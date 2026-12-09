package supervisor

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

// pluginHarness runs the embedded OpenCode plugin (argv[2]) under node with a fake plugin context: the socket
// (argv[3]) as its option, argv[4] as its location. Each stdin line calls a hook (before, after) with its event, runs
// execute.before of an Admission of its own (direct: socket and deadline from the line) or feeds an event to the
// plugin's subscription; a hook's return is reported on stdout by tag.
const pluginHarness = `import { createInterface } from "node:readline";
const mod = await import(process.argv[2]);
const out = (o) => process.stdout.write(JSON.stringify(o) + "\n");
const hooks = {};
const queue = [];
let wake = null;
const events = {
  [Symbol.asyncIterator]() {
    return {
      async next() {
        while (queue.length === 0) await new Promise((r) => (wake = r));
        return { value: queue.shift(), done: false };
      },
    };
  },
};
mod.default.setup({
  options: { socket: process.argv[3] },
  location: { directory: process.argv[4] },
  tool: { hook: (name, fn) => { hooks[name] = fn; return Promise.resolve({ dispose() {} }); } },
  event: { subscribe: ({ types }) => { out({ subscribed: types }); return events; } },
});
for await (const line of createInterface({ input: process.stdin })) {
  const c = JSON.parse(line);
  if (c.op === "event") {
    queue.push(c.event);
    wake?.();
    continue;
  }
  const fn = c.op === "direct"
    ? (e) => new mod.Admission({ socket: c.socket || process.argv[3], deadlineMs: c.deadlineMs }).before(e)
    : hooks[c.op === "before" ? "execute.before" : "execute.after"];
  Promise.resolve(fn(c.event)).then(
    () => out({ tag: c.tag, returned: true }),
    (err) => out({ tag: c.tag, threw: String(err) }),
  );
}
`

// admitConn is one admit the fake flowd took: its request, and how the caller ended the connection ("done": the done
// line came; "closed": it went without one).
type admitConn struct {
	req  flowdproto.AdmitRequest
	conn net.Conn
	end  chan string
}

func (c *admitConn) answer(t *testing.T, a any) {
	t.Helper()
	b, _ := json.Marshal(a)
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

type pluginRig struct {
	t      *testing.T
	in     io.WriteCloser
	lines  chan map[string]any
	seen   map[string]map[string]any
	admits chan *admitConn
	repo   string
}

// newPluginRig starts a fake flowd and the plugin under node, its location a directory inside the repository
// "myrepo".
func newPluginRig(t *testing.T) *pluginRig {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node:", err)
	}
	dir, err := os.MkdirTemp("", "oa") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	repo := filepath.Join(dir, "myrepo")
	for _, d := range []string{filepath.Join(repo, ".git"), filepath.Join(repo, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plugin := filepath.Join(dir, "server.mjs")
	harness := filepath.Join(dir, "harness.mjs")
	if err := os.WriteFile(plugin, []byte(openCodePlugin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(harness, []byte(pluginHarness), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	r := &pluginRig{t: t, lines: make(chan map[string]any, 64), seen: map[string]map[string]any{},
		admits: make(chan *admitConn, 16), repo: repo}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go r.serve(conn)
		}
	}()
	cmd := exec.Command(node, harness, plugin, sock, repo) //nolint:gosec // the test's own files
	cmd.Stderr = os.Stderr
	if r.in, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				r.lines <- m
			}
		}
		close(r.lines)
	}()
	if m := waittest.Recv(t, "the plugin's subscription", r.lines); m["subscribed"] == nil {
		t.Fatalf("first line %v, want the subscription", m)
	}
	return r
}

// serve reads one admit request, hands it to the test and reports how the caller ends the connection.
func (r *pluginRig) serve(conn net.Conn) {
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		return
	}
	c := &admitConn{conn: conn, end: make(chan string, 1)}
	_ = json.Unmarshal(line, &c.req)
	r.admits <- c
	go func() {
		defer func() { _ = conn.Close() }()
		line, err := br.ReadBytes('\n')
		var d flowdproto.AdmitDone
		if err == nil && json.Unmarshal(line, &d) == nil && d.Done {
			c.end <- "done"
			return
		}
		c.end <- "closed" // EOF, a reset or a line that is no done
	}()
}

func (r *pluginRig) send(op, tag string, ev any) {
	r.t.Helper()
	r.sendLine(map[string]any{"op": op, "tag": tag, "event": ev})
}

func (r *pluginRig) sendLine(line map[string]any) {
	r.t.Helper()
	b, _ := json.Marshal(line)
	if _, err := r.in.Write(append(b, '\n')); err != nil {
		r.t.Fatal(err)
	}
}

// returned waits for the hook call tagged tag to return.
func (r *pluginRig) returned(tag string) {
	r.t.Helper()
	for r.seen[tag] == nil {
		m, ok := <-r.lines
		if !ok {
			r.t.Fatalf("the plugin ended before %s returned", tag)
		}
		if s, _ := m["tag"].(string); s != "" {
			r.seen[s] = m
		}
	}
	if r.seen[tag]["returned"] != true {
		r.t.Fatalf("%s: %v", tag, r.seen[tag])
	}
}

// returnedWithin is returned under the hang guard.
func (r *pluginRig) returnedWithin(tag string) {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.returned(tag)
	}()
	waittest.Done(r.t, tag+" returning", done)
}

func shellCall(id, session, command string, input map[string]any) map[string]any {
	in := map[string]any{"command": command}
	for k, v := range input {
		in[k] = v
	}
	return map[string]any{"tool": "shell", "id": id, "sessionID": session, "messageID": "msg_1", "agent": "build",
		"input": in}
}

func finished(id, session string, status string, metadata map[string]any) map[string]any {
	ev := shellCall(id, session, "x", nil)
	ev["status"] = status
	if status == "completed" {
		ev["result"] = map[string]any{"metadata": metadata}
	} else {
		ev["error"] = map[string]any{"message": "failed"}
	}
	return ev
}

// admitted runs execute.before for a shell call until flowd admitted it, and returns the admit.
func (r *pluginRig) admitted(id, session string, heavy bool) *admitConn {
	r.t.Helper()
	r.send("before", "before-"+id, shellCall(id, session, "go test ./...", nil))
	c := waittest.Recv(r.t, "the admit of "+id, r.admits)
	c.answer(r.t, flowdproto.AdmitAnswer{Admitted: true, Heavy: heavy})
	r.returnedWithin("before-" + id)
	return c
}

// The request names the session, the call, the command and the repository of the call's workdir; the hook returns
// once flowd answers, and a call that ran to its end reports done.
func TestOpenCodePlugin_admitsAndReportsDone(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	r.send("before", "b1", shellCall("call_1", "ses_abc", "go test ./...", map[string]any{"workdir": "sub"}))
	c := waittest.Recv(t, "the admit", r.admits)
	want := flowdproto.AdmitRequest{Op: flowdproto.SocketOpAdmit, Session: "ses_abc", Origin: "ses_abc",
		ToolID: "call_1", Command: "go test ./...", Repo: "myrepo"}
	if c.req != want {
		t.Fatalf("request %+v, want %+v", c.req, want)
	}
	c.answer(t, flowdproto.AdmitAnswer{Admitted: true})
	r.returnedWithin("b1")
	r.send("after", "a1", finished("call_1", "ses_abc", "completed", map[string]any{"status": "completed", "exit": 0}))
	if end := waittest.Recv(t, "the ticket's end", c.end); end != "done" {
		t.Fatalf("end %s, want done", end)
	}
}

// A call that failed or was interrupted (execute.after with status error) releases without done.
func TestOpenCodePlugin_errorCloses(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	c := r.admitted("call_1", "ses_abc", true)
	r.send("after", "a1", finished("call_1", "ses_abc", "error", nil))
	if end := waittest.Recv(t, "the ticket's end", c.end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
}

// A call moved to the background, heavy or light, keeps its ticket until its shell exits, then reports done (a light
// one released at launch would end "closed"); a killed shell releases without done.
func TestOpenCodePlugin_background(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	heavy := r.admitted("call_1", "ses_abc", true)
	light := r.admitted("call_2", "ses_abc", false)
	killed := r.admitted("call_3", "ses_abc", true)
	bg := func(shell string) map[string]any {
		return map[string]any{"status": "running", "shellID": shell, "pid": 1}
	}
	r.send("after", "a1", finished("call_1", "ses_abc", "completed", bg("sh_1")))
	r.send("after", "a2", finished("call_2", "ses_abc", "completed", bg("sh_2")))
	r.send("after", "a3", finished("call_3", "ses_abc", "completed", bg("sh_3")))
	r.returnedWithin("a1")
	r.returnedWithin("a2")
	r.returnedWithin("a3")
	// The session's turn ends; background shells run on.
	r.send("event", "", map[string]any{"type": "session.execution.succeeded", "data": map[string]any{"sessionID": "ses_abc"}})
	r.send("event", "", map[string]any{"type": "shell.exited", "data": map[string]any{"id": "sh_1", "exit": 0, "status": "exited"}})
	r.send("event", "", map[string]any{"type": "shell.exited", "data": map[string]any{"id": "sh_3", "status": "killed"}})
	if end := waittest.Recv(t, "the heavy ticket's end", heavy.end); end != "done" {
		t.Fatalf("heavy end %s, want done", end)
	}
	if end := waittest.Recv(t, "the killed ticket's end", killed.end); end != "closed" {
		t.Fatalf("killed end %s, want closed", end)
	}
	r.send("event", "", map[string]any{"type": "shell.exited", "data": map[string]any{"id": "sh_2", "exit": 0, "status": "exited"}})
	if end := waittest.Recv(t, "the light ticket's end", light.end); end != "done" {
		t.Fatalf("light end %s, want done", end)
	}
}

// A shell that exits before its call's execute.after still ends the ticket.
func TestOpenCodePlugin_backgroundExitedFirst(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	c := r.admitted("call_1", "ses_abc", true)
	r.send("event", "", map[string]any{"type": "shell.exited", "data": map[string]any{"id": "sh_1", "exit": 0, "status": "exited"}})
	// The event is taken before the hook: the iterator is fed first, the hook only after the next line.
	r.send("before", "probe", map[string]any{"tool": "read"})
	r.returnedWithin("probe")
	r.send("after", "a1", finished("call_1", "ses_abc", "completed", map[string]any{"status": "running", "shellID": "sh_1"}))
	if end := waittest.Recv(t, "the ticket's end", c.end); end != "done" {
		t.Fatalf("end %s, want done", end)
	}
}

// A waiting admit ends when its call fails (the interrupt OpenCode does not tell the hook of) or its session's
// execution ends; the hook then returns and the connection closes.
func TestOpenCodePlugin_eventsEndWaits(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	r.send("before", "b1", shellCall("call_1", "ses_abc", "go test ./...", nil))
	r.send("before", "b2", shellCall("call_2", "ses_def", "go test ./...", nil))
	first := waittest.Recv(t, "the first admit", r.admits)
	second := waittest.Recv(t, "the second admit", r.admits)
	byCall := map[string]*admitConn{first.req.ToolID: first, second.req.ToolID: second}
	r.send("event", "", map[string]any{"type": "session.tool.failed",
		"data": map[string]any{"sessionID": "ses_abc", "id": "call_1", "error": map[string]any{"type": "aborted"}}})
	if end := waittest.Recv(t, "call_1's wait ending", byCall["call_1"].end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
	r.returnedWithin("b1")
	r.send("event", "", map[string]any{"type": "session.execution.interrupted",
		"data": map[string]any{"sessionID": "ses_def", "reason": "user"}})
	if end := waittest.Recv(t, "call_2's wait ending", byCall["call_2"].end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
	r.returnedWithin("b2")
}

// A session's execution end closes a foreground ticket whose execute.after never came, without done.
func TestOpenCodePlugin_executionEndClosesForeground(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	c := r.admitted("call_1", "ses_abc", true)
	r.send("event", "", map[string]any{"type": "session.execution.failed", "data": map[string]any{"sessionID": "ses_abc"}})
	if end := waittest.Recv(t, "the ticket's end", c.end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
}

// A canceled answer (its interrupt stops the call) and a bad answer (the call goes on) end the hook at once with no
// ticket held; a call of another tool asks nothing.
func TestOpenCodePlugin_neverBlocks(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	r.send("before", "b1", shellCall("call_1", "ses_abc", "go test ./...", nil))
	c := waittest.Recv(t, "the admit", r.admits)
	c.answer(t, flowdproto.AdmitAnswer{Error: flowdproto.CodeCanceled})
	r.returnedWithin("b1")
	if end := waittest.Recv(t, "the refused connection's end", c.end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
	r.send("before", "b2", shellCall("call_2", "ses_abc", "go test ./...", nil))
	c = waittest.Recv(t, "the admit", r.admits)
	_, _ = c.conn.Write([]byte("not json\n"))
	r.returnedWithin("b2")
	// Another tool asks nothing.
	r.send("before", "b3", map[string]any{"tool": "read", "id": "call_3", "sessionID": "ses_abc", "input": map[string]any{}})
	r.returnedWithin("b3")
	select {
	case c := <-r.admits:
		t.Fatalf("a read call asked flowd: %+v", c.req)
	default:
	}
}

// A socket that is not there lets the call go at once; a flowd that never answers, at the hook's own deadline, the
// connection then closed.
func TestOpenCodePlugin_noFlowdAndDeadline(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	r.sendLine(map[string]any{"op": "direct", "tag": "missing", "socket": filepath.Join(r.repo, "missing.sock"),
		"deadlineMs": 60_000, "event": shellCall("call_1", "ses_abc", "go test ./...", nil)})
	r.returnedWithin("missing")
	r.sendLine(map[string]any{"op": "direct", "tag": "silent", "deadlineMs": 50,
		"event": shellCall("call_2", "ses_abc", "go test ./...", nil)})
	c := waittest.Recv(t, "the admit", r.admits)
	if end := waittest.Recv(t, "the wait's end at the deadline", c.end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
	r.returnedWithin("silent")
}

// A subagent's call is asked under the root of its sessions' parents (nested subagents too), its wait still ends with
// its own session's execution; a child whose creation the plugin did not see, or one deleted, asks under its own id.
func TestOpenCodePlugin_subagentAsksAsRoot(t *testing.T) {
	t.Parallel()
	r := newPluginRig(t)
	created := func(id, parent string) {
		r.send("event", "", map[string]any{"type": "session.created",
			"data": map[string]any{"sessionID": id, "parentID": parent}})
	}
	created("ses_Child1", "ses_abc")
	created("ses_Grand2", "ses_Child1")
	// The events are taken before the hook: the iterator is fed first, the hook only after the next line.
	r.send("before", "probe", map[string]any{"tool": "read"})
	r.returnedWithin("probe")
	r.send("before", "b1", shellCall("call_1", "ses_Grand2", "go test ./...", nil))
	c := waittest.Recv(t, "the subagent's admit", r.admits)
	// Counted as the root's, canceled with its own session (origin).
	if c.req.Session != "ses_abc" || c.req.Origin != "ses_Grand2" || c.req.ToolID != "call_1" {
		t.Fatalf("request %+v, want session ses_abc, origin ses_Grand2", c.req)
	}
	r.send("event", "", map[string]any{"type": "session.execution.interrupted",
		"data": map[string]any{"sessionID": "ses_Grand2", "reason": "user"}})
	if end := waittest.Recv(t, "the subagent's wait ending", c.end); end != "closed" {
		t.Fatalf("end %s, want closed", end)
	}
	r.returnedWithin("b1")
	r.send("event", "", map[string]any{"type": "session.deleted", "data": map[string]any{"sessionID": "ses_Child1"}})
	r.send("before", "probe2", map[string]any{"tool": "read"})
	r.returnedWithin("probe2")
	for _, s := range []string{"ses_Child1", "ses_Unseen3"} {
		r.send("before", "b-"+s, shellCall("call-"+s, s, "go test ./...", nil))
		c := waittest.Recv(t, "the admit of "+s, r.admits)
		if c.req.Session != s || c.req.Origin != s {
			t.Errorf("request %+v, want its own session %s", c.req, s)
		}
		c.answer(t, flowdproto.AdmitAnswer{Admitted: true})
		r.returnedWithin("b-" + s)
	}
}
