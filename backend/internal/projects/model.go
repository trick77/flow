package projects

import "time"

// Project is a named group of GitHub repositories with one sandbox.
//
// Table: projects
type Project struct {
	ID   string
	Name string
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
	CreatedAt     time.Time
}
