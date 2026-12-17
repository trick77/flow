package chats

import (
	"context"
	"errors"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sessions"
)

// Start launches a follower for every chat that runs (one left running by a server that went down is caught up
// here) and retries the sandbox cleanup of the removed ones.
func (s *Service) Start(ctx context.Context) error {
	list, err := s.Store.Running(ctx)
	if err != nil {
		return err
	}
	for _, c := range list {
		s.follow(ctx, c.ID)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.retryCleanups(ctx)
	}()
	return nil
}

// Wait ends with the followers (and the cleanup pass) once their context ends: shutdown.
func (s *Service) Wait() { s.wg.Wait() }

// follow starts the chat's follower unless one runs; ctx is the server's, its end stops it. Under the chat's lock:
// the caller has the chat accepted (its command sent) before its follower may judge the unit.
func (s *Service) follow(ctx context.Context, id string) {
	s.mu.Lock()
	if s.follows[id] != nil {
		s.mu.Unlock()
		return
	}
	fctx, cancel := context.WithCancel(ctx)
	f := &follower{cancel: cancel}
	if s.follows == nil {
		s.follows = map[string]*follower{}
	}
	s.follows[id] = f
	s.wg.Add(1)
	s.mu.Unlock()
	go s.run(fctx, f, id)
}

// stopFollower ends the chat's follower (eviction); it ends on its own and frees its place and meter state.
func (s *Service) stopFollower(id string) {
	s.mu.Lock()
	f := s.follows[id]
	s.mu.Unlock()
	if f != nil {
		f.cancel()
	}
}

// run is one follower: it reads the chat's log on, meters it and notices the end of an answer or of the run. It
// ends with the chat answered or failed, or with its context.
func (s *Service) run(ctx context.Context, f *follower, id string) {
	defer s.wg.Done()
	defer f.cancel()
	// Ending frees the place, so a follow (a chat asked again) starts a new follower; only this one's own entry
	// goes, never the one its end made room for.
	defer func() {
		if s.Meter != nil {
			s.Meter.Forget(id)
		}
		s.mu.Lock()
		if s.follows[id] == f {
			delete(s.follows, id)
		}
		s.mu.Unlock()
	}()
	retry, maxRetry := s.Retry, s.MaxRetry
	if retry == 0 {
		retry = 2 * time.Second
	}
	if maxRetry == 0 {
		maxRetry = 30 * time.Second
	}
	// A sandbox that does not run is asked again ever more rarely; a change of the sandbox (a start) asks at once.
	changes, unsubscribe := sessions.SandboxChanges(s.Hub)
	defer unsubscribe()
	wait := retry
	for ctx.Err() == nil {
		sessions.DrainChanges(changes) // only changes after this look count
		next := retry
		api, err := s.Sandboxes.Warm(ctx)
		if err == nil {
			switch s.mirror(ctx, api, id, f) {
			case passDone:
				return
			case passBroke:
				// The stream ended. A unit that does not run any more ends the run as failed: a host that died
				// without a turn end leaves nothing in the log, its stream is all the follower sees. One that runs
				// is dialled again (a flowd restart, a busy store).
				if running, known := unitRunning(ctx, api, id); known && !running {
					s.fail(ctx, id, f)
					return
				}
			}
		}
		if sessions.NotRunning(err) {
			next, wait = wait, min(wait*2, maxRetry)
		} else {
			wait = retry
		}
		sessions.WaitForSandbox(ctx, changes, next)
	}
}

// passEnd is how a mirror pass ended.
type passEnd int

const (
	// passDone: the answer ended and the row says so; the follower's work is over.
	passDone passEnd = iota
	// passBroke: the stream ended before anything ended the run; the caller judges the unit.
	passBroke
)

// streamItem is one event of a chat's stream, or its failure.
type streamItem struct {
	e   event.Event
	err error
}

// check is how often a follower proves the unit of the chat it follows while its stream stays open.
func (s *Service) check() time.Duration {
	if s.Check > 0 {
		return s.Check
	}
	return 30 * time.Second
}

// mirror follows one stream from the chat's followed_seq: every event is metered first and then recorded as
// processed (one write each), so a crash in between hands it to the meter again (idempotent by session and seq)
// and never skips it. The turn's end is one write with the row's end state, so a restart in between loses nothing.
// While the stream is open the unit is proven every check: a host that died without a turn end leaves nothing in
// the log and its stream goes on. The events the stream already holds are taken first, so a turn end in it is the
// answer's and never judged a dead unit's.
func (s *Service) mirror(ctx context.Context, api flowdproto.API, id string, f *follower) passEnd {
	c, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return passDone // evicted and gone: nothing to follow
	}
	if err != nil {
		return passBroke
	}
	se := metering.Session{ID: id, ProjectID: UsageProject, Provider: string(event.ProviderClaude), Model: Model,
		Effort: string(Effort)}
	sawTurn := false
	handle := func(it streamItem) (over, broke bool) {
		if it.err != nil {
			return false, true
		}
		e := it.e
		if e.Seq <= 0 || e.Seq <= c.FollowedSeq {
			return false, false
		}
		if s.Meter != nil {
			if err := s.Meter.Observe(ctx, se, e); err != nil {
				s.log().Warn("metering the chat's event", "chat", id, "seq", e.Seq, "err", err)
				return false, true // the same event again after the wait: the meter is idempotent by session and seq
			}
		}
		if e.Kind == event.KindTurnStarted {
			sawTurn = true
		}
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			if p, perr := e.Payload(); perr == nil {
				te = *p.(*event.TurnEnded)
			}
			// A turn the crash left open is logged lost at the host's next start (docs/events.md, "Status"): it
			// ends a run of before this one, not the question this follower follows. The next turn is the answer.
			if te.Outcome == event.TurnOutcomeLost && !sawTurn {
				if err := s.Store.SetFollowed(ctx, id, e.Seq); err != nil {
					s.log().Warn("recording the chat's progress", "chat", id, "seq", e.Seq, "err", err)
					return false, true
				}
				c.FollowedSeq = e.Seq
				return false, false
			}
			failed := te.Outcome == event.TurnOutcomeError || te.Outcome == event.TurnOutcomeLost
			s.answered(ctx, id, e.Seq, failed, f)
			return true, false
		}
		if err := s.Store.SetFollowed(ctx, id, e.Seq); err != nil {
			s.log().Warn("recording the chat's progress", "chat", id, "seq", e.Seq, "err", err)
			return false, true
		}
		c.FollowedSeq = e.Seq
		return false, false
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan streamItem)
	go func() {
		defer close(events)
		for e, err := range api.Events(pctx, id, c.FollowedSeq) {
			select {
			case events <- streamItem{e, err}:
			case <-pctx.Done():
				return
			}
		}
	}()
	// drain takes what the stream already holds.
	drain := func() (over, broke, closed bool) {
		for {
			select {
			case it, ok := <-events:
				if !ok {
					return false, false, true
				}
				if over, broke := handle(it); over || broke {
					return over, broke, false
				}
			default:
				return false, false, false
			}
		}
	}
	check := time.NewTicker(s.check())
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return passDone // the server is going down: the run is nobody's to end
		case it, ok := <-events:
			if !ok {
				return passBroke
			}
			if over, broke := handle(it); over {
				return passDone
			} else if broke {
				return passBroke
			}
		case <-check.C:
			// The events first: a turn end already in the log is the answer's end, never a dead unit's.
			switch over, broke, closed := drain(); {
			case closed:
				return passBroke
			case over:
				return passDone
			case broke:
				return passBroke
			}
			// The stream goes on while a host died without a turn end: the unit is its only sign. A sandbox that
			// does not answer is no dead unit: the chat stays running and the next look is its own.
			if running, known := unitRunning(ctx, api, id); known && !running {
				s.fail(ctx, id, f)
				return passDone
			}
		}
	}
}

// answered records the end of the chat's answer at seq and stops its unit: nothing runs between two questions. A
// turn that ended interrupted is no failure. Under the chat's lock, and the follower's place is freed in it, before
// the row says the run is over: an ask right after starts its own follower, and its host is not stopped here.
func (s *Service) answered(ctx context.Context, id string, seq int64, failed bool, self *follower) {
	unlock := s.lock(id)
	defer unlock()
	if s.follows[id] == self {
		delete(s.follows, id)
	}
	if err := s.Store.SetAnswered(ctx, id, seq, failed, s.now()); err != nil {
		s.log().Warn("recording the chat's answer", "chat", id, "seq", seq, "err", err)
		return
	}
	if err := s.stopUnit(ctx, id); err != nil {
		s.log().Warn("stopping the chat's unit after its answer", "chat", id, "err", err)
	}
	s.publish()
}

// fail records that the chat's run ended without a turn end (its unit died): the answer failed and the chat reads
// unread until seen. The next question clears it. The follower's place goes with it (answered).
func (s *Service) fail(ctx context.Context, id string, self *follower) {
	unlock := s.lock(id)
	defer unlock()
	if s.follows[id] == self {
		delete(s.follows, id)
	}
	if err := s.Store.SetFailed(ctx, id, s.now()); err != nil {
		s.log().Warn("recording the chat's failure", "chat", id, "err", err)
		return
	}
	s.publish()
}

// stopUnit stops the chat's host unit after its answer; its directory and log stay for the next question. It never
// starts a stopped sandbox.
func (s *Service) stopUnit(ctx context.Context, id string) error {
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return err
	}
	return api.StopSession(ctx, id, false)
}

// unitRunning is the chat's unit state; known false when flowd cannot say.
func unitRunning(ctx context.Context, api flowdproto.API, id string) (running, known bool) {
	st, err := api.Session(ctx, id)
	if err != nil {
		return false, false
	}
	return st.Unit == flowdproto.UnitActive || st.Unit == flowdproto.UnitActivating, true
}

// evict keeps the chat list at maxList: every chat past the newest five gets removed_at, its follower ends and its
// sandbox cleanup runs at once. The row goes when the cleanup succeeded; one the sandbox was down for stays and is
// retried (retryCleanups).
func (s *Service) evict(ctx context.Context) {
	list, err := s.Store.Beyond(ctx, maxList)
	if err != nil {
		s.log().Warn("listing the chats to evict", "err", err)
		return
	}
	for _, c := range list {
		now := s.now()
		c.RemovedAt = &now
		unlock := s.lock(c.ID)
		err := s.Store.Update(ctx, c)
		unlock()
		if err != nil {
			s.log().Warn("removing the oldest chat", "chat", c.ID, "err", err)
			continue
		}
		s.stopFollower(c.ID)
		if err := s.cleanup(ctx, c.ID); err != nil {
			s.log().Warn("evicted chat's sandbox cleanup", "chat", c.ID, "err", err)
			continue
		}
		s.dropRemoved(ctx, c.ID)
		s.publish()
	}
}

// retryCleanups finishes the sandbox cleanup of every removed chat and drops its row on success: the cleanup the
// sandbox was down for, at the server's start and on every create.
func (s *Service) retryCleanups(ctx context.Context) {
	list, err := s.Store.Removed(ctx)
	if err != nil {
		s.log().Warn("listing the removed chats", "err", err)
		return
	}
	for _, c := range list {
		s.stopFollower(c.ID)
		if err := s.cleanup(ctx, c.ID); err != nil {
			s.log().Warn("removed chat's sandbox cleanup", "chat", c.ID, "err", err)
			continue
		}
		s.dropRemoved(ctx, c.ID)
		s.publish()
	}
}

// cleanup runs one removed chat's sandbox cleanup: its unit, directory and agent state stop and go first
// (StopSession remove), then its log (DropSessionLog). A log already gone is nothing left to do.
func (s *Service) cleanup(ctx context.Context, id string) error {
	api, err := s.Sandboxes.Warm(ctx) // never start a stopped sandbox for a cleanup
	if err != nil {
		return err
	}
	if err := api.StopSession(ctx, id, true); err != nil {
		return err
	}
	if err := api.DropSessionLog(ctx, id, flowdproto.SessionHistory{}); err != nil &&
		!errors.Is(err, flowdproto.ErrNotFound) {
		return err
	}
	return nil
}

// dropRemoved deletes a removed chat's row once its sandbox cleanup is done.
func (s *Service) dropRemoved(ctx context.Context, id string) {
	if err := s.Store.Delete(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
		s.log().Warn("dropping the removed chat's row", "chat", id, "err", err)
	}
}
