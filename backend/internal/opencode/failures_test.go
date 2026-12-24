package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/logtest"
)

const refusedConn = "connection refused"

// downServe is an opencode serve that answers no call but those answer names ("GET /inbox": method and the path's
// end), each with its answers in order, the last one again and again; every other call finds no connection. It keeps
// what was called.
type downServe struct {
	mu     sync.Mutex
	answer map[string][]string
	calls  []string
}

func (d *downServe) RoundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	d.calls = append(d.calls, call)
	for key, bodies := range d.answer {
		method, end, _ := strings.Cut(key, " ")
		if r.Method != method || !strings.HasSuffix(r.URL.Path, end) {
			continue
		}
		body := bodies[0]
		if len(bodies) > 1 {
			d.answer[key] = bodies[1:]
		}
		status := http.StatusOK
		switch body {
		case "":
			return nil, errors.New(refusedConn)
		case "404":
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)),
			Request: r}, nil
	}
	return nil, errors.New(refusedConn)
}

// called counts the calls whose method and path end as key says.
func (d *downServe) called(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	method, end, _ := strings.Cut(key, " ")
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, method+" ") && strings.HasSuffix(c, end) {
			n++
		}
	}
	return n
}

// downRun is a run as Adapter.Run builds it, its loop not started, in the middle of a life: connected, its session
// ensured. Its serve is down but for answer.
type downRun struct {
	*run
	serve *downServe
	out   chan event.EventDraft
	lines *logtest.Log
}

func newDownRun(t *testing.T, answer map[string][]string) *downRun {
	t.Helper()
	log, lines := logtest.New()
	serve := &downServe{answer: answer}
	client := NewClient("http://serve.invalid", "pw")
	client.http.Transport = serve
	a := New(Config{Client: client, Session: "s1", Log: log})
	out := make(chan event.EventDraft, 64)
	r := &run{a: a, ctx: t.Context(), out: out, sid: sessionID("s1"), mode: event.PermissionModeAuto,
		connected: true, ensured: true, started: true, legacyDone: true}
	r.mcp = newMCPServers(r.ctx, log, client, r.sid, mcpConfig{}, nil, r.emit)
	r.mcp.planHint, r.mcp.mcpHint = hintRemoved, hintRemoved
	r.shells = newUserShells(r.ctx, log, client, r.sid, shellBounds{}, r.emit)
	r.requests = &requests{r: client, sid: r.sid, log: log,
		modes: func() (event.PermissionMode, event.PermissionMode) { return r.mode, r.cap },
		tool:  func(string) (string, json.RawMessage, bool) { return "", nil, false }, leavePlan: r.leavePlan}
	return &downRun{run: r, serve: serve, out: out, lines: lines}
}

// said are the drafts sent so far: a notice by its code, a turn's end by its outcome, else the kind.
func (r *downRun) said(t *testing.T) []string {
	t.Helper()
	var out []string
	for len(r.out) > 0 {
		d := <-r.out
		b, err := json.Marshal(d.Data)
		if err != nil {
			t.Fatal(err)
		}
		var p struct{ Code, Outcome string }
		_ = json.Unmarshal(b, &p)
		switch d.Kind {
		case event.KindNotice:
			out = append(out, p.Code)
		case event.KindTurnEnded:
			out = append(out, "ended "+p.Outcome)
		default:
			out = append(out, string(d.Kind))
		}
	}
	return out
}

// A command that cannot be read is told and does nothing, except that a message always ends in a turn's end and a stop
// always stops.
func TestCommand_unreadable(t *testing.T) {
	t.Parallel()
	for kind, tc := range map[event.CommandKind]struct {
		level slog.Level
		msg   string
		said  []string
	}{
		event.CmdMessageSend:     {slog.LevelError, "opencode message.send unreadable", []string{"ended error"}},
		event.CmdMessageRemove:   {slog.LevelWarn, "opencode message.remove unreadable", nil},
		event.CmdPermissionReply: {slog.LevelError, "opencode permission.reply unreadable", nil},
		event.CmdQuestionReply:   {slog.LevelError, "opencode question.reply unreadable", nil},
		event.CmdPlanReply:       {slog.LevelError, "opencode plan.reply unreadable", nil},
		event.CmdSettingsSet:     {slog.LevelError, "opencode settings.set unreadable", nil},
		event.CmdShellRun:        {slog.LevelWarn, "opencode shell.run unreadable", nil},
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			r := newDownRun(t, nil)
			r.command(event.Command{ID: "c1", Kind: kind, Data: json.RawMessage(`{"`)})
			r.lines.Want(t, tc.level, tc.msg, "err", "unexpected end of JSON input")
			if said := r.said(t); !slices.Equal(said, tc.said) || len(r.serve.calls) != 0 {
				t.Errorf("said %v, want %v; called %v", said, tc.said, r.serve.calls)
			}
		})
	}
	t.Run("turn.interrupt", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, map[string][]string{"POST /interrupt": {`{"interrupted":true}`}})
		r.turn = &turn{message: "m1", prompt: "msg_1", live: true}
		r.command(event.Command{ID: "c1", Kind: event.CmdTurnInterrupt, Data: json.RawMessage(`{"`)})
		r.lines.Want(t, slog.LevelWarn, "opencode turn.interrupt unreadable, taken as a plain stop")
		if r.serve.called("POST /interrupt") != 1 || !r.turn.interrupted {
			t.Errorf("not stopped: called %v", r.serve.calls)
		}
		r.stopGrace()
	})
}

const (
	child     = "ses_child"
	jobsPath  = "GET /experimental/job"
	oneShell  = `{"data":[{"kind":"shell","id":"job1","status":"running","shellID":"sh1"}]}`
	oneChild  = `{"data":[{"kind":"subagent","id":"` + child + `","status":"running"}]}`
	noEntries = `{"data":[]}`
)

// withChild has a subagent run, its frames mapped.
func (r *downRun) withChild() {
	r.children = map[string]bool{child: true}
	r.running = map[string]bool{child: true}
	r.subs = map[string]*subagent{child: {call: "call1", tr: &turn{}}}
}

// A stop serve did not take is told to the owner, and what still runs is not remembered as stopped: its result would
// be muted.
func TestStop_failures(t *testing.T) {
	t.Parallel()
	failed := []string{"interrupt_failed"}
	const notListed, notCancelled = "opencode background jobs not listed", "opencode background job not cancelled"
	for _, tc := range []struct {
		name   string
		answer map[string][]string
		child  bool
		stop   func(r *downRun)
		msg    string
		kv     []string
	}{
		{"all, jobs not listed", nil, false, func(r *downRun) { r.stopJobs() }, notListed, nil},
		{"all, job not cancelled", map[string][]string{jobsPath: {oneShell}}, false,
			func(r *downRun) { r.stopJobs() }, notCancelled, []string{"job", "job1", "kind", "shell"}},
		{"all, subagent not stopped", map[string][]string{jobsPath: {noEntries}}, true,
			func(r *downRun) { r.stopJobs() }, "opencode subagent not stopped", []string{"session", child}},
		{"one, subagent not stopped", nil, true, func(r *downRun) { r.stopJob(child) },
			"opencode subagent not stopped", []string{"session", child}},
		{"one, jobs not listed", nil, false, func(r *downRun) { r.stopJob("job1") }, notListed, nil},
		{"one, shell not cancelled", map[string][]string{jobsPath: {oneShell}}, false,
			func(r *downRun) { r.stopJob("sh1") }, notCancelled, []string{"job", "job1", "kind", "shell"}},
		{"one, unmapped subagent not cancelled", map[string][]string{jobsPath: {oneChild}}, false,
			func(r *downRun) { r.stopJob(child) }, notCancelled, []string{"job", child, "kind", "subagent"}},
		{"children for plan", nil, true, func(r *downRun) { r.modeToChildren(event.PermissionModePlan) },
			"opencode subagent not stopped for plan", []string{"session", child}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDownRun(t, tc.answer)
			if tc.child {
				r.withChild()
			}
			tc.stop(r)
			r.lines.Want(t, slog.LevelWarn, tc.msg, append(tc.kv, "err", refusedConn)...)
			if said := r.said(t); !slices.Equal(said, failed) {
				t.Errorf("said %v, want %v", said, failed)
			}
			if len(r.stoppedChildren) != 0 || len(r.cancelledJobs) != 0 {
				t.Errorf("remembered as stopped: %v, %v", r.stoppedChildren, r.cancelledJobs)
			}
		})
	}
}

// The stops the adapter makes for its own sake tell the owner nothing; the next post stops the session first.
func TestStop_ownFailures(t *testing.T) {
	t.Parallel()
	t.Run("muted run", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.muteRun(r.ctx)
		r.lines.Want(t, slog.LevelWarn, "opencode run of a cancelled job not stopped", "err", refusedConn)
		if !r.dirty || len(r.said(t)) != 0 {
			t.Errorf("dirty %v", r.dirty)
		}
	})
	t.Run("run of a message reported not started", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.turn = &turn{provider: true, live: true}
		r.selfStop(r.ctx)
		r.lines.Want(t, slog.LevelWarn, "opencode run of a message reported not started not stopped", "err", refusedConn)
		if !r.dirty || r.turn == nil || r.turn.interrupted || len(r.said(t)) != 0 {
			t.Errorf("dirty %v, turn %+v", r.dirty, r.turn)
		}
	})
	t.Run("crossed message stays queued", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.turn = &turn{provider: true, live: true, crossed: crossing{prompt: "msg_1", message: "m1"}}
		if r.takeBack(r.ctx) || !r.turn.hasCrossed() {
			t.Error("the run counts as the message's")
		}
		r.lines.Want(t, slog.LevelWarn, "opencode prompt not cancelled", "message", "m1", "err", refusedConn)
		if said := r.said(t); !slices.Equal(said, []string{"interrupt_failed"}) {
			t.Errorf("said %v", said)
		}
	})
	t.Run("session gone", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, map[string][]string{"POST /interrupt": {"404"}})
		r.turn = &turn{message: "m1", prompt: "msg_1", live: true}
		if r.stopOpenTurn(r.ctx) || r.turn != nil {
			t.Errorf("the turn is still open: %+v", r.turn)
		}
		r.lines.Want(t, slog.LevelWarn, "opencode interrupt: the session is gone")
		if said := r.said(t); !slices.Equal(said, []string{"ended interrupted"}) {
			t.Errorf("said %v", said)
		}
	})
	t.Run("host goes away", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.turn = &turn{message: "m1", prompt: "msg_1"}
		r.steers = []*heldSteer{{inbox: "msg_2", message: "m2"}}
		r.dropSteers()
		r.dropPrompts()
		r.stopTurn()
		r.lines.Want(t, slog.LevelWarn, "opencode steered message not taken back while stopping", "message", "m2")
		r.lines.Want(t, slog.LevelWarn, "opencode prompt not taken back while stopping", "inbox", "msg_1")
		r.lines.Want(t, slog.LevelError, "opencode interrupt while stopping", "err", refusedConn)
		if r.turn != nil || len(r.steers) != 0 {
			t.Errorf("turn %+v, steers %v", r.turn, r.steers)
		}
		if r.childJobsGone(r.ctx, []string{child}) {
			t.Error("children count as gone, unread")
		}
		r.lines.Want(t, slog.LevelWarn, "opencode background jobs not listed while stopping", "err", refusedConn)
	})
}

// A mode change serve took half is undone; when the undo fails too, the mode reported is still the old one.
func TestMode_notPutBack(t *testing.T) {
	t.Parallel()
	const agent = "POST /agent"
	rules := "PATCH /" + sessionID("s1")
	for _, tc := range []struct {
		from, to event.PermissionMode
		answer   map[string][]string
		msg      string
	}{
		{event.PermissionModeAuto, event.PermissionModePlan, map[string][]string{agent: {"{}", ""}},
			"opencode agent not put back"},
		{event.PermissionModePlan, event.PermissionModeAuto, map[string][]string{rules: {"{}", ""}},
			"opencode rules not put back"},
	} {
		t.Run(string(tc.to), func(t *testing.T) {
			t.Parallel()
			r := newDownRun(t, tc.answer)
			r.mode = tc.from
			data, _ := json.Marshal(event.SettingsSet{Mode: tc.to})
			r.command(event.Command{ID: "c1", Kind: event.CmdSettingsSet, Data: data})
			r.lines.Want(t, slog.LevelWarn, tc.msg, "err", refusedConn)
			r.lines.Want(t, slog.LevelError, "opencode mode not set", "mode", string(tc.to), "err", refusedConn)
			if said := r.said(t); r.mode != tc.from || !slices.Contains(said, "mode_change_failed") {
				t.Errorf("mode %s, said %v", r.mode, said)
			}
		})
	}
	t.Run("subagent's rules", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.children = map[string]bool{child: true}
		r.modeToChildren(event.PermissionModeAuto)
		r.lines.Want(t, slog.LevelWarn, "opencode subagent rules not set", "session", child, "mode", "auto")
		if said := r.said(t); len(said) != 0 {
			t.Errorf("said %v: the mode holds for the session", said)
		}
	})
}

// A message whose way to serve fails is never posted, or posted without what is missing: its turn ends as not started.
func TestSend_failures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  map[string][]string
		msg     event.MessageSend
		prompts int
		log     string
		kv      []string
		ensured bool
	}{
		{"earlier run not stopped", nil, event.MessageSend{}, 0, "opencode interrupt before the post failed",
			[]string{"err", refusedConn}, true},
		{"attachment missing", map[string][]string{"POST /interrupt": {`{"interrupted":false}`}},
			event.MessageSend{Attachments: []event.Attachment{{ID: "a1", Name: "a.png", MediaType: "image/png"}}}, 0,
			"opencode prompt failed", []string{"message", "m1"}, true},
		{"session gone, not created again", map[string][]string{"POST /interrupt": {`{"interrupted":false}`},
			"POST /prompt": {"404"}}, event.MessageSend{}, 1, "opencode session not created again",
			[]string{"err", refusedConn}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDownRun(t, tc.answer)
			r.unposted = true // the life's first post: it sweeps the inbox first
			tc.msg.MessageID, tc.msg.Text = "m1", "hi"
			data, _ := json.Marshal(tc.msg)
			r.command(event.Command{ID: "c1", Kind: event.CmdMessageSend, Data: data})
			r.lines.Want(t, slog.LevelError, tc.log, tc.kv...)
			r.lines.Want(t, slog.LevelWarn, "opencode inbox not read at a life's start", "err", refusedConn)
			if n := r.serve.called("POST /prompt"); n != tc.prompts || r.inboxSwept {
				t.Errorf("posted %d times, want %d; inbox swept %v", n, tc.prompts, r.inboxSwept)
			}
			if said := r.said(t); !slices.Equal(said, []string{"ended error"}) || r.ensured != tc.ensured {
				t.Errorf("said %v, ensured %v", said, r.ensured)
			}
		})
	}
	t.Run("owner's command without a session", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.ensured = false
		data, _ := json.Marshal(event.ShellRun{RunID: "run1", Command: "ls"})
		r.command(event.Command{ID: "c1", Kind: event.CmdShellRun, Data: data})
		r.lines.Want(t, slog.LevelError, "opencode session not ensured", "err", refusedConn)
		if len(r.shells.open) != 0 || r.ensured || r.serve.called("POST /shell") != 0 {
			t.Errorf("open %v, called %v", r.shells.open, r.serve.calls)
		}
		if said := r.said(t); len(said) != 2 || said[1] != string(event.KindToolFinished) {
			t.Errorf("said %v: the row would spin", said)
		}
	})
}

// A record, job list or inbox that cannot be read concludes nothing: what ran counts as running on.
func TestRecord_unreadable(t *testing.T) {
	t.Parallel()
	const list = "opencode message list not read"
	steer := &heldSteer{inbox: "msg_2", message: "m2"}
	for _, tc := range []struct {
		name   string
		answer map[string][]string
		run    func(t *testing.T, r *downRun)
		msg    string
		kv     []string
	}{
		{"turn's end", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.turn = &turn{message: "m1", anchor: "msg_1"}
			if r.endFromRecord(r.ctx) || r.turn == nil {
				t.Error("the turn was ended from nothing")
			}
		}, list, []string{"message", "m1"}},
		{"jobs since the last turn", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.lastAnchor = "msg_1"
			if _, ok := r.tasks.Start(adapterkit.TaskStart{ID: "job1", Kind: event.TaskKindShell}); !ok {
				t.Fatal("no task")
			}
			r.jobEndsSinceLastTurn(r.ctx)
			if !r.tasks.Live("job1") {
				t.Error("the job counts as ended")
			}
		}, list + " after a reconnect", nil},
		{"provider's run", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			if r.resumeProviderRun(r.ctx) || r.turn != nil {
				t.Error("a run was taken up")
			}
		}, list + " after a reconnect", nil},
		{"report run", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.lastAnchor = "msg_1"
			if trigger, _, ok := r.reportRecord(r.ctx); ok || trigger != "" {
				t.Errorf("report %q, ok %v", trigger, ok)
			}
		}, list + " after a reconnect", nil},
		{"subagent's next round", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.withChild()
			if !r.nextRound(r.ctx, child, r.subs[child]) || !r.running[child] {
				t.Error("the subagent counts as ended")
			}
		}, "opencode subagent messages not read after a reconnect", []string{"session", child}},
		{"subagent of a call", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.mapRecordChildren(r.ctx, []recordCall{{id: "call1"}})
			if len(r.subs) != 0 {
				t.Errorf("mapped %v by a guess", r.subs)
			}
		}, "opencode background jobs not listed for a subagent call of the record", nil},
		{"deleted subagent's shells", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.orphans = map[string]bool{"sh1": true}
			r.endOrphans(r.ctx)
			if !r.orphans["sh1"] {
				t.Error("the shell counts as ended")
			}
		}, "opencode background jobs not listed for a deleted subagent's shells", nil},
		{"steered message, record", nil, func(t *testing.T, r *downRun) {
			t.Helper()
			r.steers = []*heldSteer{steer}
			r.verifySteer(r.ctx, steer, false)
			if r.heldBy("msg_2") == nil {
				t.Error("handed back: it might still run")
			}
		}, list + " for a steered message", []string{"message", "m2"}},
		{"steered message, inbox", map[string][]string{"GET /message": {noEntries}}, func(t *testing.T, r *downRun) {
			t.Helper()
			r.steers = []*heldSteer{steer}
			r.verifySteer(r.ctx, steer, false)
			if r.heldBy("msg_2") == nil {
				t.Error("handed back: it might still run")
			}
		}, "opencode inbox not read for a steered message", []string{"message", "m2"}},
		{"steered message of an earlier life", map[string][]string{"GET /inbox": {`{"data":[{"id":"msg_9",` +
			`"type":"user","delivery":"steer","payload":{"metadata":{"` + steerMark + `":"steer"}}}]}`}},
			func(t *testing.T, r *downRun) {
				t.Helper()
				r.sweepInbox(r.ctx)
				if r.serve.called("DELETE /inbox/msg_9") != 1 {
					t.Errorf("called %v", r.serve.calls)
				}
			}, "opencode steered message of an earlier life not taken back", []string{"inbox", "msg_9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDownRun(t, tc.answer)
			tc.run(t, r)
			r.lines.Want(t, slog.LevelWarn, tc.msg, append(tc.kv, "err", refusedConn)...)
			if said := r.said(t); slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "ended") }) {
				t.Errorf("said %v", said)
			}
		})
	}
}

// The entries that tell the model of flow's tools are only a hint: one serve did not take leaves the state unknown, so
// the next turn tries again.
func TestMCPHints_failures(t *testing.T) {
	t.Parallel()
	const entry = "/instructions/entries/"
	t.Run("set", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.mcp.calls.cfg.command, r.mcp.flow.ok = []string{"flow", "mcp"}, true
		for want := 1; want <= 2; want++ {
			r.mcp.syncMCP(event.PermissionModePlan)
			if n := r.serve.called("PUT " + entry + toolsInstructionKey); n != want {
				t.Errorf("tried %d times, want %d", n, want)
			}
			if n := r.lines.Count(slog.LevelWarn, "opencode flow tools instruction not set"); n != want {
				t.Errorf("told %d times, want %d", n, want)
			}
			if n := r.lines.Count(slog.LevelWarn, "opencode plan instruction not updated", "set", "true"); n != want {
				t.Errorf("plan entry told %d times, want %d", n, want)
			}
		}
		r.mcp.unregister()
		r.lines.Want(t, slog.LevelDebug, "opencode flow tool server not unregistered", "err", refusedConn)
	})
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		const msg = "opencode flow tools instruction not removed"
		r := newDownRun(t, nil)
		r.mcp.calls.cfg.command, r.mcp.mcpHint = []string{"flow", "mcp"}, hintSet
		r.mcp.syncMCP(event.PermissionModeAuto) // the registration fails too
		r.lines.Want(t, slog.LevelWarn, msg, "err", refusedConn)
		if r.mcp.mcpHint != hintUnknown {
			t.Errorf("hint %d, the next turn would not try again", r.mcp.mcpHint)
		}
		r.mcp.calls.cfg.command = nil
		r.mcp.adopt(event.PermissionModeAuto)
		if n := r.lines.Count(slog.LevelWarn, msg); n != 2 {
			t.Errorf("told %d times", n)
		}
	})
	t.Run("implementer's rules", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		if r.mcp.applyForeign(nil, nil, nil) || !r.mcp.foreignUnset {
			t.Error("the next prompt would go out with the parent's servers open")
		}
		r.lines.Want(t, slog.LevelWarn, "opencode implementer rules with the directory's MCP servers not set", "err",
			refusedConn)
	})
	t.Run("central server", func(t *testing.T) {
		t.Parallel()
		r := newDownRun(t, nil)
		r.mcp.calls.cfg.remote = []RemoteMCP{{Name: "docs", URL: "https://docs.example.com/mcp"}}
		if names, ok := r.mcp.calls.registerRemoteAll(r.ctx, nil); ok {
			t.Errorf("counts as registered: %+v", names)
		}
		r.lines.Want(t, slog.LevelWarn, "opencode MCP server not registered", "server", "docs", "err", refusedConn)
	})
}

// A refusal serve does not take leaves the prompt waiting there, so it is not remembered as answered.
func TestRequests_refusalFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		run func(q *requests) error
		msg string
	}{
		"rejected": {func(q *requests) error { return q.reject(ctx, "per_1", requestSID, "no", "refused for the test") },
			"opencode permission not refused"},
		"refused outside a turn": {func(q *requests) error {
			q.refuse(ctx, &entry{id: "per_1", sid: requestSID})
			return errors.New("not returned")
		}, "opencode permission not refused"},
		"plan again": {func(q *requests) error {
			q.answered = map[string]planAnswer{"per_1": {"reject", "no"}}
			handled, err := q.resendPlan(ctx, "per_1")
			if !handled {
				return nil
			}
			return err
		}, "opencode plan not answered again"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log, lines := logtest.New()
			f := &fakeReplier{fail: 99}
			q := newRequests(f, nil)
			q.log = log
			if err := tc.run(q); err == nil {
				t.Error("no error")
			}
			lines.Want(t, slog.LevelWarn, tc.msg, "request", "per_1", "err", "the server did not answer")
			if q.replied["per_1"] || len(f.calls) != 2 {
				t.Errorf("replied %v after %d calls", q.replied, len(f.calls))
			}
		})
	}
}

// A command of the owner's serve does not end still gets SIGTERM; a group that cannot be signalled is told, one that
// is gone only for a real signal. It swaps KillGroup, so it does not run in parallel.
func TestKillShell_failures(t *testing.T) {
	kill := KillGroup
	t.Cleanup(func() { KillGroup = kill })
	var answer error
	var sent []syscall.Signal
	KillGroup = func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return answer
	}
	r := newDownRun(t, nil)
	r.shells.bounds.killGrace = time.Hour
	group := r.shells.shellGroup("sh1", json.RawMessage(`{"shell":{"pid":4711}}`))
	if group == nil {
		t.Fatal("no process group")
	}
	sh := &userShell{shellID: "sh1", group: group}
	r.shells.rows["sh1"] = sh
	r.shells.killShell(r.ctx, sh)
	r.lines.Want(t, slog.LevelWarn, "opencode shell command not killed", "shell", "sh1", "err", refusedConn)
	if !slices.Contains(sent, syscall.SIGTERM) || !sh.termSent {
		t.Errorf("sent %v", sent)
	}
	answer = syscall.EINVAL
	_ = group.Signal(4711, 0)
	r.lines.Want(t, slog.LevelWarn, "opencode shell process group not probed", "shell", "sh1", "pid", "4711")
	_ = group.Signal(4711, syscall.SIGKILL)
	r.lines.Want(t, slog.LevelWarn, "opencode shell command not signalled", "shell", "sh1", "pid", "4711")
	answer = syscall.ESRCH
	_ = group.Signal(4711, syscall.SIGKILL)
	r.lines.Want(t, slog.LevelDebug, "opencode shell command not signalled", "shell", "sh1", "pid", "4711")
	if err := group.Signal(4711, 0); !errors.Is(err, syscall.ESRCH) ||
		r.lines.Count(slog.LevelWarn, "opencode shell process group not probed") != 1 {
		t.Errorf("a probe's answer is news: %v", err)
	}
}
