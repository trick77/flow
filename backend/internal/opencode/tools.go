package opencode

import (
	"encoding/json"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// opencodeTools maps OpenCode's tool names to Flow's kinds. OpenCode names a tool as the model calls it (lower case,
// one word); the sidecar holds the same table for Claude's names. Both of the subagent tool's names are here: 2.4.1
// calls it subagent, earlier versions task, and the two differ in more than the name (backgroundTool).
var opencodeTools = map[string]event.ToolKind{
	"shell":     event.ToolKindBash,
	"read":      event.ToolKindRead,
	"edit":      event.ToolKindEdit,
	"patch":     event.ToolKindEdit,
	"multiedit": event.ToolKindEdit,
	"write":     event.ToolKindWrite,
	"glob":      event.ToolKindSearch,
	"grep":      event.ToolKindSearch,
	"list":      event.ToolKindSearch,
	"search":    event.ToolKindSearch,
	"webfetch":  event.ToolKindWeb,
	"websearch": event.ToolKindWeb,
	"todowrite": event.ToolKindTodo,
	"todoread":  event.ToolKindTodo,
	"task":      event.ToolKindSubagent,
	"subagent":  event.ToolKindSubagent,
	"question":  event.ToolKindQuestion,
}

// toolKind is the Flow kind of an OpenCode tool. An MCP tool's name (`server_tool`) cannot be told from a tool's own
// here, so like any name the table does not hold it is "other".
func toolKind(name string) event.ToolKind {
	if k, ok := opencodeTools[name]; ok {
		return k
	}
	return event.ToolKindOther
}

// toolFields reads a tool row's summary fields out of the call's input: the path, and the one field the kind shows.
// A value of another JSON type than a string is ignored, and so is an empty one.
func toolFields(kind event.ToolKind, input json.RawMessage, cwd string) (path, command, pattern, url, description string) {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return "", "", "", "", ""
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := in[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	if p := str("path", "filePath", "file_path"); p != "" {
		path = adapterkit.DisplayPath(p, cwd)
	}
	switch kind {
	case event.ToolKindBash:
		command = str("command")
		description = str("description")
	case event.ToolKindSearch:
		pattern = str("pattern")
	case event.ToolKindWeb:
		url = str("url")
	case event.ToolKindSubagent:
		description = str("description")
	}
	return path, command, pattern, url, description
}

// agentTypeMax is the contract's bound for a subagent call's type (100 UTF-8 bytes): the field names a choice the
// agent made, not free text a reader needs whole.
const agentTypeMax = 100

// subagentType is the subagent type a call of kind subagent asked for, read off the input as the call made it (before
// it is capped for the event): the subagent tool names it "agent" (a recorded 2.4.1 call carries
// {"agent":"general","description":…,"prompt":…}), as the older task tool does. An input without "agent" takes a
// string "subagent_type", as other versions have named it. A value of another JSON type is ignored, and the type is cut
// to the contract's bound on a rune boundary.
func subagentType(kind event.ToolKind, input json.RawMessage) string {
	if kind != event.ToolKindSubagent {
		return ""
	}
	var in struct {
		Agent        string `json:"agent"`
		SubagentType string `json:"subagent_type"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	t := in.Agent
	if t == "" {
		t = in.SubagentType
	}
	return cutBytes(t, agentTypeMax)
}

// backgroundTool reports whether a call returns at once and reports its work later, so that its tool.finished says the
// launch worked rather than how the work ended. In this server version the subagent tool always does: it answers with
// the child's session id and the child's report arrives later as a synthetic inbox item of the parent's. The older
// task tool waited for its subagent and its result was that subagent's answer.
func backgroundTool(name string) bool { return name == "subagent" }

// outputText is a tool result's text: its content parts joined by newlines, a part of another type standing in as
// "[type]" so a result the model can read does not vanish from the row. Content that is not an array has no text.
func outputText(content json.RawMessage) string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Type == "text" {
			out = append(out, p.Text)
			continue
		}
		out = append(out, "["+p.Type+"]")
	}
	return strings.Join(out, "\n")
}

// cutField is a summary field shortened the way tool output is: head and tail with the mark when it would not fit.
func cutField(s string) string {
	s, _ = adapterkit.CutHeadTail(s, adapterkit.Cap)
	return s
}

// cutFields shortens each of a tool row's summary fields to the same bound.
func cutFields(path, command, pattern, url, description string) (string, string, string, string, string) {
	return cutField(path), cutField(command), cutField(pattern), cutField(url), cutField(description)
}
