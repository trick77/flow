// Package sandboxes is Flow's side of the sandbox lifecycle: one sandbox for all projects, created from the base
// image through sandbox.Runtime, flowd delivered and started, every project's checkouts and setup scripts brought in
// (owner: sandboxes area, docs/ownership.md).
package sandboxes

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound means there is no sandbox row yet: it was never brought up.
var ErrNotFound = errors.New("sandboxes: not found")

// States of a sandbox, as the API reports them (apitypes.SandboxState).
const (
	StateNone     = "none"
	StateSetup    = "setup"
	StateWarm     = "warm"
	StateStopping = "stopping"
	StateStopped  = "stopped"
	StateFailed   = "failed"
)

// Store keeps sandbox rows. Put writes every column but the auto-update run and notice ones: a bring-up holds its
// row for minutes and must not overwrite what those store methods wrote meanwhile.
type Store interface {
	// Get returns the sandbox row, ErrNotFound when there is none.
	Get(ctx context.Context) (Sandbox, error)
	Put(ctx context.Context, s Sandbox) error
	// SetState sets the state and error code.
	SetState(ctx context.Context, id, state, errorCode string) error
	// SetAutoUpdateRun records an auto-update run under way, with the harness versions before it; a run begun marks
	// its instance not created yet.
	SetAutoUpdateRun(ctx context.Context, id string, from map[string]string) error
	// SetAutoUpdateRunCreated records that the run's instance was made from the new image (a create succeeded while
	// a run is set): the next warm bring-up reports the update even when this one fails past the create. No run, no
	// change.
	SetAutoUpdateRunCreated(ctx context.Context, id string) error
	// ClearAutoUpdateRun ends a run without a notice.
	ClearAutoUpdateRun(ctx context.Context, id string) error
	// FinishAutoUpdate ends a run with its notice (at): a notice already unseen keeps its own from, so it shows
	// the whole jump. No run, no change.
	FinishAutoUpdate(ctx context.Context, id string, at time.Time) error
	// MarkAutoUpdateSeen clears the notice at, only when it is the one recorded; true when it cleared one. The run
	// columns are never touched.
	MarkAutoUpdateSeen(ctx context.Context, id string, at time.Time) (bool, error)
}
