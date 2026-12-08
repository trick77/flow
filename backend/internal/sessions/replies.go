package sessions

import (
	"cmp"
	"context"
	"errors"
	"sync"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// The replies: a message one session sends another it did not start is a request (session_requests) that its turn's
// end in the target answers, exactly once. The follower moves the request with the target's log (mirrorRequests),
// replyPass takes the stored reply to the sender as a child.report marked peer. What is owed comes from the row alone,
// and the command id names the request: a Flow restart loses no reply and the host answers a repeat as a duplicate.

const (
	replyEmpty    = "The turn ended without a reply."
	replyRemoved  = "The owner removed the message before it was read."
	replyArchived = "The session was archived before it answered."
)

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
		return s.Store.StartRequest(ctx, um.MessageID)
	case event.KindMessageDequeued:
		md := p.(*event.MessageDequeued)
		if md.Reason != event.DequeueReasonRemoved {
			return nil
		}
		n, err = s.Store.FailRequest(ctx, md.MessageID, replyRemoved)
	default: // KindTurnEnded
		outcome := event.ReportOutcomeFailed
		if err == nil && p.(*event.TurnEnded).Outcome == event.TurnOutcomeCompleted {
			outcome = event.ReportOutcomeDone
		}
		text := m.LastText
		if !m.SetLastText { // the row holds the turn's text already (turnText)
			se, err := s.Store.Get(ctx, id)
			if err != nil {
				return err
			}
			text = se.LastText
		}
		n, err = s.Store.AnswerStarted(ctx, id, string(outcome),
			cmp.Or(apitypes.CutBytes(text, reportSummaryMax), replyEmpty))
	}
	if n > 0 {
		s.kickReports()
	}
	return err
}

// replyPass sends the replies due, as reportPass the reports: never starting the sandbox, each sender's in order, the
// senders' side by side (at most reportParents at once), one whose send failed skipped until its back-off ends. A
// back-off that ends is found by RunReports' tick.
func (s *Service) replyPass(ctx context.Context) {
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

// reply takes a request's reply to its sender; a sender gone or archived is told nothing, and the reply counts as
// delivered. False: the request stays due and the next try sends the same command again.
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
	if err == nil && sender.ArchivedAt == nil {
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
