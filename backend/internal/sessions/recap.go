package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/sandboxes"
)

const (
	// DefaultRecapQuiet is how long a session stays quiet before its finished turns are recapped when RecapQuiet is
	// 0: an owner still at it would get an entry per message.
	DefaultRecapQuiet = 15 * time.Minute
	// DefaultRecapTick is how often RunRecap looks when RecapTick is 0.
	DefaultRecapTick = time.Minute
)

const (
	// recapReadWait bounds one read of a session's log delta.
	recapReadWait = 30 * time.Second
	// recapParallel is how many sessions one pass recaps at a time: each holds a helper call.
	recapParallel = 2
	// recapMaxChunks bounds the calls of one run; the rest of a long delta waits for the next pass.
	recapMaxChunks = 5
	// recapSmallRunes: a chunk with less owner and agent text than this, and no commit or pull request, is no stage
	// worth an entry. Its cursor still moves, so the pass does not read the same turns every minute.
	recapSmallRunes = 200
	// recapMaxShrink is the highest power of two the budget is divided by after failures.
	recapMaxShrink = 3
	// recapPauseAfter consecutive failures pause a session, for recapPauses in turn (the last one repeats).
	recapPauseAfter = 3
)

var recapPauses = []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour}

// recapFail is a session's failures since its last recap: n shrinks the next call's budget, until pauses it.
type recapFail struct {
	n     int
	until time.Time
}

// recapTurn is one finished turn's items; to is the seq of its turn.ended.
type recapTurn struct {
	items []helper.RecapItem
	to    int64
}

// recapChunk is the turns one call covers, up to to.
type recapChunk struct {
	items []helper.RecapItem
	to    int64
}

// RunRecap runs RecapPass at once and then every RecapTick until ctx ends; at once returns without Recaps. A failed
// pass is logged and the next one tries again.
func (s *Service) RunRecap(ctx context.Context) {
	if s.Recaps == nil {
		return
	}
	t := time.NewTicker(cmp.Or(s.RecapTick, DefaultRecapTick))
	defer t.Stop()
	for {
		if n, err := s.RecapPass(ctx); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("recap sessions", "err", err)
			}
		} else if n > 0 {
			s.Log.Debug("recapped sessions", "entries", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GoRecap runs RunRecap in the background, held for WaitRecap.
func (s *Service) GoRecap(ctx context.Context) { s.recapping.Go(func() { s.RunRecap(ctx) }) }

// WaitRecap waits for the RunRecap that GoRecap started to return (after its ctx ended): no write of it lands after
// the database closed.
func (s *Service) WaitRecap() { s.recapping.Wait() }

// RecapPass recaps the sessions that are due; it returns how many entries it stored. What is due comes from the
// database every pass, so a restart loses nothing. The log is only readable in a warm sandbox, and the pass never
// starts one.
func (s *Service) RecapPass(ctx context.Context) (int, error) {
	if s.Recaps == nil {
		return 0, nil
	}
	api, err := s.Sandboxes.Warm(ctx)
	if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound) ||
		errors.Is(err, sandboxes.ErrMayRun) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// Archived sessions are listed at once: their log stays readable while the sandbox is warm, and no follower
	// exists for them.
	due, err := s.Store.RecapDue(ctx, s.now().Add(-cmp.Or(s.RecapQuiet, DefaultRecapQuiet)))
	if err != nil {
		return 0, err
	}
	run := s.recapPick(due)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int
	)
	slots := make(chan struct{}, recapParallel)
	for _, se := range run {
		if ctx.Err() != nil {
			s.recapDone(se.ID)
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			defer s.recapDone(se.ID)
			n := s.recapOne(ctx, api, se)
			mu.Lock()
			total += n
			mu.Unlock()
		})
	}
	wg.Wait()
	return total, ctx.Err()
}

// recapPick prunes the failure and busy state to the due list (an archived or deleted session leaves nothing
// behind) and marks busy the due sessions neither busy nor paused, which it returns.
func (s *Service) recapPick(due []Session) []Session {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]bool, len(due))
	for _, se := range due {
		ids[se.ID] = true
	}
	for id := range s.recapFails {
		if !ids[id] {
			delete(s.recapFails, id)
		}
	}
	for id := range s.recapBusy {
		if !ids[id] {
			delete(s.recapBusy, id)
		}
	}
	if s.recapBusy == nil {
		s.recapBusy = map[string]bool{}
	}
	var run []Session
	for _, se := range due {
		if s.recapBusy[se.ID] || now.Before(s.recapFails[se.ID].until) {
			continue
		}
		s.recapBusy[se.ID] = true
		run = append(run, se)
	}
	return run
}

func (s *Service) recapDone(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.recapBusy, id)
}

// recapDivisor is what the delta budget is divided by after the session's failures: an input the model keeps
// choking on shrinks.
func (s *Service) recapDivisor(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return 1 << min(s.recapFails[id].n, recapMaxShrink)
}

// recapFailed counts a failure; from the recapPauseAfter-th on in a row the session pauses. Nothing reaches the owner.
func (s *Service) recapFailed(id string, why error) {
	s.mu.Lock()
	if s.recapFails == nil {
		s.recapFails = map[string]recapFail{}
	}
	f := s.recapFails[id]
	f.n++
	if f.n >= recapPauseAfter {
		f.until = s.now().Add(recapPauses[min(f.n-recapPauseAfter, len(recapPauses)-1)])
	}
	s.recapFails[id] = f
	s.mu.Unlock()
	if f.n >= recapPauseAfter {
		s.Log.Warn("session recap paused", "session", id, "failures", f.n, "until", f.until, "err", why)
		return
	}
	s.Log.Debug("session recap failed", "session", id, "failures", f.n, "err", why)
}

func (s *Service) recapSucceeded(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.recapFails, id)
}

var (
	errRecapUnusable = errors.New("no usable recap")
	errRecapNoTurn   = errors.New("no finished turn in the log past the recap cursor")
)

// recapOne recaps the session's finished turns past its cursor in up to recapMaxChunks calls; the count of entries
// stored. Nothing is stored once ctx ended: the database closes next, and the call is redone after the restart.
func (s *Service) recapOne(ctx context.Context, api flowdproto.API, se Session) int {
	evs, err := s.recapRead(ctx, api, se)
	if err != nil {
		if ctx.Err() == nil {
			s.recapFailed(se.ID, err)
		}
		return 0
	}
	budget := helper.RecapDeltaRunes / s.recapDivisor(se.ID)
	chunks := recapChunks(recapTurns(evs), budget)
	if len(chunks) == 0 { // the log holds no turn.ended up to the row's: counted, so the session pauses
		s.recapFailed(se.ID, errRecapNoTurn)
		return 0
	}
	after, recap := se.RecapSeq, se.Recap
	stored, published := 0, false
	for _, c := range chunks {
		if ctx.Err() != nil {
			break
		}
		if recapSmall(c.items) {
			applied, err := s.Store.AddRecap(ctx, se.ID, after, c.to, "", "")
			if err != nil || !applied {
				s.recapStoreFailed(ctx, se.ID, err)
				break
			}
			after = c.to
			continue
		}
		entries, err := s.Store.RecapEntries(ctx, se.ID)
		if err != nil {
			s.recapStoreFailed(ctx, se.ID, err)
			break
		}
		texts := make([]string, len(entries))
		for i, e := range entries {
			texts[i] = e.Text
		}
		res, ok := s.Recaps.Recap(ctx, se.ID, se.ProjectID, helper.RecapInput{Title: se.Title, Entries: texts,
			Delta: c.items})
		if ctx.Err() != nil {
			break
		}
		if !ok {
			s.recapFailed(se.ID, errRecapUnusable)
			break
		}
		next := nextRecap(recap, res)
		applied, err := s.Store.AddRecap(ctx, se.ID, after, c.to, res.Entry, next)
		if err != nil || !applied { // applied false: another run wrote this delta
			s.recapStoreFailed(ctx, se.ID, err)
			break
		}
		s.recapSucceeded(se.ID)
		stored++
		if next != "" {
			recap, published = next, true
		}
		after = c.to
	}
	if published && se.ArchivedAt == nil { // Publish reports an archived session as removed
		s.Publish(ctx, se.ID)
	}
	return stored
}

// recapStoreFailed logs a store error (nil: another run wrote first, which is fine); neither counts as the model's
// failure.
func (s *Service) recapStoreFailed(ctx context.Context, id string, err error) {
	if err != nil && ctx.Err() == nil {
		s.Log.Warn("storing a session recap", "session", id, "err", err)
	}
}

// nextRecap is the recap to store with res: the model's, or, when it gave none, the entry itself for a session
// without a recap, else the old one with the entry appended while that fits; "" keeps the old one.
func nextRecap(old string, res helper.RecapResult) string {
	switch {
	case res.Recap != "":
		return res.Recap
	case old == "":
		return res.Entry
	case len(old)+1+len(res.Entry) <= helper.RecapBytes:
		return old + " " + res.Entry
	}
	return ""
}

// recapRead reads the session's log past its cursor up to its last finished turn, in the pattern of readSchedule.
// Events after TurnEndSeq belong to a turn not finished when the row was read: never half a turn.
func (s *Service) recapRead(ctx context.Context, api flowdproto.API, se Session) ([]event.Event, error) {
	rctx, cancel := context.WithTimeout(ctx, recapReadWait)
	defer cancel()
	var out []event.Event
	for e, err := range api.Events(rctx, se.ID, se.RecapSeq) {
		if err != nil {
			return nil, fmt.Errorf("reading the log for a recap: %w", err)
		}
		if e.Kind == event.KindStreamCaughtUp || e.Seq > se.TurnEndSeq {
			break
		}
		out = append(out, e)
		if e.Seq >= se.TurnEndSeq {
			break
		}
	}
	if rctx.Err() != nil {
		return nil, fmt.Errorf("reading the log for a recap: %w", rctx.Err())
	}
	return out, nil
}

// recapTurns groups the events into finished turns, each ending at its turn.ended; an unfinished turn's events are
// dropped. Owner messages and commits keep their place, the last pull request snapshot and the agent's last top-level
// reply close the turn. A subagent's text and a child's report are left out.
func recapTurns(evs []event.Event) []recapTurn {
	var (
		turns []recapTurn
		cur   []helper.RecapItem
		agent string
		prs   *event.PullRequestsUpdated
	)
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			if prs != nil {
				for _, it := range prs.Items {
					if it.Number > 0 {
						cur = append(cur, helper.RecapItem{Kind: helper.RecapPullRequest,
							Text: fmt.Sprintf("%s #%d %s (%s)", it.Repo, it.Number, it.Title, it.State)})
					}
				}
			}
			if agent != "" {
				cur = append(cur, helper.RecapItem{Kind: helper.RecapAgent, Text: agent})
			}
			turns = append(turns, recapTurn{items: cur, to: e.Seq})
			cur, agent, prs = nil, "", nil
			continue
		}
		switch e.Kind {
		case event.KindMessageUser, event.KindAssistantText, event.KindCommitsAdded, event.KindPullRequestsUpdated:
		default:
			continue
		}
		p, err := e.Payload()
		if err != nil {
			continue
		}
		switch p := p.(type) {
		case *event.UserMessage:
			if p.Origin == event.MessageOriginUser || p.Origin == event.MessageOriginParentSession {
				cur = append(cur, helper.RecapItem{Kind: helper.RecapOwner, Text: p.Text})
			}
		case *event.AssistantText:
			if e.ParentTool == "" {
				agent = p.Text
			}
		case *event.CommitsAdded:
			cur = append(cur, helper.RecapItem{Kind: helper.RecapCommit,
				Text: fmt.Sprintf("%d commit(s) in %s", p.Count, p.Repo)})
		case *event.PullRequestsUpdated:
			prs = p
		}
	}
	return turns
}

// recapChunks packs consecutive turns into at most recapMaxChunks chunks whose items stay within budget runes (each
// item counted up to helper.RecapItemRunes, as the helper cuts it); a turn larger than budget is a chunk of its own.
func recapChunks(turns []recapTurn, budget int) []recapChunk {
	var (
		out  []recapChunk
		cur  recapChunk
		size int
		open bool
	)
	for _, t := range turns {
		n := 0
		for _, it := range t.items {
			n += min(utf8.RuneCountInString(it.Text), helper.RecapItemRunes)
		}
		if open && size+n > budget {
			out = append(out, cur)
			if len(out) == recapMaxChunks {
				return out
			}
			cur, size = recapChunk{}, 0
		}
		cur.items = append(cur.items, t.items...)
		cur.to, size, open = t.to, size+n, true
	}
	if open {
		out = append(out, cur)
	}
	return out
}

// recapSmall: under recapSmallRunes of owner and agent text and no commit or pull request.
func recapSmall(items []helper.RecapItem) bool {
	n := 0
	for _, it := range items {
		switch it.Kind {
		case helper.RecapCommit, helper.RecapPullRequest:
			return false
		}
		n += utf8.RuneCountInString(strings.TrimSpace(it.Text))
	}
	return n < recapSmallRunes
}
