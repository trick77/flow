package signals

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sessions"
)

const (
	// DefaultTick is how often Run looks when Tick is 0.
	DefaultTick = 30 * time.Second
	// DefaultParallel is how many targets run at once when Parallel is 0.
	DefaultParallel = 2
	// DefaultRunMax is how long a target may run when RunMax is 0.
	DefaultRunMax = 6 * time.Hour
	// maxArchiveTries is how often the archive of a nothing target's session is tried before the target counts as
	// changed: its session then follows the changed rule, set aside and marked seen.
	maxArchiveTries = 5
	// doneQuiet is how long a session stays done before the reconcile takes its run as over. The host writes done at
	// every turn's end, also right before it starts a queued message: the sessions' own done note waits the same way
	// (sessions.doneQuiet, 3 s), and this is above it so the note's fast path comes first.
	doneQuiet = 5 * time.Second
	// startTimeout bounds one session's creation: a sandbox bring-up with its setup scripts fits, a create that hangs
	// does not hold the pass for good.
	startTimeout = 45 * time.Minute
	// pruneEvery is how often old signals are pruned.
	pruneEvery = 24 * time.Hour
	// KeepFor is how long Prune keeps a finished signal, and a push without findings left.
	KeepFor = 90 * 24 * time.Hour
)

// The error codes of a target that failed for a reason of the signals' own; a failed create's is the create's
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
	// CodeRepoGone: the project no longer holds the repository before the target's session started.
	CodeRepoGone = "repo_gone"
	// CodeInternal: a create failed with an error that names no code.
	CodeInternal = "internal"
	// CodeNotDeployed: the run merged without the deploy the project's switch asked for.
	CodeNotDeployed = "merged, not deployed"
	// CodeLeftWork: the run reported nothing and left work behind, under the project's switch without its deploy.
	CodeLeftWork = "reported nothing, left work"
)

// Run runs a pass at once and then every Tick, or sooner when a push wakes it, until ctx ends. A failed pass is
// logged and the next one tries again.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(cmp.Or(s.Tick, DefaultTick))
	defer t.Stop()
	kick := s.kicks()
	for {
		if err := s.pass(ctx); err != nil && ctx.Err() == nil {
			s.log().Error("signals pass", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// Go runs Run in the background, held for Wait.
func (s *Service) Go(ctx context.Context) { s.working.Go(func() { s.Run(ctx) }) }

// Wait waits for the Run that Go started to return (after its ctx ended).
func (s *Service) Wait() { s.working.Wait() }

func (s *Service) kicks() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kick == nil {
		s.kick = make(chan struct{}, 1)
	}
	return s.kick
}

// wake has Run make its next pass now; one wake is kept while a pass runs.
func (s *Service) wake() {
	select {
	case s.kicks() <- struct{}{}:
	default:
	}
}

// pass is one look of the worker. Each step runs whatever the one before it did: a failing step is reported with
// the others' and tried again by the next pass.
//
// The archives left over (a nothing target's) come before the reconcile, whose targets get their first try as they
// end: one try a pass. Pending targets start after that, so a slot freed in this pass is taken in it.
func (s *Service) pass(ctx context.Context) error {
	s.passing.Lock()
	defer s.passing.Unlock()
	var errs []error
	for _, step := range []func(context.Context) error{s.archiveNothing, s.reconcile, s.startPending, s.prune} {
		if ctx.Err() != nil {
			break
		}
		errs = append(errs, step(ctx))
	}
	return errors.Join(errs...)
}

// startPending starts the sessions of pending targets, oldest push first, while fewer than Parallel targets hold a
// slot (slotsHeld). A repository whose target still runs starts nothing: its follow-up waits for that one to end.
// Every target it takes ends running or failed, so the loop ends; a create cut off by shutdown leaves its target
// pending for the next start of Flow, whose create answers the session this one may have made (the message's
// clientId).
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
// keep every signal from starting anything. Once answered they count again. A session that cannot be read holds its
// slot.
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

// Active reports whether a signal works now: a target waits for its session or one holds its slot. Read beside the
// worker's pass and by Flow's auto-update (under the sandbox's lock): the look is a store read and a session's
// mirrored state, never the sandboxes area.
func (s *Service) Active(ctx context.Context) (bool, error) {
	pending, err := s.Store.AnyPending(ctx)
	if err != nil || pending {
		return pending, err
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
// nothing ends the run until the owner answers, which may be never. Its target is over (finalize, end.parked); the
// session stays as it is, answerable.
func parked(st sessions.RunState) bool {
	return !st.Archived && (event.SessionStatus(st.Status) == event.SessionStatusPlan ||
		event.SessionStatus(st.Status) == event.SessionStatusQuestion) && !st.TurnOpen
}

// start makes one pending target's session. A create that fails fails the target with the error's code, and the
// owner is told: there is no session to find it in.
func (s *Service) start(ctx context.Context, t Target) error {
	fail := func(code string) error {
		ok, err := s.Store.FailTarget(ctx, t.ID, code, s.now())
		if err != nil || !ok {
			return err
		}
		s.log().Warn("signal failed without a session", "signal", t.ID, "repo", t.Repo, "code", code)
		t.Status, t.Error = StatusFailed, code
		s.tell(t, StatusFailed)
		s.publish(t.ID)
		return nil
	}
	if t.ProjectID == nil {
		return fail(CodeProjectGone)
	}
	repos, err := s.Projects.Repos(ctx, *t.ProjectID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(repos, func(r projects.Repo) bool { return strings.EqualFold(r.FullName, t.Repo) })
	if i < 0 {
		return fail(CodeRepoGone)
	}
	// The switch is read as it stands at the start and kept on the target: what the run may do follows it from
	// here on, whatever the settings say later.
	ship, err := s.Store.Switch(ctx, *t.ProjectID)
	if err != nil {
		return err
	}
	findings, err := s.Store.Findings(ctx, []string{t.ID})
	if err != nil {
		return err
	}
	list := findings[t.ID]
	ids := make([]string, len(list))
	for i, f := range list {
		ids[i] = f.ID
	}
	// The session has this one repository, and works in its worktree: its directory in the session directory
	// (layout.RepoDir), named for the repository alone.
	dir, _ := layout.RepoDir(t.Repo)
	cctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	sessionID, err := s.Sessions.CreateForSignal(cctx, sessions.SignalStart{TargetID: t.ID, ProjectID: *t.ProjectID,
		RepoID: repos[i].ID, Title: Title(t.Repo, list),
		Prompt: Prompt(PromptInput{Repo: t.Repo, Dir: dir, Findings: list, Ship: ship})})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // shutdown: nothing is known of the create
		}
		s.log().Warn("signal session not created", "signal", t.ID, "repo", t.Repo, "err", err)
		return fail(errorCode(err))
	}
	// Not pending any more: the session's first turn ended before the create answered, and its note ended the target
	// (SessionEnded), or it was pruned meanwhile. The session stays, as its sessions do. A finding that arrived while
	// the session was created missed the prompt and waits in a follow-up of its own (StartTarget).
	followUp, ok, err := s.Store.StartTarget(ctx, t.ID, sessionID, ship, s.now(), ids)
	if err != nil || !ok {
		return err
	}
	s.seedView(t.ID) // the publish below shows a run that has just begun
	s.publish(t.ID)
	if followUp != "" {
		s.publish(followUp)
	}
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
// RecoverScheduled), a session it started is unfinished or one's report is still to come. The one rule for a run
// that is not over (ended) and for a session a later run must not stop (keeps).
func goesOn(st sessions.RunState) bool {
	return st.TurnOpen || st.BackgroundTasks > 0 || st.Scheduled || !st.ScheduledKnown || st.Children > 0 ||
		st.Reports > 0
}

// keeps reports whether the session of an ended target is the owner's by now, and so not the worker's to put away:
// the owner wrote in it or pinned it, it works or waits again (a message on its way, an answer owed), or it goes
// on by itself (goesOn: its run may have been given up at RunMax with the session left to finish, and the archive
// stops the host before it looks for work). A decision alone (an approval, an answer to a question) is no writing.
func keeps(st sessions.RunState) bool {
	switch event.SessionStatus(st.Status) {
	case event.SessionStatusWorking, event.SessionStatusQueued:
		return true
	}
	return st.OwnerWrote || st.Pinned || waits(st) || goesOn(st)
}

// stuck reports whether a running target whose session does not wait for the owner has run longer than runMax.
// Waiting for the owner is not running: the time counts from when the session was last seen waiting, as exact as
// the passes are apart, else from the target's start. So a session the owner answers after hours has runMax to go
// on, and one that then never ends is given up runMax after the answer.
func stuck(t Target, now time.Time, runMax time.Duration) bool {
	from := t.StartedAt
	if t.WaitedAt != nil && (from == nil || t.WaitedAt.After(*from)) {
		from = t.WaitedAt
	}
	return from != nil && !now.Before(from.Add(runMax))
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
			s.progress(ctx, t, st)
		case stuck(t, now, cmp.Or(s.RunMax, DefaultRunMax)):
			errs = append(errs, s.finalize(ctx, t, end{failed: true, code: CodeTimeout}))
		default:
			s.progress(ctx, t, st)
		}
	}
	return errors.Join(errs...)
}

// progress publishes a running target when what the page shows of its run moved since it was last shown: the facts
// Flow sees of the plan check, the building and the gate, and whether its session waits or is archived. A look that
// finds nothing new says nothing; a target never shown since Flow started is published once. Without this the page
// would learn of the steps only when some other change republished the target.
func (s *Service) progress(ctx context.Context, t Target, st sessions.RunState) {
	facts, err := s.Sessions.SignalFacts(ctx, *t.SessionID)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("signals: reading a session's facts", "session", *t.SessionID, "err", err)
		}
		return
	}
	fp := viewFingerprint(st, facts)
	s.mu.Lock()
	if s.shown == nil {
		s.shown = map[string]string{}
	}
	last, seen := s.shown[t.ID]
	s.shown[t.ID] = fp
	s.mu.Unlock()
	if seen && last == fp {
		return
	}
	s.publish(t.ID)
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
	// CodeSessionRemoved, which is no failure of the signal's.
	removed bool
	// parked: the session waits for the owner's answer to a plan with no host running (parked). The run is over and
	// no failure; there is no status of its own for it: changed when the agent reported that, else unreported, as
	// when the plan still expired with the stop. A reported nothing does not count: that would archive a session
	// that asks the owner something. The session is not touched.
	parked bool
}

// finalize ends an open target, once: of two calls for it (the fast path and the reconcile) one writes, tells the
// owner and ends the run, the other does nothing. Its status follows the session and the agent's report: failed for
// a failed session, else what was reported, unreported for none.
func (s *Service) finalize(ctx context.Context, t Target, e end) error {
	// Read again: a report may have come since the caller's list.
	t2, err := s.Store.Target(ctx, t.ID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	t = t2
	now := s.now()
	f := Final{Status: StatusUnreported, At: now}
	if t.SessionID == nil && e.session != "" {
		t.SessionID, f.SessionID = &e.session, e.session
	}
	switch {
	case e.failed:
		f.Status, f.Error = StatusFailed, e.code
	case t.ReportedOutcome == OutcomeChanged:
		// What Flow saw decides over what the agent says: under the project's standing word a merge counts as done
		// only with a deploy behind it, whatever the sentence reports.
		if t.Ship && t.DeployedAt == nil {
			f.Status, f.Error = StatusFailed, CodeNotDeployed
		} else {
			f.Status = StatusChanged
		}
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
			s.log().Warn("signals: reading a session's cost", "session", *t.SessionID, "err", err)
		}
	}
	ok, err := s.Store.Finalize(ctx, t.ID, f)
	if err != nil || !ok {
		return err
	}
	s.forgetView(t.ID) // its end publishes all there is to show of it
	t.Status, t.Error = f.Status, f.Error
	if t.SessionID != nil {
		// Its plan review sessions end with the target.
		s.Sessions.EndReviews(ctx, *t.SessionID)
	}
	switch {
	case f.Status == StatusNothing:
		// At once, so the session does not sit unseen in the sidebar until the next pass.
		err = s.archive(ctx, t)
	case !e.removed:
		s.tell(t, f.Status)
		if f.Status == StatusChanged {
			s.settle(ctx, t)
		}
	}
	s.publish(t.ID)
	return err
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
		errs = append(errs, s.archive(ctx, t))
	}
	return errors.Join(errs...)
}

// archive puts away the session of a nothing target: archived unless work would be lost, then marked seen, so it
// shows in the run history only. An archive whose check finds work proves the report wrong: what the work left
// behind is what the run really did, `changed` under the owner's standing word only with the deploy Flow saw, else
// `failed` "reported nothing, left work" (finalize's rule, above a report that claimed nothing), and the owner is
// told. An archive that cannot be decided now (the sandbox does not run or cannot be reached, so nothing could be
// checked) is tried again by later passes, maxArchiveTries times in all, and then counts the same.
func (s *Service) archive(ctx context.Context, t Target) error {
	if t.SessionID == nil {
		return s.Store.ArchiveDone(ctx, t.ID)
	}
	err := s.Sessions.ArchiveUnlessLoss(ctx, *t.SessionID)
	var ae *apitypes.Error
	gone := errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeNotFound
	if err == nil || gone {
		if !gone {
			if err := s.Sessions.MarkAllSeen(ctx, *t.SessionID); err != nil && ctx.Err() == nil {
				s.log().Warn("signals: marking an archived session seen", "session", *t.SessionID, "err", err)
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
			s.log().Info("signal session not archived yet", "signal", t.ID, "session", *t.SessionID, "tries", tries,
				"err", err)
			return nil
		}
	}
	// What the work left behind says what the report that claimed nothing really was: under the project's standing
	// word a merge without the deploy Flow saw is `failed`, whatever the agent said (finalize's rule); without that
	// word the run is `changed`, the owner's to take further until acknowledged.
	status, code := StatusChanged, ""
	if t.Ship && t.DeployedAt == nil {
		status, code = StatusFailed, CodeLeftWork
	}
	ok, err := s.Store.Flip(ctx, t.ID, status, code)
	if err != nil || !ok {
		return err
	}
	s.log().Info("signal reported nothing, left work", "signal", t.ID, "session", *t.SessionID, "status", status,
		"work", lost)
	t.Status, t.Error = status, code
	s.tell(t, status)
	if status == StatusChanged {
		s.settle(ctx, t)
	}
	s.publish(t.ID)
	return nil
}

// settle sets the session of a changed run aside (the sidebar's Done shelf) and marks it seen, unless the owner took
// it over (keeps). Seen comes after the settle: the status mirror brings a set-aside session with an unseen turn end
// back into the main list. The note is what tells the owner of the run; the session itself need not stay in the main
// list. A kept, gone or archived session is no failure of the signal's, and neither is a shutdown. It is tried once:
// a settle that fails leaves the session unseen in the main list, where the owner sees it; there is no retry.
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
		if err := s.Sessions.MarkAllSeen(ctx, id); err != nil && ctx.Err() == nil {
			s.log().Warn("signals: marking a settled session seen", "session", id, "err", err)
		}
		return
	}
	var ae *apitypes.Error
	switch {
	case errors.Is(err, sessions.ErrKept), ctx.Err() != nil:
	case errors.As(err, &ae) && (ae.Code == apitypes.ErrorCodeNotFound || ae.Code == apitypes.ErrorCodeConflict ||
		ae.Code == apitypes.ErrorCodeSessionArchived):
	default:
		s.log().Warn("signals: setting a changed run's session aside", "signal", t.ID, "session", id, "err", err)
	}
}

// tell sends the owner the note of a target that ended as status. Never for nothing: a changed run with its
// sentence, a failed or unreported one as failed with why.
func (s *Service) tell(t Target, status string) {
	if s.Notify == nil || status == StatusNothing {
		return
	}
	d := notify.SignalDetail{SignalID: t.ID, Repo: t.Repo, Project: t.ProjectName, Summary: t.Summary}
	if t.SessionID != nil {
		d.SessionID = *t.SessionID
	}
	if status != StatusChanged {
		d.Failed, d.Reason = true, t.Error
		if d.Reason == "" {
			d.Reason = "ended without a report"
		}
	}
	s.Notify(notify.SignalNote(d))
}

// prune drops old signals and the pushes with no finding left (Store.Prune) once every pruneEvery, the first time
// with the first pass.
func (s *Service) prune(ctx context.Context) error {
	now := s.now()
	if !s.prunedAt.IsZero() && now.Sub(s.prunedAt) < pruneEvery {
		return nil
	}
	ids, err := s.Store.Prune(ctx, now, KeepFor)
	if err != nil {
		return err
	}
	s.prunedAt = now
	if len(ids) > 0 {
		s.log().Info("signals pruned", "count", len(ids))
	}
	for _, id := range ids {
		s.forgetView(id)
		if s.Removed != nil {
			s.Removed(id)
		}
	}
	return nil
}
