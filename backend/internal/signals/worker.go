package signals

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/sessions"
)

const (
	// DefaultTick is how often Run looks when Tick is 0.
	DefaultTick = 30 * time.Second
	// DefaultParallel is how many targets run at once when Parallel is 0.
	DefaultParallel = 2
	// DefaultRunMax is how long a target may run when RunMax is 0.
	DefaultRunMax = 6 * time.Hour
	// pruneEvery is how often old signals are pruned.
	pruneEvery = 24 * time.Hour
	// KeepFor is how long Prune keeps a finished signal, and a push without findings left.
	KeepFor = 90 * 24 * time.Hour
)

// The error codes of a target that failed for a reason of the signals' own; a failed create's is the create's
// (apitypes.ErrorCode), a failed turn's the turn's.
const (
	CodeTimeout        = runs.CodeTimeout
	CodeSessionFailed  = runs.CodeSessionFailed
	CodeSessionRemoved = runs.CodeSessionRemoved
	CodeProjectGone    = runs.CodeProjectGone
	CodeInternal       = runs.CodeInternal
	// CodeRepoGone: the project no longer holds the repository before the target's session started.
	CodeRepoGone = "repo_gone"
	// CodeNotDeployed: the run merged without the deploy the project's switch asked for.
	CodeNotDeployed = "merged, not deployed"
	// CodeLeftWork: the run reported nothing and left work behind, under the project's switch without its deploy.
	CodeLeftWork = "reported nothing, left work"
)

// Run runs a pass at once and then every Tick, or sooner when a push wakes it, until ctx ends. A failed pass is
// logged and the next one tries again.
func (s *Service) Run(ctx context.Context) {
	s.loop.Run(ctx, cmp.Or(s.Tick, DefaultTick), s.pass, func(err error) { s.log().Error("signals pass", logging.Err(err)) })
}

// Go runs Run in the background, held for Wait.
func (s *Service) Go(ctx context.Context) { s.working.Go(func() { s.Run(ctx) }) }

// Wait waits for the Run that Go started to return (after its ctx ended).
func (s *Service) Wait() { s.working.Wait() }

// wake has Run make its next pass now.
func (s *Service) wake() { s.loop.Wake() }

// worker is the shared worker on the signals' settings as they stand.
func (s *Service) worker() runs.Worker[Target] {
	return runs.Worker[Target]{IDAttr: "signal", Area: area{s},
		Store: s.Store, Sessions: s.Sessions, NotFound: ErrNotFound, Cost: s.Cost, Now: s.now, Log: s.log(),
		Parallel: cmp.Or(s.Parallel, DefaultParallel), RunMax: cmp.Or(s.RunMax, DefaultRunMax)}
}

// pass is one look of the worker (runs.Loop.Pass).
//
// The archives left over (a nothing target's) come before the reconcile, whose targets get their first try as they
// end: one try a pass. Pending targets start after that, so a slot freed in this pass is taken in it.
func (s *Service) pass(ctx context.Context) error {
	w := s.worker()
	return s.loop.Pass(ctx, w.ArchiveNothing, w.Reconcile, w.StartPending, s.forgetEndedViews, s.prune)
}

// forgetEndedViews drops the shown fingerprints of targets that do not run any more: one whose session's note ended it
// (SessionEnded) beside this pass may have been written again after its forgetView. Only the pass writes them, so none
// of a running target is missing from the list.
func (s *Service) forgetEndedViews(ctx context.Context) error {
	running, err := s.Store.RunningTargets(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.shown, func(id, _ string) bool {
		return !slices.ContainsFunc(running, func(t Target) bool { return t.ID == id })
	})
	return nil
}

// Active reports whether a signal works now (runs.Worker.Active).
func (s *Service) Active(ctx context.Context) (bool, error) { return s.worker().Active(ctx) }

// SessionEnded takes the sessions' done or failed note of a session: it ends the target the session was started for,
// and reports whether the note is the signal's to tell (runs.Worker.SessionEnded).
func (s *Service) SessionEnded(ctx context.Context, sessionID string, failed bool, code string) (owned bool) {
	return s.worker().SessionEnded(ctx, sessionID, failed, code)
}

// area is what a signal's run does its own way (runs.Area).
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

func (a area) TargetID(st sessions.RunState) *string { return st.SignalTargetID }

// AnyPending asks for every pending target, a follow-up too that waits for the running one of its repository.
func (a area) AnyPending(ctx context.Context) (bool, error) { return a.s.Store.AnyPending(ctx) }

// Start makes one pending target's session. A create that fails fails the target with the error's code, and the
// owner is told: there is no session to find it in.
func (a area) Start(ctx context.Context, t Target) error {
	s := a.s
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
	// The session has this one repository, and works in its worktree: its directory in the session directory
	// (layout.RepoDir), named for the repository alone.
	dir, _ := layout.RepoDir(t.Repo)
	in := PromptInput{Repo: t.Repo, Dir: dir, Ship: ship}
	// What one message cannot hold waits in a follow-up, as a late finding does.
	in.Findings, err = s.Store.TakePrompt(ctx, t.ID, func(all []Finding) int {
		in.Findings = all
		return fitting(in)
	})
	if err != nil {
		return err
	}
	sessionID, code, err := runs.Create(ctx, func(ctx context.Context) (string, error) {
		return s.Sessions.CreateForSignal(ctx, sessions.SignalStart{TargetID: t.ID, ProjectID: *t.ProjectID,
			RepoID: repos[i].ID, Title: Title(t.Repo, in.Findings), Prompt: Prompt(in)})
	})
	if code != "" {
		s.log().Warn("signal session not created", "signal", t.ID, "repo", t.Repo, logging.Err(err))
		return fail(code)
	}
	if err != nil {
		return err
	}
	// Not pending any more: the session's first turn ended before the create answered, and its note ended the target
	// (SessionEnded), or it was pruned meanwhile. The session stays, as its sessions do. A finding that arrived since
	// the prompt was settled missed it and waits in a follow-up of its own (StartTarget, or the end's Finalize).
	followUp, ok, err := s.Store.StartTarget(ctx, t.ID, sessionID, ship, s.now())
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

// Progress publishes a running target when what the page shows of its run moved since it was last shown: the facts
// Flow sees of the plan check, the building and the gate, and whether its session waits or is archived. A look that
// finds nothing new says nothing; a target never shown since Flow started is published once. Without this the page
// would learn of the steps only when some other change republished the target.
func (a area) Progress(ctx context.Context, t Target, st sessions.RunState) {
	s := a.s
	facts, err := s.Sessions.SignalFacts(ctx, *t.SessionID)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("reading a session's facts", "session", *t.SessionID, logging.Err(err))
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

func (a area) Note(context.Context, Target) (runs.Tell[Target], error) { return a.s.tell, nil }

// ChangedAs lets what Flow saw decide over what the agent says: under the project's standing word a merge counts as
// done only with a deploy behind it, whatever the sentence reports.
func (a area) ChangedAs(t Target) (status, code string) {
	if t.Ship && t.DeployedAt == nil {
		return StatusFailed, CodeNotDeployed
	}
	return StatusChanged, ""
}

func (a area) Finalize(ctx context.Context, t Target, f runs.Final, _ bool) (bool, error) {
	followUp, ok, err := a.s.Store.Finalize(ctx, t.ID, f)
	if err != nil || !ok {
		return ok, err
	}
	if followUp != "" {
		a.s.publish(followUp)
	}
	a.s.forgetView(t.ID) // its end publishes all there is to show of it
	if t.SessionID != nil {
		// Its plan review sessions end with the target.
		a.s.Sessions.EndReviews(ctx, *t.SessionID)
	}
	return true, nil
}

func (a area) Shown(context.Context, Target) error { return nil }

func (a area) Closed(context.Context, Target) error { return nil }

// LeftWork ends the target as what the work left behind says the run really was, whatever the agent said: under the
// project's standing word a merge without the deploy Flow saw is `failed` "reported nothing, left work" (ChangedAs'
// rule); without that word the run is `changed`, the owner's to take further until acknowledged. The owner is told.
func (a area) LeftWork(ctx context.Context, t Target, tell runs.Tell[Target], lost bool) error {
	s := a.s
	status, code := StatusChanged, ""
	if t.Ship && t.DeployedAt == nil {
		status, code = StatusFailed, CodeLeftWork
	}
	ok, err := s.Store.Flip(ctx, t.ID, status, code)
	if err != nil || !ok {
		return err
	}
	s.log().Info("signal reported nothing, left work", "signal", t.ID, "session", *t.SessionID, "state", status,
		"work", lost)
	t.Status, t.Error = status, code
	tell(t, status)
	if status == StatusChanged {
		s.worker().Settle(ctx, t)
	}
	s.publish(t.ID)
	return nil
}

func (a area) Stays(Target) bool { return false }

func (a area) SetAside(context.Context, Target) {}

func (a area) Publish(t Target) { a.s.publish(t.ID) }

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
