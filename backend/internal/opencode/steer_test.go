package opencode_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/opencode"
	"github.com/trick77/ship/kit/waittest"
)

// steerHarness runs the adapter alone over a fake serve, its drafts collected: what the host is owed about a steered
// message is the drafts themselves, which the host never logs as they come.
type steerHarness struct {
	t  *testing.T
	f  *fakeServe
	a  *opencode.Adapter
	mu sync.Mutex
	ds []event.EventDraft
	// stop ends the adapter's run as the host's going away does, and waits for it; twice is once.
	stop func()
}

// newSteerHarness starts the adapter over f; wait is its SteerWait (zero: one no test sits through).
func newSteerHarness(t *testing.T, f *fakeServe, wait time.Duration) *steerHarness {
	t.Helper()
	if wait == 0 {
		wait = time.Hour
	}
	if f.onPrompt == nil {
		f.onPrompt = func(int, string) {} // the test pushes the frames itself
	}
	h := &steerHarness{t: t, f: f}
	h.a = opencode.New(opencode.Config{Client: opencode.NewClient(f.URL(), password), Session: sid,
		Dir: t.TempDir(), Model: model, Reconnect: 10 * time.Millisecond, SteerWait: wait,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.a.Run(ctx, out)
	}()
	go func() {
		for {
			select {
			case d := <-out:
				h.mu.Lock()
				h.ds = append(h.ds, d)
				h.mu.Unlock()
			case <-done:
				return
			}
		}
	}()
	h.stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(h.stop)
	return h
}

func (h *steerHarness) drafts() []event.EventDraft {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ds)
}

// waitDrafts waits until cond holds for the drafts so far and returns them.
func (h *steerHarness) waitDrafts(what string, cond func([]event.EventDraft) bool) []event.EventDraft {
	h.t.Helper()
	var ds []event.EventDraft
	waittest.For(h.t, what, func() bool {
		ds = h.drafts()
		return cond(ds)
	})
	return ds
}

// waitKind waits for the n-th draft of kind.
func (h *steerHarness) waitKind(kind event.EventKind, n int) []event.EventDraft {
	h.t.Helper()
	return h.waitDrafts(string(kind), func(ds []event.EventDraft) bool { return countDrafts(ds, kind) >= n })
}

func countDrafts(ds []event.EventDraft, kind event.EventKind) int {
	n := 0
	for _, d := range ds {
		if d.Kind == kind {
			n++
		}
	}
	return n
}

func (h *steerHarness) command(id string, kind event.CommandKind, payload any) {
	h.t.Helper()
	_ = h.a.Send(command(h.t, id, kind, payload))
}

// frame pushes one frame of the session.
func (h *steerHarness) frame(typ string, data map[string]any) {
	d := map[string]any{"sessionID": h.f.sid}
	for k, v := range data {
		d[k] = v
	}
	h.f.push(jsonFrame(typ, d))
}

func (h *steerHarness) delivered(inbox string) {
	h.frame("session.inbox.delivered", map[string]any{"inboxID": inbox})
}

// text pushes a text block and waits for its draft: every frame before it was handled.
func (h *steerHarness) text(id string) {
	h.t.Helper()
	n := countDrafts(h.drafts(), event.KindAssistantText)
	h.frame("session.text.ended", map[string]any{"assistantMessageID": id, "ordinal": 0, "text": id})
	h.waitKind(event.KindAssistantText, n+1)
}

// live starts message m1's turn and waits until its execution runs.
func (h *steerHarness) live() {
	h.t.Helper()
	h.command("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
		Origin: event.MessageOriginUser})
	waitFor(h.t, "the post", func() bool { return h.f.promptCount() == 1 })
	h.frame("session.execution.started", nil)
	h.delivered("msg_m1")
	h.text("msg_a1")
}

// steer hands message id into the open turn.
func (h *steerHarness) steer(id string) {
	h.command(id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: "also " + id,
		Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer})
}

// steered hands message id into the open turn and waits for its post.
func (h *steerHarness) steered(id string) {
	h.t.Helper()
	n := h.f.promptCount()
	h.steer(id)
	waitFor(h.t, "the steer's post", func() bool { return h.f.promptCount() == n+1 })
	h.f.mu.Lock()
	p := h.f.prompts[n]
	h.f.mu.Unlock()
	if p.id != "msg_"+id || p.delivery != "steer" || !p.steered || p.text != "also "+id {
		h.t.Fatalf("posted %+v", p)
	}
}

// end pushes the execution's end and waits for the turn's.
func (h *steerHarness) end(typ string) {
	h.t.Helper()
	n := countDrafts(h.drafts(), event.KindTurnEnded)
	h.frame(typ, nil)
	h.waitKind(event.KindTurnEnded, n+1)
}

// word is a draft about a steered message: its kind and the message it names.
type word struct {
	kind event.EventKind
	id   string
}

// words are the drafts that carry a messageId (the steer's words and turn.started), and every turn.ended, in order.
func words(t *testing.T, ds []event.EventDraft) []word {
	t.Helper()
	var out []word
	for _, d := range ds {
		switch d.Kind {
		case event.KindMessageUser, event.KindMessageQueued, event.KindTurnStarted:
			var p struct {
				MessageID string `json:"messageId"`
				Origin    string `json:"origin"`
			}
			if err := json.Unmarshal(d.Data, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, word{d.Kind, p.MessageID + p.Origin})
		case event.KindTurnEnded:
			var p event.TurnEnded
			if err := json.Unmarshal(d.Data, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, word{d.Kind, string(p.Outcome) + "/" + p.ErrorCode + string(p.Origin)})
		}
	}
	return out
}

func wantWords(t *testing.T, ds []event.EventDraft, want ...word) {
	t.Helper()
	if got := words(t, ds); !slices.Equal(got, want) {
		t.Errorf("drafts %+v\nwant %+v", got, want)
	}
}

var (
	readM2   = word{event.KindMessageUser, "m2"}
	backM2   = word{event.KindMessageQueued, "m2"}
	endedOK  = word{event.KindTurnEnded, "completed/"}
	endedOff = word{event.KindTurnEnded, "interrupted/"}
)

// The agent reads the steer inside the running execution: message.user, then the turn's end; posted as steer, marked.
func TestSteerReadInTheTurn(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 0)
	h.live()
	h.steered("m2")
	h.delivered("msg_m2")
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), readM2, endedOK)
}

// A steer that came too late for its turn: the server starts a run for it, which is that message's own turn, not a
// run of the server's, and ends like any.
func TestSteerLateOwnTurn(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 0)
	h.live()
	h.steered("m2")
	h.end("session.execution.succeeded")
	h.frame("session.execution.started", nil)
	h.delivered("msg_m2")
	h.text("msg_a2")
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
}

// The run that follows the turn is one a background result started: announced as the server's, and the held steer
// delivered in it is read there.
func TestSteerReadInARunOfTheServer(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 0)
	h.live()
	h.steered("m2")
	h.end("session.execution.succeeded")
	h.frame("session.execution.started", nil)
	h.delivered("msg_job")
	h.delivered("msg_m2")
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "provider"}, readM2,
		word{event.KindTurnEnded, "completed/provider"})
}

// A frame before the held steer's delivery that does not say whose the run is leaves it unannounced: the delivery
// still makes it the steer's own turn.
func TestSteerRunNotSettledByOtherFrames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(h *steerHarness)
	}{
		{"another session's step", func(h *steerHarness) {
			h.f.push(jsonFrame("session.step.started", map[string]any{"sessionID": "ses_other",
				"assistantMessageID": "msg_b1"}))
		}},
		{"the owner's command result", func(h *steerHarness) {
			h.delivered("msg_shell")
		}},
		{"an enqueued item", func(h *steerHarness) {
			h.f.push(jobResult(h.f, "msg_job", "sh_1", "completed"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSteerHarness(t, newFake(t), 0)
			h.live()
			h.steered("m2")
			h.end("session.execution.succeeded")
			// The result of a command the owner ran, which the run takes in with what it delivers.
			h.f.push(jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": "msg_shell", "sessionID": h.f.sid,
				"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
					"text": "ls", "metadata": map[string]any{"source": "shell", "shellID": "shl_1"}}}}))
			h.frame("session.execution.started", nil)
			tc.before(h)
			h.delivered("msg_m2")
			h.text("msg_a2")
			h.end("session.execution.succeeded")
			wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
		})
	}
}

// A run that starts while a steer is held and a cancelled job's result is muted is not stopped: the server promotes the
// pending steer with the result, and a steer delivered into a stopped run would never be answered. It is the steer's
// own turn.
func TestSteerRunNotMuted(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	h := newSteerHarness(t, f, 0)
	h.live()
	h.steered("m2")
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.mu.Unlock()
	h.end("session.execution.succeeded")
	h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})
	waitFor(t, "the job's cancel", func() bool { return slices.Equal(f.jobCancelIDs(), []string{"sh_1"}) })
	interrupts := f.interruptCount()
	f.push(jobResult(f, "msg_job", "sh_1", "cancelled"))
	h.frame("session.execution.started", nil)
	h.delivered("msg_job")
	h.delivered("msg_m2")
	h.text("msg_a2")
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
	if n := f.interruptCount(); n != interrupts {
		t.Errorf("%d stops of the steer's run", n-interrupts)
	}
}

// The same when a stream break hid the run's start: the record shows the steer taken in after the muted result, so the
// run is taken up, not stopped, and the steer is read in it.
func TestSteerRunNotMutedAfterBreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	h := newSteerHarness(t, f, 0)
	h.live()
	h.steered("m2")
	h.end("session.execution.succeeded")
	h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})
	waitFor(t, "the job's cancel", func() bool { return slices.Equal(f.jobCancelIDs(), []string{"sh_1"}) })
	f.mu.Lock()
	f.messageList = []map[string]any{{"id": "msg_m2", "type": "user"},
		{"id": "msg_wake", "type": "synthetic",
			"metadata": map[string]any{"source": "shell", "shellID": "sh_1", "jobID": "sh_1", "state": "cancelled"}},
		{"id": "msg_i1", "type": "idle", "outcome": "succeeded"}, {"id": "msg_m1", "type": "user"}}
	f.active = true
	interrupts := f.interruptCalls
	f.mu.Unlock()
	f.closeStreams()
	h.waitKind(event.KindMessageUser, 1)
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "provider"}, readM2,
		word{event.KindTurnEnded, "completed/provider"})
	if n := f.interruptCount(); n != interrupts {
		t.Errorf("%d stops of the steer's run", n-interrupts)
	}
}

// A run started while a steer is held and not announced yet is no turn to the host, which sends the owner's
// background stop and the stop of one task then: both are taken, not dropped as stops while a turn runs.
func TestSteerRunTakesBackgroundStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop event.TurnInterrupt
	}{
		{"background", event.TurnInterrupt{Background: true}},
		{"one task", event.TurnInterrupt{TaskID: "sh_2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.jobs = []map[string]any{runningJob(f, "sh_1"), runningJob(f, "sh_2")}
			h := newSteerHarness(t, f, 0)
			h.waitKind(event.KindTaskStarted, 2)
			h.live()
			h.steered("m2")
			h.end("session.execution.succeeded")
			h.frame("session.execution.started", nil)
			// sh_1's result, which leaves the run unannounced: once its job's end is out, the start was handled.
			f.mu.Lock()
			f.jobs[0]["status"] = "completed"
			f.mu.Unlock()
			f.push(jobResult(f, "msg_j1", "sh_1", "completed"))
			h.waitKind(event.KindTaskEnded, 1)
			h.command("i1", event.CmdTurnInterrupt, tc.stop)
			waitFor(t, "the job's cancel", func() bool { return slices.Equal(f.jobCancelIDs(), []string{"sh_2"}) })
			h.delivered("msg_m2")
			h.end("session.execution.succeeded")
			wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
		})
	}
}

// What meets no live turn of the owner's is handed back at once, nothing posted.
func TestSteerHandedBack(t *testing.T) {
	t.Parallel()
	t.Run("no turn", func(t *testing.T) {
		t.Parallel()
		h := newSteerHarness(t, newFake(t), 0)
		h.steer("m2")
		h.waitKind(event.KindMessageQueued, 1)
		wantWords(t, h.drafts(), backM2)
		if n := h.f.promptCount(); n != 0 {
			t.Errorf("%d posts", n)
		}
	})
	t.Run("prompt not delivered", func(t *testing.T) {
		t.Parallel()
		h := newSteerHarness(t, newFake(t), 0)
		h.command("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
			Origin: event.MessageOriginUser})
		waitFor(t, "the post", func() bool { return h.f.promptCount() == 1 })
		h.steer("m2")
		h.waitKind(event.KindMessageQueued, 1)
		if n := h.f.promptCount(); n != 1 {
			t.Errorf("%d posts", n)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		h := newSteerHarness(t, newFake(t), 0)
		h.live()
		h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{})
		h.steer("m2")
		h.waitKind(event.KindMessageQueued, 1)
		if n := h.f.promptCount(); n != 1 {
			t.Errorf("%d posts", n)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		f.promptStatusFor = func(n int) int {
			if n == 1 {
				return http.StatusBadRequest
			}
			return 0
		}
		h := newSteerHarness(t, f, 0)
		h.live()
		h.steer("m2")
		h.waitKind(event.KindMessageQueued, 1)
		if got := f.cancelledIDs(); len(got) != 0 {
			t.Errorf("cancels %v: a refused post took nothing", got)
		}
	})
}

// A post whose answer was lost may have been taken: it is taken back, and, the server holding nothing under it, handed
// back once the wait finds it in neither the record nor the inbox.
func TestSteerUnclearPost(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.promptStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	h := newSteerHarness(t, f, 20*time.Millisecond)
	h.live()
	h.steer("m2")
	waitFor(t, "the take-back", func() bool { return slices.Contains(f.cancelledIDs(), "msg_m2") })
	h.end("session.execution.succeeded")
	h.waitKind(event.KindMessageQueued, 1)
	wantWords(t, h.drafts(), endedOK, backM2)
}

// Remove (and send now, which the host sends as a remove) takes a held steer back: the cancelled frame hands it back.
// One read already is not taken back, and stays read.
func TestSteerRemove(t *testing.T) {
	t.Parallel()
	t.Run("pending", func(t *testing.T) {
		t.Parallel()
		h := newSteerHarness(t, newFake(t), 0)
		h.live()
		h.steered("m2")
		h.command("r1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"})
		h.waitKind(event.KindMessageQueued, 1)
		h.end("session.execution.succeeded")
		wantWords(t, h.drafts(), backM2, endedOK)
		if got := h.f.cancelledIDs(); !slices.Equal(got, []string{"msg_m2"}) {
			t.Errorf("cancels %v", got)
		}
	})
	t.Run("read first", func(t *testing.T) {
		t.Parallel()
		h := newSteerHarness(t, newFake(t), 0)
		h.live()
		h.steered("m2")
		h.delivered("msg_m2")
		h.waitKind(event.KindMessageUser, 1)
		h.command("r1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"})
		// Behind the remove: once its interrupt is in, the remove was handled.
		h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{})
		waitFor(t, "the stop", func() bool { return h.f.interruptCount() >= 2 })
		h.end("session.execution.interrupted")
		wantWords(t, h.drafts(), readM2, endedOff)
		if got := h.f.cancelledIDs(); len(got) != 0 {
			t.Errorf("cancels %v", got)
		}
	})
	t.Run("delivered meanwhile", func(t *testing.T) {
		t.Parallel()
		// The server delivered it as the take-back went out: 204 without a frame, and the delivery says read.
		f := newFake(t)
		h := newSteerHarness(t, f, 0)
		h.live()
		h.steered("m2")
		f.mu.Lock()
		f.pending = nil
		f.delivered["msg_m2"] = true
		f.mu.Unlock()
		h.command("r1", event.CmdMessageRemove, event.MessageRemove{MessageID: "m2"})
		waitFor(t, "the take-back", func() bool { return slices.Contains(f.cancelledIDs(), "msg_m2") })
		h.delivered("msg_m2")
		h.end("session.execution.succeeded")
		wantWords(t, h.drafts(), readM2, endedOK)
	})
}

// A stop takes every held steer back before its interrupt: the interrupt would leave them for the next post.
func TestSteerStopTakesBackFirst(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 0)
	h.live()
	h.steered("m2")
	n := len(h.f.requests())
	h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{})
	h.waitKind(event.KindMessageQueued, 1)
	h.end("session.execution.interrupted")
	if got := h.f.orderSince(n); len(got) < 2 || got[0] != "cancel" || got[1] != "interrupt" {
		t.Errorf("requests %v, want the take-back before the interrupt", got)
	}
	wantWords(t, h.drafts(), backM2, endedOff)
}

// A take-back that fails leaves the steer held: no word without the cancelled frame. The wait after the turn takes it
// back again.
func TestSteerStopTakeBackFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.cancelStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	// The wait's take-back (the second) is held at the server until the steer was seen still held.
	var calls atomic.Int32
	arrived, release := make(chan struct{}), make(chan struct{})
	f.beforeCancel = func() {
		if calls.Add(1) == 2 {
			close(arrived)
			<-release
		}
	}
	h := newSteerHarness(t, f, 20*time.Millisecond)
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free) // before the adapter stops and the server closes
	h.live()
	h.steered("m2")
	h.command("i1", event.CmdTurnInterrupt, event.TurnInterrupt{})
	waitFor(t, "the stop", func() bool { return f.interruptCount() >= 2 })
	h.end("session.execution.interrupted")
	waittest.Done(t, "the wait's take-back", arrived)
	if got := words(t, h.drafts()); !slices.Equal(got, []word{endedOff}) {
		t.Errorf("drafts %+v: want the steer still held", got)
	}
	free()
	h.waitKind(event.KindMessageQueued, 1)
	wantWords(t, h.drafts(), endedOff, backM2)
}

// A steer still held SteerWait after its turn, with no run started for it, is taken back.
func TestSteerTakenBackAfterWait(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 20*time.Millisecond)
	h.live()
	h.steered("m2")
	h.end("session.execution.succeeded")
	h.waitKind(event.KindMessageQueued, 1)
	wantWords(t, h.drafts(), endedOK, backM2)
	if got := h.f.cancelledIDs(); !slices.Equal(got, []string{"msg_m2"}) {
		t.Errorf("cancels %v", got)
	}
}

// The empty execution a post of an id the server knew resumes is nobody's turn: no run of the server's is announced,
// and the steer still held starts its own turn when its run comes.
func TestSteerEmptyRunIgnored(t *testing.T) {
	t.Parallel()
	h := newSteerHarness(t, newFake(t), 0)
	h.live()
	h.steered("m2")
	h.end("session.execution.succeeded")
	h.frame("session.execution.started", nil)
	h.frame("session.execution.succeeded", nil)
	h.frame("session.execution.started", nil)
	h.delivered("msg_m2")
	h.end("session.execution.succeeded")
	wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
}

// A stream break hid the steer's delivery: the record shows it in the execution, so it is read before the turn's end,
// also when that end says the execution went unseen.
func TestSteerReadFromRecordBeforeExitedEnd(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	h := newSteerHarness(t, f, 0)
	h.live()
	h.steered("m2")
	f.mu.Lock()
	f.messageList = []map[string]any{{"id": "msg_m2", "type": "user"}, {"id": "msg_m1", "type": "user"}}
	f.active = false
	f.mu.Unlock()
	f.closeStreams()
	h.waitKind(event.KindTurnEnded, 1)
	wantWords(t, h.drafts(), readM2, word{event.KindTurnEnded, "error/adapter_exited"})
}

// An end that says the execution went unseen, the steer not in the record: the host sends it again as an ordinary
// message, so the adapter owes no word; it takes the steer back so it cannot run besides.
func TestSteerForgottenAtExitedEnd(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	h := newSteerHarness(t, f, 0)
	h.live()
	h.steered("m2")
	f.mu.Lock()
	f.messageList = []map[string]any{{"id": "msg_m1", "type": "user"}}
	f.active = false
	f.mu.Unlock()
	f.closeStreams()
	h.waitKind(event.KindTurnEnded, 1)
	waitFor(t, "the take-back", func() bool { return slices.Contains(f.cancelledIDs(), "msg_m2") })
	wantWords(t, h.drafts(), word{event.KindTurnEnded, "error/adapter_exited"})
}

// Through the host: a steer read in the turn is logged there, one too late for it opens its own turn.
func TestSteerThroughTheHost(t *testing.T) {
	t.Parallel()
	frame := func(f *fakeServe, typ, inbox string) {
		d := map[string]any{"sessionID": f.sid}
		if inbox != "" {
			d["inboxID"] = inbox
		}
		f.push(jsonFrame(typ, d))
	}
	run := func(t *testing.T) (*rig, *fakeServe) {
		t.Helper()
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		r := newRig(t, opts{serve: f})
		r.send("m1", "one")
		waitFor(t, "the post", func() bool { return f.promptCount() == 1 })
		frame(f, "session.execution.started", "")
		frame(f, "session.inbox.delivered", "msg_m1")
		// Once its text is logged, the turn is live at the adapter: a steer before that would be handed back.
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": "msg_a1",
			"ordinal": 0, "text": "working"}))
		r.waitKind(event.KindAssistantText, 1)
		for _, id := range []string{"m2", "m3"} {
			if _, err := r.h.Command(command(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id,
				Text: "also " + id, Origin: event.MessageOriginUser, WhenBusy: event.WhenBusySteer})); err != nil {
				t.Fatal(err)
			}
		}
		waitFor(t, "the steers' posts", func() bool { return f.promptCount() == 3 })
		return r, f
	}
	turnsOf := func(evs []event.Event) map[string]string {
		out := map[string]string{}
		for _, e := range evs {
			if e.Kind == event.KindMessageUser {
				var u event.UserMessage
				_ = json.Unmarshal(e.Data, &u)
				out[u.MessageID] = e.Turn
			}
		}
		return out
	}
	t.Run("read", func(t *testing.T) {
		t.Parallel()
		r, f := run(t)
		frame(f, "session.inbox.delivered", "msg_m2")
		frame(f, "session.inbox.delivered", "msg_m3")
		frame(f, "session.execution.succeeded", "")
		evs := r.waitKind(event.KindTurnEnded, 1)
		if got := turnsOf(evs); got["m2"] != "t-1" || got["m3"] != "t-1" {
			t.Errorf("user messages in %v, want both in t-1", got)
		}
		if r.h.Queued("m2") || r.h.Queued("m3") {
			t.Error("still queued")
		}
	})
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		r, f := run(t)
		frame(f, "session.inbox.delivered", "msg_m2")
		frame(f, "session.execution.succeeded", "")
		frame(f, "session.execution.started", "")
		frame(f, "session.inbox.delivered", "msg_m3")
		frame(f, "session.execution.succeeded", "")
		evs := r.waitKind(event.KindTurnEnded, 2)
		if got := turnsOf(evs); got["m2"] != "t-1" || got["m3"] != "t-2" {
			t.Errorf("user messages in %v, want m3 opening t-2", got)
		}
		starts, turns := turnStarts(t, evs)
		if len(starts) != 2 || starts[1].MessageID != "m3" || starts[1].Origin != "" || turns[1] != "t-2" {
			t.Errorf("turn.started %+v in %v", starts, turns)
		}
		if n := f.promptCount(); n != 3 {
			t.Errorf("%d posts: nothing is posted again", n)
		}
	})
}

// inboxItem is a pending item as the inbox list answers it.
func inboxItem(f *fakeServe, id, typ, delivery string, metadata map[string]any) map[string]any {
	payload := map[string]any{"text": id}
	if metadata != nil {
		payload["metadata"] = metadata
	}
	return map[string]any{"id": id, "sessionID": f.sid, "type": typ, "delivery": delivery, "payload": payload,
		"time": map[string]any{"created": 1796218990989}}
}

// A life's start takes back the steered messages an earlier life left pending, and nothing else: an ordinary prompt,
// a shell's result and a queued item stay.
func TestSteerSweptAtLifeStart(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	steered := map[string]any{"flow": "steer"}
	f.pending = []map[string]any{inboxItem(f, "msg_old", "user", "steer", steered),
		inboxItem(f, "msg_plain", "user", "steer", nil),
		inboxItem(f, "msg_shell", "synthetic", "steer", map[string]any{"source": "shell"}),
		inboxItem(f, "msg_later", "user", "queue", steered)}
	newSteerHarness(t, f, 0)
	// The job list is read right after the sweep, on the same connect.
	waitFor(t, "the life's start", func() bool { return slices.Contains(f.requests(), "jobs") })
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_old"}) {
		t.Errorf("cancels %v, want the steered one alone", got)
	}
	if got := f.pendingIDs(); !slices.Equal(got, []string{"msg_plain", "msg_shell", "msg_later"}) {
		t.Errorf("pending %v", got)
	}
}

// A sweep the first connect could not make goes before the life's first post.
func TestSteerSweptBeforeFirstPost(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.pending = []map[string]any{inboxItem(f, "msg_old", "user", "steer", map[string]any{"flow": "steer"})}
	f.inboxStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	h := newSteerHarness(t, f, 0)
	h.command("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
		Origin: event.MessageOriginUser})
	waitFor(t, "the post", func() bool { return f.promptCount() == 1 })
	got := f.requests()
	cancel, prompt := slices.Index(got, "cancel"), slices.Index(got, "prompt")
	if cancel < 0 || cancel > prompt || !slices.Equal(f.cancelledIDs(), []string{"msg_old"}) {
		t.Errorf("requests %v, cancels %v: want the take-back before the post", got, f.cancelledIDs())
	}
}

// A host that goes away takes its held steers back before it stops the session: the next host sends them again.
func TestSteerTakenBackWhenTheHostGoes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	h := newSteerHarness(t, f, 0)
	h.live()
	h.steered("m2")
	n := len(f.requests())
	h.stop()
	if got := f.orderSince(n); len(got) < 2 || got[0] != "cancel" || got[1] != "interrupt" {
		t.Errorf("requests %v, want the take-back before the interrupt", got)
	}
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_m2"}) {
		t.Errorf("cancels %v", got)
	}
}

// A stream break while a steer is held, its turn over: once back, the server says what became of it.
func TestSteerSettledAfterBreak(t *testing.T) {
	t.Parallel()
	idle := func(id string) map[string]any {
		return map[string]any{"id": id, "type": "idle", "outcome": "succeeded"}
	}
	user := func(id string) map[string]any { return map[string]any{"id": id, "type": "user"} }
	// broken ends m1's turn, holds m2 and breaks the stream once the server is set up as edit says.
	broken := func(t *testing.T, edit func(f *fakeServe)) *steerHarness {
		t.Helper()
		f := newFake(t)
		h := newSteerHarness(t, f, 0)
		h.live()
		h.steered("m2")
		h.end("session.execution.succeeded")
		f.mu.Lock()
		f.active = false
		edit(f)
		f.mu.Unlock()
		f.closeStreams()
		return h
	}
	t.Run("ran in the break", func(t *testing.T) {
		t.Parallel()
		h := broken(t, func(f *fakeServe) {
			f.messageList = []map[string]any{idle("msg_i2"), user("msg_m2"), idle("msg_i1"), user("msg_m1")}
		})
		h.waitKind(event.KindTurnEnded, 2)
		wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
	})
	t.Run("two ran together in the break", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		h := newSteerHarness(t, f, 0)
		h.live()
		h.steered("m2")
		h.steered("m3")
		h.end("session.execution.succeeded")
		f.mu.Lock()
		f.active = false
		// One run took both: m2 is its turn, m3 read in it, and nothing opens a second turn for m3.
		f.messageList = []map[string]any{idle("msg_i2"), user("msg_m3"), user("msg_m2"), idle("msg_i1"),
			user("msg_m1")}
		f.mu.Unlock()
		f.closeStreams()
		h.waitKind(event.KindTurnEnded, 2)
		// Behind the settle: the next message is posted once the reconnect was handled whole.
		h.command("m4", event.CmdMessageSend, event.MessageSend{MessageID: "m4", Text: "four",
			Origin: event.MessageOriginUser})
		waitFor(t, "the next post", func() bool { return f.promptCount() == 4 })
		wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, word{event.KindMessageUser, "m3"},
			endedOK)
	})
	t.Run("still pending", func(t *testing.T) {
		t.Parallel()
		h := broken(t, func(f *fakeServe) {
			f.messageList = []map[string]any{idle("msg_i1"), user("msg_m1")}
		})
		// The life's start read the inbox once; the settle after the reconnect reads it again.
		waitFor(t, "the settle", func() bool {
			h.f.mu.Lock()
			defer h.f.mu.Unlock()
			return h.f.inboxCalls >= 2
		})
		h.frame("session.execution.started", nil)
		h.delivered("msg_m2")
		h.end("session.execution.succeeded")
		wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
	})
	t.Run("gone in the break", func(t *testing.T) {
		t.Parallel()
		h := broken(t, func(f *fakeServe) {
			// Taken back with its cancelled frame lost in the break.
			f.pending = nil
			f.messageList = []map[string]any{idle("msg_i1"), user("msg_m1")}
		})
		h.waitKind(event.KindMessageQueued, 1)
		wantWords(t, h.drafts(), endedOK, backM2)
	})
	t.Run("turn open at the break", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		h := newSteerHarness(t, f, 0)
		h.live()
		h.steered("m2")
		f.mu.Lock()
		f.active = false
		// m1's execution ended in the break, and the server ran m2 by itself after it.
		f.messageList = []map[string]any{idle("msg_i2"), user("msg_m2"), idle("msg_i1"), user("msg_m1")}
		f.mu.Unlock()
		f.closeStreams()
		h.waitKind(event.KindTurnEnded, 2)
		wantWords(t, h.drafts(), endedOK, word{event.KindTurnStarted, "m2"}, endedOK)
	})
}
