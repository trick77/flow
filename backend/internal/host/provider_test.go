package host

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// providerTurn is the turn.started draft an adapter announces a turn with that the provider began by itself.
func providerTurn() event.EventDraft {
	return draft(event.KindTurnStarted, event.TurnStarted{})
}

// turnStartedOf reads the payload of the n-th turn.started in the log (from 1) and the turn it opened.
func turnStartedOf(t *testing.T, evs []event.Event, n int) (event.TurnStarted, string) {
	t.Helper()
	for _, e := range evs {
		if e.Kind != event.KindTurnStarted {
			continue
		}
		if n--; n == 0 {
			var p event.TurnStarted
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			return p, e.Turn
		}
	}
	t.Fatalf("no such turn.started in %v", kinds(evs))
	return event.TurnStarted{}, ""
}

// The adapter announces a turn the provider started: the host opens it as its own, with no user message and no
// command to the adapter, the turn's drafts land in it, and its turn.ended ends it.
func TestProviderTurn_opensAndEnds(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	f.out <- providerTurn()
	evs := r.waitKind(event.KindTurnStarted, 1)
	p, turn := turnStartedOf(t, evs, 1)
	want := event.TurnStarted{Origin: event.TurnOriginProvider, Provider: event.ProviderClaude,
		Model: "claude-opus-5-5", Effort: event.EffortDefault}
	if p != want || turn != "t-1" {
		t.Fatalf("turn.started %+v on %q, want %+v on t-1", p, turn, want)
	}
	if n := count(evs, event.KindMessageUser); n != 0 {
		t.Errorf("%d message.user for a provider turn", n)
	}

	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool-1", Name: "Bash", Kind: event.ToolKindBash})
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitStatusAfter(event.KindTurnEnded, 1)
	evs = r.events()
	gapless(t, evs)
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted, event.KindTurnEnded:
			if e.Turn != "t-1" {
				t.Errorf("%s on turn %q", e.Kind, e.Turn)
			}
		}
	}
	if hello := r.h.Hello(0); hello.Status != event.SessionStatusDone || hello.Busy {
		t.Errorf("after the end: hello %+v", hello)
	}
	select {
	case c := <-f.got:
		t.Errorf("the adapter got %s for a turn it started", c.Kind)
	default:
	}
}

// While a provider turn runs, the owner's commands work as in any turn: a message queues and starts once the turn has
// ended, an interrupt reaches the adapter, and a permission request is shown.
func TestProviderTurn_commandsInside(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	f.out <- providerTurn()
	r.waitKind(event.KindTurnStarted, 1)

	if _, err := r.h.Command(send(t, "m1", "next")); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindMessageQueued, 1)
	if n := count(evs, event.KindMessageUser); n != 0 {
		t.Fatalf("the message started a turn inside the provider's: %v", kinds(evs))
	}

	f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "perm-p1", Tool: "Bash",
		Kind: event.PermissionKindCommand, Command: "ls", Mode: event.PermissionModeAuto})
	r.waitKind(event.KindPermissionRequested, 1)
	if s := r.h.Hello(0).Status; s != event.SessionStatusApproval {
		t.Errorf("status %s with the request open, want approval", s)
	}

	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if c := waittest.Recv(t, "the interrupt", f.got); c.Kind != event.CmdTurnInterrupt || c.ID != "i1" {
		t.Fatalf("adapter got %+v, want the interrupt", c)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeInterrupted})
	if c := waittest.Recv(t, "the queued message", f.got); c.Kind != event.CmdMessageSend || c.ID != "m1" {
		t.Fatalf("adapter got %+v, want the queued message", c)
	}
	evs = r.waitKind(event.KindTurnStarted, 2)
	gapless(t, evs)
	if p, turn := turnStartedOf(t, evs, 2); p.MessageID != "m1" || p.Origin != "" || turn != "t-2" {
		t.Errorf("second turn.started %+v on %q", p, turn)
	}
	if n := count(evs, event.KindPermissionResolved); n != 1 {
		t.Errorf("%d permission.resolved (the interrupted request must expire)", n)
	}
}

// A stop of the background work with no turn open reaches the adapter, marked as such: the provider may run work
// only it can stop. A plain stop with no turn open reaches it not: a turn's stop that came late must not end a dev
// server. The host writes nothing for either.
func TestInterrupt_noTurnReachesTheAdapter(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "start the dev server")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitStatusAfter(event.KindTurnEnded, 1)
	before := r.events()

	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})); err != nil {
		t.Fatal(err)
	}
	// The forwarder keeps the order: the first command the adapter gets is the second stop.
	c := waittest.Recv(t, "a command for the adapter", f.got)
	var p event.TurnInterrupt
	if c.Kind != event.CmdTurnInterrupt || c.ID != "i2" || json.Unmarshal(c.Data, &p) != nil || !p.Background {
		t.Fatalf("adapter got %+v, want the background stop i2", c)
	}
	if after := r.events(); len(after) != len(before) {
		t.Errorf("the interrupt wrote %v", kinds(after[len(before):]))
	}
}

// The stop of one task reaches the adapter with its task id and interrupts no turn; with background it is refused.
func TestInterrupt_taskStop(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "run the workflow")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "task-1"})); err != nil {
		t.Fatal(err)
	}
	c := waittest.Recv(t, "the task stop", f.got)
	var p event.TurnInterrupt
	if c.Kind != event.CmdTurnInterrupt || c.ID != "i1" || json.Unmarshal(c.Data, &p) != nil || p.TaskID != "task-1" {
		t.Fatalf("adapter got %+v, want the task stop i1", c)
	}
	r.h.mu.Lock()
	interrupting := r.h.interruptCmd
	r.h.mu.Unlock()
	if interrupting != "" {
		t.Errorf("the task stop interrupts the turn (%s)", interrupting)
	}
	bad := event.TurnInterrupt{TaskID: "task-3", Background: true}
	if _, err := r.h.Command(cmd(t, "bad", event.CmdTurnInterrupt, bad)); err == nil {
		t.Errorf("%+v accepted", bad)
	}
}

// A provider turn a schedule fired carries the draft's trigger and scheduledFor on the turn.started the host writes.
func TestProviderTurn_trigger(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	due := time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC)
	f.out <- draft(event.KindTurnStarted, event.TurnStarted{Origin: event.TurnOriginProvider,
		Trigger: event.TurnTriggerWakeup, ScheduledFor: &due, Model: "not-the-hosts"})
	p, _ := turnStartedOf(t, r.waitKind(event.KindTurnStarted, 1), 1)
	if p.Trigger != event.TurnTriggerWakeup || p.ScheduledFor == nil || !p.ScheduledFor.Equal(due) ||
		p.Model != "claude-opus-5-5" || p.Origin != event.TurnOriginProvider {
		t.Errorf("turn.started %+v", p)
	}
}
