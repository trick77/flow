package claude_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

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
		Model: "claude-opus-5-5", Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto}, Dir: dir}
	var err error
	h, err = openHost(t, host.Config{Spec: spec, LogPath: logPath, Adapter: a, Version: "1.2.3", Log: log})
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
	t.Parallel()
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

// While a turn runs a user command still runs outside it; a plain interrupt ends the turn only, a stop of the shells
// kills the command, and Claude Code hears that it was killed with the next message, only once.
func TestShell_plainInterruptLeavesItShellsStopKills(t *testing.T) {
	r := shellRig(t, 0)
	r.send("m1", "wait")
	r.waitKind(event.KindTurnStarted, 1)
	r.waitCmds("message.send", 1)
	mark := filepath.Join(t.TempDir(), "running")
	sh1 := "echo started; touch " + mark + "; sleep 600"
	r.shell("sh1", sh1)
	evs := r.waitKind(event.KindToolStarted, 1)
	if _, startEv, _, _ := toolRows(t, evs, "shell-sh1"); startEv.Turn != "" {
		t.Errorf("a user command inside turn %q", startEv.Turn)
	}
	waitFile(t, mark)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindTurnEnded, 1)
	if n := count(r.events(), event.KindToolFinished); n != 0 {
		t.Fatal("a plain interrupt killed the user's command")
	}
	if _, err := r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindToolFinished, 1)
	_, _, end, endEv := toolRows(t, evs, "shell-sh1")
	if end.Status != event.ToolStatusInterrupted || endEv.Turn != "" || !strings.Contains(end.Output, "started") {
		t.Errorf("killed command %+v turn %q", end, endEv.Turn)
	}
	// SIGTERM ended it: a stop that waits out the grace ends it by SIGKILL (137).
	if end.Result == nil || end.Result.ExitCode != 128+int(syscall.SIGTERM) {
		t.Errorf("killed command's result %+v, want exit code 143", end.Result)
	}
	r.shell("sh2", "echo second")
	r.waitKind(event.KindToolFinished, 2)
	r.send("m2", "hello")
	sent := r.waitCmds("message.send", 2)
	var m event.MessageSend
	_ = json.Unmarshal(sent[1].Data, &m)
	want := "<bash-input>" + sh1 + "</bash-input>\n<bash-stdout>started\n</bash-stdout>" +
		"<bash-stderr>Command was killed</bash-stderr>\n" +
		"<bash-input>echo second</bash-input>\n<bash-stdout>second\n</bash-stdout><bash-stderr></bash-stderr>\n\nhello"
	if m.Text != want {
		t.Errorf("message after two commands\n got %q\nwant %q", m.Text, want)
	}
}

// Output past the bound keeps its head and tail.
func TestShell_outputBounded(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	r.shell("sh1", "echo first; head -c 200000 /dev/zero | tr '\\0' x; echo; echo last")
	evs := r.waitKind(event.KindToolFinished, 1)
	_, _, end, _ := toolRows(t, evs, "shell-sh1")
	if end.Status != event.ToolStatusOk || !end.OutputTruncated || len(end.Output) > adapterkit.Cap ||
		!strings.HasPrefix(end.Output, "first\n") || !strings.HasSuffix(end.Output, "last\n") {
		t.Errorf("bounded output: status %s truncated %v len %d", end.Status, end.OutputTruncated, len(end.Output))
	}
}

// finishedRows are the log's tool.finished rows of a tool id, in order.
func finishedRows(evs []event.Event, id string) []event.ToolFinished {
	var out []event.ToolFinished
	for _, e := range evs {
		var p event.ToolFinished
		if e.Kind == event.KindToolFinished && json.Unmarshal(e.Data, &p) == nil && p.ToolID == id {
			out = append(out, p)
		}
	}
	return out
}

// filePgid is the process group a user command wrote to path (`echo $$ > path`: bash -c leads its group).
func filePgid(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	pgid, aerr := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || aerr != nil || pgid <= 1 {
		t.Fatalf("no process group in %s: %q %v", path, b, err)
	}
	return pgid
}

// groupGone waits up to waittest.HangGuard for a process group to be empty.
func groupGone(pgid int) bool {
	for deadline := time.Now().Add(waittest.HangGuard); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
			return true
		}
	}
	return false
}

// waitFile waits until a user command wrote path: the command really runs, and what it printed before is in its pipe.
func waitFile(t *testing.T, path string) {
	t.Helper()
	waittest.For(t, path+" written", func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

// A command that exits while a process it started in the background still runs (holding its output, as `server &`
// does) is finished detached, its output already with the agent; a stop of the shells ends that process and a final
// row says so, interrupted, with the first row's output and result.
func TestShell_detachedKilledByShellsStop(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	pidFile := filepath.Join(t.TempDir(), "pgid")
	r.shell("sh1", "echo $$ > "+pidFile+"; echo first; sleep 600 & exit 0")
	evs := r.waitKind(event.KindToolFinished, 1)
	rows := finishedRows(evs, "shell-sh1")
	if len(rows) != 1 || !rows[0].Detached || rows[0].Status != event.ToolStatusOk || rows[0].Result == nil ||
		rows[0].Result.ExitCode != 0 {
		t.Fatalf("first row %+v", rows)
	}
	pgid := filePgid(t, pidFile)
	if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		t.Fatal("the background process is gone before any stop")
	}
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	rows = finishedRows(r.waitKind(event.KindToolFinished, 2), "shell-sh1")
	// The final row has the whole output, whatever the first one caught; the first one's is a part of it.
	if len(rows) != 2 || rows[1].Detached || rows[1].Status != event.ToolStatusInterrupted ||
		rows[1].Output != "first\n" || !strings.HasPrefix(rows[1].Output, rows[0].Output) || rows[1].Result == nil ||
		rows[1].Result.ExitCode != 0 {
		t.Errorf("final row %+v", rows)
	}
	if !groupGone(pgid) {
		t.Error("the background process outlived the stop")
	}
}
