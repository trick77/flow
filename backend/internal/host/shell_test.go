package host

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// next is the next command the fake adapter got.
func (f *fakeAdapter) next(t *testing.T) event.Command {
	t.Helper()
	select {
	case c := <-f.got:
		return c
	case <-time.After(waittest.HangGuard):
		t.Fatal("the adapter got nothing")
		return event.Command{}
	}
}

// none checks that the fake adapter got nothing more.
func (f *fakeAdapter) none(t *testing.T) {
	t.Helper()
	select {
	case c := <-f.got:
		t.Errorf("the adapter got %s %s", c.Kind, c.Data)
	case <-time.After(50 * time.Millisecond):
	}
}

// A shell run goes to the adapter whether a turn runs or not, never queues and starts no turn; its tool rows are
// written outside the turn, the agent's inside it. A stop of the shells reaches the adapter only while a shell run
// is going; a plain stop with no turn open never does.
func TestShellRun_routedAndTurnless(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	user := func(id string) event.EventDraft {
		d := draft(event.KindToolStarted, event.ToolStarted{ToolID: "shell-" + id, Name: "Bash",
			Kind: event.ToolKindBash, Command: "ls", Origin: event.ToolOriginUser})
		d.Cmd = id
		return d
	}
	finished := func(id string) event.EventDraft {
		return draft(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk})
	}

	if _, err := r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "ls"})); err != nil {
		t.Fatal(err)
	}
	if c := f.next(t); c.Kind != event.CmdShellRun || c.ID != "sh1" {
		t.Errorf("adapter got %s %s", c.Kind, c.ID)
	}
	if r.h.Hello(0).Status != event.SessionStatusIdle {
		t.Errorf("a shell run set status %s", r.h.Hello(0).Status)
	}
	f.out <- user("sh1")
	r.waitKind(event.KindToolStarted, 1)
	// A plain stop with no turn open is nothing, also while a user command runs: only a stop of the shells ends it.
	_, _ = r.h.Command(cmd(t, "i0", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	f.none(t)
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	if c := f.next(t); c.Kind != event.CmdTurnInterrupt || c.ID != "i1" {
		t.Errorf("shells stop with a shell running: adapter got %s %s", c.Kind, c.ID)
	}
	f.out <- finished("shell-sh1")
	r.waitKind(event.KindToolFinished, 1)
	_, _ = r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	f.none(t)

	// With a turn open: the run is forwarded at once, not queued.
	_, _ = r.h.Command(send(t, "m1", "hi"))
	if c := f.next(t); c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	if _, err := r.h.Command(cmd(t, "sh2", event.CmdShellRun, event.ShellRun{RunID: "sh2", Command: "ls"})); err != nil {
		t.Fatal(err)
	}
	if c := f.next(t); c.Kind != event.CmdShellRun || r.h.Queued("sh2") {
		t.Errorf("shell run in a turn: adapter got %s, queued %v", c.Kind, r.h.Queued("sh2"))
	}
	f.out <- user("sh2")
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "toolu_1", Name: "Bash", Kind: event.ToolKindBash})
	f.out <- finished("shell-sh2")
	f.out <- finished("toolu_1")
	evs := r.waitKind(event.KindToolFinished, 3)
	turns := map[string]string{}
	for _, e := range evs {
		if e.Kind != event.KindToolStarted && e.Kind != event.KindToolFinished {
			continue
		}
		var p struct {
			ToolID string `json:"toolId"`
		}
		_ = json.Unmarshal(e.Data, &p)
		turns[string(e.Kind)+" "+p.ToolID] = e.Turn
	}
	for k, want := range map[string]string{
		"tool.started shell-sh1": "", "tool.finished shell-sh1": "",
		"tool.started shell-sh2": "", "tool.finished shell-sh2": "",
		"tool.started toolu_1": "t-1", "tool.finished toolu_1": "t-1",
	} {
		if got, ok := turns[k]; !ok || got != want {
			t.Errorf("%s in turn %q, want %q", k, got, want)
		}
	}
	if n := count(evs, event.KindMessageUser); n != 1 {
		t.Errorf("%d message.user rows, want the one message's", n)
	}
}

// The replay answers a shell run with a canned row of the user's, so the UI can be demoed.
func TestReplay_shellRun(t *testing.T) {
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), replay(t))
	if _, err := r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "ls -la"})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted:
			var p event.ToolStarted
			_ = json.Unmarshal(e.Data, &p)
			if p.ToolID != "shell-sh1" || p.Origin != event.ToolOriginUser || p.Command != "ls -la" || e.Turn != "" ||
				e.Cmd != "sh1" {
				t.Errorf("tool.started %+v turn %q", p, e.Turn)
			}
		case event.KindToolFinished:
			var p event.ToolFinished
			_ = json.Unmarshal(e.Data, &p)
			if p.ToolID != "shell-sh1" || p.Status != event.ToolStatusOk || p.Output != "replayed: ls -la\n" ||
				e.Turn != "" {
				t.Errorf("tool.finished %+v turn %q", p, e.Turn)
			}
		case event.KindTurnStarted, event.KindMessageUser:
			t.Errorf("a shell run wrote %s", e.Kind)
		}
	}
}

// A shell run without a runId or a command is refused and leaves nothing behind that would forward interrupts.
func TestShellRun_invalidRefused(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	for _, p := range []event.ShellRun{{RunID: "", Command: "ls"}, {RunID: "sh1", Command: "  "}} {
		if _, err := r.h.Command(cmd(t, "bad-"+p.RunID, event.CmdShellRun, p)); err == nil {
			t.Errorf("shell run %+v accepted", p)
		}
	}
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	f.none(t)
}

// A stop of the shells only reaches the adapter while one runs and never interrupts the turn.
func TestShellRun_shellsStopLeavesTheTurn(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(cmd(t, "i0", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	f.none(t)
	_, _ = r.h.Command(send(t, "m1", "hi"))
	f.next(t)
	_, _ = r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "sleep 9"}))
	f.next(t)
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	c := f.next(t)
	var p event.TurnInterrupt
	if c.ID != "i1" || json.Unmarshal(c.Data, &p) != nil || !p.Shells {
		t.Errorf("adapter got %s %s", c.ID, c.Data)
	}
	f.none(t)
	if r.h.Hello(0).Status != event.SessionStatusWorking {
		t.Errorf("status %s after a shells stop", r.h.Hello(0).Status)
	}
	// The turn still ends as the agent's own, not as interrupted.
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(e.Data, &te)
			if te.Outcome != event.TurnOutcomeCompleted || e.Cmd != "" {
				t.Errorf("turn ended %+v cmd %q", te, e.Cmd)
			}
		}
	}
}

// A shutdown when idle waits for the user's shell commands as for a turn; meanwhile no turn starts and no new
// command runs.
func TestShellRun_shutdownWhenIdleWaits(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "ls"}))
	f.next(t)
	d := draft(event.KindToolStarted, event.ToolStarted{ToolID: "shell-sh1", Name: "Bash", Kind: event.ToolKindBash,
		Origin: event.ToolOriginUser})
	d.Cmd = "sh1"
	f.out <- d
	r.waitKind(event.KindToolStarted, 1)
	if _, err := r.h.Command(cmd(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop, WhenIdle: true})); err != nil {
		t.Fatal(err)
	}
	if c := f.next(t); c.Kind != event.CmdHostShutdown {
		t.Errorf("adapter got %s", c.Kind)
	}
	if _, err := r.h.Command(send(t, "m1", "hi")); err != nil || !r.h.Queued("m1") {
		t.Errorf("message while waiting to stop: err %v, queued %v", err, r.h.Queued("m1"))
	}
	// With the queue holding one, a second message and a send-now still start nothing.
	if _, err := r.h.Command(cmd(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "now",
		Origin: event.MessageOriginUser, WhenBusy: event.WhenBusyInterrupt})); err != nil || !r.h.Queued("m2") {
		t.Errorf("second message while waiting to stop: err %v, queued %v", err, r.h.Queued("m2"))
	}
	if _, err := r.h.Command(cmd(t, "now", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "m1"})); err != nil ||
		!r.h.Queued("m1") {
		t.Errorf("send now while waiting to stop: err %v, queued %v", err, r.h.Queued("m1"))
	}
	f.none(t)
	if _, err := r.h.Command(cmd(t, "sh2", event.CmdShellRun, event.ShellRun{RunID: "sh2", Command: "ls"})); err == nil {
		t.Error("a host waiting to stop took a shell run")
	}
	select {
	case <-r.h.Stopped():
		t.Fatal("stopped with a user command running")
	case <-time.After(50 * time.Millisecond):
	}
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "shell-sh1", Status: event.ToolStatusOk})
	select {
	case <-r.h.Stopped():
	case <-time.After(waittest.HangGuard):
		t.Fatal("no stop after the user command ended")
	}
	if n := count(r.events(), event.KindTurnStarted); n != 0 {
		t.Errorf("%d turns started on a stopping host", n)
	}
}

// When the adapter's run ends its user commands are gone: no interrupt is forwarded for them any more.
func TestShellRun_adapterEndForgetsShells(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "ls"}))
	f.next(t)
	close(f.out)
	select {
	case <-r.done:
	case <-time.After(waittest.HangGuard):
		t.Fatal("Pump did not return")
	}
	r.done <- nil // for the rig's stop
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	_, _ = r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	f.none(t)
}

// A user command that exits while processes it started run on (tool.finished detached) is no longer waited for by a
// shutdown when idle, but a stop of the shells still reaches the adapter for it, by run too, until the final
// tool.finished of the same toolId says those processes are gone. Both rows are written outside any turn.
func TestShellRun_detached(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	for _, id := range []string{"sh1", "sh2"} {
		_, _ = r.h.Command(cmd(t, id, event.CmdShellRun, event.ShellRun{RunID: id, Command: "npm run dev &"}))
		f.next(t)
		d := draft(event.KindToolStarted, event.ToolStarted{ToolID: "shell-" + id, Name: "Bash",
			Kind: event.ToolKindBash, Origin: event.ToolOriginUser})
		d.Cmd = id
		f.out <- d
	}
	r.waitKind(event.KindToolStarted, 2)
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "shell-sh1", Status: event.ToolStatusOk,
		Detached: true})
	r.waitKind(event.KindToolFinished, 1)

	// sh1 is detached, sh2 still runs: a stop of either reaches the adapter, of an unknown run not.
	for _, run := range []string{"sh1", "sh2", ""} {
		_, _ = r.h.Command(cmd(t, "i-"+run, event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true, RunID: run}))
		if c := f.next(t); c.ID != "i-"+run {
			t.Errorf("stop of run %q: adapter got %s", run, c.ID)
		}
	}
	_, _ = r.h.Command(cmd(t, "i-x", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true, RunID: "nope"}))
	f.none(t)

	// sh2 ends for good: a shutdown when idle does not wait for sh1's leftovers.
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "shell-sh2", Status: event.ToolStatusOk})
	r.waitKind(event.KindToolFinished, 2)
	_, _ = r.h.Command(cmd(t, "i-sh2b", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true, RunID: "sh2"}))
	f.none(t)
	// The detached run still takes a stop of all shells.
	_, _ = r.h.Command(cmd(t, "i-all", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	if c := f.next(t); c.ID != "i-all" {
		t.Errorf("stop of all shells with one detached: adapter got %s", c.ID)
	}
	// The final row of sh1: nothing is left to stop.
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "shell-sh1", Status: event.ToolStatusInterrupted})
	evs := r.waitKind(event.KindToolFinished, 3)
	_, _ = r.h.Command(cmd(t, "i-end", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	f.none(t)
	for _, e := range evs {
		if (e.Kind == event.KindToolFinished || e.Kind == event.KindToolStarted) && e.Turn != "" {
			t.Errorf("%s in turn %q", e.Kind, e.Turn)
		}
	}
}

// A shutdown when idle waits for a running user command but not for the leftovers it detached from.
func TestShellRun_shutdownWhenIdleSkipsDetached(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(cmd(t, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "npm run dev &"}))
	f.next(t)
	d := draft(event.KindToolStarted, event.ToolStarted{ToolID: "shell-sh1", Name: "Bash", Kind: event.ToolKindBash,
		Origin: event.ToolOriginUser})
	d.Cmd = "sh1"
	f.out <- d
	r.waitKind(event.KindToolStarted, 1)
	if _, err := r.h.Command(cmd(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop, WhenIdle: true})); err != nil {
		t.Fatal(err)
	}
	f.next(t)
	select {
	case <-r.h.Stopped():
		t.Fatal("stopped with a user command running")
	case <-time.After(50 * time.Millisecond):
	}
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "shell-sh1", Status: event.ToolStatusOk,
		Detached: true})
	select {
	case <-r.h.Stopped():
	case <-time.After(waittest.HangGuard):
		t.Fatal("a shutdown when idle waited for a detached command's leftovers")
	}
}
