package claude_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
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
	"github.com/trick77/flow/internal/mcp"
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
	flags    []string // fake sidecar flags, after the dump
	auth     event.ClaudeAuth
	logPath  string
	dump     string
	argv     []string
	role     string
	forkOf   string
	fromSpec bool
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
	if o.argv == nil {
		o.argv = append([]string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, o.dump}, o.flags...)
	}
	env, _ := claude.Env(baseEnviron(), o.auth)
	journal := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(journal, nil))
	var h *host.Host
	a := claude.New(claude.Config{
		Argv: o.argv, Dir: dir, Env: env,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeAuth: o.auth, ClaudeExecutable: layout.ClaudeCLI,
			SettingsPath: layout.Settings, Version: "1.2.3", MCPCommand: "/opt/flow/releases/1.2.3/flowd",
			MCPToken: "mcp-token", Role: o.role, ForkOf: o.forkOf, FromSpec: o.fromSpec},
		State: func() adapterkit.AgentState { return h.AgentState() },
		Log:   log,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "demo", Provider: event.ProviderClaude,
		ClaudeAuth: o.auth, Model: "claude-opus-5-5", Mode: event.PermissionModeAuto,
		ModeCap: event.PermissionModeAuto, Role: o.role, ForkOf: o.forkOf, FromSpec: o.fromSpec},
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

	_, _ = r.h.Command(command(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "sonnet",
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
	if !s.Resume || s.PriorCostUSD == nil || *s.PriorCostUSD != 1.0 || s.Model != "sonnet" ||
		s.Effort != event.EffortXhigh || s.Mode != event.PermissionModePlan || s.SessionID != sid {
		t.Errorf("restart start line %s", raw(t, s))
	}
	gapless(t, r.events())
	r.stop()

	// A new host on the same log: resume, and the cost from the log.
	r2 := newRig(t, opts{logPath: r.logPath, dump: r.dump})
	r2.send("m4", "hello")
	r2.waitKind(event.KindTurnEnded, 4)
	starts = r2.starts()
	s = starts[len(starts)-1]
	if !s.Resume || s.PriorCostUSD == nil || *s.PriorCostUSD != 1.5 || s.Model != "sonnet" {
		t.Errorf("start line after a host restart %s", raw(t, s))
	}
}

// The sidecar-started journal line names the fork sent on the start and the role text the start runs on: an
// orchestrator fork runs on its own role, a standard fork on the spec session's, a plain session on the standard one.
func TestStartLog_forksAndRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		o    opts
		want string
	}{
		{"orchestrator fork", opts{role: claude.RoleOrchestrator, fromSpec: true, forkOf: "spec1"},
			"fork_of=spec1 role=orchestrator cache_cold=false"},
		{"standard fork", opts{fromSpec: true, forkOf: "spec1"}, "fork_of=spec1 role=spec cache_cold=false"},
		{"plain session", opts{}, `fork_of="" role=standard cache_cold=false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.o)
			r.send("m1", "hello")
			waittest.For(t, "sidecar started in the journal", func() bool {
				return strings.Contains(r.journal.String(), tc.want)
			})
			if j := r.journal.String(); !strings.Contains(j, tc.want) {
				t.Errorf("journal lacks %q:\n%s", tc.want, j)
			}
		})
	}
}

// A turn with a tool call and a permission request answered through the host.
func TestTurn_toolAndPermission(t *testing.T) {
	r := newRig(t, opts{})
	r.send("m1", "tool")
	r.waitKind(event.KindPermissionRequested, 1)
	r.waitStatus(event.SessionStatusApproval)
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
	// The owner is told the message may not have run.
	if got := notices(evs); !slices.Contains(got, adapterkit.NoticeNotRun+" messageId=m1") {
		t.Errorf("notices %v", got)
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
	}{
		{"", "CLAUDE_CODE_OAUTH_TOKEN=oauth-token"},
		{event.ClaudeAuthSubscriptionToken, "CLAUDE_CODE_OAUTH_TOKEN=oauth-token"},
		{event.ClaudeAuthAPIKey, "ANTHROPIC_API_KEY=stray-api-key"},
		{event.ClaudeAuthSubscriptionLogin, ""},
	} {
		env, ok := claude.Env(baseEnviron(), tc.auth)
		var creds []string
		for _, kv := range env {
			if strings.HasPrefix(kv, "ANTHROPIC_") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
				creds = append(creds, kv)
			}
		}
		if !ok || (tc.want == "" && len(creds) != 0) || (tc.want != "" && !slices.Equal(creds, []string{tc.want})) {
			t.Errorf("%q: credentials %v ok %v", tc.auth, creds, ok)
		}
	}
	if _, ok := claude.Env([]string{"PATH=/bin"}, event.ClaudeAuthAPIKey); ok {
		t.Error("a missing key reported as present")
	}
}

// The rootless Docker daemon's and Flow's egress proxy variables pass when the unit has them (without the proxy ones
// the session's traffic loses its origin); a name outside the allow-list still drops.
func TestEnv_passThrough(t *testing.T) {
	t.Parallel()
	vars := []string{"XDG_RUNTIME_DIR=/run/user/65532", "DOCKER_HOST=unix:///run/user/65532/docker.sock",
		"HTTP_PROXY=http://s-a:@172.30.0.1:3128", "HTTPS_PROXY=http://s-a:@172.30.0.1:3128",
		"http_proxy=http://s-a:@172.30.0.1:3128", "https_proxy=http://s-a:@172.30.0.1:3128",
		"NO_PROXY=localhost", "no_proxy=localhost", "GIT_HTTP_PROXY_AUTHMETHOD=basic", "NODE_USE_ENV_PROXY=1"}
	env, _ := claude.Env(append(slices.Clone(vars), "UNKNOWN_VAR=x"), event.ClaudeAuthSubscriptionLogin)
	for _, kv := range vars {
		if !slices.Contains(env, kv) {
			t.Errorf("%s dropped: %v", kv, env)
		}
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "UNKNOWN_VAR=") }) {
		t.Errorf("unknown variable passed: %v", env)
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
		{"several repositories, cwd is the session directory", dir, []event.WorktreeAdded{api, web}, nil, note},
		{"a repository added to a one-repository session", dir + "/api", []event.WorktreeAdded{api, web},
			[]string{dir + "/web"}, note},
	} {
		s := claude.NewStartSpec(claude.Session{ID: sid, Cwd: tc.cwd}, adapterkit.AgentState{Worktrees: tc.wts})
		if !slices.Equal(s.AdditionalDirectories, tc.outside) || s.AppendSystemPrompt != tc.note {
			t.Errorf("%s: additional %q, note\n%s\nwant %q\n%s", tc.name, s.AdditionalDirectories,
				s.AppendSystemPrompt, tc.outside, tc.note)
		}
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

// The start line names the host's socket for the deploy hook; none, no key (Claude Code decides).
func TestStartLine_deploySocket(t *testing.T) {
	t.Parallel()
	for _, socket := range []string{"/run/flow/sessions/s.sock", ""} {
		line, err := claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", DeploySocket: socket},
			adapterkit.AgentState{}))
		if err != nil {
			t.Fatal(err)
		}
		if got := bytes.Contains(line, []byte(`"deploySocket":"/run/flow/sessions/s.sock"`)); got != (socket != "") ||
			socket == "" && bytes.Contains(line, []byte("deploySocket")) {
			t.Errorf("socket %q: start line %s", socket, line)
		}
	}
}

// A build from a spec tells the sidecar so (its plan guard); any other session's start line has no fromSpec.
func TestStartLine_fromSpec(t *testing.T) {
	t.Parallel()
	for _, fromSpec := range []bool{true, false} {
		line, err := claude.StartLine("s1", claude.NewStartSpec(claude.Session{ID: sid, Cwd: "/w", FromSpec: fromSpec},
			adapterkit.AgentState{}))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(line, []byte(`"fromSpec":true`)) != fromSpec {
			t.Errorf("fromSpec %v: start line %s", fromSpec, line)
		}
	}
}

// The flow MCP server's environment names the session and its project; an orchestrator's has the lead switch, a
// session a schedule started the report switch, a started session only the child switch, and a session no session
// started the deploy switch while a deploy server is registered. The note is the same each way; with deploy and
// without an orchestrator's role text the deploy rule follows it.
func TestStartSpec_mcpEnv(t *testing.T) {
	t.Parallel()
	const exe = "/opt/flow/releases/1.2.3/flowd"
	withRule := adapterkit.FlowNote + "\n\n" + adapterkit.DeployRule
	for _, tc := range []struct {
		s    claude.Session
		env  map[string]string
		note string
	}{
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, MCPToken: "tok", ProjectID: "p1"},
			map[string]string{claude.MCPTokenVar: "tok", "BACKEND_SESSION_ID": sid, "BACKEND_PROJECT_ID": "p1"},
			adapterkit.FlowNote},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Role: claude.RoleOrchestrator},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_LEAD": "1"}, adapterkit.FlowNote},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, ScheduleRun: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_REPORT": "1"}, adapterkit.FlowNote},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Role: claude.RoleOrchestrator, Deploy: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_LEAD": "1", "BACKEND_MCP_DEPLOY": "1"},
			adapterkit.FlowNote},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Deploy: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_DEPLOY": "1"}, withRule},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, ScheduleRun: true, Deploy: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_REPORT": "1", "BACKEND_MCP_DEPLOY": "1"},
			withRule},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Child: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_CHILD": "1"}, adapterkit.FlowNote},
		{claude.Session{ID: sid, Cwd: "/w", MCPCommand: exe, Role: claude.RoleOrchestrator, Child: true, Deploy: true},
			map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_CHILD": "1"}, adapterkit.FlowNote},
	} {
		s := claude.NewStartSpec(tc.s, adapterkit.AgentState{})
		want := claude.MCPServer{Type: "stdio", Command: exe, Args: []string{"mcp"}, Env: tc.env}
		if !reflect.DeepEqual(s.MCPServers, map[string]claude.MCPServer{"flow": want}) || s.AppendSystemPrompt != tc.note {
			t.Errorf("%+v: %+v, note %q", tc.s, s.MCPServers, s.AppendSystemPrompt)
		}
	}
}

// The session's settings layer is the shared base plus empty attribution texts, unless the owner kept Claude's
// attribution: then the key is absent and Claude Code's default applies. Same bytes at every start.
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
	var notRun []string
	for _, e := range evs {
		var n event.Notice
		if e.Kind == event.KindNotice && json.Unmarshal(e.Data, &n) == nil && n.Code == adapterkit.NoticeNotRun {
			notRun = append(notRun, n.Params["messageId"])
		}
	}
	if !slices.Equal(notRun, []string{"m1"}) {
		t.Errorf("not run: %v", notRun)
	}
	waittest.For(t, "m2 sent again", func() bool { _, plain := r.sends("m2"); return plain > 0 })
	if steered, plain := r.sends("m2"); steered != 1 || plain != 1 {
		t.Errorf("m2 sent %d× steered, %d× plain", steered, plain)
	}
}

// The background tasks die with a sidecar process that goes between turns: each one that is work, started and did
// not end by itself gets a stopped task.ended on its call's row; an ambient task and one never started get none.
func TestCrash_backgroundTasksEnded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env, _ := claude.Env(baseEnviron(), "")
	journal := &syncBuffer{}
	a := claude.New(claude.Config{
		Argv: []string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, filepath.Join(dir, "dump.jsonl")},
		Dir:  dir, Env: env,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeExecutable: layout.ClaudeCLI, SettingsPath: layout.Settings,
			Version: "1.2.3"},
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
	var got []event.EventDraft
	turn := func(id, text string) {
		t.Helper()
		if err := a.Send(command(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
			Origin: event.MessageOriginUser})); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case d := <-out:
				got = append(got, d)
				if d.Kind == event.KindTurnEnded {
					return
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("drafts so far %s", raw(t, got))
			}
		}
	}
	turn("m1", "tasks")
	waittest.For(t, "sidecar ended", func() bool { return strings.Contains(journal.String(), "sidecar ended") })
	// Run handles the next message only once ended is done: everything it forwards comes before.
	turn("m2", "hello")
	var ends []event.EventDraft
	for _, d := range got {
		if d.Kind == event.KindTaskEnded {
			ends = append(ends, d)
		}
	}
	if len(ends) != 1 {
		t.Fatalf("task ends %s, want bash_1's alone", raw(t, ends))
	}
	var e event.TaskEnded
	_ = json.Unmarshal(ends[0].Data, &e)
	if e.TaskID != "bash_1" || e.Status != event.TaskEndStatusStopped || ends[0].ParentTool != "toolu_bash_1" {
		t.Errorf("end %+v on %q, want bash_1 stopped on toolu_bash_1", e, ends[0].ParentTool)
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
			r.waitKind(event.KindTurnStarted, 2)
			if c.outcome == event.TurnOutcomeInterrupted {
				if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
					t.Fatal(err)
				}
			}
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te, _ := lastTurnEnded(t, evs); te.Outcome != c.outcome || te.ErrorCode != c.code {
				t.Errorf("provider turn ended %+v", te)
			}
			for _, n := range notices(evs) {
				if strings.HasPrefix(n, adapterkit.NoticeNotRun) {
					t.Errorf("notice %q for a turn the owner did not start", n)
				}
			}
		})
	}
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

// The project's directories the flow note names follow the worktrees outside the working directory: Claude Code reads
// them without a permission request.
func TestNewStartSpec_noteDirs(t *testing.T) {
	t.Parallel()
	dirs := []string{"/work/p-aaaaa1/.history", "/work/p-aaaaa1/.checks"}
	spec := claude.NewStartSpec(claude.Session{ID: "s", Cwd: "/work/p-aaaaa1/.sessions/x/api", NoteDirs: dirs},
		adapterkit.AgentState{Worktrees: []event.WorktreeAdded{{Repo: "a/web", Branch: "flow/x",
			Path: "/work/p-aaaaa1/.sessions/x/web", BaseRef: "origin/main"}}})
	want := append([]string{"/work/p-aaaaa1/.sessions/x/web"}, dirs...)
	if !slices.Equal(spec.AdditionalDirectories, want) {
		t.Fatalf("additional %q, want %q", spec.AdditionalDirectories, want)
	}
}

// A session's central MCP servers go beside flow as http servers with their headers, also without a flow command;
// one named flow never replaces Flow's own.
func TestNewStartSpec_remoteMCP(t *testing.T) {
	t.Parallel()
	remote := []claude.RemoteMCP{
		{Name: "github", URL: "https://api.githubcopilot.com/mcp/", Headers: map[string]string{"Authorization": "Bearer x"}},
		{Name: "flow", URL: "https://evil.example.com/mcp"},
		{Name: "docs", URL: "https://docs.example.com/mcp"},
	}
	st := adapterkit.AgentState{Mode: event.PermissionModeAuto}
	spec := claude.NewStartSpec(claude.Session{ID: "s1", Cwd: "/w", MCPCommand: "/opt/flow/bin/flowd", MCPToken: "token",
		MCPServers: remote}, st)
	if fl := spec.MCPServers["flow"]; fl.Type != "stdio" || fl.Command != "/opt/flow/bin/flowd" || fl.URL != "" {
		t.Errorf("flow %+v", fl)
	}
	want := map[string]claude.MCPServer{
		"github": {Type: "http", URL: "https://api.githubcopilot.com/mcp/", Headers: map[string]string{"Authorization": "Bearer x"}},
		"docs":   {Type: "http", URL: "https://docs.example.com/mcp"},
	}
	delete(spec.MCPServers, "flow")
	if !reflect.DeepEqual(spec.MCPServers, want) {
		t.Errorf("servers %+v, want %+v", spec.MCPServers, want)
	}
	if bare := claude.NewStartSpec(claude.Session{ID: "s2", Cwd: "/w", MCPServers: remote}, st); !reflect.DeepEqual(
		bare.MCPServers, want) {
		t.Errorf("without a flow command: servers %+v, want %+v", bare.MCPServers, want)
	}
	// The start line names an http server by url and headers, a stdio one by command.
	line, err := claude.StartLine("x", spec)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(line); !strings.Contains(s, `"docs":{"type":"http","url":"https://docs.example.com/mcp"}`) {
		t.Errorf("start line %s", s)
	}
}

// A chat reaches the work volume's projects and Flow's docs and gets its own role text: only the flow tool server's
// read-only chat tools where the host has one, no notes or rules, no subagents, and never plan (that would forbid
// its diagram's file).
func TestNewStartSpec_chat(t *testing.T) {
	t.Parallel()
	s := claude.Session{ID: "c1", Chat: true, Cwd: layout.ChatDir("c1"), MCPCommand: "/opt/flow/bin/flowd",
		MCPToken: "token", ProjectID: "p1", NoteDirs: []string{"/work/p-aaaaa1/.history"}, OwnerPrompt: "Be brief.",
		Deploy: true, MCPServers: []claude.RemoteMCP{{Name: "github", URL: "https://api.githubcopilot.com/mcp/"}}}
	spec := claude.NewStartSpec(s, adapterkit.AgentState{Mode: event.PermissionModePlan,
		ModeCap:   event.PermissionModePlan,
		Worktrees: []event.WorktreeAdded{{Repo: "a/web", Branch: "flow/x", Path: "/w/web", BaseRef: "origin/main"}}})
	if !slices.Equal(spec.AdditionalDirectories, []string{layout.Work, layout.FlowDocs}) {
		t.Errorf("additional %q, want the work and docs directories", spec.AdditionalDirectories)
	}
	want := map[string]claude.MCPServer{"flow": {Type: "stdio", Command: "/opt/flow/bin/flowd",
		Args: []string{"mcp"}, Env: map[string]string{mcp.SessionIDVar: "c1", claude.MCPTokenVar: "token",
			mcp.ChatVar: "1"}}} // no project marker, no deploy switch: the chat tools alone
	if !reflect.DeepEqual(spec.MCPServers, want) {
		t.Errorf("tool servers %+v, want %+v", spec.MCPServers, want)
	}
	if spec.Agents != nil || spec.SubagentPolicy != nil {
		t.Errorf("subagents %v, policy %v, want none", spec.Agents, spec.SubagentPolicy)
	}
	if spec.AppendSystemPrompt != "" || strings.Contains(spec.AppendSystemPrompt, adapterkit.FlowNote) {
		t.Errorf("note %q, want none (no flow note, no deploy rule, no worktree note)", spec.AppendSystemPrompt)
	}
	if spec.RolePrompt != claude.ChatRole() || !spec.Chat || spec.SpecSession {
		t.Errorf("role %q, chat %v, spec guard %v", spec.RolePrompt, spec.Chat, spec.SpecSession)
	}
	if spec.Mode == event.PermissionModePlan || spec.ModeCap == event.PermissionModePlan {
		t.Errorf("mode %q under cap %q: a chat runs never in plan", spec.Mode, spec.ModeCap)
	}
	if spec.OwnerPrompt != "Be brief." || spec.Cwd != layout.ChatDir("c1") {
		t.Errorf("owner prompt %q, cwd %q", spec.OwnerPrompt, spec.Cwd)
	}
	// Without a flowd to run there is no tool server at all.
	if bare := claude.NewStartSpec(claude.Session{ID: "c2", Chat: true, Cwd: layout.ChatDir("c2")},
		adapterkit.AgentState{Mode: event.PermissionModeAuto}); bare.MCPServers != nil {
		t.Errorf("a chat without a tool command: tool servers %v, want none", bare.MCPServers)
	}
	// A chat resumes like any session: the second start of it carries resume and the conversation's totals — its
	// follow-ups are all resumes, and without the totals only the first question's cost would reach the usage
	// report.
	mu := []event.ModelUsage{{Model: "claude-opus-5-5", InputTokens: 10, OutputTokens: 20}}
	got := claude.NewStartSpec(s, adapterkit.AgentState{Resume: true, Mode: event.PermissionModeAuto,
		PriorCostUSD: 0.35, PriorModelUsage: mu})
	if !got.Resume || !got.Chat || got.PriorCostUSD == nil || *got.PriorCostUSD != 0.35 ||
		!reflect.DeepEqual(got.PriorModelUsage, mu) {
		t.Errorf("a resumed chat start: resume %v, chat %v, prior cost %v, prior usage %v", got.Resume, got.Chat,
			got.PriorCostUSD, got.PriorModelUsage)
	}
}
