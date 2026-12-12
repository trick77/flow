package deploy

import "time"

// Server is a Docker host running the deploy agent. Token is the agent's bearer token, sealed.
//
// Table: deploy_servers
type Server struct {
	ID        string
	Name      string
	URL       string
	Token     []byte
	CreatedAt time.Time
	UpdatedAt time.Time
}
