package opencode

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// opencodeTools maps OpenCode's tool names to Flow's kinds. OpenCode names a tool as the model calls it (lower case,
// one word); the sidecar holds the same table for Claude's names. `webfetch` is no tool of OpenCode 2.7.0, where a fetch
// runs inside `execute` and gets that call's row; the name stays for sessions recorded before.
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
// it is capped for the event): OpenCode's subagent tool names it "agent" (a recorded 2.4.1 call carries
// {"agent":"general","description":…,"prompt":…}). An input without "agent" takes a string "subagent_type", as other
// versions have named it. A value of another JSON type is ignored, and the type is cut to the contract's bound on a
// rune boundary.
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
	return adapterkit.HeadBytes(t, agentTypeMax)
}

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

// metadataExit is the exit code in a call's or an item's metadata, nil when there is none; metadata that is no
// object has none. False when the exit is no whole number an int32 holds: whether the command succeeded is unknown
// then, and must not read as a success.
func metadataExit(metadata json.RawMessage) (*float64, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(metadata, &m) != nil {
		return nil, true
	}
	raw, ok := m["exit"]
	if !ok {
		return nil, true
	}
	var exit *float64
	if json.Unmarshal(raw, &exit) != nil {
		return nil, false
	}
	if exit != nil && (*exit != math.Trunc(*exit) || *exit < math.MinInt32 || *exit > math.MaxInt32) {
		return nil, false
	}
	return exit, true
}

// resultFacts are the counts a call that ended ok puts on its row, under their names in event.ToolResult. Pointers,
// because a count of zero is a fact ("0 results") that type's omitempty would drop; the sidecar sends zeros too.
type resultFacts struct {
	Matches *int `json:"matches,omitempty"`
	Added   *int `json:"added,omitempty"`
	Removed *int `json:"removed,omitempty"`
}

// factsOf reads a call's counts out of its metadata: an edit's lines, summed over its files, and a search's matches.
// Nil when the tool has none or the metadata does not read as expected: a missing or odd count is never guessed. Nor is
// a truncated search's: it is only the number of results listed (opencode serve 2.4.5: 100 for 200 matches and for
// 2000).
func factsOf(name string, metadata json.RawMessage) *resultFacts {
	var m map[string]json.RawMessage
	if json.Unmarshal(metadata, &m) != nil {
		return nil
	}
	if toolKind(name) == event.ToolKindEdit {
		var files []struct {
			Additions *int `json:"additions"`
			Deletions *int `json:"deletions"`
		}
		if json.Unmarshal(m["files"], &files) != nil || len(files) == 0 {
			return nil
		}
		added, removed := 0, 0
		for _, f := range files {
			if f.Additions == nil || f.Deletions == nil || *f.Additions < 0 || *f.Deletions < 0 {
				return nil
			}
			added += *f.Additions
			removed += *f.Deletions
		}
		return &resultFacts{Added: &added, Removed: &removed}
	}
	// grep and glob name their count differently; no other search tool was seen with one.
	key, ok := map[string]string{"grep": "matches", "glob": "count"}[name]
	if !ok {
		return nil
	}
	if raw, ok := m["truncated"]; ok {
		var truncated bool
		if json.Unmarshal(raw, &truncated) != nil || truncated {
			return nil
		}
	}
	var n *int
	if json.Unmarshal(m[key], &n) != nil || n == nil || *n < 0 {
		return nil
	}
	return &resultFacts{Matches: n}
}
