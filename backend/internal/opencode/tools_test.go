package opencode

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/contractfixture"
	"github.com/trick77/flow/internal/event"
)

// TestAgentTypeFixture checks every case of contract/fixtures/agenttype.jsonl against the Go rule; the sidecar's suite
// checks the same lines against its own.
func TestAgentTypeFixture(t *testing.T) {
	t.Parallel()
	type agentType struct {
		Case    string
		In, Out contractfixture.Text
	}
	for _, c := range contractfixture.Lines[agentType](t, "agenttype.jsonl") {
		input, err := json.Marshal(map[string]string{"agent": string(c.In)})
		if err != nil {
			t.Fatal(err)
		}
		if got := subagentType(event.ToolKindSubagent, input); got != string(c.Out) {
			t.Errorf("%s: subagentType = %q, want %q", c.Case, got, c.Out)
		}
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

// finishedResult is the result a draft's JSON carries, "" without one: read raw, since event.ToolResult cannot tell a
// zero from an absent count.
func finishedResult(t *testing.T, d event.EventDraft) string {
	t.Helper()
	var f struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(d.Data, &f); err != nil {
		t.Fatal(err)
	}
	return string(f.Result)
}

// Whatever a success frame's metadata holds, the call's row finishes; only counts that read as expected are on it.
func TestTurn_resultFacts(t *testing.T) {
	t.Parallel()
	const ok, failed = event.ToolStatusOk, event.ToolStatusError
	for _, c := range []struct {
		tool, metadata string
		status         event.ToolStatus
		want           string
	}{
		{"edit", `{"files":[{"file":"a","patch":"p","status":"modified","additions":2,"deletions":1}],"truncated":false}`,
			ok, `{"added":2,"removed":1}`},
		{"patch", `{"files":[{"additions":2,"deletions":1},{"additions":3,"deletions":0}]}`, ok, `{"added":5,"removed":1}`},
		{"edit", `{"files":[{"additions":0,"deletions":0}]}`, ok, `{"added":0,"removed":0}`},
		{"edit", `{"files":[{"additions":2,"deletions":1},{"additions":3}]}`, ok, ""},
		{"edit", `{"files":[{"additions":"2","deletions":1}]}`, ok, ""},
		{"edit", `{"files":[{"additions":2.5,"deletions":1}]}`, ok, ""},
		{"edit", `{"files":[{"additions":-2,"deletions":1}]}`, ok, ""},
		{"edit", `{"files":[null]}`, ok, ""},
		{"edit", `{"files":[]}`, ok, ""},
		{"edit", `{"files":{"additions":2,"deletions":1}}`, ok, ""},
		{"edit", `{"truncated":false}`, ok, ""},
		{"edit", `{"exit":1,"files":[{"additions":2,"deletions":1}]}`, failed, `{"exitCode":1}`},
		{"grep", `{"matches":2,"truncated":false}`, ok, `{"matches":2}`},
		{"grep", `{"matches":0}`, ok, `{"matches":0}`},
		{"grep", `{"count":2}`, ok, ""},
		{"grep", `{"matches":"2"}`, ok, ""},
		{"grep", `{"matches":null}`, ok, ""},
		{"grep", `{"matches":-1}`, ok, ""},
		{"grep", `{"matches":100,"truncated":true}`, ok, ""},
		{"grep", `{"matches":100,"truncated":"odd"}`, ok, ""},
		{"glob", `{"count":100,"truncated":true}`, ok, ""},
		{"edit", `{"files":[{"additions":2,"deletions":1}],"truncated":true}`, ok, `{"added":2,"removed":1}`},
		{"edit", `{"files":[{"additions":2,"deletions":1}],"truncated":"odd"}`, ok, `{"added":2,"removed":1}`},
		// An exit that cannot be read is no success, and no code either.
		{"grep", `{"matches":2,"exit":"odd"}`, failed, ""},
		{"shell", `{"exit":"0"}`, failed, ""},
		{"shell", `{"exit":{}}`, failed, ""},
		{"shell", `{"exit":0.5}`, failed, ""},
		{"shell", `{"exit":null}`, ok, ""},
		{"shell", `{"exit":0}`, ok, ""},
		{"shell", `{"exit":1e30}`, failed, ""},
		{"shell", `{"exit":-1e30}`, failed, ""},
		{"shell", `{"exit":2147483647}`, failed, `{"exitCode":2147483647}`},
		{"shell", `{"exit":2147483648}`, failed, ""},
		// Metadata that is no object holds no exit.
		{"shell", `"ok"`, ok, ""},
		{"shell", `[1]`, ok, ""},
		{"shell", `null`, ok, ""},
		{"grep", `{"matches":2,"exit":1}`, failed, `{"exitCode":1}`},
		{"glob", `{"count":1,"truncated":false}`, ok, `{"matches":1}`},
		{"glob", `{"matches":1}`, ok, ""},
		{"list", `{"count":1,"matches":1}`, ok, ""},
		{"write", `{"files":[{"additions":2,"deletions":1}]}`, ok, ""},
		{"read", `{"truncated":false,"matches":1}`, ok, ""},
		{"grep", `"odd"`, ok, ""},
		{"grep", `[1]`, ok, ""},
		{"grep", `null`, ok, ""},
	} {
		drafts, _ := through(t, &turn{},
			envAt(t, "session.tool.input.started", 1, `{"id":"c","name":"`+c.tool+`"}`),
			envAt(t, "session.tool.called", 2, `{"id":"c","input":{}}`),
			envAt(t, "session.tool.success", 9,
				`{"id":"c","content":[{"type":"text","text":"out"}],"metadata":`+c.metadata+`}`))
		if len(drafts) != 2 || drafts[1].Kind != event.KindToolFinished {
			t.Fatalf("%s %s: drafts %v", c.tool, c.metadata, kinds(drafts))
		}
		var tf event.ToolFinished
		if err := json.Unmarshal(drafts[1].Data, &tf); err != nil {
			t.Fatal(err)
		}
		if tf.ToolID != "c" || tf.Status != c.status || tf.Output != "out" || tf.DurationMs != 7 {
			t.Errorf("%s %s: finish %+v", c.tool, c.metadata, tf)
		}
		if got := finishedResult(t, drafts[1]); got != c.want {
			t.Errorf("%s %s: result %s, want %s", c.tool, c.metadata, got, c.want)
		}
	}
}

// A failed call's error of another type than an object still ends its row as an error: a string is its output.
func TestTurn_toolFailedOddError(t *testing.T) {
	t.Parallel()
	for errJSON, want := range oddErrors {
		drafts, _ := through(t, &turn{},
			envAt(t, "session.tool.called", 1, `{"id":"c","input":{}}`),
			envAt(t, "session.tool.failed", 9, `{"id":"c","error":`+errJSON+`}`))
		if len(drafts) != 2 {
			t.Fatalf("%s: drafts %v", errJSON, kinds(drafts))
		}
		var tf event.ToolFinished
		_ = json.Unmarshal(drafts[1].Data, &tf)
		if tf.Status != event.ToolStatusError || tf.Output != want {
			t.Errorf("%s: finish %+v, want an error %q", errJSON, tf, want)
		}
	}
}

// oddErrors are errors of a failed call that are no plain object, with the message each gives.
var oddErrors = map[string]string{
	`"it broke"`:                      "it broke",
	`7`:                               "",
	`["x"]`:                           "",
	`null`:                            "",
	`{"type":7,"message":"it broke"}`: "it broke",
	`{"type":"boom","message":{}}`:    "",
}

// A call that did not end ok shows no counts, also when its frame carries them.
func TestTurn_resultFactsNotOk(t *testing.T) {
	t.Parallel()
	for _, errType := range []string{"tool.execution", "permission.rejected", "aborted"} {
		drafts, _ := through(t, &turn{},
			envAt(t, "session.tool.input.started", 1, `{"id":"c","name":"grep"}`),
			envAt(t, "session.tool.called", 2, `{"id":"c","input":{}}`),
			envAt(t, "session.tool.failed", 9,
				`{"id":"c","error":{"type":"`+errType+`","message":"no"},"metadata":{"matches":2}}`))
		if len(drafts) != 2 {
			t.Fatalf("%s: drafts %v", errType, kinds(drafts))
		}
		if got := finishedResult(t, drafts[1]); got != "" {
			t.Errorf("%s: result %s", errType, got)
		}
	}
}

// The recorded turn: what opencode serve's frames say about its edits, searches and write, as the rows carry it.
func TestTurn_recordedResultFacts(t *testing.T) {
	t.Parallel()
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	var got []string
	name := ""
	for _, f := range fixtureFrames(t, "../../../contract/fixtures/opencode/edit-search.sse") {
		if f.SessionID == "" {
			continue
		}
		drafts, _ := tr.translate(f)
		for _, d := range drafts {
			switch d.Kind {
			case event.KindToolStarted:
				var ts event.ToolStarted
				_ = json.Unmarshal(d.Data, &ts)
				name = ts.Name
			case event.KindToolFinished:
				var tf event.ToolFinished
				_ = json.Unmarshal(d.Data, &tf)
				got = append(got, name+" "+string(tf.Status)+" "+finishedResult(t, d))
			}
		}
	}
	want := []string{`edit ok {"added":2,"removed":1}`, `grep ok {"matches":2}`, `grep ok {"matches":0}`,
		`glob ok {"matches":3}`, `glob ok {"matches":0}`, `edit error `, `write ok `}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q\nwant %q", got, want)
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

// planInstruction is paid on every request in plan mode.
func TestPlanInstructionSize(t *testing.T) {
	t.Parallel()
	const ceiling = 203
	if n := len(planInstruction); n > ceiling {
		t.Errorf("planInstruction %d bytes, ceiling %d", n, ceiling)
	}
}
