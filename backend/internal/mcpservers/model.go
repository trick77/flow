package mcpservers

import "time"

// Server is an http MCP server the owner defined once; Headers are its own, in the order they were given.
//
// Table: mcp_servers
type Server struct {
	ID        string
	Name      string
	URL       string
	Headers   []Header
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Header is one header a server is asked with. Value is sealed when Sensitive, the plain bytes otherwise.
//
// Table: mcp_server_headers
type Header struct {
	ServerID  string
	Name      string
	Value     []byte
	Sensitive bool
}

// ProjectServer is a server active in a project: its sessions get it at their next agent start.
//
// Table: project_mcp_servers
type ProjectServer struct {
	ProjectID string
	ServerID  string
}
