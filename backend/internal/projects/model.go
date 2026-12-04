package projects

import "time"

// Project is a named group of GitHub repositories with one sandbox.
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
	Color     string
	CreatedAt time.Time
	UpdatedAt time.Time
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
