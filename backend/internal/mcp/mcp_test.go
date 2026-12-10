package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// exchange feeds the lines to a server reading projectsFile, started without session and project, and returns its
// replies, one per output line.
func exchange(t *testing.T, projectsFile string, lines ...string) []reply {
	t.Helper()
	return exchangeWith(t, newServer(projectsFile, "", "", "", false, false, false), lines...)
}

// exchangeWith feeds the lines to s and returns its replies, one per output line. The input stays open until every
// line that asks for an answer (a request with an id, an unreadable line) got one: its end would cancel a running
// call.
func exchangeWith(t *testing.T, s *server, lines ...string) []reply {
	t.Helper()
	want := 0
	for _, l := range lines {
		for _, part := range strings.Split(l, "\n") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			if req, ok := parse([]byte(part)); !ok || len(req.ID) > 0 || len(part) > maxLine {
				want++
			}
		}
	}
	p := servePiped(s)
	go func() { _, _ = io.WriteString(p.in, strings.Join(lines, "\n")+"\n") }()
	var replies []reply
	for range want {
		replies = append(replies, p.next(t))
	}
	_ = p.in.Close()
	for p.lines.Scan() {
		var r reply
		if err := json.Unmarshal(p.lines.Bytes(), &r); err != nil {
			t.Fatalf("output line %q: %v", p.lines.Text(), err)
		}
		replies = append(replies, r)
	}
	if err := <-p.served; err != nil {
		t.Fatal(err)
	}
	return replies
}

func one(t *testing.T, projectsFile, line string) reply {
	t.Helper()
	r := exchange(t, projectsFile, line)
	if len(r) != 1 {
		t.Fatalf("%d replies to %s", len(r), line)
	}
	return r[0]
}

type callResult struct {
	Content []struct {
		Type, Text string
	} `json:"content"`
	IsError *bool `json:"isError"`
}

func call(t *testing.T, projectsFile, line string) callResult {
	t.Helper()
	return callWith(t, newServer(projectsFile, "", "", "", false, false, false), line)
}

// callWith sends one tools/call line to s and returns its result.
func callWith(t *testing.T, s *server, line string) callResult {
	t.Helper()
	replies := exchangeWith(t, s, line)
	if len(replies) != 1 {
		t.Fatalf("%d replies to %s", len(replies), line)
	}
	r := replies[0]
	if r.Error != nil {
		t.Fatalf("error %+v", r.Error)
	}
	var res callResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("content %+v", res.Content)
	}
	return res
}

func writeProjects(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "projects.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHandshake(t *testing.T) {
	r := exchange(t, "/nonexistent",
		`{"jsonrpc":"2.0","id":0,"method":"server/discover","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"p","method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`,
	)
	if len(r) != 4 {
		t.Fatalf("%d replies: %+v", len(r), r)
	}
	if string(r[0].ID) != "0" || r[0].Error == nil || r[0].Error.Code != -32601 || r[0].Result != nil {
		t.Errorf("server/discover: %+v", r[0])
	}
	var init struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
		ServerInfo      struct{ Name, Version string }
	}
	if err := json.Unmarshal(r[1].Result, &init); err != nil {
		t.Fatal(err)
	}
	if r[1].JSONRPC != "2.0" || string(r[1].ID) != "1" || init.ProtocolVersion != "2024-11-05" ||
		string(init.Capabilities["tools"]) != "{}" || init.ServerInfo.Name != "flow" || init.ServerInfo.Version == "" {
		t.Errorf("initialize: %+v %s", r[1], r[1].Result)
	}
	if string(r[2].ID) != `"p"` || string(r[2].Result) != "{}" || r[2].Error != nil {
		t.Errorf("ping: %+v", r[2])
	}
	if err := json.Unmarshal(r[3].Result, &init); err != nil || init.ProtocolVersion != "2025-06-18" {
		t.Errorf("initialize without a version: %s", r[3].Result)
	}
}

func TestToolsList(t *testing.T) {
	r := one(t, "/nonexistent", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var res struct {
		Tools []map[string]json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		var name string
		_ = json.Unmarshal(tl["name"], &name)
		names = append(names, name)
	}
	if !slices.Equal(names, []string{"list_projects", "request_secret", "preview", "create_session", "send_message",
		"get_status", "list_sessions", "wait_for_sessions"}) {
		t.Fatalf("tools %v", names)
	}
	tl := res.Tools[0]
	var ann struct {
		ReadOnlyHint bool `json:"readOnlyHint"`
	}
	if err := json.Unmarshal(tl["annotations"], &ann); err != nil || !ann.ReadOnlyHint {
		t.Errorf("annotations %s", tl["annotations"])
	}
	if _, ok := tl["_meta"]; ok {
		t.Error("list_projects has _meta")
	}
	if string(tl["name"]) != `"list_projects"` || string(tl["inputSchema"]) != `{"properties":{},"type":"object"}` {
		t.Errorf("tool %s", r.Result)
	}
	if !strings.Contains(string(tl["description"]), "`current` marks") {
		t.Errorf("description %s", tl["description"])
	}

	// request_secret: the interaction flag in _meta, no annotations (a read-only hint would skip the owner).
	tl = res.Tools[1]
	if string(tl["name"]) != `"request_secret"` {
		t.Fatalf("second tool %s", tl["name"])
	}
	if _, ok := tl["annotations"]; ok {
		t.Errorf("request_secret has annotations %s", tl["annotations"])
	}
	var meta map[string]any
	if err := json.Unmarshal(tl["_meta"], &meta); err != nil || meta["anthropic/requiresUserInteraction"] != true {
		t.Errorf("_meta %s", tl["_meta"])
	}
	var schema struct {
		Type       string                       `json:"type"`
		Properties map[string]map[string]string `json:"properties"`
		Required   []string                     `json:"required"`
	}
	if err := json.Unmarshal(tl["inputSchema"], &schema); err != nil || schema.Type != "object" ||
		schema.Properties["name"]["type"] != "string" || schema.Properties["purpose"]["type"] != "string" ||
		!slices.Equal(schema.Required, []string{"name", "purpose"}) {
		t.Errorf("inputSchema %s", tl["inputSchema"])
	}
	if !strings.Contains(string(tl["description"]), "Opens a field in Flow where a secret you cannot get yourself") ||
		!strings.Contains(string(tl["description"]), "use it by reference, never print the value") {
		t.Errorf("description %s", tl["description"])
	}
}

// secretServer is a server of the session whose secrets live below a temporary directory, returned too.
func secretServer(t *testing.T, sessionID string) (*server, string) {
	t.Helper()
	root := t.TempDir()
	s := newServer("/nonexistent", sessionID, "", "", false, false, false)
	s.secretFile = func(session, name string) string { return filepath.Join(root, session, name) }
	return s, root
}

func secretCall(name string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_secret","arguments":{"name":"` +
		name + `","purpose":"Publish the package."}}}`
}

// writeSecret puts a secret file where the owner's value would land.
func writeSecret(t *testing.T, root, session, name, content string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(root, session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequestSecret(t *testing.T) {
	s, root := secretServer(t, "s1")
	const value = "hunter2-do-not-leak"
	path := writeSecret(t, root, "s1", "npm-token", value, 0o600)
	res := callWith(t, s, secretCall("npm-token"))
	switch {
	case strings.Contains(res.Content[0].Text, value):
		t.Error("answer carries the secret's content") // never printed
	case res.IsError != nil || !strings.Contains(res.Content[0].Text, path):
		t.Errorf("file present: %+v, want its path %q", res, path)
	}

	// No file: the call was let through without the owner's value.
	res = callWith(t, s, secretCall("db-password"))
	const notGranted = "No secret was provided. Continue without it or stop; do not ask for it in chat."
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != notGranted {
		t.Errorf("file absent: %+v", res)
	}

	// A directory in place of the file is no secret.
	if err := os.MkdirAll(filepath.Join(root, "s1", "a-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	res = callWith(t, s, secretCall("a-dir"))
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretNotGranted {
		t.Errorf("directory: %+v", res)
	}

	// Another session's secret is not this session's.
	writeSecret(t, root, "s2", "other", "x", 0o600)
	res = callWith(t, s, secretCall("other"))
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretNotGranted {
		t.Errorf("other session's file: %+v", res)
	}
}

// The success answer names the file and carries the handling rules.
func TestRequestSecret_grantedAnswer(t *testing.T) {
	s, root := secretServer(t, "s1")
	path := writeSecret(t, root, "s1", "npm-token", "v", 0o600)
	res := callWith(t, s, secretCall("npm-token"))
	text := res.Content[0].Text
	if res.IsError != nil {
		t.Fatalf("granted: %+v", res)
	}
	if strings.Count(text, path) != 2 || !strings.HasPrefix(text, "The secret is in "+path+".") ||
		!strings.Contains(text, "`\"$(cat "+path+")\"`") {
		t.Errorf("path not given as result and in the example: %q", text)
	}
	for _, rule := range []string{
		"Never print, echo, log or copy it or any part of it",
		"never write it into a repository file",
		"White space around the value was dropped",
		"If it is gone or the value does not work, call request_secret again; never ask for a secret in chat.",
	} {
		if !strings.Contains(text, rule) {
			t.Errorf("rule %q missing: %q", rule, text)
		}
	}
}

// The handler only looks for the file: an unreadable one still yields its path.
func TestRequestSecret_doesNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	s, root := secretServer(t, "s1")
	path := writeSecret(t, root, "s1", "pin", "1234", 0o000)
	res := callWith(t, s, secretCall("pin"))
	if res.IsError != nil || !strings.Contains(res.Content[0].Text, path) {
		t.Errorf("unreadable file: %+v", res)
	}
}

func TestRequestSecret_badName(t *testing.T) {
	s, root := secretServer(t, "s1")
	writeSecret(t, root, "s1", "x", "v", 0o600)
	for _, name := range []string{"", "../s1/x", "Upper", ".hidden", "a/b", strings.Repeat("a", 64)} {
		res := callWith(t, s, secretCall(name))
		if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretBadName {
			t.Errorf("name %q: %+v", name, res)
		}
	}
	res := callWith(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_secret"}}`)
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretBadName {
		t.Errorf("no arguments: %+v", res)
	}
}

func TestRequestSecret_noSession(t *testing.T) {
	s, root := secretServer(t, "")
	writeSecret(t, root, "", "npm-token", "v", 0o600)
	res := callWith(t, s, secretCall("npm-token"))
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretNoSession {
		t.Errorf("no session: %+v", res)
	}
}

func TestListProjects(t *testing.T) {
	const content = `{"projects":[{"id":"p1","name":"one","repos":[{"fullName":"o/r","defaultBranch":"master"}]}]}`
	path := writeProjects(t, "\n"+content+"\n")
	res := call(t, path, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects","arguments":{}}}`)
	if res.IsError != nil || res.Content[0].Text != content {
		t.Errorf("result %+v", res)
	}

	res = call(t, writeProjects(t, `{"projects":[`), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`)
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != projectsUnreadable {
		t.Errorf("file that does not parse: %+v", res)
	}

	res = call(t, filepath.Join(t.TempDir(), "missing.json"),
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`)
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != projectsNotDelivered {
		t.Errorf("missing file: %+v", res)
	}

	// A directory in place of the file: an error, without the path.
	dir := t.TempDir()
	res = call(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`)
	if res.IsError == nil || !*res.IsError || strings.Contains(res.Content[0].Text, dir) {
		t.Errorf("unreadable file: %+v", res)
	}
}

// With a project in its environment the current mark is the server's, never the file's; without one the file's marks
// stand (a host started from a spec written before the variable).
func TestListProjects_currentFromEnvironment(t *testing.T) {
	path := writeProjects(t, `{"projects":[`+
		`{"id":"p1","name":"one","current":true,"repos":[{"fullName":"o/r","defaultBranch":"master"}]},`+
		`{"id":"p2","name":"two","repos":[]}]}`)
	const req = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`
	for _, c := range []struct{ projectID, want string }{
		{"p2", `{"projects":[{"id":"p1","name":"one","repos":[{"fullName":"o/r","defaultBranch":"master"}]},` +
			`{"id":"p2","name":"two","current":true,"repos":[]}]}`},
		{"", `{"projects":[{"id":"p1","name":"one","current":true,"repos":[{"fullName":"o/r","defaultBranch":"master"}]},` +
			`{"id":"p2","name":"two","repos":[]}]}`},
		{"p9", `{"projects":[{"id":"p1","name":"one","repos":[{"fullName":"o/r","defaultBranch":"master"}]},` +
			`{"id":"p2","name":"two","repos":[]}]}`},
	} {
		res := callWith(t, newServer(path, "s1", c.projectID, "", false, false, false), req)
		if res.IsError != nil || res.Content[0].Text != c.want {
			t.Errorf("project %q: %+v, want %s", c.projectID, res, c.want)
		}
	}
}

// The server takes session, project, token and the plan, lead and report switches from the environment and asks it for
// nothing else.
func TestServerFromEnv(t *testing.T) {
	env := map[string]string{SessionIDVar: "s1", ProjectIDVar: "p1", "BACKEND_MCP_TOKEN": "t", "OTHER": "x"}
	var asked []string
	s := serverFromEnv("/nonexistent", func(k string) string {
		asked = append(asked, k)
		return env[k]
	})
	if s.sessionID != "s1" || s.projectID != "p1" || s.token != "t" {
		t.Errorf("session %q, project %q, token %q", s.sessionID, s.projectID, s.token)
	}
	if !slices.Equal(asked, []string{SessionIDVar, ProjectIDVar, TokenVar, PlanVar, LeadVar, ReportVar}) {
		t.Errorf("asked for %v", asked)
	}
}

// piped is a server serving on pipes: in for its input, replies for its output lines, served for serve's return.
type piped struct {
	in     *io.PipeWriter
	lines  *bufio.Scanner
	served chan error
}

func servePiped(s *server) *piped {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &piped{in: inW, lines: bufio.NewScanner(outR), served: make(chan error, 1)}
	p.lines.Buffer(nil, maxLine+1)
	go func() {
		p.served <- s.serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()
	return p
}

func (p *piped) send(t *testing.T, lines ...string) {
	t.Helper()
	if _, err := io.WriteString(p.in, strings.Join(lines, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (p *piped) next(t *testing.T) reply {
	t.Helper()
	if !p.lines.Scan() {
		t.Fatalf("no reply: %v", p.lines.Err())
	}
	var r reply
	if err := json.Unmarshal(p.lines.Bytes(), &r); err != nil {
		t.Fatalf("output line %q: %v", p.lines.Text(), err)
	}
	return r
}

// end closes the input and checks serve returns with no further output.
func (p *piped) end(t *testing.T) {
	t.Helper()
	_ = p.in.Close()
	select {
	case err := <-p.served:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("serve did not return after the input ended")
	}
	if p.lines.Scan() {
		t.Errorf("extra output %q", p.lines.Text())
	}
}

// blockingTool waits for its context's end and tells over ended that it saw it.
func blockingTool(ended chan<- struct{}) tool {
	return tool{name: "slow", inputSchema: map[string]any{"type": "object"},
		call: func(ctx context.Context, _, _ json.RawMessage) (string, bool) {
			<-ctx.Done()
			close(ended)
			return "slow done", false
		}}
}

// A tools/call that blocks holds back no later request; the end of the input ends the call, and it writes no result.
func TestSlowCallDoesNotBlock(t *testing.T) {
	ended := make(chan struct{})
	s := newServer("/nonexistent", "", "", "", false, false, false)
	s.tools = []tool{blockingTool(ended)}
	p := servePiped(s)
	p.send(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if r := p.next(t); string(r.ID) != "2" {
		t.Fatalf("first reply %+v, want the ping's", r)
	}
	p.end(t)
	select {
	case <-ended:
	default:
		t.Error("serve returned while the call still ran")
	}
}

// notifications/cancelled ends the call it names, which writes no result; another call and later requests go on.
func TestCancelledCall(t *testing.T) {
	ended := make(chan struct{})
	s := newServer("/nonexistent", "", "", "", false, false, false)
	s.tools = []tool{blockingTool(ended)}
	p := servePiped(s)
	p.send(t, `{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"slow"}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"b"}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"a","reason":"user"}}`)
	select {
	case <-ended:
	case <-time.After(waittest.HangGuard):
		t.Fatal("the cancelled call still runs")
	}
	p.send(t, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if r := p.next(t); string(r.ID) != "2" {
		t.Errorf("reply %+v, want only the ping's", r)
	}
	p.end(t)
}

func TestUnknownTool(t *testing.T) {
	r := one(t, "/nonexistent", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope"}}`)
	if r.Error == nil || r.Error.Code != -32602 || r.Result != nil {
		t.Errorf("unknown tool: %+v", r)
	}
}

// isParseError says r answers an unreadable line.
func isParseError(r reply) bool {
	return r.JSONRPC == "2.0" && string(r.ID) == "null" && r.Result == nil && r.Error != nil &&
		r.Error.Code == -32700 && r.Error.Message == "parse error"
}

func TestUnreadableLines(t *testing.T) {
	// A notification and an empty line stay unanswered; a line that is not JSON gets a parse error.
	r := exchange(t, "/nonexistent",
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`not json`,
		``,
		`{"jsonrpc":"2.0","id":`,
	)
	if len(r) != 2 || !isParseError(r[0]) || !isParseError(r[1]) {
		t.Errorf("replies %+v", r)
	}
}

func TestProtocolVersion(t *testing.T) {
	for _, c := range []struct{ asked, want string }{
		{"2025-11-25", "2025-11-25"},
		{"2025-06-18", "2025-06-18"},
		{"2024-11-05", "2024-11-05"},
		{"2025-03-26", "2025-11-25"}, // batches, not served
		{"2099-01-01", "2025-11-25"},
		{"2024-10-07", "2025-11-25"},
	} {
		r := one(t, "/nonexistent",
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+c.asked+`"}}`)
		var init struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(r.Result, &init); err != nil || init.ProtocolVersion != c.want {
			t.Errorf("asked %s: answered %s, want %s", c.asked, r.Result, c.want)
		}
	}
}

func TestLargeProjectFile(t *testing.T) {
	content := `{"projects":[{"id":"p","name":"` + strings.Repeat("x", 1<<20) + `","repos":[]}]}`
	path := writeProjects(t, content)
	res := call(t, path, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`)
	if res.IsError != nil || res.Content[0].Text != content {
		t.Errorf("1 MiB file did not round-trip (%d bytes)", len(res.Content[0].Text))
	}
}

func TestLongLines(t *testing.T) {
	// A request line near maxLine is served; one beyond it gets a parse error and the next is still answered.
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("a", maxLine-100) + `"}}`
	tooBig := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"pad":"` + strings.Repeat("a", maxLine) + `"}}`
	r := exchange(t, "/nonexistent", big, tooBig, `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	if len(r) != 3 || string(r[0].ID) != "1" || !isParseError(r[1]) || string(r[2].ID) != "3" {
		t.Errorf("replies %+v", r)
	}
}

func TestRunEOF(t *testing.T) {
	var out, errOut bytes.Buffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`) // last line without a newline
	if code := Run(nil, in, &out, &errOut); code != 0 {
		t.Errorf("exit %d", code)
	}
	if out.String() != `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n" || errOut.Len() != 0 {
		t.Errorf("stdout %q stderr %q", out.String(), errOut.String())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestRunWriteFails(t *testing.T) {
	var errOut bytes.Buffer
	if code := Run(nil, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), failWriter{}, &errOut); code != 1 ||
		errOut.Len() == 0 {
		t.Errorf("exit %d, stderr %q", code, errOut.String())
	}
}
