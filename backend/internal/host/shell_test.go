package host

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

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
	next := func() event.Command { t.Helper(); return waittest.Recv(t, "a command for the adapter", f.got) }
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
	if c := next(); c.Kind != event.CmdShellRun || c.ID != "sh1" {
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
	if c := next(); c.Kind != event.CmdTurnInterrupt || c.ID != "i1" {
		t.Errorf("shells stop with a shell running: adapter got %s %s", c.Kind, c.ID)
	}
	f.out <- finished("shell-sh1")
	r.waitKind(event.KindToolFinished, 1)
	_, _ = r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}))
	f.none(t)

	// With a turn open: the run is forwarded at once, not queued.
	_, _ = r.h.Command(send(t, "m1", "hi"))
	if c := next(); c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	if _, err := r.h.Command(cmd(t, "sh2", event.CmdShellRun, event.ShellRun{RunID: "sh2", Command: "ls"})); err != nil {
		t.Fatal(err)
	}
	if c := next(); c.Kind != event.CmdShellRun || r.h.Queued("sh2") {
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
