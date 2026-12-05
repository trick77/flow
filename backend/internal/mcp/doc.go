// Package mcp is the flow tool server (flowd mcp, an MCP stdio server each agent starts). Today it serves
// list_projects, which reads a file flowd writes (layout.ProjectsFile); request_secret, which only reports the
// path of a secret the owner typed: the value goes Flow → flowd, which stages it per request
// (layout.SecretPendingFile) → the session's host, which moves it to layout.SecretFile when it accepts the reply. It
// is asked for in the agent's permission step and never passes through this server; and preview, which turns a port
// or worktree files into the addresses the owner opens, from layout.PreviewFile and the session's spec. Tools that
// need Flow to decide something (sessions started by an agent) will relay through flowd and are not built.
// Owner: flowd runtime area (docs/ownership.md).
package mcp
