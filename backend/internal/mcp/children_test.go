package mcp

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// The course ends a started session's unit on the wait answer that tells it is at rest (no report follows a wait): it
// reads infoBlock's lines.
func TestWaitAnswerReadByTheCourse(t *testing.T) {
	answer := strings.Join([]string{
		infoBlock(flowdproto.ChildInfo{Session: "a", Title: `Fix "x"`, Status: event.SessionStatusDone,
			Mode: "auto", Repos: []string{"o/r"}, LastText: "done\nb \"y\" status=done mode=auto"}),
		infoBlock(flowdproto.ChildInfo{Session: "b", Title: "Still", Status: event.SessionStatusWorking, Mode: "auto"}),
		infoBlock(flowdproto.ChildInfo{Session: "c", Title: "Asks", Status: event.SessionStatusQuestion, Mode: "auto"}),
		infoBlock(flowdproto.ChildInfo{Session: "d", Title: "Gone", Status: event.SessionStatusWorking, Ended: true,
			Mode: "auto"}),
		infoBlock(flowdproto.ChildInfo{Session: "e", Title: "Broke", Status: event.SessionStatusFailed, Mode: "auto",
			ReviewRole: "code-review"}),
		childStillWorking,
	}, "\n")
	if got := course.WaitedEnded(answer); !slices.Equal(got, []string{"a", "d", "e"}) {
		t.Fatalf("ended %v, want [a d e] from\n%s", got, answer)
	}
}

// fakeFlowd is a flowd.sock that records each control request and answers it with reply, one line per connection.
type fakeFlowd struct {
	path  string
	reply string
	mu    sync.Mutex
	reqs  []flowdproto.SocketControl
}

// shortDir is a temporary directory with a short path: unix socket paths are bounded.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// startFlowd listens on a short socket path and serves until the test ends.
func startFlowd(t *testing.T, reply string) *fakeFlowd {
	t.Helper()
	f := &fakeFlowd{path: filepath.Join(shortDir(t), "f.sock"), reply: reply}
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, err := bufio.NewReader(conn).ReadBytes('\n')
			if err == nil {
				var req flowdproto.SocketControl
				_ = json.Unmarshal(line, &req)
				f.mu.Lock()
				f.reqs = append(f.reqs, req)
				f.mu.Unlock()
				_, _ = conn.Write([]byte(f.reply + "\n"))
			}
			_ = conn.Close()
		}
	}()
	return f
}

func (f *fakeFlowd) requests() []flowdproto.SocketControl {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]flowdproto.SocketControl(nil), f.reqs...)
}

// childServer is an orchestrator session's server with a token, talking to socket.
func childServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", switches{lead: true})
	s.socket = socket
	return s
}

func toolCall(name, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

// relayed calls the tool against a fake flowd answering reply and returns the result and the one request it got.
func relayed(t *testing.T, reply, name, args string) (callResult, flowdproto.SocketControl) {
	t.Helper()
	f := startFlowd(t, reply)
	res := callWith(t, childServer(f.path), toolCall(name, args))
	reqs := f.requests()
	if len(reqs) != 1 {
		t.Fatalf("%s: %d requests to flowd", name, len(reqs))
	}
	r := reqs[0]
	if r.Op != flowdproto.SocketOpControl || r.Token != "tok" || r.Session != "s1" {
		t.Errorf("%s: request %+v", name, r)
	}
	return res, r
}

func wantText(t *testing.T, what string, res callResult, isError bool, text string) {
	t.Helper()
	if (res.IsError != nil && *res.IsError) != isError || res.Content[0].Text != text {
		t.Errorf("%s: %+v (isError %v), want %q (isError %v)", what, res.Content[0].Text, res.IsError, text, isError)
	}
}

// Each child tool relays one control request of its kind with the arguments as flowd reads them, and renders the
// answer.
func TestChildTools(t *testing.T) {
	for _, c := range []struct {
		tool, args, reply string
		kind              flowdproto.ControlKind
		data, want        string
	}{
		{"create_session", `{"title":"Fix \"x\"","prompt":"Do it.","repos":["o/a","o/b"],"mode":"plan"}`,
			`{"session":"c1","title":"Fix \"x\"","repos":["o/a","o/b"],"mode":"plan","status":"idle"}`,
			flowdproto.ControlChildCreate, `{"title":"Fix \"x\"","prompt":"Do it.","repos":["o/a","o/b"],"mode":"plan"}`,
			`c1 "Fix \"x\"" status=idle mode=plan repos=o/a,o/b` + "\n" + childCreated},
		{"create_session", `{"title":"Spec","prompt":"Plan it.","kind":"spec"}`,
			`{"session":"c1","title":"Spec","repos":[],"mode":"plan","status":"idle"}`,
			flowdproto.ControlChildCreate, `{"title":"Spec","prompt":"Plan it.","repos":null,"kind":"spec"}`,
			`c1 "Spec" status=idle mode=plan` + "\n" + childHandoffCreated},
		{"create_session", `{"title":"Review","prompt":"Check it.","role":"plan-reviewer"}`,
			`{"session":"c1","title":"Review","repos":[],"mode":"plan","status":"idle","reviewRole":"plan-reviewer"}`,
			flowdproto.ControlChildCreate, `{"title":"Review","prompt":"Check it.","repos":null,"role":"plan-reviewer"}`,
			`c1 "Review" status=idle mode=plan review=plan-reviewer` + "\n" + childReviewCreated},
		{"create_session", `{"title":"Review","prompt":"Check it.","role":"plan-reviewer"}`,
			`{"session":"c1","title":"Review","repos":[],"mode":"plan","status":"idle","reviewRole":"plan-reviewer",` +
				`"reviews":[{"session":"c2","title":"Review","repos":[],"mode":"plan","status":"idle",` +
				`"reviewRole":"plan-reviewer"}]}`,
			flowdproto.ControlChildCreate, `{"title":"Review","prompt":"Check it.","repos":null,"role":"plan-reviewer"}`,
			`c1 "Review" status=idle mode=plan review=plan-reviewer` + "\n" +
				`c2 "Review" status=idle mode=plan review=plan-reviewer` + "\n" + childReviewsCreated},
		{"send_message", `{"session":"c1","text":"Go on."}`, `null`, flowdproto.ControlChildSend,
			`{"session":"c1","text":"Go on."}`, childSent},
		{"get_status", `{"session":"c1"}`,
			`{"session":"c1","title":"T","repos":[],"mode":"default","status":"done","lastText":"Done.\nAll green."}`,
			flowdproto.ControlChildStatus, `{"session":"c1"}`, `c1 "T" status=done mode=default` + "\n  Done.\n  All green."},
		{"get_status", `{"session":"c1"}`,
			`{"session":"c1","title":"T","repos":[],"mode":"default","status":"working","project":"demo",` +
				`"startedBy":"p0","branch":"flow/a"}`,
			flowdproto.ControlChildStatus, `{"session":"c1"}`,
			`c1 "T" status=working mode=default project="demo" started_by=p0 branch=flow/a`},
		{"get_status", `{"session":"s1"}`,
			`{"session":"s1","title":"Spec","repos":[],"mode":"plan","status":"done","project":"demo",` +
				`"branch":"flow/a","recap":"Approved.","build":{"session":"b1","title":"Build","repos":[],` +
				`"mode":"auto","status":"working","project":"demo","branch":"flow/a-2"}}`,
			flowdproto.ControlChildStatus, `{"session":"s1"}`,
			`s1 "Spec" status=done mode=plan project="demo" branch=flow/a` + "\n" +
				`  build: b1 "Build" status=working mode=auto project="demo" branch=flow/a-2` + "\n  recap: Approved."},
		{"list_sessions", `{}`, `[{"session":"c1","title":"A","repos":["o/a"],"mode":"plan","status":"working",` +
			`"lastText":"not shown"},{"session":"c2","title":"B","mode":"default","status":"done"}]`,
			flowdproto.ControlChildList, `{}`,
			`c1 "A" status=working mode=plan repos=o/a` + "\n" + `c2 "B" status=done mode=default`},
		{"list_sessions", `{"scope":"all"}`,
			`[{"session":"c1","title":"A","repos":[],"mode":"auto","status":"working","project":"demo",` +
				`"startedBy":"p0","branch":"flow/a"},{"session":"c2","title":"B","repos":[],"mode":"auto",` +
				`"status":"done","project":"demo","startedBy":"p1","branch":"flow/b"}]`,
			flowdproto.ControlChildList, `{"scope":"all"}`,
			`c1 "A" status=working mode=auto project="demo" started_by=p0 branch=flow/a` + "\n" +
				`c2 "B" status=done mode=auto project="demo" started_by=p1 branch=flow/b`},
		{"wait_for_sessions", `{"sessions":["c1","c2"],"any":true,"timeout_seconds":30}`,
			`[{"session":"c1","title":"A","mode":"plan","status":"done","lastText":"ok"},` +
				`{"session":"c2","title":"B","mode":"plan","status":"working"}]`,
			flowdproto.ControlChildWait, `{"sessions":["c1","c2"],"any":true,"timeoutSeconds":30}`,
			`c1 "A" status=done mode=plan` + "\n  ok\n" + `c2 "B" status=working mode=plan` + "\n" + childStillWorking},
		{"end_session", `{"session":"c1"}`,
			`{"session":"c1","title":"T","mode":"plan","status":"idle","ended":true,"lastText":"Done.\nBye."}`,
			flowdproto.ControlChildEnd, `{"session":"c1"}`,
			"Ended.\n" + `c1 "T" status=idle ended mode=plan` + "\n  Done.\n  Bye."},
	} {
		reply := `{"id":"r","data":` + c.reply + `}`
		if c.reply == "null" {
			reply = `{"id":"r"}`
		}
		res, req := relayed(t, reply, c.tool, c.args)
		if req.Kind != c.kind || string(req.Data) != c.data {
			t.Errorf("%s: request %s %s", c.tool, req.Kind, req.Data)
		}
		wantText(t, c.tool, res, false, c.want)
	}
}

// peerLine appends started_by and branch whether or not the project is told.
func TestPeerLine_startedByAndBranch(t *testing.T) {
	c := flowdproto.ChildInfo{Session: "c1", Title: "T", Status: event.SessionStatusWorking, Mode: "auto"}
	base := infoLine(c)
	if got := peerLine(c); got != base {
		t.Errorf("no fields: %q, want %q", got, base)
	}
	c.StartedBy, c.Branch = "p0", "flow/a"
	if got, want := peerLine(c), base+" started_by=p0 branch=flow/a"; got != want {
		t.Errorf("without project: %q, want %q", got, want)
	}
	c.Project = "demo"
	if got, want := peerLine(c), base+` project="demo" started_by=p0 branch=flow/a`; got != want {
		t.Errorf("with project: %q, want %q", got, want)
	}
}

// Flow's refusal reaches the agent as "code: sentence"; an answer of the wrong shape and a missing socket as failures.
func TestChildRefused(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","error":"forbidden","data":"not a session you started"}`, "get_status",
		`{"session":"c9"}`)
	wantText(t, "refused with detail", res, true, "forbidden: not a session you started")

	res, _ = relayed(t, `{"id":"r","data":"x"}`, "get_status", `{"session":"c1"}`)
	wantText(t, "answer of the wrong shape", res, true, childBadReply)

	res = callWith(t, childServer(filepath.Join(shortDir(t), "none.sock")), toolCall("list_sessions", `{}`))
	wantText(t, "no socket", res, true, childUnreachable)
}

// A spec session's server has no switch on (its host sets neither LeadVar nor DeployVar): it starts, messages and
// waits for its review session, and has neither end_session nor deploy.
func TestSpecSessionTools(t *testing.T) {
	var got []string
	for _, tl := range newServer("/nonexistent", "s1", "p1", "tok", switches{}).tools {
		got = append(got, tl.name)
	}
	want := []string{"list_projects", "request_secret", "preview", "create_session", "send_message", "get_status",
		"list_sessions", "wait_for_sessions"}
	if !slices.Equal(got, want) {
		t.Errorf("tools %v, want %v", got, want)
	}
}

// Without session or token, and with arguments that do not fit, nothing is asked of flowd.
func TestChildNotRelayed(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":[]}`)
	s := newServer("/nonexistent", "s1", "", "", switches{})
	s.socket = f.path
	wantText(t, "no token", callWith(t, s, toolCall("list_sessions", `{}`)), true, childNoSession)

	s = childServer(f.path)
	for _, c := range []struct{ tool, args, want string }{
		{"create_session", `{"title":"T"}`, childCreateArgs},
		{"send_message", `{"session":"c1"}`, childSendArgs},
		{"get_status", `{}`, childStatusArgs},
		{"list_sessions", `{"scope":"mine"}`, childListArgs},
		{"wait_for_sessions", `{"sessions":[]}`, childWaitArgs},
	} {
		wantText(t, c.tool+" "+c.args, callWith(t, s, toolCall(c.tool, c.args)), true, c.want)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests to flowd", n)
	}
}

// A cancelled call closes its connection to flowd at once and writes no result.
func TestChildCallCancelled(t *testing.T) {
	path := filepath.Join(shortDir(t), "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got, closed := make(chan struct{}), make(chan struct{})
	go func() { // never answers: reads the request line, then waits for the caller to close
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		r := bufio.NewReader(conn)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		close(got)
		_, _ = r.ReadByte()
		close(closed)
	}()

	p := servePiped(childServer(path))
	p.send(t, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_session",`+
		`"arguments":{"title":"T","prompt":"P"}}}`)
	waittest.Done(t, "flowd never got the request", got)
	p.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	waittest.Done(t, "the connection to flowd stayed open", closed)
	p.send(t, `{"jsonrpc":"2.0","id":8,"method":"ping"}`)
	if r := p.next(t); string(r.ID) != "8" {
		t.Errorf("reply %+v, want only the ping's", r)
	}
	p.end(t)
}
