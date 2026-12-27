package schedules

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/runs"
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
	// dueBatch is how many due schedules one pass claims: every schedule there may be.
	dueBatch = MaxSchedules
	// pruneEvery is how often old runs are pruned.
	pruneEvery = 24 * time.Hour
)

// The error codes of a target that failed for a reason of the schedule's own; a failed create's is the create's
// (apitypes.ErrorCode), a failed turn's the turn's.
const (
	CodeTimeout        = runs.CodeTimeout
	CodeSessionFailed  = runs.CodeSessionFailed
	CodeSessionRemoved = runs.CodeSessionRemoved
	CodeProjectGone    = runs.CodeProjectGone
	CodeInternal       = runs.CodeInternal
)

// runSuffix rides every schedule session's first message, after the prompt: the agent learns that nobody answers and
// how to report.
const runSuffix = "\n\nThis is an unattended scheduled run. Nobody answers questions. Before you finish, call the " +
	"flow tool `report_run`: `changed` if you changed anything (commits, pushes, PRs, merges, releases, issues), " +
	"otherwise `nothing`, with one sentence saying what."

// RunSchedules runs a pass at once and then every Tick, or sooner when RunNow wakes it, until ctx ends. A failed pass
// is logged and the next one tries again.
func (s *Service) RunSchedules(ctx context.Context) {
	s.loop.Run(ctx, cmp.Or(s.Tick, DefaultTick), s.pass, func(err error) { s.log().Error("schedules pass", logging.Err(err)) })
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

// worker is the shared worker on the schedules' settings as they stand.
func (s *Service) worker() runs.Worker[Target] {
	return runs.Worker[Target]{IDAttr: "target", Area: area{s},
		Store: s.Store, Sessions: s.Sessions, NotFound: ErrNotFound, Cost: s.Cost, Now: s.now, Log: s.log(),
		Parallel: cmp.Or(s.Parallel, DefaultParallel), RunMax: cmp.Or(s.RunMax, DefaultRunMax)}
}

// pass is one look of the worker (runs.Loop.Pass).
//
// The archives left over (a nothing target's, a replaced one's) come before the reconcile, whose targets get their
// first try as they end: one try a pass.
// Running targets are ended before pending ones start, so a slot freed in this pass is taken in it; the runs are
// ended last, after a start that failed ended its target.
func (s *Service) pass(ctx context.Context) error {
	w := s.worker()
	return s.loop.Pass(ctx, s.claimDue, w.ArchiveNothing, s.replaceLeft, w.Reconcile, w.StartPending, s.finishRuns,
		s.disableProjectless, s.prune)
}

// Active reports whether a schedule works now (runs.Worker.Active).
func (s *Service) Active(ctx context.Context) (bool, error) { return s.worker().Active(ctx) }

// SessionEnded takes the sessions' done or failed note of a session: it ends the target the session was started for,
// and reports whether the note is the schedule's to tell (runs.Worker.SessionEnded).
func (s *Service) SessionEnded(ctx context.Context, sessionID string, failed bool, code string) (owned bool) {
	return s.worker().SessionEnded(ctx, sessionID, failed, code)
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

// area is what a schedule's run does its own way (runs.Area).
type area struct{ s *Service }

var _ runs.Area[Target] = area{}

func (a area) Shared(t Target) runs.Target {
	return runs.Target{ID: t.ID, ProjectID: t.ProjectID, SessionID: t.SessionID, Status: t.Status,
		ReportedOutcome: t.ReportedOutcome, Error: t.Error, StartedAt: t.StartedAt, WaitedAt: t.WaitedAt,
		FinishedAt: t.FinishedAt, ArchiveTries: t.ArchiveTries}
}

func (a area) With(t Target, sh runs.Target) Target {
	t.SessionID, t.Status, t.Error = sh.SessionID, sh.Status, sh.Error
	return t
}

func (a area) TargetID(st sessions.RunState) *string { return st.ScheduleTargetID }

func (a area) AnyPending(ctx context.Context) (bool, error) {
	pending, err := a.s.Store.PendingTargets(ctx, 1)
	return len(pending) > 0, err
}

// Start makes one pending target's session. A create that fails fails the target with the error's code, and the
// owner is told: there is no session to find it in.
func (a area) Start(ctx context.Context, t Target) error {
	s := a.s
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
	var specs []Spec
	if s.MaxSpecs > 0 {
		if specs, err = s.Store.Specs(ctx, sch.ID, *t.ProjectID, maxSpecsTold); err != nil {
			return err
		}
	}
	prompt := sch.Prompt + runSuffix + specsText(s.MaxSpecs, specs)
	sessionID, code, err := runs.Create(ctx, func(ctx context.Context) (string, error) {
		return s.Sessions.CreateForSchedule(ctx, sessions.ScheduleStart{TargetID: t.ID, ProjectID: *t.ProjectID,
			Title: sch.Name, Prompt: prompt, Provider: sch.Provider, Model: sch.Model, Effort: sch.Effort,
			ClaudeAuth: sch.ClaudeAuth, Mode: sch.Mode})
	})
	if code != "" {
		s.log().Warn("schedule session not created", "schedule", sch.ID, "target", t.ID, logging.Err(err))
		return fail(code)
	}
	if err != nil {
		return err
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

func (a area) Progress(context.Context, Target, sessions.RunState) {}

func (a area) Note(ctx context.Context, t Target) (runs.Tell[Target], error) {
	sch, err := a.s.Store.Get(ctx, t.ScheduleID)
	if err != nil {
		return nil, err
	}
	return func(t Target, status string) { a.s.tell(sch, t, status) }, nil
}

func (a area) ChangedAs(Target) (status, code string) { return StatusChanged, "" }

func (a area) Finalize(ctx context.Context, t Target, f runs.Final, removed bool) (bool, error) {
	// A session the owner put away while it ran shows nothing: it replaces none, as a nothing target's.
	return a.s.Store.Finalize(ctx, t.ID, Final{Status: f.Status, Error: f.Error, At: f.At, DurationMs: f.DurationMs,
		CostUSD: f.CostUSD, SessionID: f.SessionID, Replaces: f.Status != StatusNothing && !removed, Removed: removed})
}

// Shown puts the sessions before it away at once, too: the sidebar shows the new session in the old one's place, not
// beside it.
func (a area) Shown(ctx context.Context, t Target) error { return a.s.replaceFor(ctx, t) }

func (a area) Closed(ctx context.Context, t Target) error {
	return a.s.finishRun(ctx, t.ScheduleID, t.RunID)
}

// LeftWork makes the target changed: the owner is told, unless the nothing already was (LeftOpen), and it follows the
// changed rule: its session is set aside and marked seen, and the target counts on Schedules until its page was opened,
// or the session stays in the main list (Stays).
func (a area) LeftWork(ctx context.Context, t Target, tell runs.Tell[Target], lost bool) error {
	s := a.s
	ok, err := s.Store.FlipChanged(ctx, t.ID)
	if err != nil || !ok {
		return err
	}
	s.log().Info("schedule target reported nothing, counts as changed", "target", t.ID, "session", *t.SessionID,
		"work", lost)
	if !t.LeftOpen {
		tell(t, StatusChanged)
	}
	s.worker().Settle(ctx, t)
	s.publish(t.ScheduleID)
	return s.replaceFor(ctx, t) // its session stays after all
}

// Stays: a run that left something undone and started no spec session for it keeps its session in the main list,
// unseen. Set aside, only the note would tell the owner, and one missed is found by chance.
func (a area) Stays(t Target) bool { return t.LeftOpen && t.SpecRequest == "" }

// SetAside counts the target until the schedule's page was opened.
func (a area) SetAside(ctx context.Context, t Target) {
	if err := a.s.Store.MarkSetAside(ctx, t.ID); err != nil && ctx.Err() == nil {
		a.s.log().Warn("counting a set-aside session", "target", t.ID, logging.Err(err))
	}
}

func (a area) Publish(t Target) { a.s.publish(t.ScheduleID) }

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
// The session stays, for good, when it is the owner's by now (runs.Keeps), when the archive's check finds work, and
// when the archive could not be done in runs.MaxArchiveTries passes (the sandbox does not run or cannot be reached).
// A target is looked at for one later run only (replaceEarlier), so a session that stays is not tried again by the
// runs after.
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
	case runs.Keeps(st):
		return s.Store.ReplaceDone(ctx, t.ID)
	}
	// Asked again by the archive, with the session's lock held: the lock may be waited for as long as a host's start
	// for the owner's message takes, and the read above is old by then. The read still comes first: a session that is
	// kept anyway waits for no lock.
	unknown, unseen := false, false
	err = s.Sessions.ArchiveUnlessLossIf(ctx, *t.SessionID, func(st sessions.RunState) bool {
		unknown, unseen = !st.ScheduledKnown, st.Unseen
		return !runs.Keeps(st)
	})
	var ae *apitypes.Error
	gone := errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeNotFound
	switch {
	case errors.Is(err, sessions.ErrKept) && unknown:
		s.Sessions.RecoverScheduled(ctx, *t.SessionID)
		return nil // as above: a later pass decides
	case errors.Is(err, sessions.ErrKept):
	case err == nil:
		// It was unseen in the main list for what its run left open (Stays): from here on only the count tells.
		if unseen && t.Status == StatusChanged && (area{s}).Stays(t) {
			area{s}.SetAside(ctx, t)
		}
		if err := s.Sessions.MarkAllSeen(ctx, *t.SessionID); err != nil && ctx.Err() == nil {
			s.log().Warn("marking a replaced session seen", "session", *t.SessionID, logging.Err(err))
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
		if tries < runs.MaxArchiveTries {
			s.log().Info("schedule session not replaced yet", "target", t.ID, "session", *t.SessionID, "tries", tries,
				logging.Err(err))
			return nil
		}
		s.log().Info("schedule session not replaced, its archive keeps failing", "target", t.ID, "session", *t.SessionID)
	}
	return s.Store.ReplaceDone(ctx, t.ID)
}

// tell sends the owner the note of a target that ended as status: for nothing only when it left something undone, and
// then without its session, which is archived.
func (s *Service) tell(sch Schedule, t Target, status string) {
	if s.Notify == nil || status == StatusNothing && !t.LeftOpen {
		return
	}
	d := notify.ScheduleDetail{ScheduleID: sch.ID, Name: sch.Name, Project: t.ProjectName, Summary: t.Summary,
		Failed: status == StatusFailed, ErrorCode: t.Error, LeftOpen: t.LeftOpen}
	if t.SessionID != nil && status != StatusNothing {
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
	unfinished, err := s.Store.UnfinishedRuns(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range unfinished {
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
