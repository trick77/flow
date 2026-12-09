package claude_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	return shellRigWith(t, timeout, os.Args[0])
}

// shellRigWith is shellRig with the sidecar's executable: a path a test can point elsewhere between starts.
func shellRigWith(t *testing.T, timeout time.Duration, exe string) *rig {
	t.Helper()
	dir := t.TempDir()
	logPath, dump := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "dump.jsonl")
	env, _ := claude.Env(baseEnviron(), "")
	journal := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(journal, nil))
	var h *host.Host
	a := claude.New(claude.Config{
		Argv: []string{exe, "-test.run=^TestFakeSidecar$", "--", fakeMarker, dump}, Dir: dir, Env: env,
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

// The user commands' context goes before the text of a message with attachments, and the attachments stay with it.
func TestShell_contextKeepsAttachments(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	r.shell("sh1", "echo out")
	r.waitKind(event.KindToolFinished, 1)
	as := []event.Attachment{{ID: "a1", Name: "one.png", MediaType: "image/png", Size: 3}}
	if _, err := r.h.Command(command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "look",
		Origin: event.MessageOriginUser, Attachments: as})); err != nil {
		t.Fatal(err)
	}
	sent := r.waitCmds("message.send", 1)
	var m event.MessageSend
	if err := json.Unmarshal(sent[0].Data, &m); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.Text, "<bash-input>echo out</bash-input>") || !strings.HasSuffix(m.Text, "\n\nlook") {
		t.Errorf("message to Claude Code %q", m.Text)
	}
	if len(m.Attachments) != 1 || m.Attachments[0] != as[0] {
		t.Errorf("attachments %+v", m.Attachments)
	}
}

// While a turn runs a user command still runs outside it; an interrupt ends both, and Claude Code hears that the
// command was killed with the next message, only once.
func TestShell_plainInterruptLeavesItShellsStopKills(t *testing.T) {
	r := shellRig(t, 0)
	r.send("m1", "wait")
	r.waitKind(event.KindTurnStarted, 1)
	r.waitCmds("message.send", 1)
	mark := filepath.Join(t.TempDir(), "running")
	sh1 := "echo started; touch " + mark + "; sleep 30"
	r.shell("sh1", sh1)
	evs := r.waitKind(event.KindToolStarted, 1)
	if _, startEv, _, _ := toolRows(t, evs, "shell-sh1"); startEv.Turn != "" {
		t.Errorf("a user command inside turn %q", startEv.Turn)
	}
	waitFile(t, mark)
	// The turn's stop ends the turn only: the user's command runs on.
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindTurnEnded, 1)
	time.Sleep(200 * time.Millisecond)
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

// With no turn open a plain interrupt leaves a user command running, a stop of the shells ends it, and the time
// limit ends one as that stop does.
func TestShell_interruptWithoutTurnAndTimeout(t *testing.T) {
	r := shellRig(t, 0)
	mark := filepath.Join(t.TempDir(), "running")
	r.shell("sh1", "touch "+mark+"; sleep 30")
	r.waitKind(event.KindToolStarted, 1)
	waitFile(t, mark)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindToolFinished); n != 0 {
		t.Fatal("a plain interrupt without a turn killed the user's command")
	}
	if _, err := r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, _, end, _ := toolRows(t, evs, "shell-sh1"); end.Status != event.ToolStatusInterrupted {
		t.Errorf("shells stop without a turn: %+v", end)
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

// A command past the bound runs whole; its row keeps its head and tail.
func TestShell_commandBounded(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	r.shell("sh1", "echo first # "+strings.Repeat("x", adapterkit.Cap)+"\necho last")
	evs := r.waitKind(event.KindToolFinished, 1)
	start, _, end, _ := toolRows(t, evs, "shell-sh1")
	if len(start.Command) > adapterkit.Cap || !strings.HasPrefix(start.Command, "echo first # x") ||
		!strings.Contains(start.Command, adapterkit.CutMark) || !strings.HasSuffix(start.Command, "x\necho last") {
		t.Errorf("command of %d bytes is not head, mark and tail", len(start.Command))
	}
	if end.Output != "first\nlast\n" {
		t.Errorf("output %q", end.Output)
	}
}

// A stop of only the user's commands kills them and leaves the turn running: the sidecar never hears of it.
func TestShell_shellsStopLeavesTheTurn(t *testing.T) {
	r := shellRig(t, 0)
	r.send("m1", "wait")
	r.waitCmds("message.send", 1)
	mark := filepath.Join(t.TempDir(), "running")
	r.shell("sh1", "touch "+mark+"; sleep 30")
	r.waitKind(event.KindToolStarted, 1)
	waitFile(t, mark)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, _, end, _ := toolRows(t, evs, "shell-sh1"); end.Status != event.ToolStatusInterrupted {
		t.Errorf("stopped command %+v", end)
	}
	time.Sleep(100 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 0 || len(r.cmds("turn.interrupt")) != 0 {
		t.Errorf("a shells stop ended %d turns, the sidecar got %d interrupts", n, len(r.cmds("turn.interrupt")))
	}
	_, _ = r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	if te, _ := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("plain stop after it: %s", te.Outcome)
	}
}

// The context of a message that never reached Claude Code goes with the next one: the sidecar did not start, then
// it died before it took the message.
func TestShell_contextSurvivesAMessageNotRun(t *testing.T) {
	t.Parallel()
	exe := filepath.Join(t.TempDir(), "sidecar")
	r := shellRigWith(t, 0, exe)
	r.shell("sh1", "echo kept")
	r.waitKind(event.KindToolFinished, 1)
	r.send("m1", "one") // no such executable: the sidecar does not start
	r.waitKind(event.KindTurnEnded, 1)
	if err := os.Symlink("/usr/bin/true", exe); err != nil { // starts and exits at once
		t.Fatal(err)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	r.waitJournal("sidecar ended")
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.Args[0], exe); err != nil {
		t.Fatal(err)
	}
	r.send("m3", "hello")
	sent := r.waitCmds("message.send", 1)
	var m event.MessageSend
	_ = json.Unmarshal(sent[0].Data, &m)
	if want := "<bash-input>echo kept</bash-input>\n<bash-stdout>kept\n</bash-stdout><bash-stderr></bash-stderr>\n\nhello"; m.Text != want {
		t.Errorf("message after two that did not run\n got %q\nwant %q", m.Text, want)
	}
}

// The context waiting for the next message is bounded: the oldest commands go whole, one line says how many.
func TestShell_pendingContextBounded(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	for i := range 6 {
		id := "sh" + strconv.Itoa(i)
		r.shell(id, "echo "+id+"; head -c 16000 /dev/zero | tr '\\0' a")
		r.waitKind(event.KindToolFinished, i+1)
	}
	r.send("m1", "hello")
	sent := r.waitCmds("message.send", 1)
	var m event.MessageSend
	_ = json.Unmarshal(sent[0].Data, &m)
	if !strings.HasPrefix(m.Text, "<bash-stderr>[2 earlier bash-mode commands omitted]</bash-stderr>\n<bash-input>echo sh2;") ||
		!strings.HasSuffix(m.Text, "\n\nhello") || len(m.Text) > 4*adapterkit.Cap+200 {
		t.Errorf("bounded context: %d bytes, starts %q", len(m.Text), m.Text[:min(len(m.Text), 120)])
	}
}

// A shutdown when idle waits for a running user command and stops the host once it ended on its own; a shutdown now
// kills it.
func TestShell_shutdownWhenIdleWaits(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "sleep 0.5; echo done")
	r.waitKind(event.KindToolStarted, 1)
	if _, err := r.h.Command(command(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop, WhenIdle: true})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.h.Stopped():
		t.Fatal("the host stopped with a user command running")
	case <-time.After(200 * time.Millisecond):
	}
	select {
	case <-r.h.Stopped():
	case <-time.After(waittest.HangGuard):
		t.Fatal("no stop after the user command ended")
	}
	if _, _, end, _ := toolRows(t, r.events(), "shell-sh1"); end.Status != event.ToolStatusOk || end.Output != "done\n" {
		t.Errorf("command a shutdown waited for: %+v", end)
	}

	r = shellRig(t, 0)
	mark := filepath.Join(t.TempDir(), "running")
	r.shell("sh2", "touch "+mark+"; sleep 30")
	r.waitKind(event.KindToolStarted, 1)
	waitFile(t, mark)
	if _, err := r.h.Command(command(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, _, end, _ := toolRows(t, evs, "shell-sh2"); end.Status != event.ToolStatusInterrupted {
		t.Errorf("command at a shutdown now: %+v", end)
	}
}

// scriptSidecar is a sidecar that logs every line it reads to <dump>.lines and answers the first message.send with a
// background task's passthrough and then a refusal (turn.ended error), leaving the next ones unanswered.
const scriptSidecar = `#!/bin/bash
n=0
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$4.lines"
  case "$line" in
    *'"kind":"message.send"'*)
      n=$((n+1))
      if [ "$n" -eq 1 ]; then
        printf '%s\n' '{"kind":"provider.passthrough","data":{"provider":"claude","name":"system/task_started","raw":{"type":"system","subtype":"task_started","task_id":"t1"}}}'
        printf '%s\n' '{"kind":"turn.ended","data":{"outcome":"error","errorCode":"provider_error","durationMs":1}}'
      fi;;
  esac
done
`

// A background task's passthrough proves nothing about the message: a refusal after it gives the context back.
func TestShell_contextBackAfterPassthroughThenRefusal(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "sidecar")
	if err := os.WriteFile(exe, []byte(scriptSidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	r := shellRigWith(t, 0, exe)
	r.shell("sh1", "echo kept")
	r.waitKind(event.KindToolFinished, 1)
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "two")
	var texts []string
	waittest.For(t, "two message.send at the sidecar", func() bool {
		b, _ := os.ReadFile(r.dump + ".lines")
		texts = texts[:0]
		for _, l := range strings.Split(string(b), "\n") {
			var c event.Command
			var m event.MessageSend
			if json.Unmarshal([]byte(l), &c) == nil && c.Kind == event.CmdMessageSend && json.Unmarshal(c.Data, &m) == nil {
				texts = append(texts, m.Text)
			}
		}
		return len(texts) >= 2
	})
	ctx := "<bash-input>echo kept</bash-input>\n<bash-stdout>kept\n</bash-stdout><bash-stderr></bash-stderr>\n\n"
	if len(texts) != 2 || texts[0] != ctx+"one" || texts[1] != ctx+"two" {
		t.Errorf("messages %q, want the context with both", texts)
	}
}

// A stop that meets a command which already exited is no kill: the command ended on its own (ok, exit 0). Commands
// race stops here; whichever wins, a row says interrupted only with the signal's exit status.
func TestShell_stopAfterExitIsNoKill(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	n := 0
	for round := range 10 {
		for i := range 10 {
			r.shell("sh-"+strconv.Itoa(round)+"-"+strconv.Itoa(i), "true")
		}
		n += 10
		if round%2 == 1 {
			time.Sleep(time.Duration(round) * time.Millisecond)
		}
		_, _ = r.h.Command(command(t, "stop-"+strconv.Itoa(round), event.CmdTurnInterrupt,
			event.TurnInterrupt{Shells: true}))
		r.waitKind(event.KindToolFinished, n)
	}
	for _, e := range r.events() {
		if e.Kind != event.KindToolFinished {
			continue
		}
		var f event.ToolFinished
		_ = json.Unmarshal(e.Data, &f)
		code := 0
		if f.Result != nil {
			code = f.Result.ExitCode
		}
		if (f.Status == event.ToolStatusInterrupted) != (code != 0) || f.Status == event.ToolStatusError {
			t.Errorf("%s: status %s with exit %d", f.ToolID, f.Status, code)
		}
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

// shellPgid is the process group a user command printed as its first line (`echo $$`: bash -c leads its group).
func shellPgid(t *testing.T, f event.ToolFinished) int {
	t.Helper()
	line, _, _ := strings.Cut(f.Output, "\n")
	pgid, err := strconv.Atoi(line)
	if err != nil || pgid <= 1 {
		t.Fatalf("no process group in %q", f.Output)
	}
	return pgid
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
	r.shell("sh1", "echo $$ > "+pidFile+"; echo first; sleep 30 & exit 0")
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
	r.send("m1", "hello")
	sent := r.waitCmds("message.send", 1)
	var m event.MessageSend
	_ = json.Unmarshal(sent[0].Data, &m)
	if strings.Count(m.Text, "<bash-input>") != 1 || strings.Contains(m.Text, shellKilledText) {
		t.Errorf("message to Claude Code %q, want the command's context once, not killed", m.Text)
	}
}

// shellKilledText is what Claude Code hears for a command a stop killed.
const shellKilledText = "Command was killed"

// Processes a command left behind that end on their own end the run: a final row, ok, without detached.
func TestShell_detachedEndsOnItsOwn(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "echo $$; sleep 1 >/dev/null 2>&1 & exit 0")
	rows := finishedRows(r.waitKind(event.KindToolFinished, 1), "shell-sh1")
	if len(rows) != 1 || !rows[0].Detached || rows[0].Status != event.ToolStatusOk {
		t.Fatalf("first row %+v", rows)
	}
	pgid := shellPgid(t, rows[0])
	rows = finishedRows(r.waitKind(event.KindToolFinished, 2), "shell-sh1")
	if len(rows) != 2 || rows[1].Detached || rows[1].Status != event.ToolStatusOk || rows[1].Output != rows[0].Output {
		t.Errorf("final row %+v", rows)
	}
	if !groupGone(pgid) {
		t.Error("the group is not empty after its final row")
	}
	// Nothing is left to stop: a stop of the shells writes nothing.
	_, _ = r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindToolFinished); n != 2 {
		t.Errorf("%d tool.finished rows after a stop with nothing left", n)
	}
}

// A stop of one run kills only that run's leftovers; a shutdown when idle does not wait for the others, and the
// adapter kills them when it stops.
func TestShell_detachedStopByRunAndShutdown(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "echo $$; sleep 30 >/dev/null 2>&1 & exit 0")
	r.shell("sh2", "echo $$; sleep 30 >/dev/null 2>&1 & exit 0")
	evs := r.waitKind(event.KindToolFinished, 2)
	one, two := finishedRows(evs, "shell-sh1"), finishedRows(evs, "shell-sh2")
	if len(one) != 1 || !one[0].Detached || len(two) != 1 || !two[0].Detached {
		t.Fatalf("first rows %+v %+v", one, two)
	}
	pgid1, pgid2 := shellPgid(t, one[0]), shellPgid(t, two[0])
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt,
		event.TurnInterrupt{Shells: true, RunID: "sh1"})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindToolFinished, 3)
	if one = finishedRows(evs, "shell-sh1"); len(one) != 2 || one[1].Status != event.ToolStatusInterrupted {
		t.Errorf("stopped run %+v", one)
	}
	if !groupGone(pgid1) {
		t.Error("the stopped run's process outlived the stop")
	}
	time.Sleep(200 * time.Millisecond)
	if two = finishedRows(r.events(), "shell-sh2"); len(two) != 1 {
		t.Errorf("a stop of sh1 ended sh2: %+v", two)
	}
	if errors.Is(syscall.Kill(-pgid2, 0), syscall.ESRCH) {
		t.Fatal("a stop of sh1 killed sh2's process")
	}
	if _, err := r.h.Command(command(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop, WhenIdle: true})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.h.Stopped():
	case <-time.After(waittest.HangGuard):
		t.Fatal("a shutdown when idle waited for a detached command's process")
	}
	r.stop()
	if !groupGone(pgid2) {
		t.Error("a detached command's process outlived the adapter")
	}
}

// A process a command left behind that keeps writing to the command's output keeps running: the detached row comes
// at once, without waiting for the output to close, and its writes never meet a closed pipe. A stop kills it, and the
// final row carries what it wrote since.
func TestShell_detachedKeepsWriting(t *testing.T) {
	r := shellRig(t, 0)
	dir := t.TempDir()
	pidFile, tickFile := filepath.Join(dir, "pid"), filepath.Join(dir, "ticks")
	t0 := time.Now()
	// Each tick goes to the output first, then to tickFile: the test counts the loop's writes there, the output
	// reaches it only in rows.
	r.shell("sh1", "(while :; do echo tick; echo tick >> "+tickFile+"; sleep 0.1; done) & echo $! > "+pidFile+
		"; exit 0")
	rows := finishedRows(r.waitKind(event.KindToolFinished, 1), "shell-sh1")
	// The loop's pid, not a process group: bash -c has no job control, so the loop runs in the shell's group.
	loop := filePgid(t, pidFile)
	// The row came while the loop still ran, not after it: it does not wait for the output to close.
	if err := syscall.Kill(loop, 0); err != nil {
		t.Fatalf("the background loop was gone when the detached row came: %v", err)
	}
	if d := time.Since(t0); d > 30*time.Second {
		t.Errorf("the detached row took %v", d)
	}
	if len(rows) != 1 || !rows[0].Detached || rows[0].Status != event.ToolStatusOk {
		t.Fatalf("first row %+v", rows)
	}
	// The loop goes on writing after the row: three more ticks than it had then.
	ticks := waitTicks(t, tickFile, countTicks(t, tickFile)+3)
	if err := syscall.Kill(loop, 0); err != nil {
		t.Fatalf("the background loop died while writing: %v", err)
	}
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	rows = finishedRows(r.waitKind(event.KindToolFinished, 2), "shell-sh1")
	if len(rows) != 2 || rows[1].Detached || rows[1].Status != event.ToolStatusInterrupted ||
		strings.Count(rows[1].Output, "tick") < ticks {
		t.Errorf("final row %+v, want at least %d ticks", rows, ticks)
	}
	waittest.For(t, "background loop gone after the stop", func() bool { return syscall.Kill(loop, 0) != nil })
}

// countTicks is how many ticks the loop wrote to path so far.
func countTicks(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "tick")
}

// waitTicks waits for at least n ticks in path and returns how many there are.
func waitTicks(t *testing.T, path string, n int) int {
	t.Helper()
	got := 0
	waittest.For(t, fmt.Sprintf("%d ticks in %s", n, path), func() bool {
		got = countTicks(t, path)
		return got >= n
	})
	return got
}

// A plain command is one row, its output whole.
func TestShell_plainCommandOneRow(t *testing.T) {
	r := shellRig(t, 0)
	r.shell("sh1", "echo hi")
	r.waitKind(event.KindToolFinished, 1)
	time.Sleep(200 * time.Millisecond)
	if rows := finishedRows(r.events(), "shell-sh1"); len(rows) != 1 || rows[0].Detached ||
		rows[0].Status != event.ToolStatusOk || rows[0].Output != "hi\n" {
		t.Errorf("rows %+v", rows)
	}
}

// The first row of a detached command has what the command printed last, also when it still sat in the pipe when
// the command exited.
func TestShell_detachedFirstRowHasTheTail(t *testing.T) {
	t.Parallel()
	for i := range 5 {
		r := shellRig(t, 0)
		id := "sh" + strconv.Itoa(i)
		r.shell(id, "seq 1 20000; sleep 30 >/dev/null 2>&1 & exit 0")
		rows := finishedRows(r.waitKind(event.KindToolFinished, 1), "shell-"+id)
		if len(rows) != 1 || !rows[0].Detached || !strings.HasSuffix(rows[0].Output, "\n20000\n") {
			out := ""
			if len(rows) > 0 {
				out = rows[0].Output[max(0, len(rows[0].Output)-40):]
			}
			t.Fatalf("first row ends %q", out)
		}
		r.stop()
	}
}

// When the host stops, a detached row gets no final row: the host writes nothing more.
func TestShell_detachedNoFinalRowAfterHostStop(t *testing.T) {
	t.Parallel()
	r := shellRig(t, 0)
	pidFile := filepath.Join(t.TempDir(), "pgid")
	r.shell("sh1", "echo $$ > "+pidFile+"; sleep 30 >/dev/null 2>&1 & exit 0")
	r.waitKind(event.KindToolFinished, 1)
	pgid := filePgid(t, pidFile)
	r.stop()
	if rows := finishedRows(r.events(), "shell-sh1"); len(rows) != 1 || !rows[0].Detached {
		t.Errorf("rows after the host stopped %+v", rows)
	}
	if !groupGone(pgid) {
		t.Error("a detached command's process outlived the host")
	}
}
