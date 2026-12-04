package claude_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// shellRig is newRig with a time limit for the user's shell commands.
func shellRig(t *testing.T, timeout time.Duration) *rig {
	t.Helper()
	dir := t.TempDir()
	logPath, dump := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "dump.jsonl")
	env, _ := claude.Env(baseEnviron(), "")
	journal := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(journal, nil))
	var h *host.Host
	a := claude.New(claude.Config{
		Argv: []string{os.Args[0], "-test.run=^TestFakeSidecar$", "--", fakeMarker, dump}, Dir: dir, Env: env,
		Session: claude.Session{ID: sid, Cwd: dir, ClaudeExecutable: layout.ClaudeCLI, SettingsPath: layout.Settings,
			Version: "1.2.3"},
		State:        func() adapterkit.AgentState { return h.AgentState() },
		Log:          log,
		ShellTimeout: timeout,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "demo", Provider: event.ProviderClaude,
		Model: "claude-opus-5-5", Mode: event.PermissionModeAsk, ModeCap: event.PermissionModeAuto}, Dir: dir}
	var err error
	h, err = host.New(host.Config{Spec: spec, LogPath: logPath, Adapter: a, Version: "1.2.3", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, h: h, logPath: logPath, dump: dump, journal: journal, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	return r
}

func (r *rig) shell(id, line string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdShellRun, event.ShellRun{RunID: id, Command: line})); err != nil {
		r.t.Fatal(err)
	}
}

// toolRows are the log's tool.started and tool.finished of a tool id.
func toolRows(t *testing.T, evs []event.Event, id string) (start event.ToolStarted, startEv event.Event,
	end event.ToolFinished, endEv event.Event) {
	t.Helper()
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted:
			var p event.ToolStarted
			if json.Unmarshal(e.Data, &p) == nil && p.ToolID == id {
				start, startEv = p, e
			}
		case event.KindToolFinished:
			var p event.ToolFinished
			if json.Unmarshal(e.Data, &p) == nil && p.ToolID == id {
				end, endEv = p, e
			}
		}
	}
	return
}

// A user command runs without a sidecar and outside any turn: its tool rows are the user's, it never sees the Claude
// credential, and what it printed goes to Claude Code ahead of the next message, which the log keeps as written.
func TestShell_runsWithoutSidecarAndHandsItsOutputOn(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "echo out; echo err >&2; env; exit 3")
	evs := r.waitKind(event.KindToolFinished, 1)
	start, startEv, end, endEv := toolRows(t, evs, "shell-sh1")
	if start.Origin != event.ToolOriginUser || start.Kind != event.ToolKindBash || start.Name != "Bash" ||
		start.Command != "echo out; echo err >&2; env; exit 3" || startEv.Turn != "" || startEv.Cmd != "sh1" {
		t.Errorf("tool.started %+v turn %q cmd %q", start, startEv.Turn, startEv.Cmd)
	}
	if end.Status != event.ToolStatusError || end.Result == nil || end.Result.ExitCode != 3 || endEv.Turn != "" ||
		endEv.Cmd != "sh1" || !strings.HasPrefix(end.Output, "out\n") || !strings.Contains(end.Output, "err\n") {
		t.Errorf("tool.finished %+v turn %q cmd %q", end, endEv.Turn, endEv.Cmd)
	}
	if strings.Contains(end.Output, claude.OAuthTokenVar) || strings.Contains(end.Output, "oauth-token") {
		t.Error("the user's shell saw the Claude credential")
	}
	if !strings.Contains(end.Output, "SHELL=/bin/bash") {
		t.Errorf("no SHELL in the user's shell: %s", end.Output)
	}
	if n := count(evs, event.KindTurnStarted) + count(evs, event.KindMessageUser); n != 0 {
		t.Errorf("a shell run wrote %d turn or message rows", n)
	}
	if len(r.starts()) != 0 {
		t.Error("a shell run started the sidecar")
	}

	r.send("m1", "hello")
	sent := r.waitCmds("message.send", 1)
	var m event.MessageSend
	_ = json.Unmarshal(sent[0].Data, &m)
	if !strings.HasPrefix(m.Text, "<bash-input>echo out; echo err >&2; env; exit 3</bash-input>\n<bash-stdout>out\n") ||
		!strings.Contains(m.Text, "</bash-stdout><bash-stderr>err\n</bash-stderr>\n\nhello") {
		t.Errorf("message to Claude Code %q", m.Text)
	}
	for _, e := range r.events() {
		if e.Kind == event.KindMessageUser {
			var u event.UserMessage
			_ = json.Unmarshal(e.Data, &u)
			if u.Text != "hello" {
				t.Errorf("message.user %q, want the user's own text", u.Text)
			}
		}
	}
}

// While a turn runs a user command still runs outside it; an interrupt ends both, and Claude Code hears that the
// command was killed with the next message, only once.
func TestShell_interruptKillsDuringATurn(t *testing.T) {
	r := shellRig(t, 0)
	r.send("m1", "wait")
	r.waitKind(event.KindTurnStarted, 1)
	r.waitCmds("message.send", 1)
	r.shell("sh1", "echo started; sleep 30")
	evs := r.waitKind(event.KindToolStarted, 1)
	if _, startEv, _, _ := toolRows(t, evs, "shell-sh1"); startEv.Turn != "" {
		t.Errorf("a user command inside turn %q", startEv.Turn)
	}
	time.Sleep(100 * time.Millisecond)
	t0 := time.Now()
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindToolFinished, 1)
	if d := time.Since(t0); d > 4*time.Second {
		t.Errorf("the kill took %v", d)
	}
	_, _, end, endEv := toolRows(t, evs, "shell-sh1")
	if end.Status != event.ToolStatusInterrupted || endEv.Turn != "" || !strings.Contains(end.Output, "started") {
		t.Errorf("killed command %+v turn %q", end, endEv.Turn)
	}
	r.waitKind(event.KindTurnEnded, 1)
	r.shell("sh2", "echo second")
	r.waitKind(event.KindToolFinished, 2)
	r.send("m2", "hello")
	sent := r.waitCmds("message.send", 2)
	var m event.MessageSend
	_ = json.Unmarshal(sent[1].Data, &m)
	want := "<bash-input>echo started; sleep 30</bash-input>\n<bash-stdout>started\n</bash-stdout>" +
		"<bash-stderr>Command was killed</bash-stderr>\n" +
		"<bash-input>echo second</bash-input>\n<bash-stdout>second\n</bash-stdout><bash-stderr></bash-stderr>\n\nhello"
	if m.Text != want {
		t.Errorf("message after two commands\n got %q\nwant %q", m.Text, want)
	}
}

// With no turn open an interrupt still reaches the adapter while a user command runs, and the time limit ends one
// as an interrupt does.
func TestShell_interruptWithoutTurnAndTimeout(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "sleep 30")
	r.waitKind(event.KindToolStarted, 1)
	time.Sleep(100 * time.Millisecond)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, _, end, _ := toolRows(t, evs, "shell-sh1"); end.Status != event.ToolStatusInterrupted {
		t.Errorf("interrupt without a turn: %+v", end)
	}

	r = shellRig(t, 300*time.Millisecond)
	r.shell("sh2", "sleep 30")
	evs = r.waitKind(event.KindToolFinished, 1)
	if _, _, end, _ := toolRows(t, evs, "shell-sh2"); end.Status != event.ToolStatusInterrupted ||
		end.Result == nil || end.Result.ExitCode != 128+15 {
		t.Errorf("timed out command %+v", end)
	}
}

// Output past the bound keeps its head and tail.
func TestShell_outputBounded(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "echo first; head -c 200000 /dev/zero | tr '\\0' x; echo; echo last")
	evs := r.waitKind(event.KindToolFinished, 1)
	_, _, end, _ := toolRows(t, evs, "shell-sh1")
	if end.Status != event.ToolStatusOk || !end.OutputTruncated || len(end.Output) > adapterkit.Cap ||
		!strings.HasPrefix(end.Output, "first\n") || !strings.HasSuffix(end.Output, "last\n") {
		t.Errorf("bounded output: status %s truncated %v len %d", end.Status, end.OutputTruncated, len(end.Output))
	}
}
