package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

// The Flow chat's tools: they read what Flow keeps of the sandbox, except propose_action, which stores a proposal only
// the owner applies. Every call is relayed to flowd over layout.FlowdSocket as one chat.tool control request and
// answered with the text of Flow's reply; the arguments go along as they came, what they may ask is Flow's to decide.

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

// chatTable is the chat's tools in the order they are offered. They read, except propose_action, which stores a
// proposal only the owner applies.
var chatTable = []chatTool{
	{name: "flow_status", description: "Reports the running Flow version, its start time, the database size, " +
		"the sandbox state and the harness versions installed against the latest."},
	{name: "system_load", description: "Reports CPU, memory, disk, directory sizes and host memory, live or as " +
		"history.",
		properties: map[string]any{
			"range": enumProp("`1h`, `24h` or `7d`: history and operations; absent: live values.",
				[]string{"1h", "24h", "7d"}),
		}},
	{name: "usage_costs", description: "Reports costs per project, model and day, with the Claude plan limits (5 h " +
		"window and week).",
		properties: map[string]any{
			"range": enumProp("`24h` (today), `7d` (default) or `30d`: calendar days ending today.",
				[]string{"24h", "7d", "30d"}),
		}},
	{name: "list_activity", description: "Lists the sessions not archived, per project, with their status " +
		"(working, waiting for approval, question or plan, idle); `project` narrows to one.",
		properties: map[string]any{
			"project": stringProp("Project to narrow to."),
		}},
	{name: "search_history", description: "Finds archived sessions of every project by the meaning of `query`, " +
		"best match first.",
		properties: map[string]any{
			"query":   stringProp(""),
			"project": stringProp("Only this project."),
		}},
	{name: "sandbox_log", description: "Reports the last lines of the sandbox's setup log or journal.",
		properties: map[string]any{
			"source": enumProp("", []string{"setup", "journal"}),
			"lines":  map[string]any{"type": "integer", "description": "Default 50, at most 200."},
		}},
	{name: "schedules", description: "Lists the schedules with their next run and their last runs with the outcome."},
	{name: "flaky_tests", description: "Lists the flaky tests per project.",
		properties: map[string]any{
			"project": stringProp("Only this project."),
		}},
	{name: "egress", description: "Reports the egress mode, the hosts recently blocked, the open asks and the " +
		"number of rules."},
	{name: "propose_action", description: "Proposes one action for the owner to apply with a click; does " +
		"nothing itself. Session actions take `ids` or a filter (`project`, `status`, `settled`, `settledDays`, " +
		"`idleDays`; no `project`: every project), schedule and idea actions `ids`, `idea_create` `project`, " +
		"`texts`, `session_create` `project`, `kind`, `title`, `prompt`, `repos`.",
		properties: map[string]any{
			"action":      enumProp("", apitypes.ChatProposalActionValues),
			"ids":         stringsProp("Ids."),
			"project":     stringProp("Name or id."),
			"status":      stringProp("Run status; `done` = last turn ended."),
			"settled":     map[string]any{"type": "boolean", "description": "On the Done shelf."},
			"settledDays": map[string]any{"type": "integer", "description": "On the Done shelf over n days."},
			"idleDays":    map[string]any{"type": "integer", "description": "Idle over n days."},
			"texts":       stringsProp("Idea texts."),
			"kind":        enumProp("", []string{"spec", "build"}),
			"title":       stringProp(""),
			"prompt":      stringProp(""),
			"repos":       stringsProp(""),
		}},
}

// stringsProp is a list-of-strings property with its description.
func stringsProp(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

// chatTools are the chat's tools: one per row of chatTable, every call built alike (chatCall). All carry
// readOnlyHint, propose_action too: it stores only a proposal, which changes nothing of the owner's until the owner
// applies it through Flow's API; the agent has no way to apply it.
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
