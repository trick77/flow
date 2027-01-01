// Package runs holds what the areas that start sessions unattended share (schedules, signals): the rules that tell
// from a session's state whether its run goes on, waits or is over (this file), and the worker that starts, follows
// and ends the runs by them (worker.go). A run's unit is a target: one row of the area's, and the session started
// for it. What a target is beyond that, and what else its end does, is the area's (Area).
package runs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/sessions"
)

// A target's status. Pending and running are open.
const (
	StatusPending    = "pending"
	StatusRunning    = "running"
	StatusChanged    = "changed"
	StatusNothing    = "nothing"
	StatusUnreported = "unreported"
	StatusFailed     = "failed"
)

// What an agent reports of its run.
const (
	OutcomeChanged = "changed"
	OutcomeNothing = "nothing"
)

// MaxSummaryLength is how many characters of a reported sentence are kept.
const MaxSummaryLength = 500

// CheckReport is what both areas take of an agent's report (report_run): an outcome that is OutcomeChanged or
// OutcomeNothing (else invalid, field outcome), and the summary as it is stored, on one line and cut to
// MaxSummaryLength.
func CheckReport(outcome, summary string) (string, error) {
	if outcome != OutcomeChanged && outcome != OutcomeNothing {
		return "", apitypes.Invalid("outcome")
	}
	summary = strings.Join(strings.Fields(summary), " ")
	if r := []rune(summary); len(r) > MaxSummaryLength {
		summary = string(r[:MaxSummaryLength])
	}
	return summary, nil
}

// The error codes of a target that failed for a reason of the run's own; a failed create's is the create's
// (apitypes.ErrorCode), a failed turn's the turn's.
const (
	// CodeTimeout: the target ran longer than the area's RunMax.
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

const (
	// MaxArchiveTries is how often the archive of a target's session is tried before the worker gives up on it. A
	// nothing target then counts as one that left work.
	MaxArchiveTries = 5
	// DoneQuiet is how long a session stays done before the reconcile takes its run as over. The host writes done at
	// every turn's end, also right before it starts a queued message: the sessions' own done note waits the same way
	// (sessions.doneQuiet, 3 s), and this is above it so the note's fast path comes first.
	DoneQuiet = 5 * time.Second
	// startTimeout bounds one session's creation: a sandbox bring-up with its setup scripts fits, a create that hangs
	// does not hold the pass for good.
	startTimeout = 45 * time.Minute
)

// Target is what the areas' target rows share.
type Target struct {
	ID string
	// ProjectID is nil once the project is deleted.
	ProjectID *string
	// SessionID is nil before the session exists, for a target that failed without one, and once it is deleted.
	SessionID *string
	// Status is one of the Status* constants, or one of the area's own that is not open.
	Status string
	// ReportedOutcome is the agent's last report: "" (none) or one of the Outcome* constants.
	ReportedOutcome string
	Error           string
	StartedAt       *time.Time
	// WaitedAt is when the worker last saw the session wait for the owner, nil for one never seen waiting.
	WaitedAt     *time.Time
	FinishedAt   *time.Time
	ArchiveTries int
}

// Final is how an open target ended.
type Final struct {
	// Status is StatusChanged, StatusNothing, StatusUnreported or StatusFailed.
	Status string
	// Error is the error code of a failed one.
	Error      string
	At         time.Time
	DurationMs int64
	// CostUSD is nil when no cost is known.
	CostUSD *float64
	// SessionID is the session of a target that ends while still pending: its session ended before the target was
	// stored as running. "" for a running one, which has its own.
	SessionID string
}

// Sessions is what a run needs of the sessions area once its session exists (*sessions.Service is one).
type Sessions interface {
	// RunState reads a session; sessions.ErrNotFound for none.
	RunState(ctx context.Context, id string) (sessions.RunState, error)
	// RecoverScheduled has the agent's timers of a session read whose RunState does not know them (ScheduledKnown).
	RecoverScheduled(ctx context.Context, id string)
	MarkAllSeen(ctx context.Context, id string) error
	// ArchiveUnlessLossIf archives a session unless work would be lost (work_would_be_lost with its check), once may,
	// asked of the session with its lock held, says yes; sessions.ErrKept for a no, the session untouched.
	ArchiveUnlessLossIf(ctx context.Context, id string, may func(sessions.RunState) bool) error
	// SettleIf sets a session aside (the sidebar's Done shelf) once may, asked of the session with its lock held,
	// says yes; sessions.ErrKept for a no, the session untouched.
	SettleIf(ctx context.Context, id string, may func(sessions.RunState) bool) error
}

// Ended reports whether the session of a running target is over, from its row as the follower mirrored it, and
// whether it failed. The rule mirrors how sessions decide that a session is done and stays so (the done note):
//
//   - failed is over at once: a turn that failed, or one a sandbox stop cut off. Neither goes on by itself.
//   - done is over when no turn is open, no background task runs, the agent has no timer of its own pending, no
//     session it started is unfinished and none of their reports is still to come (each starts another turn, in
//     which the agent may still report: a session that starts others ends its turn to wait for them), and it has
//     stayed done for DoneQuiet: the host writes done between two queued messages too. told waives the wait: the
//     sessions' done note waited it out already. Timers not looked at since Flow started count as pending: they
//     live in the agent's process, which a restart of Flow leaves running.
//   - a session the owner archived is over whatever its status.
//   - anything else is not: working and queued run, approval, question and plan wait for the owner (the target stays
//     running, and shows under "Needs you"), idle is a session whose first turn has not started. Such a target ends
//     by RunMax at the latest, unless it waits for the owner. A plan that waits with no turn open is the one wait
//     that ends the target (Parked): nothing runs any more, and the plan may never be answered.
func Ended(st sessions.RunState, now time.Time, told bool) (over, failed bool) {
	if st.Archived {
		return true, st.Status == string(event.SessionStatusFailed)
	}
	switch event.SessionStatus(st.Status) {
	case event.SessionStatusFailed:
		return true, true
	case event.SessionStatusDone:
		if GoesOn(st) {
			return false, false
		}
		return told || !now.Before(st.StatusAt.Add(DoneQuiet)), false
	}
	return false, false
}

// GoesOn reports whether a session whose turn ended starts another by itself: a turn is open, a background task
// runs, a timer of the agent's is pending or may be (not known since Flow started: whoever asks has them read,
// RecoverScheduled), a session it started is unfinished or one's report is still to come. The one rule for a run
// that is not over (Ended) and for a session a later run must not stop (Keeps).
func GoesOn(st sessions.RunState) bool {
	return st.TurnOpen || st.BackgroundTasks > 0 || st.Scheduled || !st.ScheduledKnown || st.Children > 0 ||
		st.Reports > 0
}

// Waits reports whether the session of a running target waits for the owner: with a request of its own, or for a
// session it started that has one. It goes on no sooner than that one is answered.
func Waits(st sessions.RunState) bool {
	return !st.Archived && (st.Waiting || st.ChildrenWaiting)
}

// Parked reports whether the session of a running target waits for the owner's answer to a plan or question with no
// turn open: Flow stopped its host (idle) or the host died, and the request outlives that, so nothing runs and
// nothing ends the run until the owner answers, which may be never. Its target is over (finalize, end.parked), or a
// schedule would claim no later run for the project; the session stays as it is, answerable.
func Parked(st sessions.RunState) bool {
	return !st.Archived && (event.SessionStatus(st.Status) == event.SessionStatusPlan ||
		event.SessionStatus(st.Status) == event.SessionStatusQuestion) && !st.TurnOpen
}

// Keeps reports whether the session of an ended target is the owner's by now, and so not Flow's to put away or a
// later run's to replace: the owner wrote in it or pinned it, it works or waits again (a message on its way, an
// answer owed), or it goes on by itself (GoesOn: its run may have been given up at RunMax with the session left to
// finish, and the archive stops the host before it looks for work). A decision alone (an approval, an answer to a
// question) is no writing.
func Keeps(st sessions.RunState) bool {
	switch event.SessionStatus(st.Status) {
	case event.SessionStatusWorking, event.SessionStatusQueued:
		return true
	}
	return st.OwnerWrote || st.Pinned || Waits(st) || GoesOn(st)
}

// Stuck reports whether a running target whose session does not wait for the owner has run longer than runMax.
// Waiting for the owner is not running: the time counts from when the session was last seen waiting, as exact as
// the passes are apart, else from the target's start. So a session the owner answers after hours has runMax to go
// on, and one that then never ends is given up runMax after the answer.
func Stuck(t Target, now time.Time, runMax time.Duration) bool {
	from := t.StartedAt
	if t.WaitedAt != nil && (from == nil || t.WaitedAt.After(*from)) {
		from = t.WaitedAt
	}
	return from != nil && !now.Before(from.Add(runMax))
}

// ErrorCode is the code a failed create's target shows.
func ErrorCode(err error) string {
	var ae *apitypes.Error
	if errors.As(err, &ae) && ae.Code != "" {
		return string(ae.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout
	}
	return CodeInternal
}
