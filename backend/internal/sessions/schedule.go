package sessions

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/sandboxes"
)

// What the schedules need of sessions (internal/schedules): a session started with nobody at the keyboard, and what
// its worker reads of one to tell that it ended.

// ScheduleStart is the session a schedule starts for one target of a run.
type ScheduleStart struct {
	// TargetID is the run target (schedule_run_targets.id): stored on the session's row, and the first message's
	// clientId is made of it.
	TargetID  string
	ProjectID string
	// Title is the schedule's name, Prompt the session's first message.
	Title, Prompt string
	// Provider, Model, Effort, ClaudeAuth and Mode as a create takes them (CheckSettings).
	Provider, Model, Effort, ClaudeAuth, Mode string
}

// ScheduleClientID is the clientId of the first message of a target's session.
func ScheduleClientID(targetID string) string { return "sched-" + targetID }

// CheckSettings checks a provider, Claude credential mode, model, effort and mode kept to create sessions with later,
// as that create will, with the same refusals, and a composition in place of a model refused (field model). The
// effort is the one such a session runs at: default for none and for one the model does not take.
func (s *Service) CheckSettings(provider, claudeAuth, model, effort, mode string) (string, error) {
	st, err := s.settings(apitypes.SessionCreate{Provider: apitypes.Provider(provider),
		ClaudeAuth: apitypes.ClaudeAuth(claudeAuth), Model: model, Effort: apitypes.Effort(effort),
		Mode: apitypes.PermissionMode(mode)}, true, nil)
	return st.effort, err
}

// CreateForSchedule makes the session of a schedule's run target, as the owner's create would with every repository
// of the project, the schedule's name as title and the prompt as first message: the id of the session. A stopped
// sandbox is started for it, as for any create (Host). It is idempotent by the target: a second call (a retry after
// a crash between the create and the target's update) answers the session the first one made, and sends the prompt
// when the first was cut off before it did (finishCreate). A failure leaves no session behind (undoCreate).
func (s *Service) CreateForSchedule(ctx context.Context, in ScheduleStart) (string, error) {
	repos, err := s.Projects.Repos(ctx, in.ProjectID)
	if err != nil {
		return "", err
	}
	ids := make([]string, len(repos))
	for i, r := range repos {
		ids[i] = r.ID
	}
	created, err := s.createFor(ctx, apitypes.SessionCreate{ProjectID: in.ProjectID, RepoIds: ids,
		Provider: apitypes.Provider(in.Provider), ClaudeAuth: apitypes.ClaudeAuth(in.ClaudeAuth), Model: in.Model,
		Effort: apitypes.Effort(in.Effort), Mode: apitypes.PermissionMode(in.Mode), Title: in.Title,
		Message: &apitypes.MessageCreate{ClientID: ScheduleClientID(in.TargetID), Text: in.Prompt}},
		nil, runTarget{schedule: in.TargetID})
	if err != nil {
		return "", err
	}
	return created.Summary.ID, nil
}

// RetitleForSchedule gives the schedule's name, as it is now, to the sessions the schedule started: a run's session
// is created with the name and keeps equal to it. Only a title that is still the schedule's follows: one the owner
// renamed is the owner's (title_source owner), and an archived session keeps what it had. Open browsers learn each
// change as they learn a rename (session.updated). As a rename, it moves the title alone: the session's name, its
// worktree directories and its branch stay those made at creation (only the helper's title, seconds after a
// session's start, renames a branch).
func (s *Service) RetitleForSchedule(ctx context.Context, scheduleID, name string) error {
	title, ok := ownerTitle(name)
	if !ok {
		return apitypes.Invalid("title")
	}
	ids, err := s.Store.ScheduleTitle(ctx, scheduleID, title)
	for _, id := range ids {
		s.Publish(ctx, id)
	}
	return err
}

// RunState is what a schedule's worker reads of a session it started, as the mirror last wrote it.
type RunState struct {
	Status   string
	StatusAt time.Time
	// Waiting: the session waits for the owner (approval, secret, question or plan).
	Waiting bool
	// TurnOpen: a turn started and has not ended.
	TurnOpen bool
	// BackgroundTasks is how many background tasks run now; Scheduled whether its agent has timers of its own
	// pending. Either starts another turn by itself. ScheduledKnown is false while the timers have not been looked at
	// since Flow started: Scheduled is then false whatever the agent set, until RecoverScheduled's read is through.
	BackgroundTasks int
	Scheduled       bool
	ScheduledKnown  bool
	// Children is how many sessions it started that are neither archived nor finished (as MaxChildren counts them):
	// each tells it when it is, in a turn of its own. Reports is how many finished ones it has not had that turn
	// for yet (pendingReports). Either starts another turn by itself, too.
	Children, Reports int
	// ChildrenWaiting: one of those unfinished sessions waits for the owner, and this one for it.
	ChildrenWaiting bool
	Archived        bool
	// Unseen: it holds something the owner has not looked at.
	Unseen bool
	// OwnerWrote: the owner sent it a message beyond the schedule's prompt (Session.OwnerWrote); Pinned: the owner
	// pinned it. Either makes it the owner's to put away.
	OwnerWrote, Pinned bool
	// ScheduleTargetID is the run target the session was started for, on its row from its creation; nil for a
	// session no schedule started.
	ScheduleTargetID *string
	// SignalTargetID is the signal target the session was started for, on its row from its creation; nil for a
	// session no signal started.
	SignalTargetID *string
}

// RunState reads a session for a schedule's worker; ErrNotFound for none.
func (s *Service) RunState(ctx context.Context, id string) (RunState, error) {
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return RunState{}, err
	}
	st := RunState{Status: se.Status, StatusAt: se.StatusAt, Waiting: waitsForOwner(se.Status),
		TurnOpen: se.TurnStartedAt != nil, BackgroundTasks: se.BackgroundTasks, ScheduledKnown: true,
		Archived: se.ArchivedAt != nil, Unseen: se.Unseen, OwnerWrote: se.OwnerWrote, Pinned: se.Pinned,
		ScheduleTargetID: se.ScheduleTargetID, SignalTargetID: se.SignalTargetID}
	if st.Archived {
		return st, nil // its run is over whatever it started or scheduled
	}
	sched, known := s.schedule(id)
	st.Scheduled, st.ScheduledKnown = sched.pending, known
	children, err := s.Store.Children(ctx, id)
	if err != nil {
		return RunState{}, err
	}
	st.Children, st.Reports = unfinished(children), pendingReports(se, children)
	st.ChildrenWaiting = slices.ContainsFunc(children, func(c Session) bool {
		return c.ReviewRole == "" && waitsForOwner(c.Status)
	})
	return st, nil
}

// RecoverScheduled has the timers of a session whose RunState says ScheduledKnown false read back from its log,
// beside the caller (goRecover, as the idle pass asks for it): a later RunState knows them. A sandbox that does not
// run has no host and so no timer, which is recorded at once; one that cannot be asked now is asked by the next
// call. ctx bounds the read, so it is the caller's loop's, not a request's.
func (s *Service) RecoverScheduled(ctx context.Context, id string) {
	if _, known := s.schedule(id); known {
		return
	}
	api, err := s.Sandboxes.Warm(ctx)
	switch {
	case err == nil:
		s.goRecover(ctx, api, id)
	case errors.Is(err, sandboxes.ErrNotWarm), errors.Is(err, sandboxes.ErrNotFound):
		s.clearScheduled(ctx, id)
	}
}

// pendingReports counts the finished sessions among those parent started whose report has not started a turn of
// parent yet: not sent (status_seq above reported_seq, as RunReports reads what is due), or sent after parent's
// status last changed. A report starts a turn, which moves the parent's status past the child's; until the follower
// has mirrored that turn's start the rows say sent, and the parent looks as done as before. A review session reports
// nothing, nor does an ended one, and a status written without an event (a turn a sandbox stop cut off) is not reported by itself.
func pendingReports(parent Session, children []Session) int {
	n := 0
	for _, c := range children {
		finished := c.Status == string(event.SessionStatusDone) || c.Status == string(event.SessionStatusFailed)
		if over(c) || c.ReviewRole != "" || !finished || c.StatusSeq == 0 {
			continue
		}
		if c.StatusSeq > c.ReportedSeq || c.StatusAt.After(parent.StatusAt) {
			n++
		}
	}
	return n
}

// MarkAllSeen marks the session seen up to the end of its log as mirrored now: nothing of it is news to the owner.
func (s *Service) MarkAllSeen(ctx context.Context, id string) error {
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	return s.MarkSeen(ctx, id, se.LastSeq)
}

// SettleIf sets a session aside (the sidebar's Done shelf) once may, asked of the session with its lock held, says
// yes; ErrKept for a no, the session untouched. It is how a schedule's run that ended changed puts its session away:
// may sees the session as it is when the lock is taken, so a message or a pin that lands while it waits keeps the
// session. The owner's build created from a spec, or a revision sent to its build, sets the spec aside through it too
// (setAside), with a may that always agrees: a pin is cleared, not kept. Busy is refused as Update refuses it
// (conflict, field settled), in the write's own guard; an archived or unknown session answers as there.
func (s *Service) SettleIf(ctx context.Context, id string, may func(RunState) bool) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return err
	}
	if se.ArchivedAt != nil {
		return apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if se.ParentID != nil {
		return &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "settled"}
	}
	defer s.Lock(id)()
	st, err := s.RunState(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return err
	}
	if st.Archived {
		return apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if !may(st) {
		return ErrKept
	}
	settled := true
	if err := s.writeRow(ctx, se, Patch{Settled: &settled}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		if errors.Is(err, ErrBusy) {
			return &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "settled"}
		}
		return err
	}
	s.Publish(ctx, id)
	return nil
}
