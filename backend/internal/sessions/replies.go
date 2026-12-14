package sessions

import (
	"cmp"
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// The replies: a message one session sends another it did not start is a request (session_requests) that its turn's
// end in the target answers, exactly once. The follower moves the request with the target's log (mirrorRequests),
// replyPass takes the stored reply to the sender as a child.report marked peer. What is owed comes from the row alone,
// and the command id names the request: a Flow restart loses no reply and the host answers a repeat as a duplicate.

const (
	replyEmpty      = "The turn ended without a reply."
	replyRemoved    = "The owner removed the message before it was read."
	replyArchived   = "The session was archived before it answered."
	replyLost       = "The message was lost before the session read it."
	replyUnreadable = "The reply could not be read: ask again or read the session with get_status."
)

// requestStale is how long a request stays unanswered without moving before sweepRequests looks after it.
const requestStale = 2 * time.Minute

// turnAnswer is what a request is answered when its turn ended with outcome, having said text last.
func turnAnswer(outcome event.TurnOutcome, text string) (event.ReportOutcome, string) {
	out := event.ReportOutcomeFailed
	if outcome == event.TurnOutcomeCompleted {
		out = event.ReportOutcomeDone
	}
	return out, cmp.Or(apitypes.CutBytes(text, reportSummaryMax), replyEmpty)
}

// turnOutcome is a turn.ended's outcome, "" when it cannot be read.
func turnOutcome(e event.Event) event.TurnOutcome {
	if p, err := e.Payload(); err == nil {
		return p.(*event.TurnEnded).Outcome
	}
	return ""
}

// mirrorRequests moves the requests to session id along with its log's event e; m is e's mirror, not applied yet.
// Repeating it for the same event changes nothing.
func (s *Service) mirrorRequests(ctx context.Context, id string, e event.Event, m Mirror) error {
	switch e.Kind {
	case event.KindMessageUser, event.KindMessageDequeued, event.KindTurnEnded:
	default:
		return nil
	}
	p, err := e.Payload()
	if err != nil && e.Kind != event.KindTurnEnded {
		return nil // an event that does not read moves nothing
	}
	n := 0
	switch e.Kind {
	case event.KindMessageUser:
		um := p.(*event.UserMessage)
		if um.Origin != event.MessageOriginPeerSession {
			return nil
		}
		return s.Store.StartRequest(ctx, um.MessageID, e.Seq)
	case event.KindMessageDequeued:
		md := p.(*event.MessageDequeued)
		if md.Reason != event.DequeueReasonRemoved {
			return nil
		}
		n, err = s.Store.AnswerRequest(ctx, md.MessageID, string(event.ReportOutcomeFailed), replyRemoved)
	default: // KindTurnEnded
		outcome, reply := turnAnswer(turnOutcome(e), m.LastText)
		if !m.SetLastText {
			// turnText leaves the row's text standing: it is the turn's, or there is none and the log was unreadable (a turn
			// that said nothing sets the empty text).
			se, err := s.Store.Get(ctx, id)
			if err != nil {
				return err
			}
			if outcome, reply = turnAnswer(turnOutcome(e), se.LastText); se.LastText == "" {
				outcome, reply = event.ReportOutcomeFailed, replyUnreadable
			}
		}
		n, err = s.Store.AnswerStarted(ctx, id, string(outcome), reply)
	}
	if n > 0 {
		s.kickReports()
	}
	return err
}

// sweepRequests settles the requests nothing moved for requestStale, so each ends in a reply: their session archived
// or gone, their message lost on the way, an event the mirror missed. One whose message still waits or whose turn still
// runs is left alone for another requestStale. It looks twice per requestStale, not at every pass.
func (s *Service) sweepRequests(ctx context.Context) {
	now, stale := s.now(), cmp.Or(s.requestStale, requestStale)
	if now.Sub(s.requestsSweptAt) < stale/2 {
		return
	}
	s.requestsSweptAt = now
	list, err := s.Store.StaleRequests(ctx, now.Add(-stale))
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("replies: reading the stale requests", "err", err)
		}
		return
	}
	if len(list) == 0 {
		return
	}
	byTarget := map[string][]Request{}
	for _, r := range list {
		if !s.deciding(r.ID) {
			byTarget[r.ToSession] = append(byTarget[r.ToSession], r)
		}
	}
	api, apiErr := s.Sandboxes.Warm(ctx)
	for to, requests := range byTarget {
		se, err := s.Store.Get(ctx, to)
		switch {
		case errors.Is(err, ErrNotFound) || err == nil && se.ArchivedAt != nil:
			_, err = s.Store.FailRequestsTo(ctx, to, replyArchived)
			s.kickReports()
		case err == nil && apiErr == nil:
			err = s.settleFromLog(ctx, api, to, requests)
		}
		if err != nil && ctx.Err() == nil {
			s.Log.Warn("replies: settling stale requests", "session", to, "err", err)
		}
	}
}

// deciding reports whether a control request is being decided: its message may be on its way now.
func (s *Service) deciding(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight[id]
}

// loggedRequest is what a session's log tells of a request to it.
type loggedRequest struct {
	queued, removed, read, ended bool
	outcome                      event.ReportOutcome // with ended, as reply
	reply                        string
}

// settleFromLog answers those of the requests to session to that its log shows over: their turn ended, the owner
// removed them, or they neither wait nor were ever read. The log is read from where the first of them begins. Not from
// the row's turn_end_seq: a message queued before that turn's end and still waiting would count as lost. A log flowd
// does not know has none of them.
func (s *Service) settleFromLog(ctx context.Context, api flowdproto.API, to string, requests []Request) error {
	found := map[string]*loggedRequest{}
	after := int64(math.MaxInt64)
	for _, r := range requests {
		found[r.ID] = &loggedRequest{}
		begin := r.StartedSeq
		if r.State == "started" {
			begin-- // that event is the request's own
		}
		after = max(0, min(after, begin))
	}
	var open []*loggedRequest // read, their turn not ended yet
	text := ""
	err := readTurn(ctx, api, to, after, math.MaxInt64, func(e event.Event) {
		if e.Kind == event.KindTurnEnded {
			for _, l := range open {
				l.ended = true
				l.outcome, l.reply = turnAnswer(turnOutcome(e), text)
			}
			open = nil
			return
		}
		p, err := e.Payload()
		if err != nil {
			return
		}
		switch p := p.(type) {
		case *event.MessageQueued:
			if l := found[p.MessageID]; l != nil {
				l.queued = true
			}
		case *event.MessageDequeued:
			if l := found[p.MessageID]; l != nil {
				l.queued, l.removed = false, p.Reason == event.DequeueReasonRemoved
			}
		case *event.UserMessage:
			if l := found[p.MessageID]; l != nil && !l.read {
				l.read = true
				open = append(open, l)
			}
		case *event.TurnStarted:
			text = ""
		case *event.AssistantText:
			if e.ParentTool == "" {
				text = p.Text
			}
		}
	})
	if err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return err
	}
	for id, l := range found {
		switch {
		case l.ended:
		case l.read || l.queued:
			if err := s.Store.TouchRequest(ctx, id, s.now()); err != nil {
				return err
			}
			continue
		case l.removed:
			l.outcome, l.reply = event.ReportOutcomeFailed, replyRemoved
		default:
			l.outcome, l.reply = event.ReportOutcomeFailed, replyLost
		}
		if _, err := s.Store.AnswerRequest(ctx, id, string(l.outcome), l.reply); err != nil {
			return err
		}
		s.kickReports()
	}
	return nil
}

// replyPass sends the replies due, then sweeps: a slow read of a log holds up no reply. What the sweep answers goes out
// with the pass it kicks.
func (s *Service) replyPass(ctx context.Context) {
	s.sendReplies(ctx)
	s.sweepRequests(ctx)
}

// sendReplies sends the replies due as reportPass the reports: never starting the sandbox, each sender's in order, the
// senders' side by side (at most reportParents at once), one whose send failed skipped until its back-off ends. A
// back-off that ends is found by RunReports' tick.
func (s *Service) sendReplies(ctx context.Context) {
	list, err := s.Store.RequestsDue(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("replies: reading the requests due", "err", err)
		}
		return
	}
	due := map[string][]Request{}
	for _, r := range list {
		due[r.FromSession] = append(due[r.FromSession], r)
	}
	for id := range s.replyBackoff {
		if len(due[id]) == 0 {
			delete(s.replyBackoff, id)
		}
	}
	if len(due) == 0 {
		return
	}
	if _, err := s.Sandboxes.Warm(ctx); err != nil {
		if !NotRunning(err) && ctx.Err() == nil {
			s.Log.Debug("replies: reaching the sandbox", "err", err)
		}
		return
	}
	now := s.now()
	var mu sync.Mutex
	failed := map[string]bool{}
	sem := make(chan struct{}, reportParents)
	var wg sync.WaitGroup
	for id, requests := range due {
		if now.Before(s.replyBackoff[id].until) {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			ok := true
			for _, r := range requests {
				if ok = ok && s.reply(ctx, r); !ok {
					break // the rest waits for the back-off: a send to that session is likely to fail too
				}
			}
			mu.Lock()
			defer mu.Unlock()
			failed[id] = !ok
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	now = s.now()
	for id, f := range failed {
		if !f {
			delete(s.replyBackoff, id)
			continue
		}
		if s.replyBackoff == nil {
			s.replyBackoff = map[string]reportBackoff{}
		}
		d := reportBackoffMin
		if b, ok := s.replyBackoff[id]; ok {
			d = min(b.delay*2, reportBackoffMax)
		}
		s.replyBackoff[id] = reportBackoff{until: now.Add(d), delay: d}
	}
}

// reply takes a request's reply to its sender; a sender gone, archived or a built spec (frozen: it starts no turn) is
// told nothing, and the reply counts as delivered. False: the request stays due and the next try sends the same
// command again.
func (s *Service) reply(ctx context.Context, r Request) bool {
	defer s.Lock("reply-" + r.ID)()
	warn := func(what string, err error) bool {
		if ctx.Err() == nil {
			s.Log.Warn("replies: "+what, "request", r.ID, "from", r.FromSession, "to", r.ToSession, "err", err)
		}
		return false
	}
	sender, err := s.Store.Get(ctx, r.FromSession)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return warn("reading the sender", err)
	}
	if err == nil && sender.ArchivedAt == nil && !frozen(sender) {
		target, err := s.Store.Get(ctx, r.ToSession)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return warn("reading the session that replies", err)
		}
		sendCtx, cancel := context.WithTimeout(ctx, reportSendTimeout)
		defer cancel()
		_, err = s.Command(sendCtx, sender.ID, "reply-"+r.ID, event.CmdChildReport, event.ChildReport{
			Session: r.ToSession, Title: target.Title, Outcome: event.ReportOutcome(r.Outcome), Summary: r.Reply, Peer: true})
		var ae *apitypes.Error
		if err != nil && (!errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSessionArchived) {
			return warn("sending", err)
		}
	}
	if err := s.Store.RequestDelivered(ctx, r.ID); err != nil {
		return warn("marking a reply delivered", err)
	}
	return true
}
