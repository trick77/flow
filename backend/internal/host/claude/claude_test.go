package claude_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

const sid = "0193a8f2-9000-7000-8000-0000000000c1"

// syncBuffer is the journal: what the adapter logs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type opts struct {
	flags     []string
	auth      event.ClaudeAuth
	environ   []string
	logPath   string
	dump      string
	argv      []string
	record    string
	shutdown  time.Duration
	kill      time.Duration
	tail      time.Duration
	stderrCap int64
}

type rig struct {
	t       *testing.T
	h       *host.Host
	logPath string
	dump    string
	journal *syncBuffer
	cancel  context.CancelFunc
	done    chan error

	// What events and dumped have read so far: both files only grow, each call reads what was appended.
	mu      sync.Mutex
	reader  *eventlog.Reader
	evs     []event.Event
	dumpOff int64
	dumps   []dumpEntry
}

func baseEnviron() []string {
	// The image's default unit environment (deploy/image), then what flowd's EnvironmentFile adds, then strays.
	return []string{"PATH=/home/flow/go/bin:/usr/local/bin:/usr/bin:/bin", "HOME=/home/flow", "LANG=C.UTF-8",
		"GOMODCACHE=/srv/flow-home/cache/go-mod", "npm_config_cache=/srv/flow-home/cache/npm",
		"PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright", "DISABLE_AUTOUPDATER=1", "OPENCODE_DISABLE_AUTOUPDATE=1",
		"CLAUDE_CODE_OAUTH_TOKEN=oauth-token", "ANTHROPIC_API_KEY=stray-api-key", "ANTHROPIC_AUTH_TOKEN=stray-auth",
		"GIT_AUTHOR_NAME=stray-git", "GIT_COMMITTER_EMAIL=stray@example.com",
		"CLAUDE_CODE_USE_BEDROCK=1", "AWS_SECRET_ACCESS_KEY=stray-aws", "ANTHROPIC_BASE_URL=http://stray",
		"GH_TOKEN=stray-gh", "BACKEND_MCP_TOKEN=mcp-token", "BACKEND_LOG_LEVEL=debug"}
}

func newRig(t *testing.T, o opts) *rig {
	t.Helper()
	dir := t.TempDir()
	if o.logPath == "" {
		o.logPath = filepath.Join(dir, "events.jsonl")
	}
	if o.dump == "" {
		o.dump = filepath.Join(dir, "dump.jsonl")
	}
	if o.environ == nil {
		o.environ = baseEnviron()
	}
	if o.argv == nil {
		o.argv = append([]string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, o.dump}, o.flags...)
	}
	env, _ := claude.Env(o.environ, o.auth)
	journal := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(journal, nil))
	var h *host.Host
	a := claude.New(claude.Config{
		Argv: o.argv, Dir: dir, Env: env, RecordPath: o.record,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeAuth: o.auth, ClaudeExecutable: layout.ClaudeCLI,
			SettingsPath: layout.Settings, Version: "1.2.3", MCPCommand: "/opt/flow/releases/1.2.3/flowd",
			MCPToken: "mcp-token"},
		State: func() adapterkit.AgentState { return h.AgentState() },
		Log:   log, ShutdownWait: o.shutdown, KillWait: o.kill, StderrTailWait: o.tail,
		StderrCap: o.stderrCap,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "demo", Provider: event.ProviderClaude,
		ClaudeAuth: o.auth, Model: "claude-opus-5-5", Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto},
		Dir: dir}
	var err error
	h, err = openHost(t, host.Config{Spec: spec, LogPath: o.logPath, Adapter: a, Version: "1.2.3", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, h: h, logPath: o.logPath, dump: o.dump, journal: journal, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	return r
}

// openHost is host.New for a test rig. A test that reopens a log after its host stopped can meet a command a
// parallel test forks still holding the previous host's log (and its lock) from fork to exec, which a host in its
// own process never meets. That refusal is retried for a moment; any other error is final.
func openHost(t *testing.T, cfg host.Config) (*host.Host, error) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); ; {
		h, err := host.New(cfg)
		if !errors.Is(err, eventlog.ErrLocked) || time.Now().After(deadline) {
			return h, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stop ends the host as Run does on ctx; it returns how long the adapter took.
func (r *rig) stop() time.Duration {
	if r.cancel == nil {
		return 0
	}
	t0 := time.Now()
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(60 * time.Second):
		r.t.Fatal("the adapter did not stop")
	}
	_ = r.h.Close()
	r.cancel = nil
	return time.Since(t0)
}

// events returns the whole log, reading only the events appended since the last call.
func (r *rig) events() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil {
		r.reader = eventlog.NewReader(r.logPath)
	}
	var after int64
	if n := len(r.evs); n > 0 {
		after = r.evs[n-1].Seq
	}
	evs, err := r.reader.Read(after, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	r.evs = append(r.evs, evs...)
	return slices.Clone(r.evs)
}

func (r *rig) waitKind(kind event.EventKind, n int) []event.Event {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		evs := r.events()
		if count(evs, kind) >= n {
			return evs
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("no %d× %s in %v", n, kind, kinds(r.events()))
	return nil
}

// waitStatus waits until the host reports status: it follows the event that causes it, and a read can fall between.
func (r *rig) waitStatus(status event.SessionStatus) {
	r.t.Helper()
	waittest.For(r.t, "session status "+string(status), func() bool { return r.h.Hello(0).Status == status })
}

func count(evs []event.Event, k event.EventKind) int {
	n := 0
	for _, e := range evs {
		if e.Kind == k {
			n++
		}
	}
	return n
}

func kinds(evs []event.Event) []event.EventKind {
	var out []event.EventKind
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func gapless(t *testing.T, evs []event.Event) {
	t.Helper()
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
}

func command(t *testing.T, id string, kind event.CommandKind, payload any) event.Command {
	t.Helper()
	c, err := event.NewCommand(id, sid, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *rig) send(id, text string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser})); err != nil {
		r.t.Fatal(err)
	}
}

func lastTurnEnded(t *testing.T, evs []event.Event) (event.TurnEnded, event.Event) {
	t.Helper()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(evs[i].Data, &te)
			return te, evs[i]
		}
	}
	t.Fatal("no turn.ended")
	return event.TurnEnded{}, event.Event{}
}

// dumpEntry is one line the fake wrote.
type dumpEntry struct {
	Type string          `json:"type"`
	ID   string          `json:"id"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
	Env  []string        `json:"env"`
	Args []string        `json:"args"`
}

// dumped returns every line the fake wrote, reading only the complete lines appended since the last call.
func (r *rig) dumped() []dumpEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, err := os.Open(r.dump)
	if err != nil {
		return slices.Clone(r.dumps)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(r.dumpOff, io.SeekStart); err != nil {
		r.t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		r.t.Fatal(err)
	}
	b = b[:bytes.LastIndexByte(b, '\n')+1] // a line still being written is read next time
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var d dumpEntry
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			r.t.Fatalf("dump %s: line %q: %v", r.dump, sc.Bytes(), err)
		}
		r.dumps = append(r.dumps, d)
	}
	if err := sc.Err(); err != nil {
		r.t.Fatalf("dump %s: %v", r.dump, err)
	}
	r.dumpOff += int64(len(b))
	return slices.Clone(r.dumps)
}

func (r *rig) starts() []claude.StartSpec {
	var out []claude.StartSpec
	for _, d := range r.dumped() {
		if d.Type == "start" {
			var s claude.StartSpec
			if err := json.Unmarshal(d.Data, &s); err != nil {
				r.t.Fatal(err)
			}
			out = append(out, s)
		}
	}
	return out
}

func (r *rig) cmds(kind string) []dumpEntry {
	var out []dumpEntry
	for _, d := range r.dumped() {
		if d.Type == "cmd" && d.Kind == kind {
			out = append(out, d)
		}
	}
	return out
}

func (r *rig) waitCmds(kind string, n int) []dumpEntry {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if c := r.cmds(kind); len(c) >= n {
			return c
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("the sidecar got %d× %s, want %d", len(r.cmds(kind)), kind, n)
	return nil
}

func raw(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The start line on the first start creates the session; after the sidecar ended between turns, and after a host
// restart, it resumes, with the current settings and the cost of the earlier turns.
func TestStartLine_firstStartAndResume(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	starts := r.starts()
	if len(starts) != 1 {
		t.Fatalf("%d starts", len(starts))
	}
	dir := filepath.Dir(r.logPath)
	want := claude.StartSpec{SessionID: sid, Resume: false, Cwd: dir, Mode: event.PermissionModeAuto,
		ModeCap: event.PermissionModeAuto, Model: "claude-opus-5-5", Effort: event.EffortDefault,
		ClaudeExecutable: layout.ClaudeCLI, SettingsPath: layout.Settings, Version: "1.2.3",
		Settings: json.RawMessage(`{"attribution":{"commit":"","pr":"","sessionUrl":false},"crossSessionInbound":"refuse","remoteControlAtStartup":false,"sandbox":{"enabled":false}}`),
		MCPServers: map[string]claude.MCPServer{"flow": {Type: "stdio",
			Command: "/opt/flow/releases/1.2.3/flowd", Args: []string{"mcp"},
			Env: map[string]string{claude.MCPTokenVar: "mcp-token", "BACKEND_SESSION_ID": sid}}},
		AppendSystemPrompt: adapterkit.FlowNote}
	if raw(t, starts[0]) != raw(t, want) {
		t.Errorf("first start\n got %s\nwant %s", raw(t, starts[0]), raw(t, want))
	}
	for _, d := range r.dumped() {
		if d.Type == "start" && (!strings.Contains(string(d.Data), `"sessionId"`) ||
			strings.Contains(string(d.Data), "priorCostUsd")) {
			t.Errorf("first start line carries a prior cost or no sessionId: %s", d.Data)
		}
	}

	_, _ = r.h.Command(command(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "claude-sonnet-5",
		Effort: event.EffortXhigh, Mode: event.PermissionModePlan}))
	r.send("m2", "exit") // completes, then the sidecar exits between turns
	r.waitKind(event.KindTurnEnded, 2)
	r.waitJournal("sidecar ended") // a message sent while it is still going would fail, never be re-sent
	r.send("m3", "hello")
	r.waitKind(event.KindTurnEnded, 3)
	starts = r.starts()
	if len(starts) != 2 {
		t.Fatalf("%d starts after the exit between turns", len(starts))
	}
	s := starts[1]
	if !s.Resume || s.PriorCostUSD == nil || *s.PriorCostUSD != 1.0 || s.Model != "claude-sonnet-5" ||
		s.Effort != event.EffortXhigh || s.Mode != event.PermissionModePlan || s.SessionID != sid {
		t.Errorf("restart start line %s", raw(t, s))
	}
	evs := r.events()
	gapless(t, evs)
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(e.Data, &te)
			if te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("turn %s ended %s %s", e.Turn, te.Outcome, te.ErrorCode)
			}
		}
	}
	r.stop()

	// A new host on the same log: resume, and the cost from the log.
	r2 := newRig(t, opts{logPath: r.logPath, dump: r.dump})
	r2.send("m4", "hello")
	r2.waitKind(event.KindTurnEnded, 4)
	starts = r2.starts()
	s = starts[len(starts)-1]
	if !s.Resume || s.PriorCostUSD == nil || *s.PriorCostUSD != 1.5 || s.Model != "claude-sonnet-5" {
		t.Errorf("start line after a host restart %s", raw(t, s))
	}
}

// A turn with a tool call and a permission request answered through the host.
func TestTurn_toolAndPermission(t *testing.T) {
	r := newRig(t, opts{})
	r.send("m1", "tool")
	r.waitKind(event.KindPermissionRequested, 1)
	r.waitStatus(event.SessionStatusApproval)
	if st := r.h.Hello(0).Status; st != event.SessionStatusApproval {
		t.Fatalf("status %s", st)
	}
	if _, err := r.h.Command(command(t, "reply-req-m1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: "req-m1", Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindTurnEnded, 1)
	r.waitStatus(event.SessionStatusDone)
	evs := r.events()
	gapless(t, evs)
	var got []event.EventKind
	for _, e := range evs {
		if e.Turn == "t-1" && e.Kind != event.KindSessionStatus {
			got = append(got, e.Kind)
		}
	}
	want := []event.EventKind{event.KindMessageUser, event.KindTurnStarted, event.KindNotice, event.KindToolStarted,
		event.KindPermissionRequested, event.KindPermissionResolved, event.KindToolFinished, event.KindAssistantText,
		event.KindTurnEnded}
	if !slices.Equal(got, want) {
		t.Errorf("turn events %v\nwant %v", got, want)
	}
	te, _ := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeCompleted || te.CostUSD == nil || *te.CostUSD != 0.25 {
		t.Errorf("turn.ended %+v", te)
	}
	if st := r.h.Hello(0).Status; st != event.SessionStatusDone {
		t.Errorf("status %s", st)
	}
	if c := r.cmds("permission.reply"); len(c) != 1 || c[0].ID != "reply-req-m1" {
		t.Errorf("the sidecar got replies %+v", c)
	}
}

func TestTurn_interrupt(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "wait")
	r.waitCmds("message.send", 1)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindTurnEnded, 1)
	te, e := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeInterrupted || e.Cmd != "i1" {
		t.Errorf("turn ended %s by %q", te.Outcome, e.Cmd)
	}
}

// The stop of one task reaches the sidecar with its task id, during a turn.
func TestTurn_taskStopPassesTaskID(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "wait")
	r.waitCmds("message.send", 1)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "task-1"})); err != nil {
		t.Fatal(err)
	}
	c := r.waitCmds("turn.interrupt", 1)
	var p event.TurnInterrupt
	if c[0].ID != "i1" || json.Unmarshal(c[0].Data, &p) != nil || p.TaskID != "task-1" || p.Background || p.Shells {
		t.Errorf("the sidecar got %s %s", c[0].ID, c[0].Data)
	}
}

// The sidecar dies mid-turn: the turn fails as adapter_exited, its open request expires, and the next message
// starts a new sidecar that resumes.
func TestCrash_midTurn(t *testing.T) {
	r := newRig(t, opts{})
	r.send("m1", "crash")
	evs := r.waitKind(event.KindTurnEnded, 1)
	te, _ := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn ended %+v", te)
	}
	var res event.PermissionResolved
	for _, e := range evs {
		if e.Kind == event.KindPermissionResolved {
			_ = json.Unmarshal(e.Data, &res)
		}
	}
	if res.RequestID != "req-m1" || res.Decision != event.PermissionDecisionExpired {
		t.Errorf("open request resolved %+v", res)
	}
	r.waitStatus(event.SessionStatusFailed)
	if st := r.h.Hello(0).Status; st != event.SessionStatusFailed {
		t.Errorf("status %s", st)
	}
	if !strings.Contains(r.journal.String(), "sidecar ended") {
		t.Error("the exit is not in the journal")
	}
	// The owner is told the message may not have run, and it is not sent again by itself.
	if got := notices(evs); !slices.Contains(got, adapterkit.NoticeNotRun+" messageId=m1") {
		t.Errorf("notices %v", got)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(r.starts()); n != 1 {
		t.Errorf("%d sidecar starts before the next message", n)
	}
	r.send("m2", "hello")
	evs = r.waitKind(event.KindTurnEnded, 2)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn after the crash %+v", te)
	}
	starts := r.starts()
	if len(starts) != 2 || !starts[1].Resume || starts[1].PriorCostUSD == nil || *starts[1].PriorCostUSD != 0 {
		t.Errorf("start after the crash %s", raw(t, starts))
	}
	gapless(t, evs)
}

// The sidecar dies in a turn Claude Code began by itself: the turn fails as adapter_exited, or ends interrupted
// after an interrupt, and no message is reported as not run: the owner sent none.
func TestCrash_inProviderTurn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text    string
		outcome event.TurnOutcome
		code    string
	}{
		{"self", event.TurnOutcomeError, adapterkit.CodeExited},
		{"self-interrupt", event.TurnOutcomeInterrupted, ""},
	} {
		t.Run(c.text, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, opts{})
			r.send("m1", c.text)
			evs := r.waitKind(event.KindTurnStarted, 2)
			var st event.TurnStarted
			for _, e := range evs {
				if e.Kind == event.KindTurnStarted {
					_ = json.Unmarshal(e.Data, &st)
				}
			}
			if st.Origin != event.TurnOriginProvider {
				t.Fatalf("second turn started %s", raw(t, st))
			}
			if c.outcome == event.TurnOutcomeInterrupted {
				if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
					t.Fatal(err)
				}
			}
			evs = r.waitKind(event.KindTurnEnded, 2)
			te, _ := lastTurnEnded(t, evs)
			if te.Outcome != c.outcome || te.ErrorCode != c.code {
				t.Errorf("provider turn ended %+v", te)
			}
			for _, n := range notices(evs) {
				if strings.HasPrefix(n, adapterkit.NoticeNotRun) {
					t.Errorf("notice %q for a turn the owner did not start", n)
				}
			}
			gapless(t, evs)
		})
	}
}

// A sidecar that cannot start fails the turn; the host lives on.
func TestStart_failureFailsTheTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{argv: []string{filepath.Join(t.TempDir(), "no-node")}})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("turn ended %+v", te)
	}
	r.send("m2", "hello")
	r.waitKind(event.KindTurnEnded, 2)
}

// A sidecar that refuses its start line is stopped; the turn fails instead of hanging.
func TestStart_refusedStartLine(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{flags: []string{"refuse-start"}})
	r.send("m1", "wait")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn ended %+v", te)
	}
	if got := notices(evs); !slices.Contains(got, "sidecar_bad_command") {
		t.Errorf("the sidecar's notice is missing: %v", got)
	}
}

// notices are the logged notices as "code k=v".
func notices(evs []event.Event) []string {
	var out []string
	for _, e := range evs {
		if e.Kind == event.KindNotice {
			var n event.Notice
			_ = json.Unmarshal(e.Data, &n)
			s := n.Code
			for k, v := range n.Params {
				s += " " + k + "=" + v
			}
			out = append(out, s)
		}
	}
	return out
}

func (r *rig) waitJournal(s string) {
	r.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if strings.Contains(r.journal.String(), s) {
			return
		}
	}
	r.t.Fatalf("no %q in the journal", s)
}

// The provider's init is logged once as the resume marker: a turn interrupted before any output still resumes.
func TestInit_marksResume(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "wait")
	r.waitKind(event.KindNotice, 1)
	_, _ = r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	r.waitKind(event.KindTurnEnded, 1)
	r.stop()
	r2 := newRig(t, opts{logPath: r.logPath, dump: r.dump})
	r2.send("m2", "hello")
	evs := r2.waitKind(event.KindTurnEnded, 2)
	if s := r2.starts(); len(s) != 2 || !s[1].Resume {
		t.Errorf("start after the interrupted first turn %s", raw(t, s))
	}
	if got := notices(evs); !slices.Equal(got, []string{host.NoticeProviderSession + " providerSessionId=sid"}) {
		t.Errorf("notices %v", got)
	}
}

// An exiting sidecar's last stderr lines still reach the journal.
func TestStderr_lastWordsKept(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "lastwords")
	r.waitKind(event.KindTurnEnded, 1)
	r.waitJournal("sidecar ended")
	r.waitJournal("last-words-marker")
}

// A sidecar that ended on its own has its last stderr lines journalled before its end is.
func TestStderr_lastWordsBeforeEnded(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "lastwords")
	r.waitKind(event.KindTurnEnded, 1)
	r.waitJournal("sidecar ended")
	j := r.journal.String()
	marker, ended := strings.Index(j, "last-words-marker"), strings.Index(j, "sidecar ended")
	if marker < 0 || marker > ended {
		t.Errorf("last-words-marker at %d, sidecar ended at %d", marker, ended)
	}
}

// A process the sidecar started that holds only its stderr open does not hold up the turn's end for KillWait.
func TestStderr_holderDoesNotDelayEnd(t *testing.T) {
	t.Parallel()
	// The turn waits only for the 100 ms stderr tail. A reap that waited out DefaultKillWait instead fails the bound;
	// KillWait is set to 30 s so the configured wait cannot be mistaken for the default one.
	r := newRig(t, opts{tail: 100 * time.Millisecond, kill: 30 * time.Second})
	holder := func() int {
		for _, d := range r.dumped() {
			if pid, err := strconv.Atoi(d.ID); d.Type == "holder" && err == nil && pid > 0 {
				return pid
			}
		}
		return 0
	}
	t.Cleanup(func() {
		if pid := holder(); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	r.send("m1", "stderr-holder")
	r.waitJournal("holder-started")
	t0 := time.Now()
	r.waitKind(event.KindTurnEnded, 1)
	r.waitJournal("sidecar ended")
	if d := time.Since(t0); d >= claude.DefaultKillWait {
		t.Errorf("the turn ended after %v", d)
	}
	if !strings.Contains(r.journal.String(), "sidecar stderr still open") {
		t.Error("no stderr-still-open line in the journal")
	}
	pid := holder()
	if pid == 0 {
		t.Fatal("no holder pid recorded")
	}
	// Measured from before the turn's end, well inside the holder's own sleep: only a kill ends it by then.
	for deadline := t0.Add(holderSleep / 2); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("holder %d still running", pid)
		}
	}
}

// The stop bounds let the sidecar's own orderly shutdown (its interrupt grace) finish first.
func TestStopBounds(t *testing.T) {
	t.Parallel()
	cfg := claude.New(claude.Config{}).Config()
	if cfg.ShutdownWait <= claude.SidecarInterruptGrace || cfg.ShutdownWait+cfg.KillWait != claude.StopLimit ||
		claude.StopLimit >= 90*time.Second {
		t.Errorf("bounds %s + %s", cfg.ShutdownWait, cfg.KillWait)
	}
}

// The sidecar floods stdout and reads no stdin while the host writes commands: nothing blocks, nothing is lost.
func TestFlood_noDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "flood")
	const n = 1500
	done := make(chan error, 1)
	go func() {
		for i := range n {
			c := command(t, fmt.Sprintf("s%d", i), event.CmdSettingsSet, event.SettingsSet{Model: strings.Repeat("m", 100)})
			if _, err := r.h.Command(c); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("commands blocked while the sidecar flooded")
	}
	evs := r.waitKind(event.KindTurnEnded, 1)
	r.waitCmds("settings.set", n)
	if c := count(evs, event.KindAssistantText); c != 300 {
		t.Errorf("%d assistant.text, want 300", c)
	}
	gapless(t, evs)
}

// Lines that are no draft are refused and journalled; the log stays readable and gapless.
func TestMalformedDrafts(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "malformed")
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	if c := count(evs, event.KindAssistantText); c != 1 {
		t.Errorf("%d assistant.text, want only the valid one", c)
	}
	for _, e := range evs {
		if _, ok := e.Kind.Info(); !ok {
			t.Errorf("unknown kind %s logged", e.Kind)
		}
	}
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn %+v", te)
	}
	j := r.journal.String()
	if n := strings.Count(j, "sidecar draft refused"); n != 7 {
		t.Errorf("%d refusals journalled, want 7:\n%s", n, j)
	}
	if strings.Contains(j, "aaaaaaaa") {
		t.Error("a refused line's content reached the journal")
	}
}

// A request draft or a turn.ended that cannot be read would leave the session waiting for good: the request is
// answered no, the turn ends as failed.
func TestMalformedDrafts_requestAndTurnEnd(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "badend")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("turn %+v", te)
	}
	reply := r.cmds("permission.reply")
	if len(reply) != 1 || reply[0].ID != "refuse-req-m1" || !strings.Contains(string(reply[0].Data), `"deny"`) {
		t.Errorf("the sidecar got %+v", reply)
	}
	if n := count(evs, event.KindPermissionRequested); n != 0 {
		t.Errorf("%d unreadable requests logged", n)
	}
	r.send("m2", "hello") // the session goes on
	r.waitKind(event.KindTurnEnded, 2)
}

// host.shutdown now: the host ends the turn itself, the sidecar is interrupted and told to stop now.
func TestShutdown_immediate(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "wait")
	r.waitCmds("message.send", 1)
	if _, err := r.h.Command(command(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: "stop"})); err != nil {
		t.Fatal(err)
	}
	<-r.h.Stopped()
	r.waitCmds("host.shutdown", 1)
	// A stop that waited out DefaultKillWait (stdout still open) fails.
	if took := r.stop(); took >= claude.DefaultKillWait {
		t.Errorf("stop took %s", took)
	}
	evs := r.events()
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended", n)
	}
	if te, e := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted || e.Cmd != "sd" {
		t.Errorf("turn %+v by %q", te, e.Cmd)
	}
	if len(r.cmds("turn.interrupt")) != 1 {
		t.Error("the sidecar was not interrupted")
	}
}

// A sidecar that ignores the shutdown, stdin's end and SIGTERM is killed after the bounds.
func TestShutdown_bounded(t *testing.T) {
	// The configured bounds total 600 ms; a stop that ignored cfg.KillWait and used DefaultKillWait fails.
	r := newRig(t, opts{flags: []string{"ignore-shutdown"}, shutdown: 300 * time.Millisecond, kill: 300 * time.Millisecond})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	took := r.stop()
	if took >= claude.DefaultKillWait {
		t.Errorf("stop took %s", took)
	}
	if sd := r.cmds("host.shutdown"); len(sd) != 1 || sd[0].ID != "host-stop" {
		t.Errorf("the sidecar got %+v", sd)
	}
	if !strings.Contains(r.journal.String(), "did not stop in time") {
		t.Error("no escalation journalled")
	}
}

// Only the chosen mode's credential reaches the sidecar; stray provider variables of the host never do.
func TestEnvironment_allowList(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{auth: event.ClaudeAuthSubscriptionToken})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	var env []string
	for _, d := range r.dumped() {
		if d.Type == "env" {
			env = d.Env
		}
	}
	has := func(kv string) bool { return slices.Contains(env, kv) }
	for _, kv := range []string{"CLAUDE_CODE_OAUTH_TOKEN=oauth-token",
		"PATH=/home/flow/go/bin:/usr/local/bin:/usr/bin:/bin", "HOME=/home/flow", "LANG=C.UTF-8",
		"CLAUDE_CONFIG_DIR=" + layout.ClaudeConfig, "GH_CONFIG_DIR=" + layout.GHConfigDir,
		"DISABLE_AUTOUPDATER=1", "OPENCODE_DISABLE_AUTOUPDATE=1", "GOMODCACHE=/srv/flow-home/cache/go-mod",
		"npm_config_cache=/srv/flow-home/cache/npm", "PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright",
		"GOCACHE=" + layout.GoBuildCache, "GOFLAGS=" + layout.GoFlags, "GOLANGCI_LINT_CACHE=" + layout.LintCache} {
		if !has(kv) {
			t.Errorf("missing %s in %v", kv, env)
		}
	}
	// A command the agent runs finds its tools on that PATH.
	var found string
	for _, d := range r.dumped() {
		if d.Type == "lookpath" {
			found = string(d.Data)
		}
	}
	if !strings.Contains(found, "/sh") {
		t.Errorf("the sidecar's environment finds no sh: %s", found)
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		// A stale git identity in the environment would override the system config's live one.
		for _, bad := range []string{"ANTHROPIC_", "AWS_", "CLAUDE_CODE_USE_", "GH_TOKEN", "BACKEND_", "GIT_AUTHOR_",
			"GIT_COMMITTER_"} {
			if strings.HasPrefix(name, bad) {
				t.Errorf("%s reached the sidecar", name)
			}
		}
	}
}

func TestEnv_perMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		auth event.ClaudeAuth
		want string
		ok   bool
	}{
		{"", "CLAUDE_CODE_OAUTH_TOKEN=oauth-token", true},
		{event.ClaudeAuthSubscriptionToken, "CLAUDE_CODE_OAUTH_TOKEN=oauth-token", true},
		{event.ClaudeAuthAPIKey, "ANTHROPIC_API_KEY=stray-api-key", true},
		{event.ClaudeAuthSubscriptionLogin, "", true},
	} {
		env, ok := claude.Env(baseEnviron(), tc.auth)
		var creds []string
		for _, kv := range env {
			if strings.HasPrefix(kv, "ANTHROPIC_") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
				creds = append(creds, kv)
			}
		}
		if ok != tc.ok || (tc.want == "" && len(creds) != 0) || (tc.want != "" && !slices.Equal(creds, []string{tc.want})) {
			t.Errorf("%q: credentials %v ok %v", tc.auth, creds, ok)
		}
	}
	if _, ok := claude.Env([]string{"PATH=/bin"}, event.ClaudeAuthAPIKey); ok {
		t.Error("a missing key reported as present")
	}
	env, _ := claude.Env(nil, event.ClaudeAuthSubscriptionLogin)
	if !slices.Contains(env, "HOME="+layout.Home) || !slices.ContainsFunc(env, func(s string) bool {
		return strings.HasPrefix(s, "PATH=/")
	}) {
		t.Errorf("defaults missing: %v", env)
	}
	// The shared build and lint caches are fallbacks: a value the unit has wins.
	env, _ = claude.Env([]string{"GOCACHE=/tmp/go-build", "GOLANGCI_LINT_CACHE=/tmp/lint"},
		event.ClaudeAuthSubscriptionLogin)
	if !slices.Contains(env, "GOCACHE=/tmp/go-build") || !slices.Contains(env, "GOLANGCI_LINT_CACHE=/tmp/lint") {
		t.Errorf("unit caches replaced: %v", env)
	}
	// GOFLAGS is Flow's: a unit value would drop the SQLite exception.
	env, _ = claude.Env([]string{"GOFLAGS=-mod=mod"}, event.ClaudeAuthSubscriptionLogin)
	if !slices.Contains(env, "GOFLAGS="+layout.GoFlags) {
		t.Errorf("unit GOFLAGS kept: %v", env)
	}
}

// The rootless Docker daemon's variables pass when the unit has them; a name outside the allow-list still drops.
func TestEnv_dockerVars(t *testing.T) {
	t.Parallel()
	env, _ := claude.Env([]string{"XDG_RUNTIME_DIR=/run/user/65532", "DOCKER_HOST=unix:///run/user/65532/docker.sock",
		"UNKNOWN_VAR=x"}, event.ClaudeAuthSubscriptionLogin)
	if !slices.Contains(env, "XDG_RUNTIME_DIR=/run/user/65532") ||
		!slices.Contains(env, "DOCKER_HOST=unix:///run/user/65532/docker.sock") {
		t.Errorf("rootless Docker variables dropped: %v", env)
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "UNKNOWN_VAR=") }) {
		t.Errorf("unknown variable passed: %v", env)
	}
	env, _ = claude.Env([]string{"PATH=/bin"}, event.ClaudeAuthSubscriptionLogin)
	if slices.ContainsFunc(env, func(kv string) bool {
		return strings.HasPrefix(kv, "XDG_RUNTIME_DIR=") || strings.HasPrefix(kv, "DOCKER_HOST=")
	}) {
		t.Errorf("Docker variables without the unit having them: %v", env)
	}
}

// Flow's egress proxy variables reach the sidecar, and through it Claude Code and its commands: without them the
// session's traffic loses its origin (measured: everything logged without a project).
func TestEnv_proxyVars(t *testing.T) {
	t.Parallel()
	vars := []string{"HTTP_PROXY=http://s-a:@172.30.0.1:3128", "HTTPS_PROXY=http://s-a:@172.30.0.1:3128",
		"http_proxy=http://s-a:@172.30.0.1:3128", "https_proxy=http://s-a:@172.30.0.1:3128",
		"NO_PROXY=localhost", "no_proxy=localhost", "GIT_HTTP_PROXY_AUTHMETHOD=basic", "NODE_USE_ENV_PROXY=1"}
	env, _ := claude.Env(vars, event.ClaudeAuthSubscriptionLogin)
	for _, kv := range vars {
		if !slices.Contains(env, kv) {
			t.Errorf("%s dropped: %v", kv, env)
		}
	}
}

func TestRecord_flag(t *testing.T) {
	t.Parallel()
	rec := filepath.Join(t.TempDir(), layout.SDKRecording)
	r := newRig(t, opts{record: rec})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	var args []string
	for _, d := range r.dumped() {
		if d.Type == "args" {
			args = d.Args
		}
	}
	if len(args) < 2 || args[len(args)-2] != "--record" || args[len(args)-1] != rec {
		t.Errorf("args %v", args)
	}
	r2 := newRig(t, opts{})
	r2.send("m1", "hello")
	r2.waitKind(event.KindTurnEnded, 1)
	for _, d := range r2.dumped() {
		if d.Type == "args" && slices.Contains(d.Args, "--record") {
			t.Error("recording without the switch")
		}
	}
}

// stderr goes to the journal up to its cap and is drained beyond it.
func TestStderr_capped(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{stderrCap: 64 << 10})
	r.send("m1", "noisy")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn %+v", te)
	}
	r.stop()
	for _, e := range evs {
		if strings.Contains(string(e.Data), "eeee") {
			t.Fatal("stderr reached the event log")
		}
	}
	// The stop returns after the stderr reader's EOF, so the dropped line is already journalled.
	j := r.journal.String()
	for _, want := range []string{"over its cap", "sidecar stderr dropped"} {
		if !strings.Contains(j, want) {
			t.Errorf("journal lacks %q", want)
		}
	}
	if n := strings.Count(j, "sidecar stderr\" line=eeee"); n == 0 || n > (64<<10)/100+1 {
		t.Errorf("%d stderr lines journalled", n)
	}
}

// The agent hears nothing about its worktrees when it works in the session's one worktree. Working in the session
// directory, it gets a note naming each repository's directory; working in its first worktree after another was
// added, also that one as an additional directory (it lies outside the working directory).
func TestStartSpec_worktreeLayout(t *testing.T) {
	t.Parallel()
	const dir = "/home/flow/work/.sessions/fix"
	api := event.WorktreeAdded{Repo: "acme/api", Branch: "flow/fix", Path: dir + "/api", BaseRef: "origin/main",
		BaseSHA: "abc"}
	web := event.WorktreeAdded{Repo: "acme/web", Branch: "flow/fix", Path: dir + "/web", BaseRef: "origin/master"}
	note := "The session's repositories, each a git worktree in its own directory " +
		"(run git commands inside the repository's directory):\n" +
		"- " + dir + "/api: acme/api, branch flow/fix, based on origin/main\n" +
		"- " + dir + "/web: acme/web, branch flow/fix, based on origin/master"
	for _, tc := range []struct {
		name    string
		cwd     string
		wts     []event.WorktreeAdded
		outside []string
		note    string
	}{
		{"one repository, cwd is its worktree", dir + "/api", []event.WorktreeAdded{api}, nil, ""},
		{"no worktree", dir, nil, nil, ""},
		{"several repositories, cwd is the session directory", dir, []event.WorktreeAdded{api, web}, nil, note},
		{"a repository added to a one-repository session", dir + "/api", []event.WorktreeAdded{api, web},
			[]string{dir + "/web"}, note},
		{"one repository, cwd is the session directory (a session from before)", dir, []event.WorktreeAdded{api}, nil,
			"The session's repositories, each a git worktree in its own directory " +
				"(run git commands inside the repository's directory):\n" +
				"- " + dir + "/api: acme/api, branch flow/fix, based on origin/main"},
	} {
		s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: tc.cwd}, adapterkit.AgentState{Worktrees: tc.wts})
		if !slices.Equal(s.AdditionalDirectories, tc.outside) || s.AppendSystemPrompt != tc.note {
			t.Errorf("%s: additional %q, note\n%s\nwant %q\n%s", tc.name, s.AdditionalDirectories,
				s.AppendSystemPrompt, tc.outside, tc.note)
		}
	}
}

// A session with the flow MCP server is told it exists (Claude Code defers MCP tools until the model searches for
// them), after the layout note; one without the server is not.
// The project's history directory is an additional directory, after the worktrees outside cwd, so the grep the flow
// note suggests asks for no permission; without one nothing is added.
func TestStartSpec_historyDir(t *testing.T) {
	t.Parallel()
	const dir = "/home/flow/work/.sessions/fix"
	wts := []event.WorktreeAdded{{Repo: "acme/api", Path: dir + "/api"}, {Repo: "acme/web", Path: "/elsewhere/web"}}
	s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir + "/api", HistoryDir: "/home/flow/work/.history"},
		adapterkit.AgentState{Worktrees: wts})
	if want := []string{"/elsewhere/web", "/home/flow/work/.history"}; !slices.Equal(s.AdditionalDirectories, want) {
		t.Errorf("additional directories %v, want %v", s.AdditionalDirectories, want)
	}
	if s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir}, adapterkit.AgentState{}); s.AdditionalDirectories != nil {
		t.Errorf("without a history directory: %v", s.AdditionalDirectories)
	}
}

func TestStartSpec_mcpNote(t *testing.T) {
	t.Parallel()
	const dir = "/home/flow/work/.sessions/fix"
	wts := []event.WorktreeAdded{{Repo: "acme/api", Branch: "flow/fix", Path: dir + "/api", BaseRef: "origin/main"},
		{Repo: "acme/web", Branch: "flow/fix", Path: dir + "/web", BaseRef: "origin/main"}}
	layoutNote := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir}, adapterkit.AgentState{Worktrees: wts}).
		AppendSystemPrompt
	if layoutNote == "" || strings.Contains(layoutNote, "MCP") {
		t.Fatalf("no MCP command: note %q", layoutNote)
	}
	const exe = "/opt/flow/releases/1.2.3/flowd"
	if s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir + "/api"},
		adapterkit.AgentState{Worktrees: wts[:1]}); s.AppendSystemPrompt != "" || s.MCPServers != nil {
		t.Errorf("no MCP command, no layout note: note %q, servers %v", s.AppendSystemPrompt, s.MCPServers)
	}
	if s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir + "/api", MCPCommand: exe},
		adapterkit.AgentState{Worktrees: wts[:1]}); s.AppendSystemPrompt != adapterkit.FlowNote {
		t.Errorf("MCP command alone: note %q", s.AppendSystemPrompt)
	}
	if s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir, MCPCommand: exe},
		adapterkit.AgentState{Worktrees: wts}); s.AppendSystemPrompt != layoutNote+"\n\n"+adapterkit.FlowNote {
		t.Errorf("both: note %q", s.AppendSystemPrompt)
	}
}

// The start line names the attachments directory the sidecar reads a message's images from; none, no key.
func TestStartLine_attachmentsDir(t *testing.T) {
	t.Parallel()
	const dir = "/srv/flow-work/sessions/" + sid + "/attachments"
	line, err := claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", AttachmentsDir: dir},
		adapterkit.AgentState{}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(line, []byte(`"attachmentsDir":"`+dir+`"`)) {
		t.Errorf("start line %s", line)
	}
	line, err = claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w"}, adapterkit.AgentState{}))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(line, []byte("attachmentsDir")) {
		t.Errorf("start line without a directory %s", line)
	}
}

// The start line names flowd's socket for the Bash hook's admission; none, no key (and no hook).
func TestStartLine_admitSocket(t *testing.T) {
	t.Parallel()
	line, err := claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w",
		AdmitSocket: "/run/flow/flowd.sock"}, adapterkit.AgentState{}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(line, []byte(`"admitSocket":"/run/flow/flowd.sock"`)) {
		t.Errorf("start line %s", line)
	}
	line, err = claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w"}, adapterkit.AgentState{}))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(line, []byte("admitSocket")) {
		t.Errorf("start line without a socket %s", line)
	}
}

// The earlier usage per model goes out on a resume only; unknown, it is left out.
func TestStartLine_priorModelUsage(t *testing.T) {
	t.Parallel()
	c := 0.5
	for _, tc := range []struct {
		st   adapterkit.AgentState
		want string // "": no key
	}{
		{adapterkit.AgentState{Resume: true, PriorModelUsage: []event.ModelUsage{{Model: "m", InputTokens: 1,
			OutputTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 4, CostUSD: &c}}},
			`[{"model":"m","inputTokens":1,"outputTokens":2,"cacheReadTokens":3,"cacheWriteTokens":4,"costUsd":0.5}]`},
		{adapterkit.AgentState{Resume: true}, ""},
		{adapterkit.AgentState{PriorModelUsage: []event.ModelUsage{{Model: "m"}}}, ""},
	} {
		line, err := claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w"}, tc.st))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Data struct {
				PriorModelUsage json.RawMessage `json:"priorModelUsage"`
			} `json:"data"`
		}
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatal(err)
		}
		if string(got.Data.PriorModelUsage) != tc.want {
			t.Errorf("priorModelUsage %s, want %s", got.Data.PriorModelUsage, tc.want)
		}
	}
}

// The flow MCP server's environment names the session and its project; a session without a project gets the
// session's only, and an orchestrator's has the lead switch besides. The note is the same each way.
func TestStartSpec_mcpEnv(t *testing.T) {
	t.Parallel()
	const exe = "/opt/flow/releases/1.2.3/flowd"
	s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, MCPToken: "tok", ProjectID: "p1"},
		adapterkit.AgentState{})
	want := claude.MCPServer{Type: "stdio", Command: exe, Args: []string{"mcp"},
		Env: map[string]string{claude.MCPTokenVar: "tok", "BACKEND_SESSION_ID": sid, "BACKEND_PROJECT_ID": "p1"}}
	if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) || s.AppendSystemPrompt != adapterkit.FlowNote {
		t.Errorf("with a project: %+v, note %q", s.MCPServers, s.AppendSystemPrompt)
	}
	s = claude.NewStartSpec(claude.Session{ID: "other", Cwd: "/w", MCPCommand: exe}, adapterkit.AgentState{})
	want.Env = map[string]string{"BACKEND_SESSION_ID": "other"}
	if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) || s.AppendSystemPrompt != adapterkit.FlowNote {
		t.Errorf("without a project: %+v, note %q", s.MCPServers, s.AppendSystemPrompt)
	}
	s = claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Role: claude.RoleOrchestrator},
		adapterkit.AgentState{})
	want.Env = map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_LEAD": "1"}
	if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) || s.AppendSystemPrompt != adapterkit.FlowNote {
		t.Errorf("orchestrator: %+v, note %q", s.MCPServers, s.AppendSystemPrompt)
	}
	// A session a schedule started has the report switch; the lead switch wins over it.
	s = claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, ScheduleRun: true}, adapterkit.AgentState{})
	want.Env = map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_REPORT": "1"}
	if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) || s.AppendSystemPrompt != adapterkit.FlowNote {
		t.Errorf("schedule run: %+v, note %q", s.MCPServers, s.AppendSystemPrompt)
	}
	s = claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Role: claude.RoleOrchestrator,
		ScheduleRun: true}, adapterkit.AgentState{})
	want.Env = map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_LEAD": "1"}
	if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) {
		t.Errorf("orchestrator with a schedule run: %+v", s.MCPServers)
	}
}

// The session's settings layer is the shared base plus empty attribution texts, unless the owner kept Claude's
// attribution: then the key is absent and Claude Code's default applies. Nothing else: the agent language is in the
// owner's text only, never Claude Code's language key. Same bytes at every start.
func TestSettingsLayer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    claude.Session
		want string
	}{
		{"default: off", claude.Session{},
			`{"attribution":{"commit":"","pr":"","sessionUrl":false},"crossSessionInbound":"refuse","remoteControlAtStartup":false,"sandbox":{"enabled":false}}`},
		{"kept by the owner", claude.Session{Attribution: true}, `{"crossSessionInbound":"refuse","remoteControlAtStartup":false,"sandbox":{"enabled":false}}`},
		{"with owner text", claude.Session{OwnerPrompt: "# Preferences\n\nAnswer in German."},
			`{"attribution":{"commit":"","pr":"","sessionUrl":false},"crossSessionInbound":"refuse","remoteControlAtStartup":false,"sandbox":{"enabled":false}}`},
	} {
		got := claude.SettingsLayer(tc.s)
		if string(got) != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
		if again := claude.NewStartSpec(tc.s, adapterkit.AgentState{}).Settings; string(again) != string(got) {
			t.Errorf("%s: start spec carries %s", tc.name, again)
		}
	}
}

// The owner's text travels in its own field beside the environment note, never merged into it.
func TestStartSpec_ownerPromptBesideTheNote(t *testing.T) {
	t.Parallel()
	const dir = "/home/flow/work/.sessions/fix"
	wts := []event.WorktreeAdded{{Repo: "acme/api", Branch: "flow/fix", Path: dir + "/api", BaseRef: "origin/main"},
		{Repo: "acme/web", Branch: "flow/fix", Path: dir + "/web", BaseRef: "origin/main"}}
	owner := "# Preferences\n\nAnswer in German."
	s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir, OwnerPrompt: owner}, adapterkit.AgentState{Worktrees: wts})
	if s.OwnerPrompt != owner || s.AppendSystemPrompt == "" || strings.Contains(s.AppendSystemPrompt, "owner") {
		t.Errorf("note %q, owner %q", s.AppendSystemPrompt, s.OwnerPrompt)
	}
	if s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: dir + "/api"},
		adapterkit.AgentState{Worktrees: wts[:1]}); s.OwnerPrompt != "" || s.AppendSystemPrompt != "" {
		t.Errorf("nothing set: note %q, owner %q", s.AppendSystemPrompt, s.OwnerPrompt)
	}
}

// An orchestrator session's start line carries its role text, its subagents' definitions with the spec's models and
// efforts, and the policy for every other subagent.
func TestStartSpec_orchestratorRole(t *testing.T) {
	t.Parallel()
	s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", Role: claude.RoleOrchestrator,
		Agents: []flowdproto.AgentSpec{{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
			{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortHigh}}}, adapterkit.AgentState{})
	line, err := claude.StartLine("start-1", s)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data struct {
			RolePrompt string `json:"rolePrompt"`
			Agents     map[string]struct {
				Model  string `json:"model"`
				Effort string `json:"effort"`
			} `json:"agents"`
			SubagentPolicy struct {
				Inherit []string `json:"inherit"`
				Model   string   `json:"model"`
				Effort  string   `json:"effort"`
			} `json:"subagentPolicy"`
		} `json:"data"`
	}
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatal(err)
	}
	d := got.Data
	if !strings.HasPrefix(d.RolePrompt, "## Orchestrated session") || d.Agents["Explore"].Model != "claude-sonnet-5-5" ||
		d.Agents["implementer"].Effort != "high" || !slices.Equal(d.SubagentPolicy.Inherit, []string{"Plan"}) ||
		d.SubagentPolicy.Model != "opus" || d.SubagentPolicy.Effort != "medium" {
		t.Errorf("start line %s", line)
	}

	// The session's composition decides the role text and the subagents.
	o := claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", Role: claude.RoleOrchestrator,
		Composition: "orchestrated-opencode",
		Agents: []flowdproto.AgentSpec{{Name: "Explore", Model: "claude-sonnet-5-5"},
			{Name: "implementer", Model: "claude-opus-5-5"}}}, adapterkit.AgentState{})
	if !strings.Contains(o.RolePrompt, "YOUR worktree") || len(o.Agents) != 1 ||
		o.Agents["Explore"].Model != "claude-sonnet-5-5" || o.SubagentPolicy == nil {
		t.Errorf("orchestrated-opencode: prompt %q, agents %+v, policy %+v", o.RolePrompt, o.Agents, o.SubagentPolicy)
	}
}

// The real sidecar (sidecar/dist) accepts the start line and speaks the protocol. No message is sent, so the SDK's
// query never runs and Claude Code is never started; claudeExecutable points nowhere besides.
func TestRealSidecar_acceptsTheStartLine(t *testing.T) {
	t.Parallel()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "sidecar"))
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node:", err)
	}
	for _, p := range []string{"dist/main.js", "node_modules/@anthropic-ai/claude-agent-sdk"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Skip("sidecar not built:", err)
		}
	}
	env, _ := claude.Env([]string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin"}, event.ClaudeAuthSubscriptionLogin)
	spec := claude.NewStartSpec(claude.Session{ID: sid, Cwd: t.TempDir(), ClaudeExecutable: "/nonexistent/claude",
		SettingsPath: layout.Settings, Version: "test", MCPCommand: "/nonexistent/flowd", MCPToken: "x"},
		adapterkit.AgentState{Resume: true, PriorCostUSD: 1.25,
			PriorModelUsage: []event.ModelUsage{{Model: "m", InputTokens: 1}}, Model: "m", Mode: event.PermissionModeAuto,
			Worktrees: []event.WorktreeAdded{{Repo: "a/api", Branch: "flow/x", Path: "/nonexistent/x/api",
				BaseRef: "origin/main"}}})
	if !strings.HasPrefix(spec.AppendSystemPrompt, "The session's repositories") ||
		!strings.HasSuffix(spec.AppendSystemPrompt, "\n\n"+adapterkit.FlowNote) || len(spec.AdditionalDirectories) != 1 {
		t.Fatalf("start spec without the layout: %+v", spec)
	}
	start, err := claude.StartLine("start-1", spec)
	if err != nil {
		t.Fatal(err)
	}
	var in bytes.Buffer
	in.Write(start)
	for _, c := range []event.Command{
		command(t, "x1", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "m"}), // not a sidecar kind
		command(t, "s1", event.CmdSettingsSet, event.SettingsSet{Mode: event.PermissionModePlan}),
		command(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: "stop"}),
	} {
		b, _ := json.Marshal(c)
		in.Write(append(b, '\n'))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, filepath.Join(dir, "dist", "main.js"))
	cmd.Env, cmd.Dir, cmd.Stdin = env, t.TempDir(), &in
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("sidecar: %v\n%s", err, stderr.String())
	}
	var notices []string
	for line := range strings.Lines(out.String()) {
		d, err := claude.ParseDraft([]byte(strings.TrimSuffix(line, "\n")))
		if err != nil {
			t.Errorf("%v: %s", err, line)
			continue
		}
		if d.Kind == event.KindNotice {
			var n event.Notice
			_ = json.Unmarshal(d.Data, &n)
			notices = append(notices, n.Code+"/"+d.Cmd)
		}
	}
	if !slices.Equal(notices, []string{"sidecar_command_skipped/x1"}) {
		t.Errorf("notices %v (the start line must be accepted)\n%s", notices, stderr.String())
	}
}

// The end the adapter writes for a provider turn the sidecar died in is marked as that turn's, as the sidecar marks
// its own: a host that dropped the announcement for a turn of the owner's must not close that turn with it. The end
// of the owner's turn before it carries no mark.
func TestCrash_providerTurnEndIsMarked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env, _ := claude.Env(baseEnviron(), "")
	a := claude.New(claude.Config{
		Argv: []string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, filepath.Join(dir, "dump.jsonl")},
		Dir:  dir, Env: env,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeExecutable: layout.ClaudeCLI, SettingsPath: layout.Settings,
			Version: "1.2.3", MCPCommand: "/opt/flow/releases/1.2.3/flowd", MCPToken: "mcp-token"},
		State: func() adapterkit.AgentState { return adapterkit.AgentState{} },
		Log:   slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft, 64)
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, out) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	if err := a.Send(command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "self",
		Origin: event.MessageOriginUser})); err != nil {
		t.Fatal(err)
	}
	var ends []event.TurnEnded
	for len(ends) < 2 {
		select {
		case d := <-out:
			if d.Kind == event.KindTurnEnded {
				var te event.TurnEnded
				if err := json.Unmarshal(d.Data, &te); err != nil {
					t.Fatal(err)
				}
				ends = append(ends, te)
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("turn.ended drafts %+v, want two", ends)
		}
	}
	if ends[0].Origin != "" {
		t.Errorf("the owner's turn ended marked: %+v", ends[0])
	}
	if ends[1].Origin != event.TurnOriginProvider || ends[1].ErrorCode != adapterkit.CodeExited {
		t.Errorf("the provider turn ended %+v, want marked, adapter_exited", ends[1])
	}
}

// adapterRun runs an adapter on the fake sidecar without a host: the test sees every draft it forwards, and its
// journal.
type adapterRun struct {
	t       *testing.T
	a       *claude.Adapter
	out     chan event.EventDraft
	journal *syncBuffer
}

func newAdapterRun(t *testing.T) *adapterRun {
	t.Helper()
	dir := t.TempDir()
	env, _ := claude.Env(baseEnviron(), "")
	journal := &syncBuffer{}
	a := claude.New(claude.Config{
		Argv: []string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, filepath.Join(dir, "dump.jsonl")},
		Dir:  dir, Env: env,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeExecutable: layout.ClaudeCLI, SettingsPath: layout.Settings,
			Version: "1.2.3", MCPCommand: "/opt/flow/releases/1.2.3/flowd", MCPToken: "mcp-token"},
		State: func() adapterkit.AgentState { return adapterkit.AgentState{} },
		Log:   slog.New(slog.NewTextHandler(journal, nil)),
	})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft, 64)
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, out) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &adapterRun{t: t, a: a, out: out, journal: journal}
}

func (r *adapterRun) send(id, text string) {
	r.t.Helper()
	if err := r.a.Send(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser})); err != nil {
		r.t.Fatal(err)
	}
}

// until takes drafts until done says the last one completes the set, and returns them all.
func (r *adapterRun) until(done func(event.EventDraft) bool) []event.EventDraft {
	r.t.Helper()
	var got []event.EventDraft
	for {
		select {
		case d := <-r.out:
			got = append(got, d)
			if done(d) {
				return got
			}
		case <-time.After(60 * time.Second):
			r.t.Fatalf("drafts so far %s", raw(r.t, got))
		}
	}
}

func (r *adapterRun) waitJournal(s string) {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !strings.Contains(r.journal.String(), s) {
		if time.Now().After(deadline) {
			r.t.Fatalf("journal has no %q:\n%s", s, r.journal.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func kindIs(k event.EventKind) func(event.EventDraft) bool {
	return func(d event.EventDraft) bool { return d.Kind == k }
}

// A message.send reaches the sidecar after it announced a turn of its own: the host drops the announcement and the
// marked end, and the owner's turn stays open. The adapter must agree: when the sidecar then dies, the owner's
// message is reported as not run and its turn fails.
func TestCrash_afterStrayProviderEnd(t *testing.T) {
	t.Parallel()
	r := newAdapterRun(t)
	r.send("m1", "announce")
	r.until(kindIs(event.KindTurnStarted))
	r.send("m2", "marked-crash")
	var ends []event.TurnEnded
	got := r.until(func(d event.EventDraft) bool {
		if d.Kind != event.KindTurnEnded {
			return false
		}
		var te event.TurnEnded
		if err := json.Unmarshal(d.Data, &te); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, te)
		return te.Origin == ""
	})
	if len(ends) != 2 || ends[0].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.ended drafts %s, want the marked one forwarded, then the owner's turn's", raw(t, ends))
	}
	if ends[1].Outcome != event.TurnOutcomeError || ends[1].ErrorCode != adapterkit.CodeExited {
		t.Errorf("the owner's turn ended %+v, want error, adapter_exited", ends[1])
	}
	notRun := false
	for _, d := range got {
		if d.Kind != event.KindNotice {
			continue
		}
		var n event.Notice
		_ = json.Unmarshal(d.Data, &n)
		if n.Code == adapterkit.NoticeNotRun && n.Params["messageId"] == "m2" {
			notRun = true
		}
	}
	if !notRun {
		t.Errorf("no %s notice for m2 in %s", adapterkit.NoticeNotRun, raw(t, got))
	}
}

func (r *rig) steer(id, text string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer})); err != nil {
		r.t.Fatal(err)
	}
}

// sends counts the message.sends of a message the sidecars got.
func (r *rig) sends(id string) (steered, plain int) {
	for _, d := range r.dumped() {
		var m event.MessageSend
		if d.Type != "cmd" || d.Kind != string(event.CmdMessageSend) || json.Unmarshal(d.Data, &m) != nil || m.MessageID != id {
			continue
		}
		if m.WhenBusy == event.WhenBusySteer {
			steered++
		} else {
			plain++
		}
	}
	return steered, plain
}

// notRun are the messages the log says may not have run.
func notRun(evs []event.Event) []string {
	var out []string
	for _, e := range evs {
		var n event.Notice
		if e.Kind == event.KindNotice && json.Unmarshal(e.Data, &n) == nil && n.Code == adapterkit.NoticeNotRun {
			out = append(out, n.Params["messageId"])
		}
	}
	return out
}

// The sidecar dies with a steered message unread: only the turn's own message may not have run, the steered one runs
// next in a new sidecar.
func TestSteer_crash(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "steerable")
	r.steer("m2", "die")
	evs := r.waitKind(event.KindTurnStarted, 2)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn ended %+v", te)
	}
	if got := notRun(evs); !slices.Equal(got, []string{"m1"}) {
		t.Errorf("not run: %v", got)
	}
	if n := count(evs, event.KindMessageUser); n != 2 {
		t.Errorf("%d message.user", n)
	}
	waittest.For(t, "m2 sent again", func() bool { _, plain := r.sends("m2"); return plain > 0 })
	if steered, plain := r.sends("m2"); steered != 1 || plain != 1 {
		t.Errorf("m2 sent %d× steered, %d× plain", steered, plain)
	}
}

// Claude Code starts the steered message's turn by itself: that turn is the owner's, so a sidecar that dies in it
// ends it and names the message.
func TestSteer_lateStartThenCrash(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "steerable")
	r.steer("m2", "late")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te, _ := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn ended %+v", te)
	}
	if got := notRun(evs); !slices.Equal(got, []string{"m2"}) {
		t.Errorf("not run: %v", got)
	}
	if _, plain := r.sends("m2"); plain != 0 {
		t.Errorf("m2 sent again %d×", plain)
	}
}

// A removal reaches the sidecar only for a message it holds.
func TestSteer_remove(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "steerable")
	r.steer("m2", "hold")
	if _, err := r.h.Command(command(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindMessageDequeued, 1)
	if n := count(evs, event.KindMessageUser); n != 1 {
		t.Errorf("%d message.user", n)
	}
	a := newAdapterRun(t)
	a.send("m1", "steerable")
	for _, c := range []event.Command{
		command(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m9"}), // the fake would hand it back
		command(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "read", WhenBusy: event.WhenBusySteer}),
	} {
		_ = a.a.Send(c)
	}
	for _, d := range a.until(kindIs(event.KindMessageUser)) {
		if d.Kind == event.KindMessageQueued {
			t.Errorf("the sidecar was told to remove a message it does not hold: %s", d.Data)
		}
	}
}

// A steered message carries the context of the bash-mode commands before it. Handed back unread, the context goes with
// the next message instead, once.
func TestSteer_shellContext(t *testing.T) {
	t.Parallel()
	r := newRig(t, opts{})
	r.send("m1", "steerable")
	r.waitCmds("message.send", 1)
	r.shell("sh1", "echo out")
	r.waitKind(event.KindToolFinished, 1)
	const context = "<bash-input>echo out</bash-input>\n<bash-stdout>out\n</bash-stdout><bash-stderr></bash-stderr>\n\n"
	sent := func(n int, want string) {
		t.Helper()
		var m event.MessageSend
		if err := json.Unmarshal(r.waitCmds("message.send", n)[n-1].Data, &m); err != nil || m.Text != want {
			t.Errorf("message %d to Claude Code %q, want %q (%v)", n, m.Text, want, err)
		}
	}
	r.steer("m2", "hold")
	sent(2, context+"hold")
	if _, err := r.h.Command(command(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindMessageDequeued, 1)
	r.steer("m3", "hold")
	sent(3, context+"hold")
	r.steer("m4", "hold")
	sent(4, "hold")
}

// With no turn open, or one Claude Code began by itself, the sidecar never gets the message: it goes back.
func TestSteer_tooLateForTheSidecar(t *testing.T) {
	t.Parallel()
	for text, last := range map[string]event.EventKind{"hello": event.KindTurnEnded, "announce": event.KindTurnStarted} {
		r := newAdapterRun(t)
		r.send("m1", text)
		r.until(kindIs(last))
		_ = r.a.Send(command(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "die",
			WhenBusy: event.WhenBusySteer}))
		got := r.until(kindIs(event.KindMessageQueued))
		if d := got[len(got)-1]; string(d.Data) != `{"messageId":"m2"}` {
			t.Errorf("%s: draft %s", text, d.Data)
		}
	}
}

// taskEnds are the task.ended drafts among drafts, by task id; a second end of a task fails the test.
func taskEnds(t *testing.T, drafts []event.EventDraft) map[string]event.EventDraft {
	t.Helper()
	out := map[string]event.EventDraft{}
	for _, d := range drafts {
		if d.Kind != event.KindTaskEnded {
			continue
		}
		var e event.TaskEnded
		if err := json.Unmarshal(d.Data, &e); err != nil {
			t.Fatal(err)
		}
		if _, dup := out[e.TaskID]; dup {
			t.Errorf("task %s ended twice", e.TaskID)
		}
		out[e.TaskID] = d
	}
	return out
}

// passedEnds are the task ids of the task_notification pass-throughs among drafts.
func passedEnds(t *testing.T, drafts []event.EventDraft) []string {
	t.Helper()
	var out []string
	for _, d := range drafts {
		if d.Kind != event.KindProviderPassthrough {
			continue
		}
		var p event.ProviderPassthrough
		if err := json.Unmarshal(d.Data, &p); err != nil {
			t.Fatal(err)
		}
		if p.Name != "system/task_notification" {
			continue
		}
		var m struct {
			TaskID string `json:"task_id"`
		}
		_ = json.Unmarshal(p.Raw, &m)
		out = append(out, m.TaskID)
	}
	return out
}

// The background tasks die with a sidecar process that goes between turns: each one that is work, started and did
// not end by itself gets a stopped task.ended on its call's row; an ambient task, one never started and one that
// reported its own end get none, and nor does any after the sidecar wrote the ends itself. An end of a task never
// started passes through.
func TestCrash_backgroundTasksEnded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		// passed: the task_notification pass-throughs (the ends of tasks the adapter never saw start).
		passed []string
	}{
		{"tasks", nil},
		{"tasks-ended", []string{"bash_2"}},
		{"tasks-reported", []string{"bash_2"}},
	} {
		t.Run(c.text, func(t *testing.T) {
			t.Parallel()
			r := newAdapterRun(t)
			r.send("m1", c.text)
			got := r.until(kindIs(event.KindTurnEnded))
			r.waitJournal("sidecar ended")
			// Run handles the next message only once ended is done: everything it forwards comes before.
			r.send("m2", "hello")
			got = append(got, r.until(kindIs(event.KindTurnEnded))...)
			ends := taskEnds(t, got)
			if len(ends) != 1 {
				t.Fatalf("task ends %s, want bash_1's alone", raw(t, ends))
			}
			d, ok := ends["bash_1"]
			if !ok {
				t.Fatalf("no end for bash_1 in %s", raw(t, got))
			}
			var e event.TaskEnded
			_ = json.Unmarshal(d.Data, &e)
			if e.Status != event.TaskEndStatusStopped || d.ParentTool != "toolu_bash_1" {
				t.Errorf("end of bash_1 %+v on %q, want stopped on toolu_bash_1", e, d.ParentTool)
			}
			if p := passedEnds(t, got); !slices.Equal(p, c.passed) {
				t.Errorf("task_notification pass-throughs %v, want %v", p, c.passed)
			}
		})
	}
}
