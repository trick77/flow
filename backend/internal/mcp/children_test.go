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

// startFlowd listens on a short socket path (unix socket paths are bounded) and serves until the test ends.
func startFlowd(t *testing.T, reply string) *fakeFlowd {
	t.Helper()
	dir, err := os.MkdirTemp("", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeFlowd{path: filepath.Join(dir, "f.sock"), reply: reply}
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
	s := newServer("/nonexistent", "s1", "p1", "tok", false, true, false)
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

func TestCreateSession(t *testing.T) {
	res, req := relayed(t,
		`{"id":"r","data":{"session":"c1","title":"Fix \"x\"","repos":["o/a","o/b"],"mode":"plan","status":"idle"}}`,
		"create_session", `{"title":"Fix \"x\"","prompt":"Do it.","repos":["o/a","o/b"],"mode":"plan"}`)
	if req.Kind != flowdproto.ControlChildCreate ||
		string(req.Data) != `{"title":"Fix \"x\"","prompt":"Do it.","repos":["o/a","o/b"],"mode":"plan"}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "create", res, false, `c1 "Fix \"x\"" status=idle mode=plan repos=o/a,o/b`+"\n"+childCreated)

	_, req = relayed(t, `{"id":"r","data":{"session":"c1","title":"T","status":"idle"}}`, "create_session",
		`{"title":"T","prompt":"P","provider":"claude","model":"m"}`)
	if string(req.Data) != `{"title":"T","prompt":"P","repos":null,"provider":"claude","model":"m"}` {
		t.Errorf("request data %s", req.Data)
	}
}

// A role is passed on as given, an unknown one included (Flow refuses it), and the answer says to wait in this turn.
func TestCreateSessionRole(t *testing.T) {
	for _, role := range []string{flowdproto.ReviewRolePlan, "other"} {
		res, req := relayed(t, `{"id":"r","data":{"session":"c1","title":"T","mode":"plan","status":"idle"}}`,
			"create_session", `{"title":"T","prompt":"P","role":"`+role+`"}`)
		var data flowdproto.ChildCreate
		if err := json.Unmarshal(req.Data, &data); err != nil || req.Kind != flowdproto.ControlChildCreate ||
			data.Role != role {
			t.Errorf("%s: request %s %s", role, req.Kind, req.Data)
		}
		wantText(t, role, res, false, `c1 "T" status=idle mode=plan`+"\n"+
			"It checks the plan and sends no report. Call `wait_for_sessions` with it in this turn; "+
			"the answer holds its result.")
	}
}

// Every tool that shows a session says that it reviews, and as what.
func TestReviewRoleShown(t *testing.T) {
	const one = `{"session":"c1","title":"T","repos":["o/a"],"mode":"plan","status":"done","reviewRole":"plan-reviewer"}`
	const line = `c1 "T" status=done mode=plan review=plan-reviewer repos=o/a`
	for _, c := range []struct{ tool, args, data, want string }{
		{"get_status", `{"session":"c1"}`, one, line},
		{"list_sessions", `{}`, "[" + one + "]", line},
		{"list_sessions", `{"scope":"all"}`, "[" + one + "]", line},
		{"wait_for_sessions", `{"sessions":["c1"]}`, "[" + one + "]", line},
		{"create_session", `{"title":"T","prompt":"P","role":"plan-reviewer"}`, one, line + "\n" + childReviewCreated},
	} {
		res, _ := relayed(t, `{"id":"r","data":`+c.data+`}`, c.tool, c.args)
		wantText(t, c.tool+" "+c.args, res, false, c.want)
	}
}

func TestSendMessage(t *testing.T) {
	res, req := relayed(t, `{"id":"r"}`, "send_message", `{"session":"c1","text":"Go on."}`)
	if req.Kind != flowdproto.ControlChildSend || string(req.Data) != `{"session":"c1","text":"Go on."}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "send", res, false, childSent)

	for data, want := range map[string]string{
		`{}`:            "Sent.",
		`{"peer":true}`: "Sent. It answers by itself with a message when its turn ends: do not wait for it, end your turn when nothing else is left to do.",
		`{"peer":true,"waitsForOwner":true}`: "Sent. It answers by itself with a message when its turn ends: do not wait for it, end your turn when nothing else is left to do." +
			" It waits for the owner now, so that can take a while.",
	} {
		res, req = relayed(t, `{"id":"r","data":`+data+`}`, "send_message", `{"session":"c1","text":"Go on."}`)
		if string(req.Data) != `{"session":"c1","text":"Go on."}` {
			t.Errorf("request %s", req.Data)
		}
		wantText(t, data, res, false, want)
	}
	res, _ = relayed(t, `{"id":"r","data":"x"}`, "send_message", `{"session":"c1","text":"Go on."}`)
	wantText(t, "answer of the wrong shape", res, true, childBadReply)
}

func TestGetStatus(t *testing.T) {
	res, req := relayed(t,
		`{"id":"r","data":{"session":"c1","title":"T","repos":[],"mode":"default","status":"done","lastText":"Done.\nAll green."}}`,
		"get_status", `{"session":"c1"}`)
	if req.Kind != flowdproto.ControlChildStatus || string(req.Data) != `{"session":"c1"}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "status", res, false, `c1 "T" status=done mode=default`+"\n  Done.\n  All green.")
}

func TestListSessions(t *testing.T) {
	res, req := relayed(t, `{"id":"r","data":[]}`, "list_sessions", `{}`)
	if req.Kind != flowdproto.ControlChildList || string(req.Data) != `{}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "empty list", res, false, childNone)

	res, _ = relayed(t, `{"id":"r","data":[{"session":"c1","title":"A","repos":["o/a"],"mode":"plan","status":"working",`+
		`"lastText":"not shown"},{"session":"c2","title":"B","mode":"default","status":"done"}]}`, "list_sessions", `{}`)
	wantText(t, "list", res, false, `c1 "A" status=working mode=plan repos=o/a`+"\n"+`c2 "B" status=done mode=default`)
}

func TestListSessions_args(t *testing.T) {
	for _, c := range []struct{ args, data, none string }{
		{`{"scope":"started"}`, `{"scope":"started"}`, childNone},
		{`{"query":"x"}`, `{"query":"x"}`, childNoMatch},
		{`{"scope":"all"}`, `{"scope":"all"}`, childNoneAll},
		{`{"scope":"all","query":"login"}`, `{"scope":"all","query":"login"}`, childNoMatch},
	} {
		res, req := relayed(t, `{"id":"r","data":[]}`, "list_sessions", c.args)
		if req.Kind != flowdproto.ControlChildList || string(req.Data) != c.data {
			t.Errorf("%s: request %s %s", c.args, req.Kind, req.Data)
		}
		wantText(t, c.args, res, false, c.none)
	}
}

// With scope all each session has its project and a line on its work: the task while a turn is open, else the
// recap, else the task.
func TestListSessions_all(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","data":[`+
		`{"session":"c1","title":"A","repos":["o/a"],"mode":"plan","status":"working","project":"my \"p\"","task":"Fix it","recap":"Old."},`+
		`{"session":"c2","title":"B","mode":"auto","status":"done","project":"p2","task":"Fix it","recap":"Done\nand merged."},`+
		`{"session":"c3","title":"C","mode":"auto","status":"done","project":"p2","task":"Look"},`+
		`{"session":"c4","title":"D","mode":"auto","status":"idle","project":"p2"}]}`, "list_sessions", `{"scope":"all"}`)
	wantText(t, "list all", res, false, `c1 "A" status=working mode=plan repos=o/a project="my \"p\""`+"\n  Fix it\n"+
		`c2 "B" status=done mode=auto project="p2"`+"\n  Done and merged.\n"+
		`c3 "C" status=done mode=auto project="p2"`+"\n  Look\n"+
		`c4 "D" status=idle mode=auto project="p2"`)
}

func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{"a\r\nb": "a b", "a\rb": "a b", "a\n\n  b\n": "a b", "": ""} {
		if got := oneLine(in); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// An open turn shows its task first, waiting for the owner too.
func TestListSessions_about(t *testing.T) {
	for _, c := range []struct {
		status event.SessionStatus
		want   string
	}{
		{event.SessionStatusWorking, "Task"}, {event.SessionStatusQueued, "Task"}, {event.SessionStatusApproval, "Task"},
		{event.SessionStatusQuestion, "Task"}, {event.SessionStatusPlan, "Task"}, {event.SessionStatusIdle, "Recap"},
		{event.SessionStatusDone, "Recap"}, {event.SessionStatusFailed, "Recap"},
	} {
		// The default scope: no project.
		res, _ := relayed(t, `{"id":"r","data":[{"session":"c1","title":"A","mode":"auto","status":"`+string(c.status)+
			`","task":"Task","recap":"Recap","lastText":"not shown"}]}`, "list_sessions", `{}`)
		wantText(t, string(c.status), res, false, `c1 "A" status=`+string(c.status)+" mode=auto\n  "+c.want)
	}
}

// A list of scope all as long as Flow answers at most says that there may be more.
func TestListSessions_cut(t *testing.T) {
	const line = `c "A" status=idle mode=auto`
	const hint = "\n30 shown, the most recently active; more may exist: narrow with `query`."
	for _, c := range []struct {
		n          int
		args, hint string
	}{{30, `{"scope":"all"}`, hint}, {29, `{"scope":"all"}`, ""}, {30, `{}`, ""}} {
		infos := strings.TrimSuffix(strings.Repeat(`{"session":"c","title":"A","mode":"auto","status":"idle"},`, c.n), ",")
		res, _ := relayed(t, `{"id":"r","data":[`+infos+`]}`, "list_sessions", c.args)
		wantText(t, c.args, res, false, strings.TrimSuffix(strings.Repeat(line+"\n", c.n), "\n")+c.hint)
	}
}

func TestGetStatus_peer(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","data":{"session":"c1","title":"T","mode":"auto","status":"done","project":"p2",`+
		`"task":"Fix it","recap":"Fixed\nit.","lastText":"Done.\nAll green."}}`, "get_status", `{"session":"c1"}`)
	wantText(t, "status", res, false, `c1 "T" status=done mode=auto project="p2"`+
		"\n  task: Fix it\n  recap: Fixed it.\n  Done.\n  All green.")
}

func TestWaitForSessions(t *testing.T) {
	const working = `{"id":"r","data":[{"session":"c1","title":"A","mode":"plan","status":"done","lastText":"ok"},` +
		`{"session":"c2","title":"B","mode":"plan","status":"working"}]}`
	res, req := relayed(t, working, "wait_for_sessions", `{"sessions":["c1","c2"],"any":true,"timeout_seconds":30}`)
	if req.Kind != flowdproto.ControlChildWait ||
		string(req.Data) != `{"sessions":["c1","c2"],"any":true,"timeoutSeconds":30}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "wait", res, false, `c1 "A" status=done mode=plan`+"\n  ok\n"+`c2 "B" status=working mode=plan`+"\n"+childStillWorking)

	// A review session still working gets a line of its own.
	const other, review = `{"session":"c1","title":"A","mode":"plan","status":"working"}`,
		`{"session":"c2","title":"B","mode":"plan","status":"working","reviewRole":"plan-reviewer"}`
	const otherLine, reviewLine = `c1 "A" status=working mode=plan`, `c2 "B" status=working mode=plan review=plan-reviewer`
	const noReport = "A review session reports only in this answer. Waited less than 600 s: wait again. Still " +
		"working after a 600 s wait: it hangs, `end_session`, one retry, then ask the owner."
	for data, want := range map[string]string{
		review:               reviewLine + "\n" + noReport,
		other + "," + review: otherLine + "\n" + reviewLine + "\n" + childStillWorking + "\n" + noReport,
		`{"session":"c1","title":"A","mode":"plan","status":"done","reviewRole":"plan-reviewer"},` + other: `c1 "A" status=done mode=plan review=plan-reviewer` +
			"\n" + otherLine + "\n" + childStillWorking,
	} {
		res, _ = relayed(t, `{"id":"r","data":[`+data+`]}`, "wait_for_sessions", `{"sessions":["c1","c2"]}`)
		wantText(t, data, res, false, want)
	}

	// Done, failed and waiting for the owner end a wait: no "still working" line.
	res, _ = relayed(t, `{"id":"r","data":[{"session":"c1","title":"A","mode":"plan","status":"failed"},`+
		`{"session":"c2","title":"B","mode":"plan","status":"question"}]}`, "wait_for_sessions", `{"sessions":["c1","c2"]}`)
	wantText(t, "settled", res, false, `c1 "A" status=failed mode=plan`+"\n"+`c2 "B" status=question mode=plan`)

	// Nor does an ended session still work, whatever its status.
	res, _ = relayed(t, `{"id":"r","data":[{"session":"c1","title":"A","mode":"plan","status":"working","ended":true},`+
		`{"session":"c2","title":"B","mode":"plan","status":"idle","reviewRole":"plan-reviewer","ended":true}]}`,
		"wait_for_sessions", `{"sessions":["c1","c2"]}`)
	wantText(t, "ended", res, false, `c1 "A" status=working ended mode=plan`+"\n"+
		`c2 "B" status=idle ended mode=plan review=plan-reviewer`)

	for _, c := range []struct {
		args string
		want int
	}{
		{`{"sessions":["c1"]}`, waitDefault},
		{`{"sessions":["c1"],"timeout_seconds":0}`, 120},
		{`{"sessions":["c1"],"timeout_seconds":-5}`, 120},
		{`{"sessions":["c1"],"timeout_seconds":9999}`, 600},
		{`{"sessions":["c1"],"timeout_seconds":600}`, waitMax},
	} {
		_, req := relayed(t, `{"id":"r","data":[]}`, "wait_for_sessions", c.args)
		var data flowdproto.ChildWait
		if err := json.Unmarshal(req.Data, &data); err != nil || data.TimeoutSeconds != c.want || data.Any {
			t.Errorf("%s: data %s, want timeout %d", c.args, req.Data, c.want)
		}
	}
}

func TestEndSession(t *testing.T) {
	res, req := relayed(t,
		`{"id":"r","data":{"session":"c1","title":"T","mode":"plan","status":"idle","ended":true,"lastText":"Done.\nBye."}}`,
		"end_session", `{"session":"c1"}`)
	if req.Kind != flowdproto.ControlChildEnd || string(req.Data) != `{"session":"c1"}` {
		t.Errorf("request %s %s", req.Kind, req.Data)
	}
	wantText(t, "end", res, false, "Ended.\n"+`c1 "T" status=idle ended mode=plan`+"\n  Done.\n  Bye.")

	res, _ = relayed(t, `{"id":"r","error":"forbidden","data":"not a session you started"}`, "end_session",
		`{"session":"c9"}`)
	wantText(t, "refused", res, true, "forbidden: not a session you started")

	res, _ = relayed(t, `{"id":"r","data":"x"}`, "end_session", `{"session":"c1"}`)
	wantText(t, "answer of the wrong shape", res, true, childBadReply)

	tl := childServer("").endSessionTool()
	if len(tl.annotations) != 1 || tl.annotations["destructiveHint"] != true {
		t.Errorf("annotations %v", tl.annotations)
	}
}

func TestChildRefused(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","error":"forbidden"}`, "send_message", `{"session":"c9","text":"x"}`)
	wantText(t, "refused", res, true, "forbidden")

	res, _ = relayed(t, `{"id":"r","error":"forbidden","data":"not a session you started"}`, "get_status",
		`{"session":"c9"}`)
	wantText(t, "refused with detail", res, true, "forbidden: not a session you started")

	res, _ = relayed(t, `{"id":"r","error":"invalid","data":{"field":"repos"}}`, "create_session",
		`{"title":"T","prompt":"P"}`)
	wantText(t, "refused with object data", res, true, "invalid")

	res, _ = relayed(t, `not json`, "list_sessions", `{}`)
	wantText(t, "unreadable answer", res, true, childUnreachable)

	res, _ = relayed(t, `{"id":"r","data":"x"}`, "get_status", `{"session":"c1"}`)
	wantText(t, "answer of the wrong shape", res, true, childBadReply)
}

func TestChildUnreachable(t *testing.T) {
	dir, err := os.MkdirTemp("", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	res := callWith(t, childServer(filepath.Join(dir, "none.sock")), toolCall("list_sessions", `{}`))
	wantText(t, "no socket", res, true, childUnreachable)
}

func TestChildNoToken(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":[]}`)
	for _, c := range []struct{ session, token string }{{"s1", ""}, {"", "tok"}} {
		s := newServer("/nonexistent", c.session, "", c.token, false, false, false)
		s.socket = f.path
		res := callWith(t, s, toolCall("list_sessions", `{}`))
		wantText(t, "session "+c.session+" token "+c.token, res, true, childNoSession)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests to flowd", n)
	}
}

func TestChildBadArgs(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":[]}`)
	s := childServer(f.path)
	for _, c := range []struct{ tool, args, want string }{
		{"create_session", `{}`, childCreateArgs},
		{"create_session", `{"title":"T"}`, childCreateArgs},
		{"create_session", `{"title":"","prompt":"P"}`, childCreateArgs},
		{"create_session", `{"title":"T","prompt":"P","repos":"o/a"}`, childCreateArgs},
		{"create_session", `{"title":1,"prompt":"P"}`, childCreateArgs},
		{"create_session", `{"title":"T","prompt":"P","role":1}`, childCreateArgs},
		{"send_message", `{"session":"c1"}`, childSendArgs},
		{"send_message", `{"session":"c1","text":5}`, childSendArgs},
		{"get_status", `{}`, childStatusArgs},
		{"get_status", `{"session":["c1"]}`, childStatusArgs},
		{"end_session", `{}`, childStatusArgs},
		{"end_session", `{"session":""}`, childStatusArgs},
		{"end_session", `{"session":["c1"]}`, childStatusArgs},
		{"list_sessions", `{"scope":"mine"}`, childListArgs},
		{"list_sessions", `{"scope":""}`, childListArgs},
		{"list_sessions", `{"scope":1}`, childListArgs},
		{"list_sessions", `{"query":["x"]}`, childListArgs},
		{"wait_for_sessions", `{}`, childWaitArgs},
		{"wait_for_sessions", `{"sessions":[]}`, childWaitArgs},
		{"wait_for_sessions", `{"sessions":[""]}`, childWaitArgs},
		{"wait_for_sessions", `{"sessions":["c1"],"timeout_seconds":1.5}`, childWaitArgs},
		{"wait_for_sessions", `{"sessions":["c1"],"any":"yes"}`, childWaitArgs},
	} {
		res := callWith(t, s, toolCall(c.tool, c.args))
		wantText(t, c.tool+" "+c.args, res, true, c.want)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests to flowd", n)
	}
}

// holdingFlowd is a flowd.sock that never answers: it reads the request line, then signals on closed once the caller
// closed the connection.
func holdingFlowd(t *testing.T) (path string, got, closed <-chan struct{}) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path = filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	gotc, closedc := make(chan struct{}), make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		r := bufio.NewReader(conn)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		close(gotc)
		_, _ = r.ReadByte() // returns once the caller closed
		close(closedc)
	}()
	return path, gotc, closedc
}

func waitFor(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	waittest.Done(t, what, ch)
}

// A cancelled call closes its connection to flowd at once and writes no result.
func TestChildCallCancelled(t *testing.T) {
	path, got, closed := holdingFlowd(t)
	p := servePiped(childServer(path))
	p.send(t, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_session",`+
		`"arguments":{"title":"T","prompt":"P"}}}`)
	waitFor(t, "flowd never got the request", got)
	p.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	waitFor(t, "the connection to flowd stayed open", closed)
	p.send(t, `{"jsonrpc":"2.0","id":8,"method":"ping"}`)
	if r := p.next(t); string(r.ID) != "8" {
		t.Errorf("reply %+v, want only the ping's", r)
	}
	p.end(t)
}

// The end of the input ends a blocked wait: its connection to flowd closes, serve returns, no result is written.
func TestChildWaitInputEnds(t *testing.T) {
	path, got, closed := holdingFlowd(t)
	p := servePiped(childServer(path))
	p.send(t, toolCall("wait_for_sessions", `{"sessions":["c1"],"timeout_seconds":600}`))
	waitFor(t, "flowd never got the request", got)
	p.end(t)
	waitFor(t, "the connection to flowd stayed open", closed)
}
