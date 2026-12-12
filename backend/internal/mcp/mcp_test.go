package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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
	return exchangeWith(t, newServer(projectsFile, "", "", "", false, false, false, false), lines...)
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
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"p","method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope"}}`,
	)
	if len(r) != 4 {
		t.Fatalf("%d replies: %+v", len(r), r)
	}
	var init struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
		ServerInfo      struct{ Name, Version string }
	}
	if err := json.Unmarshal(r[0].Result, &init); err != nil {
		t.Fatal(err)
	}
	if string(r[0].ID) != "1" || init.ProtocolVersion != "2024-11-05" ||
		string(init.Capabilities["tools"]) != "{}" || init.ServerInfo.Name != "flow" {
		t.Errorf("initialize: %+v %s", r[0], r[0].Result)
	}
	if string(r[1].ID) != `"p"` || string(r[1].Result) != "{}" || r[1].Error != nil {
		t.Errorf("ping: %+v", r[1])
	}
	if err := json.Unmarshal(r[2].Result, &init); err != nil || init.ProtocolVersion != "2025-11-25" {
		t.Errorf("initialize with an unknown version: %s", r[2].Result)
	}
	if r[3].Error == nil || r[3].Error.Code != -32602 {
		t.Errorf("unknown tool: %+v", r[3])
	}
}

// request_secret carries the interaction flag in _meta and no annotations: a read-only hint would skip the owner.
func TestToolsList(t *testing.T) {
	r := one(t, "/nonexistent", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var res struct {
		Tools []map[string]json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil || len(res.Tools) < 2 {
		t.Fatal(err, r.Result)
	}
	tl := res.Tools[1]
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
}

// secretServer is a server of the session whose secrets live below a temporary directory, returned too.
func secretServer(t *testing.T, sessionID string) (*server, string) {
	t.Helper()
	root := t.TempDir()
	s := newServer("/nonexistent", sessionID, "", "", false, false, false, false)
	s.secretFile = func(session, name string) string { return filepath.Join(root, session, name) }
	return s, root
}

func secretCall(name string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_secret","arguments":{"name":"` +
		name + `","purpose":"Publish the package."}}}`
}

// writeSecret puts a secret file where the owner's value would land.
func writeSecret(t *testing.T, root, session, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequestSecret(t *testing.T) {
	s, root := secretServer(t, "s1")
	const value = "hunter2-do-not-leak"
	path := writeSecret(t, root, "s1", "npm-token", value)
	res := callWith(t, s, secretCall("npm-token"))
	switch {
	case strings.Contains(res.Content[0].Text, value):
		t.Error("answer carries the secret's content") // never printed
	case res.IsError != nil || !strings.Contains(res.Content[0].Text, path):
		t.Errorf("file present: %+v, want its path %q", res, path)
	}

	// Another session's secret is not this session's.
	writeSecret(t, root, "s2", "other", "x")
	res = callWith(t, s, secretCall("other"))
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretNotGranted {
		t.Errorf("other session's file: %+v", res)
	}

	// A name that climbs out of the session's directory is refused.
	res = callWith(t, s, secretCall("../s2/other"))
	if res.IsError == nil || !*res.IsError || res.Content[0].Text != secretBadName {
		t.Errorf("climbing name: %+v", res)
	}
}

// With a project in its environment the current mark is the server's, never the file's.
func TestListProjects(t *testing.T) {
	path := writeProjects(t, `{"projects":[`+
		`{"id":"p1","name":"one","current":true,"repos":[{"fullName":"o/r","defaultBranch":"master"}]},`+
		`{"id":"p2","name":"two","repos":[]}]}`)
	const req = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects"}}`
	res := callWith(t, newServer(path, "s1", "p2", "", false, false, false, false), req)
	const want = `{"projects":[{"id":"p1","name":"one","repos":[{"fullName":"o/r","defaultBranch":"master"}]},` +
		`{"id":"p2","name":"two","current":true,"repos":[]}]}`
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("%+v, want %s", res, want)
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
	s := newServer("/nonexistent", "", "", "", false, false, false, false)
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

// A notification and an empty line stay unanswered; a line that is not JSON gets a parse error.
func TestUnreadableLines(t *testing.T) {
	r := exchange(t, "/nonexistent",
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`not json`,
		``,
	)
	if len(r) != 1 || string(r[0].ID) != "null" || r[0].Error == nil || r[0].Error.Code != -32700 {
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
