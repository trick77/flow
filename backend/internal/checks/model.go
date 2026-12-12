package checks

import (
	"time"

	"github.com/trick77/flow/internal/event"
)

// Run is one gate run in one of the project's sessions, from its check.ran (session, seq).
//
// Table: check_runs
type Run struct {
	ID        int64
	ProjectID string
	SessionID string
	Seq       int64
	Repo      string
	Head      string
	// Dirty: the work tree differed from Head, so the run checked more than Head.
	Dirty     bool
	StartedAt time.Time
	EndedAt   time.Time
	Result    event.CheckResult
	// Steps: the steps the run reached, stored as JSON.
	Steps []event.CheckStep
}

// Failure is one test a run saw fail; Name "" is its package or test file failing without a test named.
//
// Table: check_failures
type Failure struct {
	RunID int64
	Step  string
	Scope string
	Name  string
}
