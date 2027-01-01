package chats

import (
	"context"
	"errors"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sandboxwait"
)

// Start launches a follower for every chat that runs (one left running by a server that went down is caught up
// here), stops what still runs of the others (a server that went down between an answer's end and its unit's stop)
// and retries the sandbox cleanup of the removed ones. Its context is the server's: the followers outlive the
// requests that ask questions (net/http cancels a request's context when its handler returns).
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	list, err := s.Store.Running(ctx)
	if err != nil {
		return err
	}
	live, err := s.Store.List(ctx, maxList)
	if err != nil {
		return err
	}
	for _, c := range list {
		s.follow(c.ID, c.WaitingMsg, true)
	}
	for _, c := range live {
		if !c.Running {
			s.stopIdle(c.ID)
		}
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

// follow starts the follower of the chat's question msg ("" : the question is on file already) unless one runs.
// resumed: the run is one a server start found, not one just asked. The follower lives on the server's context,
// never the request's: net/http cancels that when its handler returns.
func (s *Service) follow(id, msg string, resumed bool) {
	s.mu.Lock()
	if s.follows[id] != nil {
		s.mu.Unlock()
		return
	}
	base := s.base
	if base == nil {
		base = context.Background()
	}
	fctx, cancel := context.WithCancel(base)
	f := &follower{cancel: cancel, msg: msg, seenQ: msg == "", resumed: resumed}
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
	retry, maxRetry := s.waits()
	// A sandbox that does not run is asked again ever more rarely; a change of the sandbox (a start) asks at once.
	changes, unsubscribe := sandboxwait.Changes(s.Hub)
	defer unsubscribe()
	wait := retry
	for ctx.Err() == nil {
		sandboxwait.Drain(changes) // only changes after this look count
		next := retry
		api, err := s.Sandboxes.Warm(ctx)
		if err == nil {
			if s.mirror(ctx, api, id, f) == passDone {
				return
			}
		}
		// Proven stopped (never ErrMayRun): the chat's unit went without a turn end, and only the next question starts
		// it again, which a running chat refuses.
		if errors.Is(err, sandboxes.ErrNotWarm) && s.fail(ctx, id, f) == nil {
			return
		}
		if sandboxwait.NotRunning(err) {
			next, wait = wait, min(wait*2, maxRetry)
		} else {
			wait = retry
		}
		sandboxwait.Wait(ctx, changes, next)
	}
}

// waits are the follower's plain retry and its longest wait for a sandbox that does not run.
func (s *Service) waits() (retry, maxRetry time.Duration) {
	return sandboxwait.FollowWaits(s.Retry, s.MaxRetry)
}

// passEnd is how a mirror pass ended.
type passEnd int

const (
	// passDone: the run is over (the answer ended, the chat failed, or the server is going down); the follower
	// ends.
	passDone passEnd = iota
	// passBroke: the pass could not go on; the caller dials the stream again.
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

// pass is one read of a chat's log: its position. A turn end closes the run only once the run's question is on
// file (its message.user, on the follower): an end before it is history — the host logs a crash's open turn lost at
// its next start, which is the next question's — and never closes a later answer. The question's id waits on the
// row (Chat.WaitingMsg), so a follower a restart starts knows to wait for it too. A run whose question is on file
// already closes on the first end.
type pass struct {
	ctx context.Context
	s   *Service
	api flowdproto.API
	id  string
	f   *follower
	se  metering.Session
	seq int64
}

// mirror follows one stream from the chat's followed_seq: every event is metered first and then recorded as
// processed (one write each), so a crash in between hands it to the meter again (idempotent by session and seq)
// and never skips it. The turn's end is one write with the row's end state, so a restart in between loses nothing.
// While the stream is open the unit is proven every check: a host that died without a turn end leaves nothing in
// the log and its stream goes on. Before the unit is judged the log is read to its end, so a turn end already in it
// is the answer's end and never a dead unit's.
func (s *Service) mirror(ctx context.Context, api flowdproto.API, id string, f *follower) passEnd {
	c, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return passDone // evicted and gone: nothing to follow
	}
	if err != nil {
		return passBroke
	}
	p := &pass{ctx: ctx, s: s, api: api, id: id, f: f, seq: c.FollowedSeq,
		se: metering.Session{ID: id, ProjectID: UsageProject, Provider: string(event.ProviderClaude), Model: Model,
			Effort: string(Effort)}}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan streamItem)
	from := p.seq // the producer's own start: the consumer advances p.seq as it goes
	go func() {
		defer close(events)
		for e, err := range api.Events(pctx, id, from) {
			select {
			case events <- streamItem{e, err}:
			case <-pctx.Done():
				return
			}
		}
	}()
	check := time.NewTicker(s.check())
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return passDone // the server is going down: the run is nobody's to end
		case it, ok := <-events:
			if !ok {
				return p.judge()
			}
			if it.err != nil {
				return p.judge()
			}
			switch over, broke := p.handle(it.e); {
			case over:
				return passDone
			case broke:
				return passBroke
			}
		case <-check.C:
			// The log first: a turn end already in it is the answer's end, never a dead unit's.
			switch over, broke := p.settle(); {
			case over:
				return passDone
			case broke:
				return passBroke
			}
			// The stream goes on while a host died without a turn end: the unit is its only sign. A sandbox that
			// does not answer is no dead unit: the chat stays running and the next look is its own.
			if over, broke := p.failIfDead(); over {
				return passDone
			} else if broke {
				return passBroke
			}
			if over, broke := p.failIfUnasked(); over {
				return passDone
			} else if broke {
				return passBroke
			}
		}
	}
}

// handle processes one event: over once the run is over, broke when the pass cannot go on (the same event is read
// again after the wait: the meter is idempotent by session and seq).
func (p *pass) handle(e event.Event) (over, broke bool) {
	if e.Seq <= 0 || e.Seq <= p.seq {
		return false, false
	}
	if p.s.Meter != nil {
		if err := p.s.Meter.Observe(p.ctx, p.se, e); err != nil {
			p.s.log().Warn("metering the chat's event", "chat", p.id, "seq", e.Seq, logging.Err(err))
			return false, true
		}
	}
	if e.Kind == event.KindMessageUser && p.f.msg != "" {
		if pl, err := e.Payload(); err == nil {
			if um, ok := pl.(*event.UserMessage); ok && um.MessageID == p.f.msg {
				// The run's question is on file: a turn end from here on may be its answer's. The row says so
				// with the progress, so a follower a restart starts knows it too.
				p.f.seenQ = true
				if err := p.s.Store.SetAsked(p.ctx, p.id, e.Seq); err != nil {
					p.s.log().Warn("recording the chat's question", "chat", p.id, "seq", e.Seq, logging.Err(err))
					return false, true
				}
				p.seq = e.Seq
				return false, false
			}
		}
	}
	if e.Kind == event.KindTurnEnded {
		if !p.f.seenQ {
			// The end of a turn of before this question: history, recorded and read on.
			if err := p.s.Store.SetFollowed(p.ctx, p.id, e.Seq); err != nil {
				p.s.log().Warn("recording the chat's progress", "chat", p.id, "seq", e.Seq, logging.Err(err))
				return false, true
			}
			p.seq = e.Seq
			return false, false
		}
		var te event.TurnEnded
		if pl, err := e.Payload(); err == nil {
			te = *pl.(*event.TurnEnded)
		}
		failed := te.Outcome == event.TurnOutcomeError || te.Outcome == event.TurnOutcomeLost
		if err := p.s.answered(p.ctx, p.id, e.Seq, failed, p.f); err != nil {
			return false, true // a broken pass: the turn end is read again and the write retried
		}
		return true, false
	}
	if err := p.s.Store.SetFollowed(p.ctx, p.id, e.Seq); err != nil {
		p.s.log().Warn("recording the chat's progress", "chat", p.id, "seq", e.Seq, logging.Err(err))
		return false, true
	}
	p.seq = e.Seq
	return false, false
}

// settleReads is how many reads of the log in a row must fail, its unit known dead at each, before the unit is judged
// without them.
const settleReads = 3

// settle reads the chat's log to its end (up to stream.caught_up) before the unit is judged: what the stream holds
// is more than one parked event, and a turn end in the backlog is the answer's end. A log that could not be read to
// its end breaks the pass while the unit runs or flowd cannot say. Of a dead unit it is read again, settleReads times in
// all: a log nobody can read would keep the chat running for good.
func (p *pass) settle() (over, broke bool) {
	retry, _ := p.s.waits()
	for try := 1; ; try++ {
		over, broke, read := p.readOn()
		if over || broke || read {
			return over, broke
		}
		if running, known := unitRunning(p.ctx, p.api, p.id); !known || running {
			return false, true
		}
		if try == settleReads {
			p.s.log().Warn("the chat's log cannot be read and its unit is dead", "chat", p.id)
			return false, false
		}
		sandboxwait.Wait(p.ctx, nil, retry)
	}
}

// readOn reads the chat's log on from the pass's position; read: up to its end. A session flowd does not know has no
// log to read.
func (p *pass) readOn() (over, broke, read bool) {
	for e, err := range p.api.Events(p.ctx, p.id, p.seq) {
		if err != nil {
			return false, false, errors.Is(err, flowdproto.ErrNotFound)
		}
		if e.Kind == event.KindStreamCaughtUp {
			return false, false, true
		}
		if over, broke := p.handle(e); over || broke {
			return over, broke, false
		}
	}
	return false, false, false
}

// failIfDead fails the run when the unit died without a turn end; broke when the row could not say so.
func (p *pass) failIfDead() (over, broke bool) {
	if running, known := unitRunning(p.ctx, p.api, p.id); !known || running {
		return false, false
	}
	if err := p.s.fail(p.ctx, p.id, p.f); err != nil {
		return false, true
	}
	return true, false
}

// failIfUnasked fails a run a server start found whose question the log does not hold: the server before ended between
// the unit's start and the send. The unit waits for a message nobody sends, and the question's text is not kept, so
// the owner asks again. Only at a check, never as soon as the log is read: a send the server before had under way has
// landed by then.
func (p *pass) failIfUnasked() (over, broke bool) {
	if p.f.seenQ || !p.f.resumed {
		return false, false
	}
	asked, known := p.asked()
	if !known {
		return false, false
	}
	if asked {
		p.f.resumed = false // it waits in the host's queue: its turn comes
		return false, false
	}
	p.s.log().Warn("the chat's question was never sent, the run failed", "chat", p.id)
	if err := p.s.fail(p.ctx, p.id, p.f); err != nil {
		return false, true
	}
	p.s.stopIdle(p.id)
	return true, false
}

// asked reports whether the chat's log holds the run's question, queued or delivered; known false when the log could
// not be read to its end. From the log's start: a question queued before the restart may lie behind the progress.
func (p *pass) asked() (asked, known bool) {
	for e, err := range p.api.Events(p.ctx, p.id, 0) {
		if err != nil {
			return false, false
		}
		if e.Kind == event.KindStreamCaughtUp {
			return false, true
		}
		if e.Kind != event.KindMessageQueued && e.Kind != event.KindMessageUser {
			continue
		}
		pl, err := e.Payload()
		if err != nil {
			continue
		}
		switch m := pl.(type) {
		case *event.MessageQueued:
			asked = m.MessageID == p.f.msg
		case *event.UserMessage:
			asked = m.MessageID == p.f.msg
		}
		if asked {
			return true, true
		}
	}
	return false, false
}

// judge settles the log and then judges the unit: the stream is gone (or broke), and a run whose turn end is
// already in the log is answered, not failed on the dead unit that logged it.
func (p *pass) judge() passEnd {
	if over, broke := p.settle(); over {
		return passDone
	} else if broke {
		return passBroke
	}
	if over, broke := p.failIfDead(); over {
		return passDone
	} else if broke {
		return passBroke
	}
	return passBroke // the unit runs: the stream is dialled again
}

// answered records the end of the chat's answer at seq and stops its unit: nothing runs between two questions. A
// turn that ended interrupted is no failure. Under the chat's lock, and the follower's place is freed in it, before
// the row says the run is over: an ask right after starts its own follower, and its host is not stopped here. An
// error comes back: the pass breaks and the turn end is read again (the meter is idempotent by session and seq). A
// stop that fails is stopIdle's: the answer is there, the chat does not read as running for it.
func (s *Service) answered(ctx context.Context, id string, seq int64, failed bool, self *follower) error {
	unlock := s.lock(id)
	defer unlock()
	s.unfollow(id, self)
	if err := s.Store.SetAnswered(ctx, id, seq, failed, s.now()); err != nil {
		return err
	}
	if err := s.stopUnit(ctx, id); err != nil {
		s.log().Warn("stopping the chat's unit after its answer (trying again)", "chat", id, logging.Err(err))
		s.stopIdle(id)
	}
	s.publish()
	return nil
}

// fail records that the chat's run ended without a turn end (its unit died or its sandbox stopped): the answer
// failed and the chat reads unread until seen. The next question clears it. The follower's place goes with it
// (answered), and an error comes back for a retry.
func (s *Service) fail(ctx context.Context, id string, self *follower) error {
	unlock := s.lock(id)
	defer unlock()
	s.unfollow(id, self)
	if err := s.Store.SetFailed(ctx, id, s.now()); err != nil {
		return err
	}
	s.publish()
	return nil
}

// unfollow frees the follower's place in the map; callers hold the chat's lock. The map itself is s.mu's.
func (s *Service) unfollow(id string, self *follower) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.follows[id] == self {
		delete(s.follows, id)
	}
}

// stopUnit stops the chat's host unit after its answer; its directory and log stay for the next question. A unit
// flowd no longer knows has nothing to stop. It never starts a stopped sandbox.
func (s *Service) stopUnit(ctx context.Context, id string) error {
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return err
	}
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return err
	}
	return nil
}

// stopIdle stops the unit of a chat no answer runs for, in the background and until it does not run: a unit left
// behind holds its memory until the chat's eviction. It ends with the chat asked again (the next answer's end stops
// the unit) or removed (the cleanup does).
func (s *Service) stopIdle(id string) {
	s.mu.Lock()
	ctx := s.base
	if ctx == nil {
		ctx = context.Background()
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		changes, unsubscribe := sandboxwait.Changes(s.Hub)
		defer unsubscribe()
		retry, maxRetry := s.waits()
		wait := retry
		for ctx.Err() == nil {
			sandboxwait.Drain(changes) // only changes after this look count
			err := s.stopIfIdle(ctx, id)
			if err == nil {
				return
			}
			next := retry
			if sandboxwait.NotRunning(err) {
				next, wait = wait, min(wait*2, maxRetry)
			} else {
				wait = retry
				s.log().Debug("stopping the idle chat's unit", "chat", id, logging.Err(err))
			}
			sandboxwait.Wait(ctx, changes, next)
		}
	}()
}

// stopIfIdle is one try of stopIdle, under the chat's lock: an ask never loses the unit it started. nil: nothing is
// left to stop.
func (s *Service) stopIfIdle(ctx context.Context, id string) error {
	defer s.lock(id)()
	c, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || err == nil && c.Running {
		return nil
	}
	if err != nil {
		return err
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return err
	}
	if running, known := unitRunning(ctx, api, id); known && !running {
		return nil
	}
	return s.stopUnit(ctx, id)
}

// unitRunning is the chat's unit state; known false when flowd cannot say (an unreachable one is no dead unit). A
// unit flowd does not know at all is known and not running: a row whose session was never there is failed, not
// redialled for ever.
func unitRunning(ctx context.Context, api flowdproto.API, id string) (running, known bool) {
	st, err := api.Session(ctx, id)
	if err != nil {
		return false, errors.Is(err, flowdproto.ErrNotFound)
	}
	return st.Unit.Running(), true
}

// evict keeps the chat list at maxList: every chat past the newest five is removed and its sandbox cleanup runs at
// once (its follower ends with the row). One at a time and under its chat's lock, re-read and re-checked against
// the newest five: an ask between the list and the lock makes a chat one of the newest (and sets it running) and
// must spare it, while the next round takes the one that took its place.
func (s *Service) evict(ctx context.Context) {
	for range 2 * maxList {
		list, err := s.Store.Beyond(ctx, maxList)
		if err != nil {
			s.log().Warn("listing the chats to evict", logging.Err(err))
			return
		}
		if len(list) == 0 {
			return
		}
		if s.removeChat(ctx, list[0].ID) {
			continue // the next one past the newest five
		}
		// Spared: it is one of the newest now. The next round's list says who took its place.
	}
}

// removeChat removes one chat and cleans its sandbox up: the row goes when the cleanup did. ok false: the chat is
// not the one to go (an ask got in first).
func (s *Service) removeChat(ctx context.Context, id string) bool {
	unlock := s.lock(id)
	removed := false
	if _, err := s.Store.Get(ctx, id); err == nil {
		if list, err := s.Store.Beyond(ctx, maxList); err == nil && containsID(list, id) {
			if err := s.Store.SetRemoved(ctx, id, s.now()); err == nil {
				removed = true
			} else {
				s.log().Warn("removing the oldest chat", "chat", id, logging.Err(err))
			}
		}
	}
	unlock()
	if !removed {
		return false
	}
	s.cleanRemoved(ctx, id) // one that fails leaves the row removed: retryCleanups finishes it
	return true
}

// containsID reports whether the list names the id.
func containsID(list []Chat, id string) bool {
	for _, c := range list {
		if c.ID == id {
			return true
		}
	}
	return false
}

// retryCleanups finishes the sandbox cleanup of every removed chat and drops its row on success: the cleanup the
// sandbox was down for, at the server's start and on every create.
func (s *Service) retryCleanups(ctx context.Context) {
	list, err := s.Store.Removed(ctx)
	if err != nil {
		s.log().Warn("listing the removed chats", logging.Err(err))
		return
	}
	for _, c := range list {
		s.cleanRemoved(ctx, c.ID)
	}
}

// cleanRemoved cleans one removed chat up and drops its row. Under the chat's lock and only while its row still
// waits: the server start's pass and a create's eviction can both have listed it, and the second finds it done.
func (s *Service) cleanRemoved(ctx context.Context, id string) {
	defer s.lock(id)()
	list, err := s.Store.Removed(ctx)
	if err != nil {
		s.log().Warn("listing the removed chats", logging.Err(err))
		return
	}
	if !containsID(list, id) {
		return
	}
	s.stopFollower(id)
	if err := s.cleanup(ctx, id); err != nil {
		s.log().Warn("removed chat's sandbox cleanup", "chat", id, logging.Err(err))
		return
	}
	s.dropRemoved(ctx, id)
	s.publish()
}

// cleanup runs one removed chat's sandbox cleanup: its unit, directory and agent state stop and go first
// (StopSession remove), then its log (DropSessionLog). A session flowd no longer knows has nothing left to do, and
// a log already gone is nothing left to drop.
func (s *Service) cleanup(ctx context.Context, id string) error {
	api, err := s.Sandboxes.Warm(ctx) // never start a stopped sandbox for a cleanup
	if err != nil {
		return err
	}
	if err := api.StopSession(ctx, id, true); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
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
		s.log().Warn("dropping the removed chat's row", "chat", id, logging.Err(err))
	}
}
