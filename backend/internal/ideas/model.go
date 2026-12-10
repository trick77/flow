package ideas

import "time"

// Idea is a thought the owner kept for a project instead of sending it to an agent.
//
// Table: project_ideas
type Idea struct {
	ID        string
	ProjectID string
	Text      string
	CreatedAt time.Time
	// DoneAt nil is an open idea.
	DoneAt *time.Time
}
