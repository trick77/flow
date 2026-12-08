package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// repeated is a text of contract/fixtures/agenttype.jsonl: [text, how often it stands].
type repeated string

func (r *repeated) UnmarshalJSON(b []byte) error {
	var text string
	var n int
	if err := json.Unmarshal(b, &[]any{&text, &n}); err != nil {
		return err
	}
	*r = repeated(strings.Repeat(text, n))
	return nil
}

// TestAgentTypeFixture checks every case of contract/fixtures/agenttype.jsonl against the Go rule; the sidecar's suite
// checks the same lines against its own.
func TestAgentTypeFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contract/fixtures/agenttype.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	cases := 0
	for line := range bytes.Lines(data) {
		var c struct {
			Case    string
			In, Out repeated
		}
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		cases++
		input, err := json.Marshal(map[string]string{"agent": string(c.In)})
		if err != nil {
			t.Fatal(err)
		}
		if got := subagentType(event.ToolKindSubagent, input); got != string(c.Out) {
			t.Errorf("%s: subagentType = %q, want %q", c.Case, got, c.Out)
		}
	}
	if cases == 0 {
		t.Error("fixture carries no case")
	}
}

// The table is the whole of OpenCode's names this build knows; anything else is "other", an MCP server's name
// included (its prefix cannot be told from a tool's own here).
func TestToolKind(t *testing.T) {
	t.Parallel()
	cases := map[string]event.ToolKind{
		"shell":       event.ToolKindBash,
		"read":        event.ToolKindRead,
		"edit":        event.ToolKindEdit,
		"patch":       event.ToolKindEdit,
		"multiedit":   event.ToolKindEdit,
		"write":       event.ToolKindWrite,
		"glob":        event.ToolKindSearch,
		"grep":        event.ToolKindSearch,
		"list":        event.ToolKindSearch,
		"search":      event.ToolKindSearch,
		"webfetch":    event.ToolKindWeb,
		"websearch":   event.ToolKindWeb,
		"todowrite":   event.ToolKindTodo,
		"todoread":    event.ToolKindTodo,
		"task":        event.ToolKindSubagent,
		"subagent":    event.ToolKindSubagent,
		"question":    event.ToolKindQuestion,
		"mystery":     event.ToolKindOther,
		"docs_lookup": event.ToolKindOther,
		"":            event.ToolKindOther,
	}
	for name, want := range cases {
		if got := toolKind(name); got != want {
			t.Errorf("toolKind(%q) = %s, want %s", name, got, want)
		}
	}
}

func TestToolFields(t *testing.T) {
	t.Parallel()
	const cwd = "/home/flow/work/.sessions/wal"
	cases := []struct {
		name    string
		kind    event.ToolKind
		input   string
		path    string
		command string
		pattern string
		url     string
		desc    string
	}{
		{"bash", event.ToolKindBash,
			`{"command":"echo hi","description":"print hi"}`,
			"", "echo hi", "", "", "print hi"},
		{"read relative path", event.ToolKindRead,
			`{"path":"note.txt"}`,
			"note.txt", "", "", "", ""},
		{"read path inside cwd", event.ToolKindRead,
			`{"path":"/home/flow/work/.sessions/wal/scener/main.go"}`,
			"scener/main.go", "", "", "", ""},
		{"read path outside cwd", event.ToolKindRead,
			`{"filePath":"/home/flow/other/main.go"}`,
			"/home/flow/other/main.go", "", "", "", ""},
		{"first path key wins", event.ToolKindRead,
			`{"filePath":"a.txt","file_path":"b.txt"}`,
			"a.txt", "", "", "", ""},
		{"file_path", event.ToolKindRead,
			`{"file_path":"c.txt"}`,
			"c.txt", "", "", "", ""},
		{"search", event.ToolKindSearch,
			`{"pattern":"TODO","path":"src"}`,
			"src", "", "TODO", "", ""},
		{"web", event.ToolKindWeb,
			`{"url":"https://example.com"}`,
			"", "", "", "https://example.com", ""},
		{"subagent", event.ToolKindSubagent,
			`{"description":"find it"}`,
			"", "", "", "", "find it"},
		{"non-string values ignored", event.ToolKindBash,
			`{"command":42,"description":["x"],"path":null}`,
			"", "", "", "", ""},
		{"not an object", event.ToolKindRead,
			`["path"]`,
			"", "", "", "", ""},
	}
	for _, c := range cases {
		path, command, pattern, url, description := toolFields(c.kind, json.RawMessage(c.input), cwd)
		if path != c.path || command != c.command || pattern != c.pattern || url != c.url ||
			description != c.desc {
			t.Errorf("%s: fields %q %q %q %q %q, want %q %q %q %q %q", c.name,
				path, command, pattern, url, description, c.path, c.command, c.pattern, c.url, c.desc)
		}
	}
}

func TestOutputText(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{`[{"type":"text","text":"one"},{"type":"text","text":"two"}]`, "one\ntwo"},
		{`[{"type":"text","text":"one"},{"type":"image"}]`, "one\n[image]"},
		{`[]`, ""},
		{`null`, ""},
		{`{"type":"text","text":"one"}`, ""},
		{``, ""},
	}
	for _, c := range cases {
		if got := outputText(json.RawMessage(c.in)); got != c.want {
			t.Errorf("outputText(%s) = %q, want %q", c.in, got, c.want)
		}
	}
}

// implementerInstruction is paid on every request of an implementer's session.
func TestImplementerInstructionSize(t *testing.T) {
	t.Parallel()
	const ceiling = 700
	if n := len(implementerInstruction); n > ceiling {
		t.Errorf("implementerInstruction %d bytes, ceiling %d", n, ceiling)
	}
}

// toolsInstruction goes into every session's instructions and is paid on every request.
// No slack: every character costs on every request, so any change in length needs the approved number moved.
func TestToolsInstructionBudget(t *testing.T) {
	t.Parallel()
	const approved = 237
	switch n := len(toolsInstruction); {
	case n > approved:
		t.Errorf("toolsInstruction %d chars, approved %d: a longer note needs the owner's word", n, approved)
	case n < approved:
		t.Errorf("toolsInstruction %d chars, approved %d: lower the number in the same commit", n, approved)
	}
}
