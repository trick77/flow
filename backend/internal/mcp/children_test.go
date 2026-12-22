package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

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

// fakeFlowd is a flowd.sock that records each control request and answers one per connection: the nth with the nth
// of answers, every later one with the last.
type fakeFlowd struct {
	path    string
	answers []string
	mu      sync.Mutex
	reqs    []flowdproto.SocketControl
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

// startFlowd is a flowd answering every request with the line reply.
func startFlowd(t *testing.T, reply string) *fakeFlowd {
	t.Helper()
	return startFlowdLines(t, reply+"\n")
}

// startFlowdLines listens on a short socket path and serves until the test ends. The answers go out as given, line
// end included: "" closes the connection without one, as a flowd that stops does.
func startFlowdLines(t *testing.T, answers ...string) *fakeFlowd {
	t.Helper()
	f := &fakeFlowd{path: filepath.Join(shortDir(t), "f.sock"), answers: answers}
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
				answer := f.answers[min(len(f.reqs), len(f.answers)-1)]
				f.reqs = append(f.reqs, req)
				f.mu.Unlock()
				_, _ = conn.Write([]byte(answer))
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

var randomWait = regexp.MustCompile(`"wait":"[0-9a-f]{32}"`)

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
			flowdproto.ControlChildWait, `{"sessions":["c1","c2"],"any":true,"timeoutSeconds":600,"wait":"ID"}`,
			`c1 "A" status=done mode=plan` + "\n  ok\n" + `c2 "B" status=working mode=plan` + "\n" + childStillWorking},
		{"wait_for_sessions", `{"sessions":["c1"]}`, `[{"session":"c1","title":"A","mode":"plan","status":"done"}]`,
			flowdproto.ControlChildWait, `{"sessions":["c1"],"timeoutSeconds":600,"wait":"ID"}`,
			`c1 "A" status=done mode=plan`},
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
		// The wait id is random: 32 hex digits, ID in the table.
		if req.Kind != c.kind || randomWait.ReplaceAllString(string(req.Data), `"wait":"ID"`) != c.data {
			t.Errorf("%s: request %s %s", c.tool, req.Kind, req.Data)
		}
		wantText(t, c.tool, res, false, c.want)
	}
}

// A review session that still works gets its own hint: wait again or treat it as hanging, never end_session, which only
// some of the sessions that start reviews are offered.
func TestWait_reviewStillWorking(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","data":[{"session":"c1","title":"Review","mode":"plan","status":"working",`+
		`"reviewRole":"plan-reviewer"}]}`, "wait_for_sessions", `{"sessions":["c1"]}`)
	wantText(t, "review still working", res, false,
		`c1 "Review" status=working mode=plan review=plan-reviewer`+"\n"+childReviewWorking)
	if strings.Contains(res.Content[0].Text, "end_session") {
		t.Errorf("the answer names end_session: %q", res.Content[0].Text)
	}
}

// A connection lost before an answer is asked again: the tool returns the second one's result. flowd had the first
// request in full (it is recorded), so this is the lost answer too: asking twice for the same wait is harmless.
// Both requests of one call carry the same wait id, another call's its own.
func TestWait_asksAgainAfterALostConnection(t *testing.T) {
	calls := map[string]bool{}
	const answer = `{"id":"r","data":[{"session":"c1","title":"A","mode":"plan","status":"done","lastText":"ok"}]}` + "\n"
	for _, c := range []struct{ name, first string }{
		{"closed without an answer", ""},
		{"answer lost on the way", answer[:len(answer)/2]},
	} {
		f := startFlowdLines(t, c.first, answer)
		res := callWith(t, childServer(f.path), toolCall("wait_for_sessions", `{"sessions":["c1"],"any":true}`))
		wantText(t, c.name, res, false, `c1 "A" status=done mode=plan`+"\n  ok")
		reqs := f.requests()
		if len(reqs) != 2 {
			t.Fatalf("%s: %d requests to flowd, want 2", c.name, len(reqs))
		}
		ids := map[string]bool{}
		for i, r := range reqs {
			var w flowdproto.ChildWait
			if err := json.Unmarshal(r.Data, &w); err != nil {
				t.Fatal(err)
			}
			if r.Kind != flowdproto.ControlChildWait || !slices.Equal(w.Sessions, []string{"c1"}) || !w.Any ||
				w.TimeoutSeconds < 1 || w.TimeoutSeconds > 600 || w.Wait == "" {
				t.Errorf("%s: request %d is %s %s", c.name, i+1, r.Kind, r.Data)
			}
			ids[w.Wait], calls[w.Wait] = true, true
		}
		if len(ids) != 1 {
			t.Errorf("%s: wait ids %v, want one for both requests", c.name, ids)
		}
	}
	if len(calls) != 2 {
		t.Errorf("wait ids %v of two calls, want two", calls)
	}
}

// Flow's refusal is an answer: it is not asked again.
func TestWait_refusalNotRepeated(t *testing.T) {
	res, _ := relayed(t, `{"id":"r","error":"forbidden","data":"not a session you started"}`, "wait_for_sessions",
		`{"sessions":["c9"]}`)
	wantText(t, "refused", res, true, "forbidden: not a session you started")
}

// A message whose answer got lost is not sent again: the first may have arrived.
func TestSendMessage_notRepeated(t *testing.T) {
	f := startFlowdLines(t, "", `{"id":"r"}`+"\n")
	res := callWith(t, childServer(f.path), toolCall("send_message", `{"session":"c1","text":"Go on."}`))
	wantText(t, "send_message", res, true, childUnreachable)
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests to flowd, want 1", n)
	}
}

// waitAttempt is one scripted attempt of waitRetry: it takes took, then fails (connected or not) or, with ok, answers.
type waitAttempt struct {
	took      time.Duration
	connected bool
	ok        bool
}

var errAttempt = errors.New("attempt failed")

// runWaitRetry runs waitRetry against the script, its last entry repeated, in the bubble's fake time. It returns the
// remaining time each attempt got, how long the whole took, and waitRetry's results.
func runWaitRetry(ctx context.Context, budget time.Duration, script ...waitAttempt) (remaining []time.Duration,
	took time.Duration, reply flowdproto.ControlReply, err error) {
	start := time.Now()
	reply, err = waitRetry(ctx, budget, func(ctx context.Context, left time.Duration) (flowdproto.ControlReply, bool,
		error) {
		a := script[min(len(remaining), len(script)-1)]
		remaining = append(remaining, left)
		select {
		case <-time.After(a.took):
		case <-ctx.Done():
			return flowdproto.ControlReply{}, a.connected, ctx.Err()
		}
		if a.ok {
			return flowdproto.ControlReply{ID: "r"}, true, nil
		}
		return flowdproto.ControlReply{}, a.connected, errAttempt
	})
	return remaining, time.Since(start), reply, err
}

func TestWaitRetry(t *testing.T) {
	const s = time.Second
	drop, refused := waitAttempt{connected: true}, waitAttempt{}
	for _, c := range []struct {
		name     string
		budget   time.Duration
		script   []waitAttempt
		took     time.Duration
		attempts int
		ok       bool
	}{
		{"answers at once", 600 * s, []waitAttempt{{took: 5 * s, ok: true}}, 5 * s, 1, true},
		{"a drop, then not reachable, then an answer", 600 * s,
			[]waitAttempt{{took: 30 * s, connected: true}, refused, refused, {took: 7 * s, ok: true}}, 40 * s, 4, true},
		{"never reachable", 600 * s, []waitAttempt{refused}, 120 * s, 121, false},
		{"dropped at once every time", 600 * s, []waitAttempt{drop}, 120 * s, 121, false},
		// Unreachable from second 50 on: the 50 s before do not count.
		{"unreachable after a long connection", 600 * s, []waitAttempt{{took: 50 * s, connected: true}, refused},
			170 * s, 121, false},
		// Failing from 0 to 100 s, then connected for 10 s: the window starts again at 110 s.
		{"a connection of 10 s restarts the window", 600 * s, slices.Concat(slices.Repeat([]waitAttempt{refused}, 100),
			[]waitAttempt{{took: 10 * s, connected: true}, refused}), 230 * s, 221, false},
		// The same with 9 s: the window goes on from 0 s, so it ends at 120 s.
		{"a shorter one does not", 600 * s, slices.Concat(slices.Repeat([]waitAttempt{refused}, 100),
			[]waitAttempt{{took: 9 * s, connected: true}, refused}), 120 * s, 112, false},
		// A dial that hangs for 10 s reached nothing: it does not count as a connection.
		{"a slow failure to connect does not", 600 * s, []waitAttempt{{took: 10 * s}}, 120 * s, 11, false},
		{"budget used up while unreachable", 60 * s, []waitAttempt{refused}, 59 * s, 60, false},
		{"budget used up by one connection", 600 * s, []waitAttempt{{took: 660 * s, connected: true}}, 660 * s, 1,
			false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				remaining, took, reply, err := runWaitRetry(t.Context(), c.budget, c.script...)
				if c.ok != (err == nil) || c.ok != (reply.ID == "r") || !c.ok && !errors.Is(err, errAttempt) {
					t.Errorf("reply %+v, error %v, want ok %v", reply, err, c.ok)
				}
				if len(remaining) != c.attempts || took != c.took {
					t.Errorf("%d attempts in %v, want %d in %v", len(remaining), took, c.attempts, c.took)
				}
				if remaining[0] != c.budget {
					t.Errorf("first attempt got %v, want the whole budget %v", remaining[0], c.budget)
				}
				for i, r := range remaining[1:] {
					if r <= 0 || r >= remaining[i] {
						t.Errorf("attempt %d got %v after %v: what is left must shrink and stay above 0", i+2, r,
							remaining[i])
					}
				}
			})
		})
	}
}

// What is left is the budget less the time gone, pauses included.
func TestWaitRetry_remaining(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const s = time.Second
		remaining, _, _, err := runWaitRetry(t.Context(), 600*s, waitAttempt{took: 30 * s, connected: true},
			waitAttempt{}, waitAttempt{ok: true})
		if want := []time.Duration{600 * s, 569 * s, 568 * s}; err != nil || !slices.Equal(remaining, want) {
			t.Errorf("remaining %v (error %v), want %v", remaining, err, want)
		}
	})
}

// A refusal is a reply like any other: returned as is, after one attempt.
func TestWaitRetry_refusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		reply, err := waitRetry(t.Context(), waitMax, func(context.Context, time.Duration) (flowdproto.ControlReply, bool,
			error) {
			n++
			return flowdproto.ControlReply{Error: "forbidden"}, true, nil
		})
		if err != nil || reply.Error != "forbidden" || n != 1 {
			t.Errorf("reply %+v, error %v after %d attempts", reply, err, n)
		}
	})
}

// The end of the call's ctx ends the wait at that moment, within an attempt and within the pause between two.
func TestWaitRetry_cancelled(t *testing.T) {
	for _, c := range []struct {
		name     string
		after    time.Duration
		script   waitAttempt
		attempts int
	}{
		{"during an attempt", 40 * time.Second, waitAttempt{took: 600 * time.Second, connected: true}, 1},
		{"during the pause", 2500 * time.Millisecond, waitAttempt{}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), c.after)
				defer cancel()
				remaining, took, _, err := runWaitRetry(ctx, waitMax, c.script)
				if !errors.Is(err, context.DeadlineExceeded) || took != c.after || len(remaining) != c.attempts {
					t.Errorf("error %v after %v and %d attempts, want the ctx's after %v and %d", err, took,
						len(remaining), c.after, c.attempts)
				}
			})
		})
	}
}

// create_session offers no provider and no model, and one passed anyway is not relayed.
func TestCreateSession_noProviderOrModel(t *testing.T) {
	props := childServer("").createSessionTool().inputSchema["properties"].(map[string]any)
	for _, name := range []string{"provider", "model"} {
		if _, ok := props[name]; ok {
			t.Errorf("create_session offers %q", name)
		}
	}
	_, req := relayed(t, `{"id":"r","data":{"session":"c1","title":"T","mode":"plan","status":"idle"}}`,
		"create_session", `{"title":"T","prompt":"P","provider":"claude","model":"x"}`)
	if want := `{"title":"T","prompt":"P","repos":null}`; string(req.Data) != want {
		t.Errorf("request %s, want %s", req.Data, want)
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
// waits for its review session, and has none of end_session, deploy and deploy_status.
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
