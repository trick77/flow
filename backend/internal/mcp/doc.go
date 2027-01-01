// Package mcp is the flow tool server (flowd mcp, an MCP stdio server each agent starts). Today it serves
// list_projects, which reads a file flowd writes (layout.ProjectsFile); request_secret, which only reports the
// path of a secret the owner typed: the value goes Flow → flowd, which stages it per request
// (layout.SecretPendingFile) → the session's host, which moves it to layout.SecretFile when it accepts the reply. It
// is asked for in the agent's permission step and never passes through this server; and preview, which turns a port
// or files of the session's directory into the addresses the owner opens, from layout.PreviewFile and the session's
// spec. The session tools (create_session, send_message, get_status, list_sessions, wait_for_sessions, and
// end_session, served only with LeadVar set: orchestrator sessions) relay each call to flowd (layout.FlowdSocket, one
// flowdproto.SocketControl line per call) and answer what Flow decided.
// report_run, served only with ReportVar set and LeadVar not (sessions a schedule started), and deploy and
// deploy_status, served only with DeployVar set, relay the same way: deploy only starts a run, deploy_status only reads
// the targets or a run. With ChildVar set (a started session) none of the three is served, nor create_session and
// wait_for_sessions.
// With ChatVar set (the Flow chat only) the server serves only the chat's tools — flow_status, system_load,
// usage_costs, list_activity, search_history, sandbox_log, schedules, flaky_tests and egress, which read, and
// propose_action, which stores a proposal only the owner applies — each relayed as a chat.tool, and none of the others.
// propose_plan, served only with PlanVar set (OpenCode sessions), answers that the plan is approved: the owner approved
// it in the agent's permission step.
// Owner: flowd runtime area (docs/ownership.md).
package mcp
