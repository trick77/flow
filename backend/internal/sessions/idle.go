package sessions

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxwait"
)

// DefaultSettleTick is how often RunSettle looks when SettleTick is 0: the rule counts days, an hour late is nothing.
const DefaultSettleTick = time.Hour

// SettleIdle sets aside every session quiet for SettleAfter that nothing keeps in the main list (Store.SettleIdle)
// and announces each; the count of them. A no-op while SettleAfter is 0.
func (s *Service) SettleIdle(ctx context.Context) (int, error) {
	if s.SettleAfter <= 0 {
		return 0, nil
	}
	// Read first: the pass at Flow's start knows no pull request yet, and would set aside a session that waits for a
	// merge. GitHub away holds one back for a while (pullDoubt).
	if err := s.readPulls(ctx); err != nil {
		return 0, err
	}
	now := s.now()
	ids, err := s.Store.SettleIdle(ctx, now.Add(-s.SettleAfter), now, s.pullKeeps())
	for _, id := range ids {
		s.Publish(ctx, id)
	}
	return len(ids), err
}

// RunSettle applies the idle rule at once and then every SettleTick until ctx ends; at once returns while SettleAfter
// is 0. A failed pass is logged and the next one tries again.
func (s *Service) RunSettle(ctx context.Context) {
	if s.SettleAfter <= 0 {
		return
	}
	t := time.NewTicker(cmp.Or(s.SettleTick, DefaultSettleTick))
	defer t.Stop()
	for {
		if n, err := s.SettleIdle(ctx); err != nil {
			if ctx.Err() == nil {
				s.Log.Error("settle idle sessions", logging.Err(err))
			}
		} else if n > 0 {
			s.Log.Info("settled idle sessions", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GoSettle runs RunSettle in the background, held for WaitSettle.
func (s *Service) GoSettle(ctx context.Context) { s.settling.Go(func() { s.RunSettle(ctx) }) }

// WaitSettle waits for the RunSettle that GoSettle started to return (after its ctx ended): no write of it lands
// after the database closed.
func (s *Service) WaitSettle() { s.settling.Wait() }

// DefaultIdleTick is how often RunIdle looks when IdleTick is 0.
const DefaultIdleTick = time.Minute

// Touch marks the session active now, pushing its host's idle stop out by IdleStopAfter: a message, a reply or any
// other use of the session (a preview request) calls it.
//
// Once Start runs only a followed session's clock is kept: its follower's end drops it (forgetSession). Callers touch
// before the session's lock, so before the row is read: an archived session, an id that names nothing or one whose
// follower ended would otherwise keep an entry for good. One not followed yet (a create, before its first message's
// answer) loses nothing: idleClock starts its clock at first sight.
func (s *Service) Touch(id string) {
	p := s.stopper()
	// Held over the clock's write: the follower's end takes itself off follows first and forgets the session then, so
	// it drops what a touch that still saw it wrote.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base != nil && s.follows[id] == nil {
		return
	}
	p.touch(id, s.now())
}

// dropChecked is the stopper's dropChecked.
func (s *Service) dropChecked(id string) { s.stopper().dropChecked(id) }

// idleStore is what the idle stopper reads and writes of the sessions (Store holds it).
type idleStore interface {
	List(ctx context.Context, f ListFilter) ([]Session, error)
	Get(ctx context.Context, id string) (Session, error)
	ApplyMirror(ctx context.Context, id string, m Mirror) error
}

// idleHost is all the idle stopper sees of the service. Service's fields are read at each call: some are set after the
// stopper was wired.
type idleHost interface {
	idleStore() idleStore
	// warm is the flowd of a sandbox that runs, never starting one (Sandboxes.Warm).
	warm(ctx context.Context) (flowdproto.API, error)
	logger() *slog.Logger
	now() time.Time
	// idleStopAfter is Service.IdleStopAfter.
	idleStopAfter() time.Duration

	Lock(id string) func()
	tryLock(id string) (unlock func(), ok bool)
	closeLostTurn(ctx context.Context, api flowdproto.API, id string)
	stop(ctx context.Context, api flowdproto.API, id string, remove bool) error
	hostStopped(ctx context.Context, api flowdproto.API, id string)

	schedule(id string) (st schedState, known bool)
	scheduleKeeps(id string) bool
	clearScheduled(ctx context.Context, id string)
	goRecover(ctx context.Context, api flowdproto.API, id string)

	renameAfterTurn(id string)
	Publish(ctx context.Context, id string)

	heldIDs() []string
	forgetMissing(held []string, list []Session)
}

// idleStore implements idleHost.
func (s *Service) idleStore() idleStore { return s.Store }

// warm implements idleHost.
func (s *Service) warm(ctx context.Context) (flowdproto.API, error) { return s.Sandboxes.Warm(ctx) }

// logger implements idleHost.
func (s *Service) logger() *slog.Logger { return s.Log }

// idleStopAfter implements idleHost.
func (s *Service) idleStopAfter() time.Duration { return s.IdleStopAfter }

// idleStopper stops the hosts nobody uses (Service.IdleStop) and alone keeps what it goes by, in memory only.
type idleStopper struct {
	wired sync.Once
	host  idleHost // set once, on first use (Service.stopper)

	// mu guards the maps and is held for them alone, never across a call to host: Touch takes it with Service.mu held.
	mu sync.Mutex
	// lastActive is each session's last activity (Touch): a Flow restart restarts every clock.
	lastActive map[string]time.Time
	// releaseChecked is, per session, the flowd release its host was last found not outdated against (current, or
	// not running): a running host never changes its release, so it is not asked again until it starts or stops.
	releaseChecked map[string]string
}

// stopper is the service's idle stopper, wired on first use.
func (s *Service) stopper() *idleStopper {
	p := &s.idle
	p.wired.Do(func() { p.host = s })
	return p
}

// Forget implements perSession.
func (p *idleStopper) Forget(id string) { p.dropClock(id) }

// Holds implements perSession.
func (p *idleStopper) Holds(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, clock := p.lastActive[id]
	_, checked := p.releaseChecked[id]
	return clock || checked
}

// IDs implements perSession.
func (p *idleStopper) IDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Concat(slices.Collect(maps.Keys(p.lastActive)), slices.Collect(maps.Keys(p.releaseChecked)))
}

// touch sets the session's last activity.
func (p *idleStopper) touch(id string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastActive == nil {
		p.lastActive = map[string]time.Time{}
	}
	p.lastActive[id] = at
}

// activeAt is the session's last activity, false when it has no clock; it starts none.
func (p *idleStopper) activeAt(id string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.lastActive[id]
	return at, ok
}

// idleClock is the session's last activity; a session seen for the first time is active now, so a Flow restart
// gives every running host a full period.
func (p *idleStopper) idleClock(id string) time.Time {
	now := p.host.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.lastActive[id]; ok {
		return t
	}
	if p.lastActive == nil {
		p.lastActive = map[string]time.Time{}
	}
	p.lastActive[id] = now
	return now
}

// dropClock drops the session's clock and the release its host was checked against.
func (p *idleStopper) dropClock(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.lastActive, id)
	delete(p.releaseChecked, id)
}

// checkedAgainst reports whether the session's host was found not outdated against flowd release rel.
func (p *idleStopper) checkedAgainst(id, rel string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.releaseChecked[id]
	return ok && r == rel
}

func (p *idleStopper) setChecked(id, rel string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.releaseChecked == nil {
		p.releaseChecked = map[string]string{}
	}
	p.releaseChecked[id] = rel
}

// dropChecked has the session's host asked for its release again.
func (p *idleStopper) dropChecked(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.releaseChecked, id)
}

// IdleStop stops the host of every session without activity for IdleStopAfter (Touch, mirrored events); the
// sandbox stays up and the next message resumes the session. A turn at work keeps its host (busy), and so does work
// the agent scheduled (schedule): a wake-up or cron dies with the host. Running background tasks keep it too, for up
// to backgroundKeep. A sandbox that does not run is never started for it.
// A host an older flowd release started stops sooner, after upgradeStopAfter, and also while IdleStopAfter is 0
// (upgradeStopOne). A turn at work whose host died is closed (closeDeadTurn). The count of hosts stopped; a session
// that failed is logged and tried again by the next pass.
// Each pass, also one with no sandbox running, ends with forgetting what is still held of sessions archived or deleted
// (forgetMissing): the paths that end one do so themselves, this is for what one of them missed.
func (s *Service) IdleStop(ctx context.Context) (int, error) { return s.stopper().pass(ctx) }

// pass is Service.IdleStop.
func (p *idleStopper) pass(ctx context.Context) (int, error) {
	held := p.host.heldIDs() // before the list: forgetMissing
	list, err := p.host.idleStore().List(ctx, ListFilter{})
	if err != nil {
		return 0, err
	}
	defer p.host.forgetMissing(held, list)
	if len(list) == 0 {
		return 0, nil
	}
	api, err := p.host.warm(ctx)
	// ErrMayRun: being brought up, or not yet warm; the next pass looks again, with no warning every minute.
	if sandboxwait.NotRunning(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	// flowd's release, asked once per pass and only when a host may be outdated; "" turns the upgrade rule off.
	var release *string
	flowdRelease := func() string {
		if release == nil {
			h, err := api.Hello(ctx)
			if err != nil {
				p.host.logger().Warn("flowd's release for the upgrade stop", logging.Err(err))
			}
			release = &h.Release
		}
		return *release
	}
	for _, se := range list {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if se.ArchivedAt != nil {
			continue
		}
		idle := p.host.now().Sub(p.idleClock(se.ID))
		if busy(se) {
			if idle >= deadHostAfter && atWork(se) {
				if err := p.closeDeadTurn(ctx, api, se.ID); err != nil {
					p.host.logger().Warn("looking after a working session's host", "session", se.ID, logging.Err(err))
				}
			}
			continue
		}
		if idle >= upgradeStopAfter && (se.BackgroundTasks > 0 || p.host.scheduleKeeps(se.ID)) {
			if err := p.clearDeadHost(ctx, api, se.ID); err != nil {
				p.host.logger().Warn("looking after a session host's own work", "session", se.ID, logging.Err(err))
			}
		}
		if se.BackgroundTasks > 0 && idle < backgroundKeep {
			continue // idleStopOne asks again under the lock
		}
		var stopped bool
		failure := "stopping an idle session host"
		switch {
		case p.host.idleStopAfter() > 0 && idle >= p.host.idleStopAfter():
			stopped, err = p.idleStopOne(ctx, api, se.ID)
		case se.TurnStartedAt == nil && idle >= upgradeStopAfter && !p.host.scheduleKeeps(se.ID):
			rel := flowdRelease()
			if rel == "" || p.checkedAgainst(se.ID, rel) {
				continue
			}
			failure = "stopping an outdated session host"
			stopped, err = p.upgradeStopOne(ctx, api, se.ID, rel)
		default:
			continue
		}
		if err != nil {
			p.host.logger().Warn(failure, "session", se.ID, logging.Err(err))
			continue
		}
		if stopped {
			n++
		}
	}
	return n, nil
}

// deadHostAfter is how long a turn at work logs nothing before its host is looked at (closeDeadTurn).
const deadHostAfter = 15 * time.Minute

// atWork: the session's turn is open, waits on nobody and was not cut off by a sandbox stop (turnCutOff).
func atWork(se Session) bool {
	return busy(se) && event.SessionStatus(se.Status) != event.SessionStatusFailed
}

// closeDeadTurn closes the turn of a session whose host died alone (a crash, a full work volume): nothing in the log
// says so and nobody may write to it, so its row would say working for good, its parent wait for a report that never
// comes, and the auto-update with it. A session somebody uses right now is left for the next pass, and so is one whose
// log holds more than its row: the turn may have ended there. The clock starts anew, so a close that failed is tried
// again after deadHostAfter, not every pass.
func (p *idleStopper) closeDeadTurn(ctx context.Context, api flowdproto.API, id string) error {
	dead, err := p.hostDied(ctx, api, id)
	if err != nil || !dead {
		return err
	}
	p.dropClock(id)
	p.host.closeLostTurn(ctx, api, id)
	return nil
}

// hostDied reports whether the session's turn is at work by its row, its log fully mirrored, while its host does not
// run; asked under the session's lock, as a start may be on its way.
func (p *idleStopper) hostDied(ctx context.Context, api flowdproto.API, id string) (bool, error) {
	unlock, ok := p.host.tryLock(id)
	if !ok {
		return false, nil
	}
	defer unlock()
	st, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		return false, nil // no log, so no turn in it to close
	}
	if err != nil || st.Unit == flowdproto.UnitActive || st.Unit == flowdproto.UnitActivating {
		return false, err
	}
	se, err := p.host.idleStore().Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && !over(se) && atWork(se) && st.LastSeq <= se.LastSeq, err
}

// clearDeadHost forgets the scheduled work and the background tasks of a session whose host does not run (killed, or
// gone with a rebuild whose stop its follower did not see): they died with it, nothing in the log says so, and they
// would hold the sandbox's auto-update (hostWork) for up to scheduleExpiry.
func (p *idleStopper) clearDeadHost(ctx context.Context, api flowdproto.API, id string) error {
	defer p.host.Lock(id)()
	st, err := api.Session(ctx, id)
	if err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return err
	}
	if err == nil && st.Unit == flowdproto.UnitActive {
		return nil
	}
	p.host.clearScheduled(ctx, id)
	se, err := p.host.idleStore().Get(ctx, id)
	if err != nil || se.BackgroundTasks == 0 {
		return err
	}
	zero := 0
	if err := p.host.idleStore().ApplyMirror(ctx, id, Mirror{Background: &zero, At: se.LastActivityAt}); err != nil {
		return err
	}
	p.host.renameAfterTurn(id) // no session.background comes to do it
	p.host.Publish(ctx, id)
	return nil
}

// upgradeStopAfter is how long a host an older flowd release started (its host code and sidecar are the old
// release's) may stay quiet before upgradeStopOne stops it, so the next message runs the new release.
const upgradeStopAfter = 10 * time.Minute

// upgradeStopOne stops one quiet host that runs an older release than flowd's (rel), under the session's lock, asking
// the row and the clock again. Stricter than the idle stop: no open turn at all, so a pending approval or question
// is never expired and no turn waiting on a plan ended for an upgrade. A host that runs with a plan a stop left
// open (status plan, no turn: started for a command) is stopped like any quiet one: the plan stays open. Scheduled
// work and background tasks keep the host as there, and so do the
// owner's open bash-mode runs (flowd's UserRuns), which the idle stop does not look at. Only the host
// stops; the session's terminals run on, on their own units. A host found current or not running is remembered
// against rel (releaseChecked) and not asked again until it starts or stops.
func (p *idleStopper) upgradeStopOne(ctx context.Context, api flowdproto.API, id, rel string) (bool, error) {
	if _, known := p.host.schedule(id); !known {
		p.host.goRecover(ctx, api, id)
		return false, nil
	}
	defer p.host.Lock(id)()
	se, err := p.host.idleStore().Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if se.ArchivedAt != nil || se.TurnStartedAt != nil {
		return false, nil
	}
	idle := p.host.now().Sub(p.idleClock(id))
	if idle < upgradeStopAfter || se.BackgroundTasks > 0 && idle < backgroundKeep {
		return false, nil
	}
	if _, known := p.host.schedule(id); !known || p.host.scheduleKeeps(id) {
		return false, nil // unknown: dropped meanwhile (the follower ended)
	}
	st, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		p.setChecked(id, rel)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Unit != flowdproto.UnitActive {
		p.dropClock(id)
		p.host.clearScheduled(ctx, id)
		p.setChecked(id, rel)
		return false, nil
	}
	if st.Release == rel {
		p.setChecked(id, rel)
		return false, nil
	}
	if st.Release == "" {
		return false, nil // flowd could not tell this time (a slow hello, systemctl failed): asked again next pass
	}
	// The owner's bash-mode runs (a command still running, a dev server started with &) die with the host as
	// background tasks do, and keep it as long. Not remembered: asked again next pass.
	if st.UserRuns > 0 && idle < backgroundKeep {
		return false, nil
	}
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return false, err
	}
	p.host.hostStopped(ctx, api, id)
	p.dropClock(id)
	p.host.logger().Info("outdated session host stopped", "session", id, "release", st.Release, "current", rel,
		"idle", idle.Round(time.Second))
	return true, nil
}

// scheduleKeeps reports whether the session's scheduled work keeps its host: a snapshot with items, younger than
// scheduleExpiry.
func (s *Service) scheduleKeeps(id string) bool {
	sched, _ := s.schedule(id)
	return sched.pending && s.now().Sub(sched.at) < scheduleExpiry
}

// busy: the session's turn is open and not waiting on the owner. A long tool call (a test suite without output) logs
// no events for its whole run, so the clock alone would stop an agent at work.
func busy(se Session) bool {
	if se.TurnStartedAt == nil {
		return false
	}
	switch event.SessionStatus(se.Status) {
	case event.SessionStatusApproval, event.SessionStatusQuestion, event.SessionStatusPlan:
		return false
	}
	return true
}

// Quiet reports whether nothing works: no session has an open turn or waits in the queue, none has background tasks or
// scheduled work that dies with its host (hostWork), and no host start and no send
// is under way (markSend: a message may start its host for minutes, its row idle until the host logs turn.started; so
// may a create, a held command or an image). Waiting on the owner is no work, and the owner's own runs are not looked
// at: only flowd knows them. A turn a sandbox stop cut off (status failed, turn_started_at kept) runs nowhere and is
// not work either, as the summary says. It reads the rows and the service's own state only, never the sandboxes area
// (an auto-update asks it under the sandbox's lock).
func (s *Service) Quiet(ctx context.Context) (bool, error) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		return false, err
	}
	for _, se := range list {
		if s.hostWork(se) {
			return false, nil
		}
		if event.SessionStatus(se.Status) == event.SessionStatusFailed {
			continue // a turn cut off by a sandbox stop: running nowhere (turnCutOff), as the summary says
		}
		if busy(se) || event.SessionStatus(se.Status) == event.SessionStatusQueued {
			return false, nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sends == 0 && len(s.sending) == 0, nil
}

// hostWork reports whether the session's host carries work that dies with it, turn or no turn: background tasks, for
// up to backgroundKeep, or scheduled work (scheduleKeeps). Told from the row's last activity, not the idle clock: that
// one starts anew with Flow, and a stale count would hold a rebuild for another day at each restart.
//
// Scheduled work not read back yet after Flow's start (recoverScheduled) counts as some. A log that cannot be read
// counts for backgroundKeep only, so it does not hold the image for ever.
func (s *Service) hostWork(se Session) bool {
	if over(se) {
		return false // its host never runs again
	}
	recent := s.now().Sub(se.LastActivityAt) < backgroundKeep
	if se.BackgroundTasks > 0 && recent || s.scheduleKeeps(se.ID) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.peekState(se.ID)
	return !st.scheduleKnown && (recent || st.recoverRetry == nil)
}

// idleStopOne stops one idle host under the session's lock, asking the row and the clock again: an archive or a
// message may have come first. A host that does not run drops the clock, so its next start counts from first sight.
// A host whose scheduled work is not known yet is left for this pass: its log is never read under the lock (a read
// takes up to scheduleRecoverWait), recoverScheduled reads it beside the pass.
func (p *idleStopper) idleStopOne(ctx context.Context, api flowdproto.API, id string) (bool, error) {
	if _, known := p.host.schedule(id); !known {
		p.host.goRecover(ctx, api, id)
		return false, nil
	}
	defer p.host.Lock(id)()
	se, err := p.host.idleStore().Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if se.ArchivedAt != nil || busy(se) {
		return false, nil
	}
	idle := p.host.now().Sub(p.idleClock(id))
	if idle < p.host.idleStopAfter() {
		return false, nil
	}
	st, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		p.dropClock(id)
		p.host.clearScheduled(ctx, id)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Unit != flowdproto.UnitActive {
		p.dropClock(id)
		p.host.clearScheduled(ctx, id)
		return false, nil
	}
	if _, known := p.host.schedule(id); !known {
		return false, nil // dropped meanwhile (the follower ended)
	}
	if p.host.scheduleKeeps(id) {
		return false, nil
	}
	// Background tasks (a dev server, a watcher) run in the provider process and die with the host, for up to
	// backgroundKeep. Asked after the unit: a host that is not active has none, whatever count the row still holds.
	if se.BackgroundTasks > 0 && idle < backgroundKeep {
		return false, nil
	}
	if err := p.host.stop(ctx, api, id, false); err != nil {
		return false, err
	}
	p.dropClock(id)
	p.host.logger().Info("idle session host stopped", "session", id, "idle", idle.Round(time.Second))
	return true, nil
}

// scheduleExpiry: Claude Code drops a recurring session cron 30 days after it was created, without a Stop hook to say
// so (CronCreate's result text: "Auto-expires after 30 days."; the sidecar's claude-schedules recordings). A snapshot
// older than that counts as empty for the idle stop: every item in it is at least that old.
const scheduleExpiry = 30 * 24 * time.Hour

// backgroundKeep bounds how long running background tasks keep a quiet host: a count the provider never brings back
// to 0 (a lost session.background, a backgrounded workflow that never reports its end) must not keep it for ever.
// Measured on the idle clock, which every logged event touches, so a dev server nobody looked at for a day is stopped.
const backgroundKeep = 24 * time.Hour

// SweepEvery is how often RunIdle retries the pending cleanups of archived sessions, and the drops of their logs,
// while the sandbox is warm: a container an archive could not remove would otherwise run until the next bring-up.
const SweepEvery = 10 * time.Minute

// RunIdle applies the idle stop (only its upgrade rule while IdleStopAfter is 0) at once and then every IdleTick
// until ctx ends, removes the half-made sessions nobody retried (dropHalfMade), retries pending cleanups and due log
// drops at most every SweepEvery (sweepPending), and sends the approved revisions not sent yet (deliverRevisions).
func (s *Service) RunIdle(ctx context.Context) {
	t := time.NewTicker(cmp.Or(s.IdleTick, DefaultIdleTick))
	defer t.Stop()
	for {
		s.dropHalfMade(ctx) // first: the idle stop would start a clock and a log read for one about to go
		if _, err := s.IdleStop(ctx); err != nil && ctx.Err() == nil {
			s.Log.Warn("stop idle session hosts", logging.Err(err))
		}
		s.sweepPending(ctx)
		s.deliverRevisions(ctx) // one the approval's send missed (a sandbox away, a restart in between)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// createPendingKeep is how long a session whose create was cut off before its first message, or failed while the
// sandbox kept what it had of it (undoCreate), waits for the create's retry (finishCreate) before it is removed.
const createPendingKeep = 15 * time.Minute

// dropHalfMade removes every session whose create was cut off before its first message and that nobody retried for
// createPendingKeep, as a failed create's. Only while the sandbox is warm: it is not started for it, and only flowd
// can tell that no message lies in the log unmirrored.
func (s *Service) dropHalfMade(ctx context.Context) {
	list, err := s.Store.HalfMade(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("half-made sessions to remove", logging.Err(err))
		}
		return
	}
	for _, se := range list {
		if ctx.Err() != nil {
			return
		}
		if s.now().Sub(se.CreatedAt) < createPendingKeep {
			continue
		}
		api, err := s.Sandboxes.Warm(ctx)
		if sandboxwait.NotRunning(err) {
			return
		}
		if err == nil {
			err = s.dropHalfMadeOne(ctx, api, se)
		}
		if err != nil {
			s.Log.Warn("removing a half-made session", "session", se.ID, logging.Err(err))
		}
	}
}

// dropHalfMadeOne removes se unless it is in use after all: asked again under the create's lock, which a retry holds
// from its look at the row to its answer, and the session's, as a message may be on its way. Either one taken: left
// for the next pass, as a create may run for longer than createPendingKeep and RunIdle waits for nobody's setup.
func (s *Service) dropHalfMadeOne(ctx context.Context, api flowdproto.API, se Session) error {
	for _, id := range []string{"create-" + se.ClientID, se.ID} {
		unlock, ok := s.tryLock(id)
		if !ok {
			return nil
		}
		defer unlock()
	}
	se, err := s.Store.Get(ctx, se.ID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	reading := s.recoverBusy[se.ID] // it would leave what it read behind
	s.mu.Unlock()
	if over(se) || !halfMade(se) || reading || s.isSending(se.ID) {
		return nil
	}
	if ahead, err := logAhead(ctx, api, se); err != nil || ahead {
		return err
	}
	s.Log.Info("removing a session whose create was cut off", "session", se.ID, "created", se.CreatedAt)
	_, err = s.undoCreate(ctx, se, nil, true)
	return err
}

// logAhead reports whether the session's log holds more than its row has mirrored: the first message may be in it.
func logAhead(ctx context.Context, api flowdproto.API, se Session) (bool, error) {
	st, err := api.Session(ctx, se.ID)
	if errors.Is(err, flowdproto.ErrNotFound) {
		return false, nil
	}
	return err == nil && st.LastSeq > se.LastSeq, err
}

// halfMade reports whether the session's create is pending and nothing else has used the session since: no message of
// the owner's on its way, no turn, nothing queued. A shell command of the owner's ended the create (ownerWrites).
func halfMade(se Session) bool {
	return se.CreatePending && !se.OwnerWrote && se.TurnStartedAt == nil && se.TurnEndSeq == 0 && len(se.QueuedIDs) == 0
}

// sweepPending runs Sweep when SweepEvery passed since its last look, an archived session's cleanup is pending or
// its log due (Store.LogsDue), and the sandbox is warm; it never starts the sandbox. The first call only starts the
// clock: the bring-up swept.
func (s *Service) sweepPending(ctx context.Context) {
	now := s.now()
	if s.sweptAt.IsZero() {
		s.sweptAt = now
		return
	}
	if now.Sub(s.sweptAt) < SweepEvery || ctx.Err() != nil {
		return
	}
	s.sweptAt = now
	list, err := s.Store.List(ctx, ListFilter{Archived: true, CleanupPending: true})
	if err != nil {
		s.Log.Warn("archived sessions to clean up", logging.Err(err))
		return
	}
	if len(list) == 0 {
		logs, err := s.Store.LogsDue(ctx, 1, s.Recaps == nil)
		if err != nil {
			s.Log.Warn("archived sessions whose log is due", logging.Err(err))
			return
		}
		if len(logs) == 0 {
			return
		}
	}
	api, err := s.Sandboxes.Warm(ctx)
	if sandboxwait.NotRunning(err) {
		return // the next bring-up sweeps
	}
	if err != nil {
		s.Log.Warn("archived sessions to clean up", logging.Err(err))
		return
	}
	s.Sweep(ctx, api)
}

// GoIdle runs RunIdle in the background, held for WaitIdle.
func (s *Service) GoIdle(ctx context.Context) { s.idling.Go(func() { s.RunIdle(ctx) }) }

// WaitIdle waits for the RunIdle that GoIdle started to return (after its ctx ended).
func (s *Service) WaitIdle() { s.idling.Wait() }
