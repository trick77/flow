package schedules

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/sessions"
)

const (
	// DefaultTick is how often RunSchedules looks when Tick is 0.
	DefaultTick = 30 * time.Second
	// DefaultParallel is how many targets run at once when Parallel is 0.
	DefaultParallel = 3
	// DefaultRunMax is how long a target may run when RunMax is 0.
	DefaultRunMax = 6 * time.Hour
	// MaxFailures is how many runs in a row may fail in every project before Flow disables the schedule.
	MaxFailures = 3
	// maxArchiveTries is how often the archive of a nothing target's session is tried before the target counts as
	// changed: its session then follows the changed rule, set aside and counted on Schedules.
	maxArchiveTries = 5
	// doneQuiet is how long a session stays done before the reconcile takes its run as over. The host writes done at
	// every turn's end, also right before it starts a queued message: the sessions' own done note waits the same way
	// (sessions.doneQuiet, 3 s), and this is above it so the note's fast path comes first.
	doneQuiet = 5 * time.Second
	// dueBatch is how many due schedules one pass claims: every schedule there may be.
	dueBatch = MaxSchedules
	// pruneEvery is how often old runs are pruned.
	pruneEvery = 24 * time.Hour
	// startTimeout bounds one session's creation: a sandbox bring-up with its setup scripts fits, a create that hangs
	// does not hold the pass for good.
	startTimeout = 45 * time.Minute
)

// The error codes of a target that failed for a reason of the schedule's own; a failed create's is the create's
// (apitypes.ErrorCode), a failed turn's the turn's.
const (
	// CodeTimeout: the target ran longer than RunMax.
	CodeTimeout = "timeout"
	// CodeSessionFailed: the session's turn failed, or a sandbox stop cut it off, and no code is known.
	CodeSessionFailed = "session_failed"
	// CodeSessionRemoved is no failure: the code of an unreported target whose session the owner archived or deleted
	// before the run was over. Nobody is told, and the run counts as any that did not fail.
	CodeSessionRemoved = "session_removed"
	// CodeProjectGone: the project was deleted before the target's session started.
	CodeProjectGone = "project_gone"
	// CodeInternal: a create failed with an error that names no code.
	CodeInternal = "internal"
)

// runSuffix rides every schedule session's first message, after the prompt: the agent learns that nobody answers and
// how to report.
const runSuffix = "\n\nThis is an unattended scheduled run. Nobody answers questions. Before you finish, call the " +
	"flow tool `report_run`: `changed` if you changed anything (commits, pushes, PRs, merges, releases, issues), " +
	"otherwise `nothing`, with one sentence saying what."

// RunSchedules runs a pass at once and then every Tick, or sooner when RunNow wakes it, until ctx ends. A failed pass
// is logged and the next one tries again.
func (s *Service) RunSchedules(ctx context.Context) {
	t := time.NewTicker(cmp.Or(s.Tick, DefaultTick))
	defer t.Stop()
	kick := s.kicks()
	for {
		if err := s.pass(ctx); err != nil && ctx.Err() == nil {
			s.log().Error("schedules pass", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// GoSchedules runs RunSchedules in the background, held for WaitSchedules.
func (s *Service) GoSchedules(ctx context.Context) { s.working.Go(func() { s.RunSchedules(ctx) }) }

// WaitSchedules waits for the RunSchedules that GoSchedules started to return (after its ctx ended) and for the
// Namer's calls under way (after Base ended): no write of them lands after the database closed. No Namer call is
// started from here on.
func (s *Service) WaitSchedules() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.working.Wait()
}

func (s *Service) kicks() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kick == nil {
		s.kick = make(chan struct{}, 1)
	}
	return s.kick
}

// wake has RunSchedules run its next pass now; one wake is kept while a pass runs.
func (s *Service) wake() {
	select {
	case s.kicks() <- struct{}{}:
	default:
	}
}

// pass is one look of the worker. Each step runs whatever the one before it did: a failing step is reported with
// the others' and tried again by the next pass.
//
// The archives left over (a nothing target's, a replaced one's) come before the reconcile, whose targets get their
// first try as they end: one try a pass.
// Running targets are ended before pending ones start, so a slot freed in this pass is taken in it; the runs are
// ended last, after a start that failed ended its target.
func (s *Service) pass(ctx context.Context) error {
	s.passing.Lock()
	defer s.passing.Unlock()
	var errs []error
	for _, step := range []func(context.Context) error{s.claimDue, s.archiveNothing, s.replaceLeft, s.reconcile,
		s.startPending, s.finishRuns, s.disableProjectless, s.prune} {
		if ctx.Err() != nil {
			break
		}
		errs = append(errs, step(ctx))
	}
	return errors.Join(errs...)
}

// claimDue starts a run of every schedule whose slot has come. The next slot counts from now: after a downtime over
// several slots one run starts, not one per slot missed.
func (s *Service) claimDue(ctx context.Context) error {
	now := s.now()
	due, err := s.Store.Due(ctx, now, dueBatch)
	if err != nil {
		return err
	}
	var errs []error
	for _, sch := range due {
		slot := now
		if sch.NextRunAt != nil {
			slot = *sch.NextRunAt
		}
		_, err := s.Store.Claim(ctx, sch.ID, now, next(sch, now), slot, false)
		switch {
		case errors.Is(err, ErrNotDue), errors.Is(err, ErrNotFound):
			continue // paused, claimed or deleted since the list was read
		case errors.Is(err, ErrBusy):
			s.log().Info("schedule slot skipped, every project still runs", "schedule", sch.ID)
		case err != nil:
			errs = append(errs, err)
			continue
		}
		s.publish(sch.ID)
	}
	return errors.Join(errs...)
}

// startPending starts the sessions of pending targets, oldest run first, while fewer than Parallel targets hold a
// slot (slotsHeld). Every target it takes ends running or failed, so the loop ends; a create cut off by shutdown
// leaves its target pending for the next start of Flow, whose create answers the session this one may have made (the
// message's clientId).
func (s *Service) startPending(ctx context.Context) error {
	for ctx.Err() == nil {
		held, err := s.slotsHeld(ctx)
		if err != nil {
			return err
		}
		free := cmp.Or(s.Parallel, DefaultParallel) - held
		if free <= 0 {
			return nil
		}
		pending, err := s.Store.PendingTargets(ctx, free)
		if err != nil || len(pending) == 0 {
			return err
		}
		for _, t := range pending {
			if err := s.start(ctx, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// slotsHeld counts the running targets that hold one of the Parallel slots: all but those whose session waits for
// the owner. Such a session does nothing until it is answered, which may take days; counted, a few of them would
// keep every schedule from starting anything. Once answered they count again, so more than Parallel targets may
// work for a while: nothing is stopped for it, only nothing new starts until the count is below Parallel again. A
// session that cannot be read holds its slot.
func (s *Service) slotsHeld(ctx context.Context) (int, error) {
	running, err := s.Store.RunningTargets(ctx)
	if err != nil {
		return 0, err
	}
	held := 0
	for _, t := range running {
		if t.SessionID != nil {
			if st, err := s.Sessions.RunState(ctx, *t.SessionID); err == nil && waits(st) {
				continue
			}
		}
		held++
	}
	return held, nil
}

// Active reports whether a schedule works now: a target waits for its session or one holds its slot. Read beside
// the worker's pass and by Flow's auto-update (under the sandbox's lock): the look is a store read and a session's
// mirrored state, never the sandboxes area.
func (s *Service) Active(ctx context.Context) (bool, error) {
	pending, err := s.Store.PendingTargets(ctx, 1)
	if err != nil {
		return false, err
	}
	if len(pending) > 0 {
		return true, nil
	}
	held, err := s.slotsHeld(ctx)
	if err != nil {
		return false, err
	}
	return held > 0, nil
}

// waits reports whether the session of a running target waits for the owner: with a request of its own, or for a
// session it started that has one. It goes on no sooner than that one is answered.
func waits(st sessions.RunState) bool {
	return !st.Archived && (st.Waiting || st.ChildrenWaiting)
}

// parked reports whether the session of a running target waits for the owner's answer to a plan or question with no
// turn open: Flow stopped its host (idle) or the host died, and the request outlives that, so nothing runs and
// nothing ends the run until the owner answers, which may be never. Its target is over (finalize, end.parked), or
// the schedule would claim no later run for the project; the session stays as it is, answerable.
func parked(st sessions.RunState) bool {
	return !st.Archived && (event.SessionStatus(st.Status) == event.SessionStatusPlan ||
		event.SessionStatus(st.Status) == event.SessionStatusQuestion) && !st.TurnOpen
}

// start makes one pending target's session. A create that fails fails the target with the error's code, and the
// owner is told: there is no session to find it in.
func (s *Service) start(ctx context.Context, t Target) error {
	sch, err := s.Store.Get(ctx, t.ScheduleID)
	if errors.Is(err, ErrNotFound) {
		return nil // deleted, its targets with it
	}
	if err != nil {
		return err
	}
	fail := func(code string) error {
		ok, err := s.Store.FailTarget(ctx, t.ID, code, s.now())
		if err != nil || !ok {
			return err
		}
		s.log().Warn("schedule target failed without a session", "schedule", sch.ID, "target", t.ID, "code", code)
		t.Error = code
		s.tell(sch, t, StatusFailed)
		s.publish(sch.ID)
		return nil
	}
	if t.ProjectID == nil {
		return fail(CodeProjectGone)
	}
	cctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	sessionID, err := s.Sessions.CreateForSchedule(cctx, sessions.ScheduleStart{TargetID: t.ID, ProjectID: *t.ProjectID,
		Title: sch.Name, Prompt: sch.Prompt + runSuffix, Provider: sch.Provider, Model: sch.Model, Effort: sch.Effort,
		ClaudeAuth: sch.ClaudeAuth, Mode: sch.Mode})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // shutdown: nothing is known of the create
		}
		s.log().Warn("schedule session not created", "schedule", sch.ID, "target", t.ID, "err", err)
		return fail(errorCode(err))
	}
	// The name may have changed since it was read above, with the session's row not there yet for that change's own
	// sync (the helper's answer comes seconds after a save, a create takes that long), or before a restart that cut
	// that sync off. Whatever the target has become meanwhile: the session is the schedule's.
	s.syncTitles(ctx, sch.ID)
	// Not pending any more: the session's first turn ended before the create answered, and its note ended the target
	// (SessionEnded), or the schedule was deleted meanwhile. The session stays, as its sessions do.
	if ok, err := s.Store.StartTarget(ctx, t.ID, sessionID, s.now()); err != nil || !ok {
		return err
	}
	s.publish(sch.ID)
	return nil
}

// errorCode is the code a failed create's target shows.
func errorCode(err error) string {
	var ae *apitypes.Error
	if errors.As(err, &ae) && ae.Code != "" {
		return string(ae.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout
	}
	return CodeInternal
}

// ended reports whether the session of a running target is over, from its row as the follower mirrored it, and
// whether it failed. The rule mirrors how sessions decide that a session is done and stays so (the done note):
//
//   - failed is over at once: a turn that failed, or one a sandbox stop cut off. Neither goes on by itself.
//   - done is over when no turn is open, no background task runs, the agent has no timer of its own pending, no
//     session it started is unfinished and none of their reports is still to come (each starts another turn, in
//     which the agent may still report: a session that starts others ends its turn to wait for them), and it has
//     stayed done for doneQuiet: the host writes done between two queued messages too. told waives the wait: the
//     sessions' done note waited it out already. Timers not looked at since Flow started count as pending: they
//     live in the agent's process, which a restart of Flow leaves running.
//   - a session the owner archived is over whatever its status.
//   - anything else is not: working and queued run, approval, question and plan wait for the owner (the target stays
//     running, and shows under "Needs you"), idle is a session whose first turn has not started. Such a target ends
//     by RunMax at the latest, unless it waits for the owner. A plan that waits with no turn open is the one wait
//     that ends the target (parked): nothing runs any more, and the plan may never be answered.
func ended(st sessions.RunState, now time.Time, told bool) (over, failed bool) {
	if st.Archived {
		return true, st.Status == string(event.SessionStatusFailed)
	}
	switch event.SessionStatus(st.Status) {
	case event.SessionStatusFailed:
		return true, true
	case event.SessionStatusDone:
		if goesOn(st) {
			return false, false
		}
		return told || !now.Before(st.StatusAt.Add(doneQuiet)), false
	}
	return false, false
}

// goesOn reports whether a session whose turn ended starts another by itself: a turn is open, a background task
// runs, a timer of the agent's is pending or may be (not known since Flow started: whoever asks has them read,
// RecoverScheduled), a session it started is unfinished or one's report is still to come. The one rule for a run that
// is not over (ended) and for a session a later run must not stop (keeps).
func goesOn(st sessions.RunState) bool {
	return st.TurnOpen || st.BackgroundTasks > 0 || st.Scheduled || !st.ScheduledKnown || st.Children > 0 ||
		st.Reports > 0
}

// reconcile ends the running targets whose session is over by the database's state, which also covers the ends Flow
// was not running for, and fails the ones that ran longer than RunMax without waiting for the owner. Such a session
// is left alone: it may still finish, only its run counts as failed.
func (s *Service) reconcile(ctx context.Context) error {
	running, err := s.Store.RunningTargets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range running {
		if ctx.Err() != nil {
			break
		}
		now := s.now()
		if t.SessionID == nil {
			// A running target had a session: deleted, which took it off the target.
			errs = append(errs, s.finalize(ctx, t, end{removed: true}))
			continue
		}
		st, err := s.Sessions.RunState(ctx, *t.SessionID)
		if errors.Is(err, sessions.ErrNotFound) {
			errs = append(errs, s.finalize(ctx, t, end{removed: true}))
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !st.ScheduledKnown {
			// Flow started again and has not read this session's timers yet: read beside the pass, known to a later one.
			s.Sessions.RecoverScheduled(ctx, *t.SessionID)
		}
		switch over, failed := ended(st, now, false); {
		case over && failed:
			errs = append(errs, s.finalize(ctx, t, end{failed: true, code: CodeSessionFailed, removed: st.Archived}))
		case over:
			errs = append(errs, s.finalize(ctx, t, end{removed: st.Archived}))
		case parked(st):
			errs = append(errs, s.finalize(ctx, t, end{parked: true}))
		case waits(st):
			// Remembered on the target: the session's row forgets that it waited with its next status.
			errs = append(errs, s.Store.TargetWaited(ctx, t.ID, now))
		case stuck(t, now, cmp.Or(s.RunMax, DefaultRunMax)):
			errs = append(errs, s.finalize(ctx, t, end{failed: true, code: CodeTimeout}))
		}
	}
	return errors.Join(errs...)
}

// stuck reports whether a running target whose session does not wait for the owner has run longer than runMax.
// Waiting for the owner is not running: the time counts from when the session was last seen waiting, as exact as the
// passes are apart, else from the target's start. So a session the owner answers after hours has runMax to go on,
// and one that then never ends is given up runMax after the answer.
func stuck(t Target, now time.Time, runMax time.Duration) bool {
	from := t.StartedAt
	if t.WaitedAt != nil && (from == nil || t.WaitedAt.After(*from)) {
		from = t.WaitedAt
	}
	return from != nil && !now.Before(from.Add(runMax))
}

// SessionEnded is the fast path of the reconcile: the sessions' done or failed note of a session (failed, with the
// turn's error code when one is known) ends its running target at once, by the same rule and the same statement, so
// the two together end it once. It reports whether the note is the schedule's to tell: the session was started for a
// target and has not gone on since that target ended. The caller then sends no note of its own. False for a session
// no schedule started, one whose schedule or run is gone, and one the owner took further after its run (a later
// turn's note is the session's own).
//
// The target is the one on the session's row, there from the session's creation, not the one that names the session:
// a target names its session only once the create has answered (StartTarget), and a first turn can fail before
// that. Such a target, still pending, is the schedule's all the same and ends here, with the session and the turn's
// error code; StartTarget then finds it ended.
func (s *Service) SessionEnded(ctx context.Context, sessionID string, failed bool, code string) (owned bool) {
	st, stErr := s.Sessions.RunState(ctx, sessionID)
	var t Target
	var err error
	switch {
	case stErr != nil:
		// Not readable now: only a target that names the session can be told.
		t, err = s.Store.TargetBySession(ctx, sessionID)
	case st.ScheduleTargetID == nil:
		return false
	default:
		t, err = s.Store.Target(ctx, *st.ScheduleTargetID)
	}
	if err != nil {
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			s.log().Warn("schedules: reading an ended session's target", "session", sessionID, "err", err)
		}
		return false
	}
	open := t.Status == StatusRunning || t.Status == StatusPending
	if stErr != nil {
		// The reconcile ends the target; the note of a target still open is not the session's.
		return open
	}
	if !open {
		return t.FinishedAt != nil && !st.StatusAt.After(*t.FinishedAt)
	}
	over, rowFailed := ended(st, s.now(), true)
	if !over {
		return true // background work or a timer goes on: the reconcile ends it once that is over
	}
	failed = failed || rowFailed
	if !failed {
		code = ""
	} else if code == "" {
		code = CodeSessionFailed
	}
	how := end{failed: failed, code: code, session: sessionID, removed: st.Archived}
	if err := s.finalize(ctx, t, how); err != nil && ctx.Err() == nil {
		s.log().Warn("schedules: ending a target", "target", t.ID, "err", err)
	}
	return true
}

// end is how the session of an open target ended, for finalize.
type end struct {
	// failed: the session failed, or the target is given up, with the error code.
	failed bool
	code   string
	// session is the session that ended, for a target that may not name it yet (SessionEnded: a pending one); "" ends
	// a running target only.
	session string
	// removed: the owner archived or deleted the session while its target was open. That is the owner's own doing,
	// known to the owner: the target ends without a note, and one that had not reported is unreported with
	// CodeSessionRemoved, which is no failure of the schedule's.
	removed bool
	// parked: the session waits for the owner's answer to a plan with no host running (parked). The run is over and
	// no failure; there is no status of its own for it: changed when the agent reported that, else unreported, as
	// when the plan still expired with the stop. A reported nothing does not count: that would archive a session
	// that asks the owner something. The session is not touched, and a later run keeps it (keeps).
	parked bool
}

// finalize ends an open target, once: of two calls for it (the fast path and the reconcile) one writes, tells the
// owner and ends the run, the other does nothing. Its status follows the session and the agent's report: failed for
// a failed session, else what was reported, unreported for none.
func (s *Service) finalize(ctx context.Context, t Target, e end) error {
	sch, err := s.Store.Get(ctx, t.ScheduleID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	// Read again: a report may have come since the caller's list.
	if t, err = s.Store.Target(ctx, t.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	now := s.now()
	f := Final{Status: StatusUnreported, At: now}
	if t.SessionID == nil && e.session != "" {
		t.SessionID, f.SessionID = &e.session, e.session
	}
	switch {
	case e.failed:
		f.Status, f.Error = StatusFailed, e.code
	case t.ReportedOutcome == OutcomeChanged:
		f.Status = StatusChanged
	case e.parked:
	case t.ReportedOutcome == OutcomeNothing:
		f.Status = StatusNothing
	case e.removed:
		f.Error = CodeSessionRemoved
	}
	if t.StartedAt != nil {
		f.DurationMs = max(now.Sub(*t.StartedAt).Milliseconds(), 0)
	}
	if s.Cost != nil && t.SessionID != nil {
		// The follower meters a turn before it mirrors its end, so an ended session's cost is complete here.
		if f.CostUSD, err = s.Cost(ctx, *t.SessionID); err != nil {
			s.log().Warn("schedules: reading a session's cost", "session", *t.SessionID, "err", err)
		}
	}
	// A session the owner put away while it ran shows nothing: it replaces none, as a nothing target's.
	f.Replaces = f.Status != StatusNothing && !e.removed
	ok, err := s.Store.Finalize(ctx, t.ID, f)
	if err != nil || !ok {
		return err
	}
	t.Status, t.Error = f.Status, f.Error
	switch {
	case f.Status == StatusNothing:
		// At once, so the session does not sit unseen in the sidebar until the next pass.
		err = s.archive(ctx, sch, t)
	case !e.removed:
		s.tell(sch, t, f.Status)
		if f.Status == StatusChanged {
			s.settle(ctx, t)
		}
		// At once, too: the sidebar shows the new session in the old one's place, not beside it.
		err = s.replaceFor(ctx, t)
	}
	s.publish(sch.ID)
	return errors.Join(err, s.finishRun(ctx, sch.ID, t.RunID))
}

// replaceLeft archives the sessions a later run replaces that are still to be archived: the ones an earlier try could
// not, and the ones marked just before Flow stopped.
func (s *Service) replaceLeft(ctx context.Context) error { return s.replaceAll(ctx, "", "") }

// replaceFor archives the sessions that t's, which the owner is shown, replaces: the first try of each.
func (s *Service) replaceFor(ctx context.Context, t Target) error {
	if t.ProjectID == nil {
		return nil // its project is gone, and with it what tied it to the earlier targets
	}
	return s.replaceAll(ctx, t.ScheduleID, *t.ProjectID)
}

func (s *Service) replaceAll(ctx context.Context, scheduleID, projectID string) error {
	// One at a time: the pass and a session's end (SessionEnded) both come here, and two tries at once would count
	// one unreachable sandbox twice.
	s.replacing.Lock()
	defer s.replacing.Unlock()
	list, err := s.Store.ToReplace(ctx, scheduleID, projectID)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range list {
		if ctx.Err() != nil {
			break
		}
		errs = append(errs, s.replace(ctx, t))
	}
	return errors.Join(errs...)
}

// replace puts away the session of an earlier target for a later run's, which the owner is shown in its place: a
// daily schedule leaves one session per project in the sidebar, not one per day. It is archived unless work would
// be lost, then marked seen (after the archive, as for a nothing target's: one that stays keeps its unseen mark).
// Nobody is told.
//
// The session stays, for good, when it is the owner's by now (keeps), when the archive's check finds work, and when
// the archive could not be done in maxArchiveTries passes (the sandbox does not run or cannot be reached). A target
// is looked at for one later run only (replaceEarlier), so a session that stays is not tried again by the runs
// after.
func (s *Service) replace(ctx context.Context, t Target) error {
	if t.SessionID == nil {
		return s.Store.ReplaceDone(ctx, t.ID)
	}
	st, err := s.Sessions.RunState(ctx, *t.SessionID)
	switch {
	case errors.Is(err, sessions.ErrNotFound):
		return s.Store.ReplaceDone(ctx, t.ID)
	case err != nil:
		return err // not counted: the sandbox was not asked
	case st.Archived:
		return s.Store.ReplaceDone(ctx, t.ID)
	case !st.ScheduledKnown:
		// Flow started again and has not read this session's timers yet: read beside the pass, decided by a later one.
		s.Sessions.RecoverScheduled(ctx, *t.SessionID)
		return nil
	case keeps(st):
		return s.Store.ReplaceDone(ctx, t.ID)
	}
	// Asked again by the archive, with the session's lock held: the lock may be waited for as long as a host's start
	// for the owner's message takes, and the read above is old by then. The read still comes first: a session that is
	// kept anyway waits for no lock.
	unknown := false
	err = s.Sessions.ArchiveUnlessLossIf(ctx, *t.SessionID, func(st sessions.RunState) bool {
		unknown = !st.ScheduledKnown
		return !keeps(st)
	})
	var ae *apitypes.Error
	gone := errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeNotFound
	switch {
	case errors.Is(err, sessions.ErrKept) && unknown:
		s.Sessions.RecoverScheduled(ctx, *t.SessionID)
		return nil // as above: a later pass decides
	case errors.Is(err, sessions.ErrKept):
	case err == nil:
		if err := s.Sessions.MarkAllSeen(ctx, *t.SessionID); err != nil && ctx.Err() == nil {
			s.log().Warn("schedules: marking a replaced session seen", "session", *t.SessionID, "err", err)
		}
		s.log().Info("schedule session replaced by a later run's", "target", t.ID, "session", *t.SessionID)
		defer s.publish(t.ScheduleID) // the run history shows it archived
	case gone:
	case ctx.Err() != nil:
		return ctx.Err()
	case ae != nil && ae.Code == apitypes.ErrorCodeWorkWouldBeLost && ae.ArchiveCheck != nil && ae.ArchiveCheck.Reachable:
		s.log().Info("schedule session not replaced, it holds work", "target", t.ID, "session", *t.SessionID)
	default:
		tries, terr := s.Store.IncArchiveTries(ctx, t.ID)
		if terr != nil {
			return terr
		}
		if tries < maxArchiveTries {
			s.log().Info("schedule session not replaced yet", "target", t.ID, "session", *t.SessionID, "tries", tries,
				"err", err)
			return nil
		}
		s.log().Info("schedule session not replaced, its archive keeps failing", "target", t.ID, "session", *t.SessionID)
	}
	return s.Store.ReplaceDone(ctx, t.ID)
}

// keeps reports whether the session of an ended target is the owner's by now, and so not a later run's to replace:
// the owner wrote in it or pinned it, it works or waits again (a message on its way, an answer owed), or it goes on
// by itself (goesOn: its run may have been given up at RunMax with the session left to finish, and the archive
// stops the host before it looks for work). A decision alone (an approval, an answer to a question) is no writing.
func keeps(st sessions.RunState) bool {
	switch event.SessionStatus(st.Status) {
	case event.SessionStatusWorking, event.SessionStatusQueued:
		return true
	}
	return st.OwnerWrote || st.Pinned || waits(st) || goesOn(st)
}

// settle sets the session of a changed run aside (the sidebar's Done shelf) and marks it seen, unless the owner took
// it over (keeps), and counts the target until the schedule's page was opened. Seen comes after the settle: the
// status mirror brings a set-aside session with an unseen turn end back into the main list. The note is what tells
// the owner of the run; the session itself need not stay in the main list. Timers not read yet (Flow started again)
// are no reason to keep it: a timer that wakes the session brings it back. A kept, gone or archived session is no
// failure of the schedule's, and neither is a shutdown. It is tried once: a settle that fails leaves the session
// unseen in the main list, where the owner sees it; there is no retry.
func (s *Service) settle(ctx context.Context, t Target) {
	if t.SessionID == nil {
		return
	}
	id := *t.SessionID
	err := s.Sessions.SettleIf(ctx, id, func(st sessions.RunState) bool {
		if !st.ScheduledKnown {
			st.ScheduledKnown, st.Scheduled = true, false
		}
		return !keeps(st)
	})
	if err == nil {
		if err := s.Store.MarkSetAside(ctx, t.ID); err != nil && ctx.Err() == nil {
			s.log().Warn("schedules: counting a set-aside session", "target", t.ID, "err", err)
		}
		if err := s.Sessions.MarkAllSeen(ctx, id); err != nil && ctx.Err() == nil {
			s.log().Warn("schedules: marking a settled session seen", "session", id, "err", err)
		}
		return
	}
	var ae *apitypes.Error
	switch {
	case errors.Is(err, sessions.ErrKept), ctx.Err() != nil:
	case errors.As(err, &ae) && (ae.Code == apitypes.ErrorCodeNotFound || ae.Code == apitypes.ErrorCodeConflict ||
		ae.Code == apitypes.ErrorCodeSessionArchived):
	default:
		s.log().Warn("schedules: setting a changed run's session aside", "target", t.ID, "session", id, "err", err)
	}
}

// archiveNothing archives the sessions of nothing targets that are still to be archived: the ones an earlier try
// could not.
func (s *Service) archiveNothing(ctx context.Context) error {
	list, err := s.Store.NothingToArchive(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range list {
		if ctx.Err() != nil {
			break
		}
		sch, err := s.Store.Get(ctx, t.ScheduleID)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				errs = append(errs, err)
			}
			continue
		}
		errs = append(errs, s.archive(ctx, sch, t))
	}
	return errors.Join(errs...)
}

// archive puts away the session of a nothing target: archived unless work would be lost, then marked seen, so it
// shows in the run history only. An archive whose check finds work proves the report wrong: the target becomes
// changed, the owner is told, and it follows the changed rule: its session is set aside and marked seen, and the
// target counts on Schedules until its page was opened. An archive that cannot be done now (the sandbox does not run
// or cannot be reached, so nothing could be checked) is tried again by later passes, maxArchiveTries times in all,
// and then counts the same.
func (s *Service) archive(ctx context.Context, sch Schedule, t Target) error {
	if t.SessionID == nil {
		return s.Store.ArchiveDone(ctx, t.ID)
	}
	err := s.Sessions.ArchiveUnlessLoss(ctx, *t.SessionID)
	var ae *apitypes.Error
	gone := errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeNotFound
	if err == nil || gone {
		if !gone {
			if err := s.Sessions.MarkAllSeen(ctx, *t.SessionID); err != nil && ctx.Err() == nil {
				s.log().Warn("schedules: marking an archived session seen", "session", *t.SessionID, "err", err)
			}
		}
		return s.Store.ArchiveDone(ctx, t.ID)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	lost := ae != nil && ae.Code == apitypes.ErrorCodeWorkWouldBeLost && ae.ArchiveCheck != nil && ae.ArchiveCheck.Reachable
	if !lost {
		tries, terr := s.Store.IncArchiveTries(ctx, t.ID)
		if terr != nil {
			return terr
		}
		if tries < maxArchiveTries {
			s.log().Info("schedule session not archived yet", "target", t.ID, "session", *t.SessionID, "tries", tries,
				"err", err)
			return nil
		}
	}
	ok, err := s.Store.FlipChanged(ctx, t.ID)
	if err != nil || !ok {
		return err
	}
	s.log().Info("schedule target reported nothing, counts as changed", "target", t.ID, "session", *t.SessionID,
		"work", lost)
	s.tell(sch, t, StatusChanged)
	s.settle(ctx, t)
	s.publish(sch.ID)
	return s.replaceFor(ctx, t) // its session stays after all
}

// tell sends the owner the note of a target that ended as status. Never for nothing.
func (s *Service) tell(sch Schedule, t Target, status string) {
	if s.Notify == nil || status == StatusNothing {
		return
	}
	d := notify.ScheduleDetail{ScheduleID: sch.ID, Name: sch.Name, Project: t.ProjectName, Summary: t.Summary,
		Failed: status == StatusFailed, ErrorCode: t.Error}
	if t.SessionID != nil {
		d.SessionID = *t.SessionID
	}
	if t.ProjectID != nil {
		d.ProjectID = *t.ProjectID
	}
	s.Notify(notify.ScheduleNote(d))
}

// finishRuns ends the runs none of whose targets is open: the ones a target's end did not end itself (a start that
// failed, an end written just before Flow stopped).
func (s *Service) finishRuns(ctx context.Context) error {
	runs, err := s.Store.UnfinishedRuns(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range runs {
		errs = append(errs, s.finishRun(ctx, r.ScheduleID, r.ID))
	}
	return errors.Join(errs...)
}

// finishRun ends a run once none of its targets is open, and counts it: a run in which every target failed is one
// more failure in a row, any other run ends the row. At MaxFailures Flow disables the schedule, as a statement of its
// own that no edit under way writes over.
func (s *Service) finishRun(ctx context.Context, scheduleID, runID string) error {
	s.ending.Lock()
	defer s.ending.Unlock()
	now := s.now()
	finished, allFailed, err := s.Store.FinishRun(ctx, runID, now)
	if err != nil || !finished {
		return err
	}
	sch, err := s.Store.Get(ctx, scheduleID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	defer s.publish(sch.ID)
	if !allFailed {
		if sch.Failures == 0 {
			return nil
		}
		return s.Store.SetFailures(ctx, sch.ID, 0)
	}
	n := sch.Failures + 1
	if err := s.Store.SetFailures(ctx, sch.ID, n); err != nil || n < MaxFailures {
		return err
	}
	disabled, err := s.Store.Disable(ctx, sch.ID, ReasonFailures, now)
	if disabled {
		s.log().Warn("schedule disabled, its runs keep failing", "schedule", sch.ID, "failures", n)
	}
	return err
}

// disableProjectless disables the schedules whose last project was deleted.
func (s *Service) disableProjectless(ctx context.Context) error {
	ids, err := s.Store.DisableProjectless(ctx, s.now())
	for _, id := range ids {
		s.log().Warn("schedule disabled, it has no project left", "schedule", id)
		s.publish(id)
	}
	return err
}

// prune drops old runs (Store.Prune) once every pruneEvery, the first time with the first pass.
func (s *Service) prune(ctx context.Context) error {
	now := s.now()
	if !s.prunedAt.IsZero() && now.Sub(s.prunedAt) < pruneEvery {
		return nil
	}
	n, err := s.Store.Prune(ctx, now)
	if err != nil {
		return err
	}
	s.prunedAt = now
	if n > 0 {
		s.log().Info("schedule runs pruned", "count", n)
	}
	return nil
}
