package host

import (
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// steerSpec is a Claude session on the adapter the test gives it (spec's is a replay, which takes no steered message).
func steerSpec() Spec { return steerSpecOf(event.ProviderClaude) }

// steerSpecOf is steerSpec for a session of provider p.
func steerSpecOf(p event.Provider) Spec {
	s := spec()
	s.Session.Replay = false
	s.Session.Provider = p
	return s
}

// steerRig is a host of a Claude session whose turn m1 runs.
func steerRig(t *testing.T) (*rig, *fakeAdapter) { return steerRigOf(t, event.ProviderClaude) }

// steerRigOf is steerRig for a session of provider p.
func steerRigOf(t *testing.T, p event.Provider) (*rig, *fakeAdapter) {
	t.Helper()
	f := newFake()
	r := startCfg(t, Config{Spec: steerSpecOf(p), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	openTurn(t, r, f)
	return r, f
}

// eachSteerProvider runs test once per provider that takes steered messages: the host's side is the same for each.
func eachSteerProvider(t *testing.T, test func(t *testing.T, p event.Provider)) {
	for _, p := range []event.Provider{event.ProviderClaude, event.ProviderOpencode} {
		t.Run(string(p), func(t *testing.T) { test(t, p) })
	}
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
	command(t, r, cmd(t, "probe", event.CmdSettingsSet, event.SettingsSet{Model: "m"}))
	if c := waittest.Recv(t, "the probe", f.got); c.ID != "probe" {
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

// The command's answer says whether the message was handed into the turn, also to a retry while it is unread.
func TestSteer_answer(t *testing.T) {
	r, f := steerRig(t)
	ours, theirs := net.Pipe()
	defer func() { _ = ours.Close() }()
	go r.h.serveConn(t.Context(), theirs)
	enc, dec := json.NewEncoder(ours), json.NewDecoder(ours)
	answer := func(c event.Command) hostproto.Response {
		t.Helper()
		if err := enc.Encode(hostproto.Request{ID: "1", Op: hostproto.OpCommand, Command: &c}); err != nil {
			t.Fatal(err)
		}
		var resp hostproto.Response
		if err := dec.Decode(&resp); err != nil || resp.Error != "" {
			t.Fatalf("answer %+v, %v", resp, err)
		}
		return resp
	}
	for _, dup := range []bool{false, true} {
		if a := answer(steerMsg(t, "m2")); !a.Steered || !a.Queued || a.Duplicate != dup {
			t.Errorf("handed: %+v", a)
		}
	}
	sentMessage(t, f)
	r.h.Draft(about(event.KindMessageUser, "m2"))
	if a := answer(steerMsg(t, "m2")); a.Steered || a.Queued {
		t.Errorf("read: %+v", a)
	}
	r.h.Draft(draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash"}))
	if a := answer(steerMsg(t, "m3")); a.Steered || !a.Queued {
		t.Errorf("queued instead: %+v", a)
	}
}

// The agent reads the message inside the open turn: logged there, with no turn of its own.
func TestSteer_readInTheTurn(t *testing.T) { eachSteerProvider(t, testSteerReadInTheTurn) }

func testSteerReadInTheTurn(t *testing.T, p event.Provider) {
	r, f := steerRigOf(t, p)
	from := len(r.events())
	steerOne(t, r, f, "m2")
	if dup, err := r.h.Command(steerMsg(t, "m2")); !dup || err != nil || !r.h.Steered("m2") {
		t.Errorf("retry: duplicate %v, %v", dup, err)
	}
	r.h.Draft(about(event.KindMessageUser, "other"))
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
	if q := payloads[event.MessageQueued](t, evs, event.KindMessageQueued)[0]; !q.Steer {
		t.Errorf("message.queued %+v", q)
	}
	if d := payloads[event.MessageDequeued](t, evs, event.KindMessageDequeued)[0]; d.Reason != event.DequeueReasonSent {
		t.Errorf("message.dequeued %+v", d)
	}
	if u := userMessage(t, evs[2]); evs[2].Turn != "t-1" || u.MessageID != "m2" || u.Text != "also m2" ||
		u.Origin != event.MessageOriginUser {
		t.Errorf("message.user %+v in %q", u, evs[2].Turn)
	}
	nothingSent(t, r, f)
}

// It came too late: the turn's end starts nothing while the adapter holds it, whatever else is queued; Claude Code's
// own turn for it opens without a second send, and the queue runs on after that one.
func TestSteer_lateStart(t *testing.T) { eachSteerProvider(t, testSteerLateStart) }

func testSteerLateStart(t *testing.T, provider event.Provider) {
	for _, end := range []event.EventDraft{turnEnd(event.TurnOutcomeCompleted, ""),
		turnEnd(event.TurnOutcomeError, "rate_limit")} { // the process runs on after an error like that
		r, f := steerRigOf(t, provider)
		command(t, r, send(t, "m0", "before"))
		steerOne(t, r, f, "m2")
		command(t, r, send(t, "m3", "behind"))
		r.h.Draft(end)
		command(t, r, send(t, "m4", "last"))
		r.h.Draft(about(event.KindTurnStarted, "m3")) // not handed: ignored
		if n := count(r.events(), event.KindTurnStarted); n != 1 || !r.h.Steered("m2") {
			t.Fatalf("%d turns, steered %v", n, r.h.Steered("m2"))
		}
		nothingSent(t, r, f)
		r.h.Draft(about(event.KindTurnStarted, "m2"))
		evs := r.events()
		p, turn := turnStartedOf(t, evs, 2)
		if want := (event.TurnStarted{MessageID: "m2", Provider: provider, Model: "m",
			Effort: event.EffortDefault}); p != want || turn != "t-2" {
			t.Errorf("turn.started %+v in %q", p, turn)
		}
		if h := r.h.Hello(0); !h.Busy || h.Status != event.SessionStatusWorking {
			t.Errorf("hello %+v", h)
		}
		if got := users(t, evs); !slices.Equal(got, []string{"m1", "m2"}) {
			t.Errorf("user messages %v", got)
		}
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		if m := sentMessage(t, f); m.MessageID != "m0" {
			t.Errorf("after it the adapter got %+v", m)
		}
		r.stop()
	}
}

// A stop hands it back: an ordinary queued message at its place, sent once by the queue. The order holds across a
// restart.
func TestSteer_handBackAfterInterrupt(t *testing.T) {
	r, f := steerRig(t)
	steerOne(t, r, f, "m2")
	command(t, r, send(t, "m3", "behind"))
	command(t, r, cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	if c := waittest.Recv(t, "the interrupt", f.got); c.Kind != event.CmdTurnInterrupt {
		t.Fatalf("the adapter got %s", c.Kind)
	}
	r.h.Draft(about(event.KindMessageQueued, "m2"))
	r.h.Draft(about(event.KindMessageQueued, "m2")) // no second time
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
	if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
		t.Errorf("user messages %v", got)
	}
}

// Sent now, the adapter is asked to take it back first: unread, it ends the turn and runs ahead of what is queued;
// read meanwhile, the turn goes on.
func TestSteer_sendNow(t *testing.T) { eachSteerProvider(t, testSteerSendNow) }

func testSteerSendNow(t *testing.T, p event.Provider) {
	now := func(t *testing.T) (*rig, *fakeAdapter) {
		r, f := steerRigOf(t, p)
		command(t, r, send(t, "m0", "before"))
		steerOne(t, r, f, "m2")
		for _, id := range []string{"n1", "n2"} { // the second changes nothing
			command(t, r, cmd(t, id, event.CmdMessageSendNow, event.MessageSendNow{MessageID: "m2"}))
		}
		c := waittest.Recv(t, "the take-back", f.got)
		if c.Kind != event.CmdMessageRemove || string(c.Data) != `{"messageId":"m2"}` {
			t.Fatalf("the adapter got %s %s", c.Kind, c.Data)
		}
		nothingSent(t, r, f)
		qs := payloads[event.MessageQueued](t, r.events(), event.KindMessageQueued)
		if q := qs[len(qs)-1]; len(qs) != 2 || !q.Steer || q.Front {
			t.Errorf("%d message.queued, the last %+v", len(qs), q)
		}
		return r, f
	}
	t.Run("unread", func(t *testing.T) {
		r, f := now(t)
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
	})
	t.Run("read", func(t *testing.T) {
		r, f := now(t)
		r.h.Draft(about(event.KindMessageUser, "m2"))
		command(t, r, cmd(t, "probe2", event.CmdSettingsSet, event.SettingsSet{Model: "m"}))
		if c := waittest.Recv(t, "the probe", f.got); c.ID != "probe2" {
			t.Errorf("the adapter got %s %s", c.Kind, c.Data)
		}
		if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
			t.Errorf("user messages %v", got)
		}
	})
	t.Run("process gone", func(t *testing.T) {
		r, f := now(t)
		r.h.Draft(turnEnd(event.TurnOutcomeError, "provider_exited"))
		if m := sentMessage(t, f); m.MessageID != "m2" {
			t.Errorf("the adapter got %+v", m)
		}
	})
	t.Run("removed after all", func(t *testing.T) {
		r, f := now(t)
		command(t, r, cmd(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"}))
		waittest.Recv(t, "the removal", f.got)
		r.h.Draft(about(event.KindMessageQueued, "m2"))
		if r.h.Queued("m2") {
			t.Error("still queued")
		}
		command(t, r, cmd(t, "probe2", event.CmdSettingsSet, event.SettingsSet{Model: "m"}))
		if c := waittest.Recv(t, "the probe", f.got); c.ID != "probe2" {
			t.Errorf("the adapter got %s %s", c.Kind, c.Data)
		}
	})
}

// A draft the host cannot take ends the wait for it all the same: the message is an ordinary queued one.
func TestSteer_ignoredDraft(t *testing.T) {
	t.Run("started in an open turn", func(t *testing.T) {
		r, f := steerRig(t)
		steerOne(t, r, f, "m2")
		r.h.Draft(about(event.KindTurnStarted, "m2"))
		if r.h.Steered("m2") || !r.h.Queued("m2") {
			t.Errorf("steered %v, queued %v", r.h.Steered("m2"), r.h.Queued("m2"))
		}
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" {
			t.Errorf("the adapter got %+v", m)
		}
	})
	t.Run("read with no turn", func(t *testing.T) {
		r, f := steerRig(t)
		steerOne(t, r, f, "m2")
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		r.h.Draft(about(event.KindMessageUser, "m2"))
		if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" {
			t.Errorf("the adapter got %+v", m)
		}
	})
}

// A turn another session's message or report started takes no steered message: its end is that session's answer.
func TestSteer_turnOfAnotherSession(t *testing.T) {
	for name, c := range map[string]func(*testing.T) event.Command{
		"peer": func(t *testing.T) event.Command {
			return cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "x",
				Origin: event.MessageOriginPeerSession, FromSession: "other"})
		},
		"parent": func(t *testing.T) event.Command {
			return cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "x",
				Origin: event.MessageOriginParentSession, FromSession: "other"})
		},
		"report": func(t *testing.T) event.Command {
			return cmd(t, "m1", event.CmdChildReport, event.ChildReport{Session: "other", Title: "x",
				Outcome: event.ReportOutcomeDone, Summary: "x"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			r := startCfg(t, Config{Spec: steerSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
			command(t, r, c(t))
			nextSend(t, f)
			command(t, r, steerMsg(t, "m2"))
			if r.h.Steered("m2") || !r.h.Queued("m2") {
				t.Errorf("steered %v, queued %v", r.h.Steered("m2"), r.h.Queued("m2"))
			}
			// The owner's own turn that follows takes one again.
			r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
			sentMessage(t, f)
			steerOne(t, r, f, "m3")
		})
	}
}

// The log tells whose turn is open: the message before its turn.started, not one read in it, and no turn's after it.
func TestSteer_turnOriginRecovered(t *testing.T) {
	ev := func(k event.EventKind, turn string, p any) event.Event {
		t.Helper()
		e, err := event.New(sid, k, time.Now(), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Turn = turn
		return e
	}
	evs := []event.Event{
		ev(event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m1", Origin: event.MessageOriginPeerSession}),
		ev(event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "m1"}),
		ev(event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m2", Origin: event.MessageOriginUser}),
		ev(event.KindTurnEnded, "t-1", event.TurnEnded{Outcome: event.TurnOutcomeCompleted}),
		ev(event.KindMessageUser, "t-2", event.UserMessage{MessageID: "m3", Origin: event.MessageOriginUser}),
		ev(event.KindTurnStarted, "t-2", event.TurnStarted{MessageID: "m3"}),
		ev(event.KindTurnEnded, "t-2", event.TurnEnded{Outcome: event.TurnOutcomeCompleted}),
		ev(event.KindTurnStarted, "t-3", event.TurnStarted{Origin: event.TurnOriginProvider}),
	}
	m := event.MessageSend{MessageID: "m9", Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer}
	for n, want := range map[int]bool{2: false, 3: false, 4: false, 6: true, 7: false, 8: false} {
		h := &Host{cfg: Config{Spec: steerSpec()}, seen: map[string]bool{}, reported: map[string]bool{}}
		h.recover(evs[:n])
		if got := h.steers(m); got != want {
			t.Errorf("after %d events: steers %v, want %v", n, got, want)
		}
	}
}

// A removal waits for the adapter's word: unread, the message leaves removed; read, it stays.
func TestSteer_remove(t *testing.T) { eachSteerProvider(t, testSteerRemove) }

func testSteerRemove(t *testing.T, p event.Provider) {
	remove := func(t *testing.T) (*rig, *fakeAdapter) {
		r, f := steerRigOf(t, p)
		steerOne(t, r, f, "m2")
		command(t, r, cmd(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"}))
		if c := waittest.Recv(t, "the removal", f.got); c.Kind != event.CmdMessageRemove {
			t.Fatalf("the adapter got %s", c.Kind)
		}
		if count(r.events(), event.KindMessageDequeued) != 0 {
			t.Error("removed before the adapter took it back")
		}
		return r, f
	}
	dequeued := func(t *testing.T, r *rig, reason event.DequeueReason) event.Event {
		t.Helper()
		evs := r.events()
		i := slices.Index(kinds(evs), event.KindMessageDequeued)
		ds := payloads[event.MessageDequeued](t, evs, event.KindMessageDequeued)
		if len(ds) != 1 || ds[0].Reason != reason || r.h.Queued("m2") {
			t.Fatalf("message.dequeued %d, queued %v", len(ds), r.h.Queued("m2"))
		}
		return evs[i]
	}
	t.Run("unread", func(t *testing.T) {
		r, f := remove(t)
		r.h.Draft(about(event.KindMessageQueued, "m2"))
		if e := dequeued(t, r, event.DequeueReasonRemoved); e.Cmd != "x1" {
			t.Errorf("cmd %q", e.Cmd)
		}
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		nothingSent(t, r, f)
	})
	t.Run("read", func(t *testing.T) {
		r, _ := remove(t)
		r.h.Draft(about(event.KindMessageUser, "m2"))
		dequeued(t, r, event.DequeueReasonSent)
		if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
			t.Errorf("user messages %v", got)
		}
	})
	t.Run("started", func(t *testing.T) {
		r, _ := remove(t)
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		r.h.Draft(about(event.KindTurnStarted, "m2"))
		dequeued(t, r, event.DequeueReasonSent)
	})
	t.Run("process gone", func(t *testing.T) {
		r, f := remove(t)
		r.h.Draft(turnEnd(event.TurnOutcomeError, "provider_exited"))
		dequeued(t, r, event.DequeueReasonRemoved)
		nothingSent(t, r, f)
	})
}

// What cannot be steered queues as ever.
func TestSteer_downgrades(t *testing.T) {
	plain := func(t *testing.T, r *rig, f *fakeAdapter, c event.Command) {
		t.Helper()
		command(t, r, c)
		qs := payloads[event.MessageQueued](t, r.events(), event.KindMessageQueued)
		if len(qs) != 1 || qs[0].Steer || !r.h.Queued("m2") || r.h.Steered("m2") {
			t.Errorf("%d message.queued, queued %v, steered %v", len(qs), r.h.Queued("m2"), r.h.Steered("m2"))
		}
		nothingSent(t, r, f)
	}
	with := func(t *testing.T, edit func(*event.MessageSend)) event.Command {
		m := event.MessageSend{MessageID: "m2", Text: "x", Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer}
		edit(&m)
		return cmd(t, "m2", event.CmdMessageSend, m)
	}
	t.Run("pending request", func(t *testing.T) {
		r, f := steerRig(t)
		r.h.Draft(draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash"}))
		plain(t, r, f, steerMsg(t, "m2"))
	})
	t.Run("attachments", func(t *testing.T) {
		r, f := steerRig(t)
		plain(t, r, f, with(t, func(m *event.MessageSend) { m.Attachments = []event.Attachment{{ID: "a1"}} }))
	})
	t.Run("origin", func(t *testing.T) {
		r, f := steerRig(t)
		plain(t, r, f, with(t, func(m *event.MessageSend) { m.Origin = event.MessageOriginParentSession }))
	})
	for name, edit := range map[string]func(*Spec){
		"replay": func(s *Spec) { s.Session.Replay = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := steerSpec()
			edit(&s)
			f := newFake()
			r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
			openTurn(t, r, f)
			plain(t, r, f, steerMsg(t, "m2"))
		})
	}
	t.Run("provider turn", func(t *testing.T) {
		f := newFake()
		r := startCfg(t, Config{Spec: steerSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
		r.h.Draft(providerTurn())
		plain(t, r, f, steerMsg(t, "m2"))
	})
	t.Run("idle", func(t *testing.T) {
		f := newFake()
		r := startCfg(t, Config{Spec: steerSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
		command(t, r, steerMsg(t, "m2"))
		if m := sentMessage(t, f); m.WhenBusy != "" || r.h.Queued("m2") {
			t.Errorf("the adapter got %+v", m)
		}
	})
}

// The provider process goes with the turn: the message runs from the queue, once.
func TestSteer_processGone(t *testing.T) {
	for _, code := range []string{"adapter_exited", "provider_exited"} {
		r, f := steerRig(t)
		steerOne(t, r, f, "m2")
		r.h.Draft(turnEnd(event.TurnOutcomeError, code))
		if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" {
			t.Errorf("%s: the adapter got %+v", code, m)
		}
		r.h.Draft(about(event.KindMessageQueued, "m2")) // the late word about it changes nothing
		nothingSent(t, r, f)
		if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
			t.Errorf("%s: user messages %v", code, got)
		}
	}
}

// A shutdown when idle waits for the adapter's word about a handed message, also when it comes after the turn's end:
// a turn Claude Code starts for it runs and ends before the host stops, and the message never runs again; one given
// back stays queued for the next start.
func TestSteer_shutdownWhenIdle(t *testing.T) {
	stopped := func(r *rig) bool {
		select {
		case <-r.h.Stopped():
			return true
		default:
			return false
		}
	}
	shutdown := func(t *testing.T, r *rig, f *fakeAdapter) {
		command(t, r, cmd(t, "down", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop,
			WhenIdle: true}))
		if c := waittest.Recv(t, "the shutdown", f.got); c.Kind != event.CmdHostShutdown {
			t.Fatalf("the adapter got %s", c.Kind)
		}
	}
	for _, when := range []string{"during the turn", "after its end"} { // when the shutdown comes
		after := when == "after its end"
		t.Run("its turn "+when, func(t *testing.T) {
			r, f := steerRig(t)
			steerOne(t, r, f, "m2")
			if !after {
				shutdown(t, r, f)
			}
			r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
			if after {
				shutdown(t, r, f)
			}
			if stopped(r) {
				t.Fatal("stopped with the message handed")
			}
			r.h.Draft(about(event.KindTurnStarted, "m2"))
			if stopped(r) || r.h.Queued("m2") {
				t.Fatalf("stopped %v, queued %v in its turn", stopped(r), r.h.Queued("m2"))
			}
			r.h.Draft(turnEnd(event.TurnOutcomeInterrupted, ""))
			if !stopped(r) {
				t.Fatal("no stop after its turn")
			}
			r.stop()
			f = newFake()
			r = startCfg(t, Config{Spec: steerSpec(), LogPath: r.path, Adapter: f})
			nothingSent(t, r, f)
			if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
				t.Errorf("user messages %v", got)
			}
		})
		t.Run("given back "+when, func(t *testing.T) {
			r, f := steerRig(t)
			steerOne(t, r, f, "m2")
			if !after {
				shutdown(t, r, f)
			}
			r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
			if after {
				shutdown(t, r, f)
			}
			if stopped(r) {
				t.Fatal("stopped with the message handed")
			}
			r.h.Draft(about(event.KindMessageQueued, "m2"))
			if !stopped(r) || !r.h.Queued("m2") {
				t.Fatalf("stopped %v, queued %v", stopped(r), r.h.Queued("m2"))
			}
		})
	}
}

// A late start whose turn the host cannot open still ends the wait for it: the queue behind it runs, a shutdown when
// idle stops.
func TestSteer_lateStartNotOpened(t *testing.T) {
	t.Run("gone from the queue", func(t *testing.T) {
		r, f := steerRig(t)
		steerOne(t, r, f, "m2")
		command(t, r, send(t, "m3", "behind"))
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		r.h.mu.Lock()
		r.h.queue = slices.DeleteFunc(r.h.queue, func(m event.MessageSend) bool { return m.MessageID == "m2" })
		r.h.mu.Unlock()
		r.h.Draft(about(event.KindTurnStarted, "m2"))
		if m := sentMessage(t, f); m.MessageID != "m3" {
			t.Errorf("the adapter got %+v", m)
		}
	})
	t.Run("not logged, shutdown when idle", func(t *testing.T) {
		r, f := steerRig(t)
		steerOne(t, r, f, "m2")
		command(t, r, cmd(t, "down", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop,
			WhenIdle: true}))
		waittest.Recv(t, "the shutdown", f.got)
		r.h.Draft(turnEnd(event.TurnOutcomeCompleted, ""))
		_ = r.h.w.Close() // every append fails from here
		r.h.Draft(about(event.KindTurnStarted, "m2"))
		select {
		case <-r.h.Stopped():
		default:
			t.Fatal("no stop")
		}
	})
}

// The adapter exits or the host stops with a message handed: the next host sends it once.
func TestSteer_restart(t *testing.T) { eachSteerProvider(t, testSteerRestart) }

func testSteerRestart(t *testing.T, p event.Provider) {
	for name, end := range map[string]func(*rig, *fakeAdapter){
		"adapter exit": func(r *rig, f *fakeAdapter) { close(f.out); r.waitKind(event.KindTurnEnded, 1) },
		"stop":         func(*rig, *fakeAdapter) {},
		"shutdown": func(r *rig, _ *fakeAdapter) {
			command(r.t, r, cmd(r.t, "down", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := steerRigOf(t, p)
			steerOne(t, r, f, "m2")
			end(r, f)
			r.stop()
			if r.h.Steered("m2") {
				t.Error("still handed")
			}
			f = newFake()
			r = startCfg(t, Config{Spec: steerSpecOf(p), LogPath: r.path, Adapter: f})
			if m := sentMessage(t, f); m.MessageID != "m2" || m.WhenBusy != "" || r.h.Steered("m2") {
				t.Errorf("the adapter got %+v", m)
			}
			nothingSent(t, r, f)
			if got := users(t, r.events()); !slices.Equal(got, []string{"m1", "m2"}) {
				t.Errorf("user messages %v", got)
			}
		})
	}
}
