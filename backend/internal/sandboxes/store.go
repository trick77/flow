// Package sandboxes is Flow's side of the sandbox lifecycle: one sandbox for all projects, created from the base
// image through sandbox.Runtime, flowd delivered and started, every project's checkouts and setup scripts brought in
// (owner: sandboxes area, docs/ownership.md).
package sandboxes

import (
	"context"
	"errors"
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
	StateDeleting = "deleting"
)

// Store keeps sandbox rows.
type Store interface {
	// Get returns the sandbox row, ErrNotFound when there is none.
	Get(ctx context.Context) (Sandbox, error)
	List(ctx context.Context) ([]Sandbox, error)
	Put(ctx context.Context, s Sandbox) error
	// SetState sets the state and error code and clears the progress code.
	SetState(ctx context.Context, id, state, errorCode string) error
}

// LegacyStore keeps the per-project rows. Gone with their table once the migration finished.
type LegacyStore interface {
	// LegacyList returns every row, none once the table is dropped.
	LegacyList(ctx context.Context) ([]LegacySandbox, error)
	LegacyDelete(ctx context.Context, id string) error
	LegacyDrop(ctx context.Context) error
}
