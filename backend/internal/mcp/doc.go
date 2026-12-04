// Package mcp is the flow tool server (flowd mcp, an MCP stdio server each agent starts). Today it serves
// list_projects, which reads a file flowd writes (layout.ProjectsFile), and request_secret, which only reports the
// path of a secret the owner typed: the value goes Flow → flowd → layout.SecretFile, asked for in the agent's
// permission step, and never passes through this server. Tools that need Flow to decide something (sessions started
// by an agent) will relay through flowd and are not built.
// Owner: flowd runtime area (docs/ownership.md).
package mcp
