package projects

import "time"

// Project is a named group of GitHub repositories.
//
// Table: projects
type Project struct {
	ID   string
	Name string
	// Dir is the project's directory in the sandbox (layout.ProjectDir of its first name and id), never changed: a
	// rename would orphan its checkouts and worktrees.
	Dir string
	// DefaultModel is the model a new session of the project is preselected with: a model id of the agent catalog,
	// apitypes.Orchestrated, or empty for the owner's default.
	DefaultModel string
	// Color is the badge colour, one of apitypes.ProjectColor; auto lets the UI derive one from the id.
	Color string
	// Kind is one of apitypes.ProjectKind, set at create; adding a repository or renaming it makes a scratch
	// project standard.
	Kind string
	// MergeGuard: the project's orchestrator sessions merge only with the code review and the gate stamped for
	// HEAD (internal/course); on unless the owner turned it off.
	MergeGuard bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Repo is one repository of a project.
//
// Table: project_repos
type Repo struct {
	ID            string
	ProjectID     string
	FullName      string
	DefaultBranch string
	Position      int
	// SetupHash is the setup script blob last taken up ('' none, or the checkout failed); SetupAttempt the counter a
	// retry increments; together they name the job (layout.SetupJobID). SetupStatus is one of the Setup* states.
	SetupHash    string
	SetupAttempt int
	SetupStatus  string
	CreatedAt    time.Time
}

// Cleanup is a deleted project's work still to remove from the sandbox: Dir is its ProjectDir (never reused, so a
// pending cleanup cannot hit another project), SessionIDs every session it had. Attempt counts the jobs started for
// it (layout.CleanupJobID).
//
// Table: project_cleanups
type Cleanup struct {
	Dir        string
	SessionIDs []string
	Attempt    int
	CreatedAt  time.Time
}

// RepoCleanup is a removed repository's checkout still to remove from the sandbox: Dir is its project's ProjectDir,
// Repo its owner/name, SessionIDs the archived sessions deleted with it. Attempt counts the jobs started for it
// (layout.RepoCleanupJobID).
//
// Table: repo_cleanups
type RepoCleanup struct {
	ID         string
	Dir        string
	Repo       string
	SessionIDs []string
	Attempt    int
	CreatedAt  time.Time
}
