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

// ErrRepoInUse means a session that is not archived has a worktree of the repository: it is not removed.
var ErrRepoInUse = errors.New("projects: a session not archived has a worktree of the repository")

// Patch changes the fields of a project that are set: the name, the default model (empty clears it), the badge
// colour and the kind.
type Patch struct {
	Name, DefaultModel, Color *string
	// Kind is set by the API only, when a rename makes a scratch project standard; it is no request field.
	Kind *string
}

// Store keeps projects and their repositories.
type Store interface {
	List(ctx context.Context) ([]Project, error)
	Get(ctx context.Context, id string) (Project, error)
	// Create stores the project with its repositories; an empty kind is stored as standard.
	Create(ctx context.Context, p Project, repos []Repo) error
	// Update writes the patch's set fields in one statement; ErrNotFound for a missing project. A patch with no
	// field set writes nothing and returns nil without looking. The caller validates every field (validName,
	// apitypes.ValidDefaultModel, the colour and kind enums).
	Update(ctx context.Context, id string, p Patch) error
	// Delete removes the project with its repositories and archived sessions, and records its Cleanup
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
	// ByRepoFullName is the oldest project that is no scratch project and holds the repository owner/name, with
	// that repo; ErrNotFound when no project holds it.
	ByRepoFullName(ctx context.Context, fullName string) (Project, Repo, error)
	// AddRepo adds a repository last in order and makes a scratch project standard, in one transaction.
	AddRepo(ctx context.Context, r Repo) error
	// RemoveRepo removes a project's repository with the archived sessions that have a worktree of it and the archived
	// ones those started, and records its RepoCleanup, in one transaction; it returns those sessions' ids.
	// ErrNotFound when the project has no such repository, ErrRepoInUse while a session that is not archived has a worktree of it; nothing is removed or
	// recorded then.
	RemoveRepo(ctx context.Context, projectID, repoID string) (sessionIDs []string, err error)
	// ArchivedSessions counts, per repository id of the project, the archived sessions RemoveRepo would delete;
	// repositories with none are absent.
	ArchivedSessions(ctx context.Context, projectID string) (map[string]int, error)
	// RepoCleanups are the pending repository cleanups, oldest first.
	RepoCleanups(ctx context.Context) ([]RepoCleanup, error)
	// RepoCleanupAttempt increments a repository cleanup's attempt and returns it; ErrNotFound when none is pending
	// with id.
	RepoCleanupAttempt(ctx context.Context, id string) (int, error)
	// RepoCleanupDone drops a repository cleanup; one already gone is no error.
	RepoCleanupDone(ctx context.Context, id string) error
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
