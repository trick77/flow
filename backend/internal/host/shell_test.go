package host

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// next is the next command the fake adapter got.
func (f *fakeAdapter) next(t *testing.T) event.Command {
	t.Helper()
	select {
	case c := <-f.got:
		return c
	case <-time.After(5 * time.Second):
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
// written outside the turn, the agent's inside it. An interrupt with no turn open reaches the adapter only while a
// shell run is going.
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
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	if c := f.next(t); c.Kind != event.CmdTurnInterrupt || c.ID != "i1" {
		t.Errorf("interrupt with a shell running: adapter got %s %s", c.Kind, c.ID)
	}
	f.out <- finished("shell-sh1")
	r.waitKind(event.KindToolFinished, 1)
	_, _ = r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{}))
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
