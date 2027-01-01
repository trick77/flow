package runs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sessions"
)

// Loop is when an area's worker looks: at once, every tick and when woken, one pass at a time. Its zero value is
// ready; it is not copied.
type Loop struct {
	// mu guards kick, which wakes Run before its tick; made on first use.
	mu   sync.Mutex
	kick chan struct{}
	// passing lets one pass run at a time.
	passing sync.Mutex
	// since is when the first Reconcile since Flow started looked, by the worker's clock; guarded by passing.
	since time.Time
}

// catchUp is how long after Flow's start no target is given up for its age: a session that ended while Flow was down
// still shows as working until its follower has mirrored the end.
const catchUp = 5 * time.Minute

// loopKey is the context key under which Pass hands its steps the Loop.
type loopKey struct{}

// followedSince is when the Loop whose pass ctx is from first reconciled, now for the first time; zero outside a pass.
func followedSince(ctx context.Context, now time.Time) time.Time {
	l, ok := ctx.Value(loopKey{}).(*Loop)
	if !ok {
		return time.Time{}
	}
	if l.since.IsZero() {
		l.since = now
	}
	return l.since
}

// catchingUp reports whether what Flow knows of a session may still be from before it started (since), so its
// target's age says nothing yet: for catchUp, and while the agent's timers are not read (ScheduledKnown) for up to
// runMax, as they never are with a flowd that cannot be reached.
func catchingUp(st sessions.RunState, since, now time.Time, runMax time.Duration) bool {
	return now.Before(since.Add(catchUp)) || !st.ScheduledKnown && now.Before(since.Add(runMax))
}

// Run runs pass at once and then every tick, or sooner when Wake asks for it, until ctx ends. failed is told of a
// pass that failed, not of one that ctx cut off; the next one tries again.
func (l *Loop) Run(ctx context.Context, tick time.Duration, pass func(context.Context) error, failed func(error)) {
	t := time.NewTicker(tick)
	defer t.Stop()
	kick := l.kicks()
	for {
		if err := pass(ctx); err != nil && ctx.Err() == nil {
			failed(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

func (l *Loop) kicks() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kick == nil {
		l.kick = make(chan struct{}, 1)
	}
	return l.kick
}

// Wake has Run make its next pass now; one wake is kept while a pass runs.
func (l *Loop) Wake() {
	select {
	case l.kicks() <- struct{}{}:
	default:
	}
}

// Pass is one look of the worker. Each step runs whatever the one before it did: a failing step is reported with
// the others' and tried again by the next pass.
func (l *Loop) Pass(ctx context.Context, steps ...func(context.Context) error) error {
	l.passing.Lock()
	defer l.passing.Unlock()
	ctx = context.WithValue(ctx, loopKey{}, l)
	var errs []error
	for _, step := range steps {
		if ctx.Err() != nil {
			break
		}
		errs = append(errs, step(ctx))
	}
	return errors.Join(errs...)
}

// Store is what the worker needs of an area's store, T being the area's target row.
type Store[T any] interface {
	// PendingTargets lists the targets that may get their session now, the next one first, limit at most.
	PendingTargets(ctx context.Context, limit int) ([]T, error)
	RunningTargets(ctx context.Context) ([]T, error)
	// Target is one target, TargetBySession the one that names the session; Worker.NotFound for none.
	Target(ctx context.Context, id string) (T, error)
	TargetBySession(ctx context.Context, sessionID string) (T, error)
	// TargetWaited records that a running target's session was seen waiting for the owner at at.
	TargetWaited(ctx context.Context, id string, at time.Time) error
	// NothingToArchive lists the nothing targets whose session is still to be archived; ArchiveDone takes one off.
	NothingToArchive(ctx context.Context) ([]T, error)
	ArchiveDone(ctx context.Context, id string) error
	// IncArchiveTries counts a failed attempt to archive a target's session: the attempts so far.
	IncArchiveTries(ctx context.Context, id string) (int, error)
}

// Tell sends the owner the note of a target that ended as status.
type Tell[T any] func(t T, status string)

// Area is where the areas differ: what they do at the named points of a run.
type Area[T any] interface {
	// Shared is the row's part the worker works with; With is the row with the session, status and error of sh, which
	// an end may have changed.
	Shared(t T) Target
	With(t T, sh Target) T
	// TargetID is the area's target the session was started for; nil for a session the area did not start.
	TargetID(st sessions.RunState) *string
	// AnyPending reports whether a target waits for its session.
	AnyPending(ctx context.Context) (bool, error)
	// Start makes one pending target's session (Create) and ends the target running, or failed with the owner told.
	Start(ctx context.Context, t T) error
	// Progress is told of a running target that goes on or waits for the owner, at every look.
	Progress(ctx context.Context, t T, st sessions.RunState)
	// Note reads what the target's note names, before the target is ended or archived; Worker.NotFound when what the
	// target belongs to is gone, and the target with it.
	Note(ctx context.Context, t T) (Tell[T], error)
	// ChangedAs is the status, and a failed one's code, of a target whose agent reported changed.
	ChangedAs(t T) (status, code string)
	// Finalize stores the end of an open target and does what goes with it before the owner is told; false for one
	// that already ended. removed: the owner archived or deleted its session.
	Finalize(ctx context.Context, t T, f Final, removed bool) (bool, error)
	// Shown follows the note of a target that ended with a session the owner is shown.
	Shown(ctx context.Context, t T) error
	// Closed comes last at a target's end, whatever it ended as, after the publish.
	Closed(ctx context.Context, t T) error
	// LeftWork ends the archiving of a nothing target whose session stays: its check found work (lost), or it could
	// not be archived MaxArchiveTries times.
	LeftWork(ctx context.Context, t T, tell Tell[T], lost bool) error
	// Stays reports whether a changed run's session is kept in the main list instead of being set aside.
	Stays(t T) bool
	// SetAside is told of a changed run's session that was set aside.
	SetAside(ctx context.Context, t T)
	// Publish tells the area's page that the target changed.
	Publish(t T)
}

// Worker is the steps the areas' passes share, and the end of a target, which the sessions' note brings too
// (SessionEnded). It holds no state: an area makes one from its settings as they stand.
type Worker[T any] struct {
	// IDAttr is the attribute a target's id is logged as.
	IDAttr   string
	Area     Area[T]
	Store    Store[T]
	Sessions Sessions
	// NotFound is the store's error for no such target.
	NotFound error
	// Cost is what a session cost so far, nil when not known; nil: no cost is stored.
	Cost func(ctx context.Context, sessionID string) (*float64, error)
	Now  func() time.Time
	Log  *slog.Logger
	// Parallel is how many targets may run at once, those whose session waits for the owner not counted; RunMax how
	// long one may run (Stuck).
	Parallel int
	RunMax   time.Duration
}

// StartPending starts the sessions of pending targets, in the store's order, while fewer than Parallel targets hold
// a slot (slotsHeld). Every target it takes ends running or failed, so the loop ends; a create cut off by shutdown
// leaves its target pending for the next start of Flow, whose create answers the session this one may have made (the
// message's clientId), sending the first message if this one did not get to it. Until then the pending target keeps
// such a session from being removed as half-made (sessions.Store.HalfMade).
func (w Worker[T]) StartPending(ctx context.Context) error {
	for ctx.Err() == nil {
		held, err := w.slotsHeld(ctx)
		if err != nil {
			return err
		}
		free := w.Parallel - held
		if free <= 0 {
			return nil
		}
		pending, err := w.Store.PendingTargets(ctx, free)
		if err != nil || len(pending) == 0 {
			return err
		}
		for _, t := range pending {
			if err := w.Area.Start(ctx, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// slotsHeld counts the running targets that hold one of the Parallel slots: all but those whose session waits for
// the owner. Such a session does nothing until it is answered, which may take days; counted, a few of them would
// keep every other run from starting. Once answered they count again, so more than Parallel targets may work for a
// while: nothing is stopped for it, only nothing new starts until the count is below Parallel again. A session that
// cannot be read holds its slot.
func (w Worker[T]) slotsHeld(ctx context.Context) (int, error) {
	running, err := w.Store.RunningTargets(ctx)
	if err != nil {
		return 0, err
	}
	held := 0
	for _, t := range running {
		if id := w.Area.Shared(t).SessionID; id != nil {
			if st, err := w.Sessions.RunState(ctx, *id); err == nil && Waits(st) {
				continue
			}
		}
		held++
	}
	return held, nil
}

// Active reports whether the area works now: a target waits for its session or one holds its slot. Read beside the
// worker's pass and by Flow's auto-update (under the sandbox's lock): the look is a store read and a session's
// mirrored state, never the sandboxes area.
func (w Worker[T]) Active(ctx context.Context) (bool, error) {
	pending, err := w.Area.AnyPending(ctx)
	if err != nil || pending {
		return pending, err
	}
	held, err := w.slotsHeld(ctx)
	if err != nil {
		return false, err
	}
	return held > 0, nil
}

// Create runs an area's create of a session within startTimeout. code is the error code of a create that failed with
// err; "" with an err is a shutdown: nothing is known of the create.
func Create(ctx context.Context, create func(context.Context) (string, error)) (sessionID, code string, err error) {
	cctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	sessionID, err = create(cctx)
	switch {
	case err == nil:
		return sessionID, "", nil
	case ctx.Err() != nil:
		return "", "", ctx.Err()
	}
	return "", ErrorCode(err), err
}

// Reconcile ends the running targets whose session is over by the database's state, which also covers the ends Flow
// was not running for, and fails the ones that ran longer than RunMax without waiting for the owner. Such a session
// is left alone: it may still finish, only its run counts as failed. None is given up while Flow catches up with its
// sessions after a start (catchingUp).
func (w Worker[T]) Reconcile(ctx context.Context) error {
	since := followedSince(ctx, w.Now())
	running, err := w.Store.RunningTargets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range running {
		if ctx.Err() != nil {
			break
		}
		now, sh := w.Now(), w.Area.Shared(t)
		if sh.SessionID == nil {
			// A running target had a session: deleted, which took it off the target.
			errs = append(errs, w.finalize(ctx, t, end{removed: true}))
			continue
		}
		st, err := w.Sessions.RunState(ctx, *sh.SessionID)
		if errors.Is(err, sessions.ErrNotFound) {
			errs = append(errs, w.finalize(ctx, t, end{removed: true}))
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !st.ScheduledKnown {
			// Flow started again and has not read this session's timers yet: read beside the pass, known to a later one.
			w.Sessions.RecoverScheduled(ctx, *sh.SessionID)
		}
		switch over, failed := Ended(st, now, false); {
		case over && failed:
			errs = append(errs, w.finalize(ctx, t, end{failed: true, code: CodeSessionFailed, removed: st.Archived}))
		case over:
			errs = append(errs, w.finalize(ctx, t, end{removed: st.Archived}))
		case Parked(st):
			errs = append(errs, w.finalize(ctx, t, end{parked: true}))
		case Waits(st):
			// Remembered on the target: the session's row forgets that it waited with its next status.
			errs = append(errs, w.Store.TargetWaited(ctx, sh.ID, now))
			w.Area.Progress(ctx, t, st)
		case Stuck(sh, now, w.RunMax) && !catchingUp(st, since, now, w.RunMax):
			errs = append(errs, w.finalize(ctx, t, end{failed: true, code: CodeTimeout}))
		default:
			w.Area.Progress(ctx, t, st)
		}
	}
	return errors.Join(errs...)
}

// SessionEnded is the fast path of the reconcile: the sessions' done or failed note of a session (failed, with the
// turn's error code when one is known) ends its running target at once, by the same rule and the same statement, so
// the two together end it once. It reports whether the note is the area's to tell: the session was started for a
// target and has not gone on since that target ended. The caller then sends no note of its own. False for a session
// the area did not start, one whose target is gone, and one the owner took further after its run (a later turn's
// note is the session's own).
//
// The target is the one on the session's row, there from the session's creation, not the one that names the session:
// a target names its session only once the create has answered (the areas' StartTarget), and a first turn can fail
// before that. Such a target, still pending, is the area's all the same and ends here, with the session and the
// turn's error code; StartTarget then finds it ended.
func (w Worker[T]) SessionEnded(ctx context.Context, sessionID string, failed bool, code string) (owned bool) {
	st, stErr := w.Sessions.RunState(ctx, sessionID)
	var t T
	var err error
	if stErr != nil {
		// Not readable now: only a target that names the session can be told.
		t, err = w.Store.TargetBySession(ctx, sessionID)
	} else {
		id := w.Area.TargetID(st)
		if id == nil {
			return false
		}
		t, err = w.Store.Target(ctx, *id)
	}
	if err != nil {
		if !errors.Is(err, w.NotFound) && ctx.Err() == nil {
			w.Log.Warn("reading an ended session's target", "session", sessionID, logging.Err(err))
		}
		return false
	}
	sh := w.Area.Shared(t)
	open := sh.Status == StatusRunning || sh.Status == StatusPending
	if stErr != nil {
		// The reconcile ends the target; the note of a target still open is not the session's.
		return open
	}
	if !open {
		return sh.FinishedAt != nil && !st.StatusAt.After(*sh.FinishedAt)
	}
	over, rowFailed := Ended(st, w.Now(), true)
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
	if err := w.finalize(ctx, t, how); err != nil && ctx.Err() == nil {
		w.Log.Warn("ending a target", "target", sh.ID, logging.Err(err))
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
	// CodeSessionRemoved, which is no failure of the run's.
	removed bool
	// parked: the session waits for the owner's answer to a plan with no host running (Parked). The run is over and
	// no failure; there is no status of its own for it: changed when the agent reported that, else unreported, as
	// when the plan still expired with the stop. A reported nothing does not count: that would archive a session
	// that asks the owner something. The session is not touched, and a schedule's later run keeps it (Keeps).
	parked bool
}

// finalize ends an open target, once: of two calls for it (the fast path and the reconcile) one writes, tells the
// owner and ends the run, the other does nothing. Its status follows the session and the agent's report: failed for
// a failed session, else what was reported (Area.ChangedAs), unreported for none.
func (w Worker[T]) finalize(ctx context.Context, t T, e end) error {
	tell, err := w.Area.Note(ctx, t)
	if err == nil {
		// Read again: a report may have come since the caller's list.
		t, err = w.Store.Target(ctx, w.Area.Shared(t).ID)
	}
	if err != nil {
		if errors.Is(err, w.NotFound) {
			return nil
		}
		return err
	}
	now, sh := w.Now(), w.Area.Shared(t)
	f := Final{Status: StatusUnreported, At: now}
	if sh.SessionID == nil && e.session != "" {
		sh.SessionID, f.SessionID = &e.session, e.session
	}
	switch {
	case e.failed:
		f.Status, f.Error = StatusFailed, e.code
	case sh.ReportedOutcome == OutcomeChanged:
		f.Status, f.Error = w.Area.ChangedAs(t)
	case e.parked:
	case sh.ReportedOutcome == OutcomeNothing:
		f.Status = StatusNothing
	case e.removed:
		f.Error = CodeSessionRemoved
	}
	if sh.StartedAt != nil {
		f.DurationMs = max(now.Sub(*sh.StartedAt).Milliseconds(), 0)
	}
	if w.Cost != nil && sh.SessionID != nil {
		// The follower meters a turn before it mirrors its end, so an ended session's cost is complete here.
		if f.CostUSD, err = w.Cost(ctx, *sh.SessionID); err != nil {
			w.Log.Warn("reading a session's cost", "session", *sh.SessionID, logging.Err(err))
		}
	}
	sh.Status, sh.Error = f.Status, f.Error
	t = w.Area.With(t, sh)
	ok, err := w.Area.Finalize(ctx, t, f, e.removed)
	if err != nil || !ok {
		return err
	}
	// The row as it ended: what an area writes beside the run (a schedule's LeftOpen) may have come since the read
	// above, and the note has to say what the page shows.
	if ended, err := w.Store.Target(ctx, sh.ID); err == nil {
		t = ended
	} else if !errors.Is(err, w.NotFound) {
		w.Log.Warn("reading an ended target", "target", sh.ID, logging.Err(err))
	}
	switch {
	case f.Status == StatusNothing:
		if !e.removed {
			tell(t, f.Status) // the area's to say or not: most have no news
		}
		// At once, so the session does not sit unseen in the sidebar until the next pass.
		err = w.archive(ctx, t, tell)
	case !e.removed:
		tell(t, f.Status)
		if f.Status == StatusChanged {
			w.Settle(ctx, t)
		}
		err = w.Area.Shown(ctx, t)
	}
	w.Area.Publish(t)
	return errors.Join(err, w.Area.Closed(ctx, t))
}

// ArchiveNothing archives the sessions of nothing targets that are still to be archived: the ones an earlier try
// could not. An area's pass has it before Reconcile, whose targets get their first try as they end: one try a pass.
func (w Worker[T]) ArchiveNothing(ctx context.Context) error {
	list, err := w.Store.NothingToArchive(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range list {
		if ctx.Err() != nil {
			break
		}
		tell, err := w.Area.Note(ctx, t)
		if err != nil {
			if !errors.Is(err, w.NotFound) {
				errs = append(errs, err)
			}
			continue
		}
		errs = append(errs, w.archive(ctx, t, tell))
	}
	return errors.Join(errs...)
}

// archive puts away the session of a nothing target: archived unless work would be lost, then marked seen, so it
// shows in the run history only. An archive whose check finds work proves the report wrong: the area ends the target
// as what the run really did, and tells the owner (Area.LeftWork). An archive that cannot be done now (the sandbox
// does not run or cannot be reached, so nothing could be checked) is tried again by later passes, MaxArchiveTries
// times in all, and then counts the same. A session that is the owner's by then (Keeps) stays as it is, for good: the
// archive would stop its host under the owner's turn. Timers not read yet (Flow started again) are read first, and a
// later pass decides.
func (w Worker[T]) archive(ctx context.Context, t T, tell Tell[T]) error {
	sh := w.Area.Shared(t)
	if sh.SessionID == nil {
		return w.Store.ArchiveDone(ctx, sh.ID)
	}
	unknown := false
	err := w.Sessions.ArchiveUnlessLossIf(ctx, *sh.SessionID, func(st sessions.RunState) bool {
		unknown = !st.ScheduledKnown
		return !Keeps(st)
	})
	if errors.Is(err, sessions.ErrKept) {
		if unknown {
			w.Sessions.RecoverScheduled(ctx, *sh.SessionID)
			return nil
		}
		return w.Store.ArchiveDone(ctx, sh.ID)
	}
	var ae *apitypes.Error
	gone := errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeNotFound
	if err == nil || gone {
		if !gone {
			if err := w.Sessions.MarkAllSeen(ctx, *sh.SessionID); err != nil && ctx.Err() == nil {
				w.Log.Warn("marking an archived session seen", "session", *sh.SessionID, logging.Err(err))
			}
		}
		return w.Store.ArchiveDone(ctx, sh.ID)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	lost := ae != nil && ae.Code == apitypes.ErrorCodeWorkWouldBeLost && ae.ArchiveCheck != nil && ae.ArchiveCheck.Reachable
	if !lost {
		tries, terr := w.Store.IncArchiveTries(ctx, sh.ID)
		if terr != nil {
			return terr
		}
		if tries < MaxArchiveTries {
			w.Log.Info("a target's session not archived yet", w.IDAttr, sh.ID, "session", *sh.SessionID, "tries",
				tries, logging.Err(err))
			return nil
		}
	}
	return w.Area.LeftWork(ctx, t, tell, lost)
}

// Settle sets the session of a changed run aside (the sidebar's Done shelf) and marks it seen, unless the owner took
// it over (Keeps) or the area keeps it in the main list (Area.Stays). Seen comes after the settle: the status mirror brings a set-aside session with an unseen turn end
// back into the main list. The note is what tells the owner of the run; the session itself need not stay in the main
// list. Timers not read yet (Flow started again) are no reason to keep it: a timer that wakes the session brings it
// back. A kept, gone or archived session is no failure of the run's, and neither is a shutdown. It is tried once: a
// settle that fails leaves the session unseen in the main list, where the owner sees it; there is no retry.
func (w Worker[T]) Settle(ctx context.Context, t T) {
	sh := w.Area.Shared(t)
	if sh.SessionID == nil || w.Area.Stays(t) {
		return
	}
	id := *sh.SessionID
	err := w.Sessions.SettleIf(ctx, id, func(st sessions.RunState) bool {
		if !st.ScheduledKnown {
			st.ScheduledKnown, st.Scheduled = true, false
		}
		return !Keeps(st)
	})
	if err == nil {
		w.Area.SetAside(ctx, t)
		if err := w.Sessions.MarkAllSeen(ctx, id); err != nil && ctx.Err() == nil {
			w.Log.Warn("marking a settled session seen", "session", id, logging.Err(err))
		}
		return
	}
	var ae *apitypes.Error
	switch {
	case errors.Is(err, sessions.ErrKept), ctx.Err() != nil:
	case errors.As(err, &ae) && (ae.Code == apitypes.ErrorCodeNotFound || ae.Code == apitypes.ErrorCodeConflict ||
		ae.Code == apitypes.ErrorCodeSessionArchived):
	default:
		w.Log.Warn("setting a changed run's session aside", w.IDAttr, sh.ID, "session", id, logging.Err(err))
	}
}
