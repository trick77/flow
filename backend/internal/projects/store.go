// Package projects owns projects and their repositories (owner: projects area, docs/ownership.md).
package projects

import (
	"context"
	"errors"
)

// ErrNotFound means no such project or repository.
var ErrNotFound = errors.New("projects: not found")

// ErrHasSessions means a project still has a session that is not archived: it is not deleted.
var ErrHasSessions = errors.New("projects: a session is not archived")

// Patch changes the fields of a project that are set: the name, the default model (empty clears it) and the badge
// colour.
type Patch struct {
	Name, DefaultModel, Color *string
}

// Store keeps projects and their repositories.
type Store interface {
	List(ctx context.Context) ([]Project, error)
	Get(ctx context.Context, id string) (Project, error)
	Create(ctx context.Context, p Project, repos []Repo) error
	// Update writes the patch's set fields in one statement; ErrNotFound for a missing project. A patch with neither
	// field writes nothing and returns nil without looking. The caller validates (validName,
	// apitypes.ValidDefaultModel).
	Update(ctx context.Context, id string, p Patch) error
	// Delete removes the project with its repositories, sandbox row and archived sessions, and records its Cleanup
	// in the same transaction; ErrHasSessions, and nothing removed or recorded, while another session exists (made
	// after the caller's own count).
	Delete(ctx context.Context, id string) error
	// Cleanups are the pending cleanups, oldest first.
	Cleanups(ctx context.Context) ([]Cleanup, error)
	// CleanupAttempt increments a cleanup's attempt and returns it; ErrNotFound when none is pending for dir.
	CleanupAttempt(ctx context.Context, dir string) (int, error)
	// CleanupDone drops a cleanup; one already gone is no error.
	CleanupDone(ctx context.Context, dir string) error
	Repos(ctx context.Context, projectID string) ([]Repo, error)
	Repo(ctx context.Context, id string) (Repo, error)
	AddRepo(ctx context.Context, r Repo) error
	// RemoveRepo fails while a session worktree refers to the repository (the foreign key restricts it).
	RemoveRepo(ctx context.Context, id string) error
	// SetRepoSetup records a repository's setup script hash, attempt and status (Repo.Setup*); ErrNotFound for a
	// missing repository.
	SetRepoSetup(ctx context.Context, id, hash string, attempt int, status string) error
}

// Repo.SetupStatus values.
const (
	SetupNone    = ""        // no script, or not run yet
	SetupRunning = "running" // its job runs, or was cut off and runs again at the next look
	SetupDone    = "done"
	SetupFailed  = "failed" // the script failed or timed out, or the checkout failed: the project is blocked
)
