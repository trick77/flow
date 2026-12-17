package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

// The Flow chat's tools: read-only views of what Flow keeps of the sandbox. Every call is relayed to flowd over
// layout.FlowdSocket as one chat.tool control request and answered with the text of Flow's reply; the arguments go
// along as they came, what they may ask is Flow's to decide.

const (
	// chatArgs answers arguments that are no object.
	chatArgs = "The arguments do not fit: one object of the tool's arguments, or none at all."
	// chatNoSession answers a server started without session or token; relay's sentence fits no chat.
	chatNoSession = "This chat cannot reach Flow."
	// chatHold bounds a chat tool call: flowd holds a chat.tool caller for 30 s and answers in it (Flow gives each
	// chat tool 15 s), the slack is the way there and back.
	chatHold = 35 * time.Second
)

// chatTool is one row of chatTable: name, description and the input schema's properties.
type chatTool struct {
	name, description string
	properties        map[string]any
}

// chatTable is the chat's read-only tools in the order they are offered.
var chatTable = []chatTool{
	{name: "flow_status", description: "Reports the running Flow version, its start time, the database size, " +
		"the sandbox state and the harness versions installed against the latest."},
	{name: "system_load", description: "Reports the live CPU, memory, disk, directory sizes and host memory; with " +
		"`range` the history and the operations of `1h`, `24h` or `7d`.",
		properties: map[string]any{
			"range": stringProp("`1h`, `24h` or `7d` for the history; absent for the live values."),
		}},
	{name: "usage_costs", description: "Reports costs per project, model and day for `range` (default `7d`), with " +
		"the Claude plan limits (the 5 h window and the week). `24h` is today's calendar day; `7d` and `30d` are " +
		"the calendar days ending today.",
		properties: map[string]any{
			"range": stringProp("`24h`, `7d` or `30d`."),
		}},
	{name: "list_activity", description: "Lists the sessions not archived, per project, with their status " +
		"(working, waiting for approval, question or plan, idle); `project` narrows to one.",
		properties: map[string]any{
			"project": stringProp("Project to narrow to."),
		}},
	{name: "sandbox_log", description: "Reports the last lines of the sandbox's setup log or its journal; `lines` " +
		"counts (default 50, at most 200).",
		properties: map[string]any{
			"source": stringProp("`setup` or `journal`."),
			"lines":  map[string]any{"type": "integer", "description": "Default 50, at most 200."},
		}},
	{name: "schedules", description: "Lists the schedules with their next run and their last runs with the outcome."},
	{name: "flaky_tests", description: "Lists the flaky tests per project (all Flow keeps under checks; it holds " +
		"no gate runs); `project` narrows to one.",
		properties: map[string]any{
			"project": stringProp("Project to narrow to."),
		}},
	{name: "egress", description: "Reports the egress mode, the hosts recently blocked, the open asks and the " +
		"number of rules."},
}

// chatTools are the chat's tools: one per row of chatTable, every call built alike (chatCall), all read-only.
func (s *server) chatTools() []tool {
	tools := make([]tool, 0, len(chatTable))
	for _, c := range chatTable {
		// A tool without arguments gets an empty properties object: a JSON Schema object's properties is never
		// null, and a client may refuse the whole tool list over one.
		props := c.properties
		if props == nil {
			props = map[string]any{}
		}
		tools = append(tools, tool{
			name:        c.name,
			description: c.description,
			inputSchema: map[string]any{"type": "object", "properties": props},
			annotations: map[string]any{"readOnlyHint": true},
			call:        s.chatCall(c.name),
		})
	}
	return tools
}

// chatCall builds one tool's call: name and the arguments reach Flow as one chat.tool (an object of arguments or
// none; only their shape is checked here) and the reply's text is the answer. Without session or token the call
// answers its own sentence, fit for a chat, and reaches out to no one.
func (s *server) chatCall(name string) func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
	return func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
		raw := bytes.TrimSpace(args)
		switch {
		case len(raw) == 0 || string(raw) == "null":
			raw = nil
		default:
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) != nil || m == nil {
				return chatArgs, true
			}
		}
		if s.token == "" || s.sessionID == "" {
			return chatNoSession, true
		}
		reply, text, ok := s.relay(ctx, flowdproto.ControlChatTool, flowdproto.ChatTool{Tool: name, Args: raw},
			chatHold)
		if !ok {
			return text, true
		}
		var out flowdproto.ChatToolReply
		if json.Unmarshal(reply.Data, &out) != nil {
			return childBadReply, true
		}
		return out.Text, false
	}
}
