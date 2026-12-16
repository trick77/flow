package host

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// steerSpec is a Claude session on the adapter the test gives it (spec's is a replay, which takes no steered message).
func steerSpec() Spec {
	s := spec()
	s.Session.Replay = false
	return s
}

// steerRig is a host of a Claude session whose turn m1 runs.
func steerRig(t *testing.T) (*rig, *fakeAdapter) {
	t.Helper()
	f := newFake()
	r := startCfg(t, Config{Spec: steerSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	openTurn(t, r, f)
	return r, f
}

func steerMsg(t *testing.T, id string) event.Command {
	t.Helper()
	return cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: "also " + id,
		Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer})
}

func command(t *testing.T, r *rig, c event.Command) {
	t.Helper()
	if _, err := r.h.Command(c); err != nil {
		t.Fatal(err)
	}
}

// steerOne steers id into the open turn and takes the command the adapter gets for it.
func steerOne(t *testing.T, r *rig, f *fakeAdapter, id string) {
	t.Helper()
	command(t, r, steerMsg(t, id))
	if !r.h.Queued(id) || !r.h.Steered(id) {
		t.Fatalf("%s: queued %v, steered %v", id, r.h.Queued(id), r.h.Steered(id))
	}
	m := sentMessage(t, f)
	if m.MessageID != id || m.WhenBusy != event.WhenBusySteer || m.Text != "also "+id {
		t.Fatalf("the adapter got %+v", m)
	}
}

// sentMessage is the next command the adapter got, a message.send.
func sentMessage(t *testing.T, f *fakeAdapter) event.MessageSend {
	t.Helper()
	c := waittest.Recv(t, "a command for the adapter", f.got)
	var m event.MessageSend
	if c.Kind != event.CmdMessageSend || json.Unmarshal(c.Data, &m) != nil {
		t.Fatalf("the adapter got %s %s", c.Kind, c.Data)
	}
	return m
}

// about is a draft of kind about a steered message.
func about(kind event.EventKind, id string) event.EventDraft {
	return draft(kind, map[string]string{"messageId": id})
}

func turnEnd(o event.TurnOutcome, code string) event.EventDraft {
	return draft(event.KindTurnEnded, event.TurnEnded{Outcome: o, ErrorCode: code})
}

// nothingSent asserts that the host handed the adapter nothing more: a command queued now is the next it gets.
func nothingSent(t *testing.T, r *rig, f *fakeAdapter) {
	t.Helper()
	id := "probe-" + strconv.Itoa(len(r.events())) // a log probed in an earlier life holds that probe's id
	command(t, r, cmd(t, id, event.CmdSettingsSet, event.SettingsSet{Model: "m"}))
	if c := waittest.Recv(t, "the probe", f.got); c.ID != id {
		t.Fatalf("the adapter got %s %s", c.Kind, c.Data)
	}
}

// users are the ids of the logged user messages, in order.
func users(t *testing.T, evs []event.Event) []string {
	t.Helper()
	var out []string
	for _, m := range payloads[event.UserMessage](t, evs, event.KindMessageUser) {
		out = append(out, m.MessageID)
	}
	return out
}

// The agent reads the message inside the open turn: logged there, with no turn of its own.
func TestSteer_readInTheTurn(t *testing.T) {
	r, f := steerRig(t)
	from := len(r.events())
	steerOne(t, r, f, "m2")
	if dup, err := r.h.Command(steerMsg(t, "m2")); !dup || err != nil || !r.h.Steered("m2") {
		t.Errorf("retry: duplicate %v, %v", dup, err)
	}
	r.h.Draft(about(event.KindMessageUser, "m2"))
	r.h.Draft(about(event.KindMessageUser, "m2")) // no second time
	if r.h.Queued("m2") || r.h.Steered("m2") {
		t.Error("still queued after it was read")
	}
	r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
	evs := r.events()[from:]
	want := []event.EventKind{event.KindMessageQueued, event.KindMessageDequeued, event.KindMessageUser,
		event.KindTurnEnded, event.KindSessionStatus}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Fatalf("log %v, want %v", got, want)
	}
	if u := userMessage(t, evs[2]); evs[2].Turn != "t-1" || u.MessageID != "m2" || u.Text != "also m2" {
		t.Errorf("message.user %+v in %q", u, evs[2].Turn)
	}
	nothingSent(t, r, f)
}

// It came too late: the turn's end starts nothing while the adapter holds it, whatever else is queued; Claude Code's
// own turn for it opens without a second send, and the queue runs on after that one.
func TestSteer_lateStart(t *testing.T) {
	r, f := steerRig(t)
	command(t, r, send(t, "m0", "before"))
	steerOne(t, r, f, "m2")
	r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
	if n := count(r.events(), event.KindTurnStarted); n != 1 || !r.h.Steered("m2") {
		t.Fatalf("%d turns, steered %v", n, r.h.Steered("m2"))
	}
	nothingSent(t, r, f)
	r.h.Draft(about(event.KindTurnStarted, "m2"))
	evs := r.events()
	if p, turn := turnStartedOf(t, evs, 2); p.MessageID != "m2" || turn != "t-2" {
		t.Errorf("turn.started %+v in %q", p, turn)
	}
	if got := users(t, evs); !slices.Equal(got, []string{"m1", "m2"}) {
		t.Errorf("user messages %v", got)
	}
	r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
	if m := sentMessage(t, f); m.MessageID != "m0" {
		t.Errorf("after it the adapter got %+v", m)
	}
}

// A stop hands it back: an ordinary queued message at its place, sent once by the queue.
func TestSteer_handBackAfterInterrupt(t *testing.T) {
	r, f := steerRig(t)
	steerOne(t, r, f, "m2")
	command(t, r, send(t, "m3", "behind"))
	command(t, r, cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	if c := waittest.Recv(t, "the interrupt", f.got); c.Kind != event.CmdTurnInterrupt {
		t.Fatalf("the adapter got %s", c.Kind)
	}
	r.h.Draft(about(event.KindMessageQueued, "m2"))
	qs := payloads[event.MessageQueued](t, r.events(), event.KindMessageQueued)
	var got []string
	for _, q := range qs {
		got = append(got, q.MessageID)
	}
	if !slices.Equal(got, []string{"m2", "m3", "m2", "m3"}) || !qs[0].Steer || qs[2].Steer || r.h.Steered("m2") {
		t.Fatalf("message.queued %v, steered %v", got, r.h.Steered("m2"))
	}
	r.h.Draft(turnEnd(event.TurnOutcomeInterrupted, ""))
	if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" {
		t.Errorf("the adapter got %+v", m)
	}
	nothingSent(t, r, f)
}

// Sent now, the adapter is asked to take it back first: unread, it ends the turn and runs ahead of what is queued.
func TestSteer_sendNow(t *testing.T) {
	r, f := steerRig(t)
	command(t, r, send(t, "m0", "before"))
	steerOne(t, r, f, "m2")
	command(t, r, cmd(t, "n1", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "m2"}))
	c := waittest.Recv(t, "the take-back", f.got)
	if c.Kind != event.CmdMessageRemove || string(c.Data) != `{"messageId":"m2"}` {
		t.Fatalf("the adapter got %s %s", c.Kind, c.Data)
	}
	r.h.Draft(about(event.KindMessageQueued, "m2"))
	if c := waittest.Recv(t, "the interrupt", f.got); c.Kind != event.CmdTurnInterrupt || c.ID != "n1" {
		t.Fatalf("the adapter got %s %s", c.Kind, c.ID)
	}
	qs := payloads[event.MessageQueued](t, r.events(), event.KindMessageQueued)
	if q := qs[len(qs)-1]; len(qs) != 3 || q.MessageID != "m2" || q.Steer || !q.Front {
		t.Errorf("%d message.queued, the last %+v", len(qs), q)
	}
	r.h.Draft(turnEnd(event.TurnOutcomeInterrupted, ""))
	if m := sentMessage(t, f); m.MessageID != "m2" {
		t.Errorf("the adapter got %+v", m)
	}
}

// A removal waits for the adapter's word: unread, the message leaves removed.
func TestSteer_remove(t *testing.T) {
	r, f := steerRig(t)
	steerOne(t, r, f, "m2")
	command(t, r, cmd(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"}))
	if c := waittest.Recv(t, "the removal", f.got); c.Kind != event.CmdMessageRemove {
		t.Fatalf("the adapter got %s", c.Kind)
	}
	if count(r.events(), event.KindMessageDequeued) != 0 {
		t.Error("removed before the adapter took it back")
	}
	r.h.Draft(about(event.KindMessageQueued, "m2"))
	evs := r.events()
	ds := payloads[event.MessageDequeued](t, evs, event.KindMessageDequeued)
	if len(ds) != 1 || ds[0].Reason != event.DequeueReasonRemoved || r.h.Queued("m2") {
		t.Fatalf("message.dequeued %+v, queued %v", ds, r.h.Queued("m2"))
	}
	r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
	nothingSent(t, r, f)
}

// What cannot be steered queues as ever.
func TestSteer_downgrades(t *testing.T) {
	for name, prep := range map[string]func(*rig) event.Command{
		"pending request": func(r *rig) event.Command {
			r.h.Draft(draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash"}))
			return steerMsg(t, "m2")
		},
		"attachments": func(*rig) event.Command {
			return cmd(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "x",
				Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer, Attachments: []event.Attachment{{ID: "a1"}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := steerRig(t)
			command(t, r, prep(r))
			qs := payloads[event.MessageQueued](t, r.events(), event.KindMessageQueued)
			if len(qs) != 1 || qs[0].Steer || !r.h.Queued("m2") || r.h.Steered("m2") {
				t.Errorf("%d message.queued, queued %v, steered %v", len(qs), r.h.Queued("m2"), r.h.Steered("m2"))
			}
			nothingSent(t, r, f)
		})
	}
}

// The host stops with a message handed: the next host sends it once.
func TestSteer_restart(t *testing.T) {
	r, f := steerRig(t)
	steerOne(t, r, f, "m2")
	r.stop()
	f = newFake()
	r = startCfg(t, Config{Spec: steerSpec(), LogPath: r.path, Adapter: f})
	if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" || r.h.Steered("m2") {
		t.Errorf("the adapter got %+v", m)
	}
	nothingSent(t, r, f)
	if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
		t.Errorf("user messages %v", got)
	}
}
