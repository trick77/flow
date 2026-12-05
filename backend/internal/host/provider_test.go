package host

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	raw := evs[slices.Index(kinds(evs), event.KindTurnStarted)].Data
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	if _, ok := fields["messageId"]; ok {
		t.Errorf("a provider turn carries a messageId: %s", raw)
	}
	if hello := r.h.Hello(0); hello.Status != event.SessionStatusWorking || !hello.Busy {
		t.Errorf("hello %+v", hello)
	}
	if n := count(evs, event.KindMessageUser); n != 0 {
		t.Errorf("%d message.user for a provider turn", n)
	}

	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool-1", Name: "Bash", Kind: event.ToolKindBash})
	f.out <- draft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "done"})
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	time.Sleep(20 * time.Millisecond) // the status follows turn.ended under the same lock
	evs = r.events()
	gapless(t, evs)
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted, event.KindAssistantText, event.KindTurnEnded:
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
		Kind: event.PermissionKindCommand, Command: "ls", Mode: event.PermissionModeAsk})
	r.waitKind(event.KindPermissionRequested, 1)
	if s := r.h.Hello(0).Status; s != event.SessionStatusApproval {
		t.Errorf("status %s with the request open, want approval", s)
	}
	select {
	case c := <-f.got:
		t.Fatalf("the request was answered for the owner: %+v", c)
	default:
	}

	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-f.got:
		if c.Kind != event.CmdTurnInterrupt || c.ID != "i1" {
			t.Fatalf("adapter got %+v, want the interrupt", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the interrupt never reached the adapter")
	}

	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeInterrupted})
	select {
	case c := <-f.got:
		if c.Kind != event.CmdMessageSend || c.ID != "m1" {
			t.Fatalf("adapter got %+v, want the queued message", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the queued message never started")
	}
	evs = r.waitKind(event.KindTurnStarted, 2)
	gapless(t, evs)
	p, turn := turnStartedOf(t, evs, 2)
	if p.MessageID != "m1" || p.Origin != "" || turn != "t-2" {
		t.Errorf("second turn.started %+v on %q", p, turn)
	}
	var ended event.Event
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			ended = e
		}
	}
	if ended.Turn != "t-1" || ended.Cmd != "i1" {
		t.Errorf("turn.ended on %q cmd %q", ended.Turn, ended.Cmd)
	}
	if n := count(evs, event.KindPermissionResolved); n != 1 {
		t.Errorf("%d permission.resolved (the interrupted request must expire)", n)
	}
}

// An announcement while a turn is open is dropped: the work belongs to the running turn, and the count stays.
func TestProviderTurn_ignoredInsideATurn(t *testing.T) {
	for name, open := range map[string]func(*testing.T, *rig, *fakeAdapter){
		"user turn": func(t *testing.T, r *rig, f *fakeAdapter) {
			_, _ = r.h.Command(send(t, "m1", "go"))
			<-f.got
		},
		"provider turn": func(_ *testing.T, r *rig, f *fakeAdapter) {
			f.out <- providerTurn()
			r.waitKind(event.KindTurnStarted, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
			open(t, r, f)
			f.out <- providerTurn()
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool-1", Name: "Bash",
				Kind: event.ToolKindBash})
			evs := r.waitKind(event.KindToolStarted, 1) // drafts are taken in order: the announcement is behind
			gapless(t, evs)
			if n := count(evs, event.KindTurnStarted); n != 1 {
				t.Fatalf("%d turn.started: %v", n, kinds(evs))
			}
			for _, e := range evs {
				if e.Kind == event.KindToolStarted && e.Turn != "t-1" {
					t.Errorf("tool.started on %q", e.Turn)
				}
			}
			r.h.mu.Lock()
			turns := r.h.turns
			r.h.mu.Unlock()
			if turns != 1 {
				t.Errorf("turn count %d, want 1", turns)
			}
		})
	}
}

// A restarted host counts a provider turn in the log like any other: the next turn's id goes on from it.
func TestProviderTurn_restartContinuesTheCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	f.out <- providerTurn()
	r.waitKind(event.KindTurnStarted, 2)
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 2)
	r.stop()

	f = newFake()
	r = start(t, path, f)
	_, _ = r.h.Command(send(t, "m2", "again"))
	<-f.got
	evs := r.waitKind(event.KindTurnStarted, 3)
	gapless(t, evs)
	if p, turn := turnStartedOf(t, evs, 3); turn != "t-3" || p.MessageID != "m2" {
		t.Errorf("turn.started %+v on %q, want m2 on t-3", p, turn)
	}
}

// adapterGot is the next command the adapter gets.
func adapterGot(t *testing.T, f *fakeAdapter) event.Command {
	t.Helper()
	select {
	case c := <-f.got:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("no command reached the adapter")
	}
	return event.Command{}
}

// A stop of the background work with no turn open reaches the adapter, marked as such: the provider may run work
// only it can stop. A plain stop with no turn open reaches it not: a turn's stop that came late must not end a dev
// server. The host writes nothing for either and keeps its status.
func TestInterrupt_noTurnReachesTheAdapter(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "start the dev server")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	time.Sleep(20 * time.Millisecond) // the status follows turn.ended under the same lock
	before := r.events()
	status := r.h.Hello(0).Status

	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})); err != nil {
		t.Fatal(err)
	}
	// The forwarder keeps the order: the first command the adapter gets is the second stop.
	c := adapterGot(t, f)
	var p event.TurnInterrupt
	if c.Kind != event.CmdTurnInterrupt || c.ID != "i2" || json.Unmarshal(c.Data, &p) != nil || !p.Background {
		t.Fatalf("adapter got %+v, want the background stop i2", c)
	}
	time.Sleep(20 * time.Millisecond)
	if after := r.events(); len(after) != len(before) {
		t.Errorf("the interrupt wrote %v", kinds(after[len(before):]))
	}
	if hello := r.h.Hello(0); hello.Status != status || hello.Busy {
		t.Errorf("hello %+v after the interrupt, want status %s", hello, status)
	}
}

// The stop of one task reaches the adapter with its task id, while a turn runs too, and interrupts no turn; with
// background or shells it is refused.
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
	c := adapterGot(t, f)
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
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	// No turn open: it still reaches the adapter.
	if _, err := r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "task-2"})); err != nil {
		t.Fatal(err)
	}
	c = adapterGot(t, f)
	p = event.TurnInterrupt{}
	if c.ID != "i2" || json.Unmarshal(c.Data, &p) != nil || p.TaskID != "task-2" {
		t.Fatalf("adapter got %+v, want the task stop i2", c)
	}
	for i, bad := range []event.TurnInterrupt{{TaskID: "task-3", Background: true}, {TaskID: "task-3", Shells: true}} {
		if _, err := r.h.Command(cmd(t, "bad"+strconv.Itoa(i), event.CmdTurnInterrupt, bad)); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// A provider turn a schedule fired carries the draft's trigger and scheduledFor on the turn.started the host writes;
// a trigger the contract does not list is dropped with its time.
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
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	f.out <- draft(event.KindTurnStarted, event.TurnStarted{Trigger: "alarm", ScheduledFor: &due})
	p, _ = turnStartedOf(t, r.waitKind(event.KindTurnStarted, 2), 2)
	if p.Trigger != "" || p.ScheduledFor != nil {
		t.Errorf("unknown trigger kept: %+v", p)
	}
}

// A stop of the background work while a turn runs does nothing: the owner asked for no interrupt. A plain stop
// behind it still interrupts the turn.
func TestInterrupt_backgroundStopLeavesTheTurn(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})); err != nil {
		t.Fatal(err)
	}
	r.h.mu.Lock()
	interrupting := r.h.interruptCmd
	r.h.mu.Unlock()
	if interrupting != "" {
		t.Errorf("the background stop interrupts the turn (%s)", interrupting)
	}
	if _, err := r.h.Command(cmd(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	c := adapterGot(t, f)
	var p event.TurnInterrupt
	if c.Kind != event.CmdTurnInterrupt || c.ID != "i2" || json.Unmarshal(c.Data, &p) != nil || p.Background {
		t.Fatalf("adapter got %+v, want the plain stop i2", c)
	}
}

// A turn.ended the adapter marks as the end of a turn it announced does not end a turn a message started: the host
// dropped that announcement, and the owner's turn runs on until its own end. The marker is never logged.
func TestProviderTurn_markedEndLeavesTheUserTurn(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- providerTurn()
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		Origin: event.TurnOriginProvider})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool-1", Name: "Bash", Kind: event.ToolKindBash})
	evs := r.waitKind(event.KindToolStarted, 1) // drafts are taken in order: the end is behind
	if n := count(evs, event.KindTurnEnded); n != 0 {
		t.Fatalf("the marked end closed the owner's turn: %v", kinds(evs))
	}
	if hello := r.h.Hello(0); !hello.Busy {
		t.Errorf("hello %+v, want the turn still running", hello)
	}

	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	// A provider turn is ended by its marked end, and the marker stays out of the log.
	f.out <- providerTurn()
	r.waitKind(event.KindTurnStarted, 2)
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		Origin: event.TurnOriginProvider})
	evs = r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded && strings.Contains(string(e.Data), "origin") {
			t.Errorf("turn.ended logged with its marker: %s", e.Data)
		}
	}
}
