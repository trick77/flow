package chats

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"log/slog"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// The end of an answer: running off, answered at the turn's end, the unit stopped after it, the owner told. A turn
// that ended interrupted is no failure; one in error or lost is.
func TestFollower_endsTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome event.TurnOutcome
		failed  bool
	}{
		{"completed", event.TurnOutcomeCompleted, false},
		{"interrupted", event.TurnOutcomeInterrupted, false},
		{"error", event.TurnOutcomeError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.fake.Script = endScript(t, tc.outcome)
			h.start(t)
			c, err := h.svc.Create(t.Context(), "Why?")
			if err != nil {
				t.Fatal(err)
			}
			got := h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
			if got.Failed != tc.failed || got.AnsweredSeq == 0 || got.FollowedSeq != got.AnsweredSeq {
				t.Errorf("row %+v", got)
			}
			if !got.Unread() {
				t.Errorf("row %+v: want unread until seen", got)
			}
			if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
				t.Errorf("unit after the answer: %+v, %v", st, err)
			}
			if h.published() < 2 { // create, then the end
				t.Errorf("%d chats.updated, want the create's and the end's", h.published())
			}
		})
	}
}

// A unit that dies without a turn end leaves nothing in the log and its stream goes on: the follower's unit check
// is all that sees it, and the chat fails. The next question works: the turn the crash left open is logged lost at
// the start and is not this answer's end.
func TestFollower_unitDiesWithoutATurnEnd(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the turn", func(c Chat) bool { return c.FollowedSeq > 0 })
	before := h.published()
	h.fake.KillUnit(c.ID)
	got := h.waitRow(t, c.ID, "the failure", func(c Chat) bool { return !c.Running })
	if !got.Failed || !got.Unread() {
		t.Errorf("row %+v, want failed and unread", got)
	}
	if got.AnsweredSeq != got.FollowedSeq {
		t.Errorf("row %+v: answered_seq %d, want the follower's %d (unread until seen)", got, got.AnsweredSeq,
			got.FollowedSeq)
	}
	if h.published() != before+1 {
		t.Errorf("%d chats.updated for the failure, want 1", h.published()-before)
	}

	// The next question clears the failure and answers.
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	if err := h.svc.Ask(t.Context(), c.ID, "And?"); err != nil {
		t.Fatal(err)
	}
	got = h.waitRow(t, c.ID, "the second answer", func(c Chat) bool { return !c.Running && c.AnsweredSeq > got.AnsweredSeq })
	if got.Failed {
		t.Errorf("row %+v: the answer of the second question failed the chat", got)
	}
}

// The unit check spares a healthy answer: a turn that runs on (its stream quiet) is never failed by a check that
// ran while it did.
func TestFollower_checkSparesAHealthyTurn(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the turn", func(c Chat) bool { return c.FollowedSeq > 0 })
	// A check must have run before the assertion: the unit was proven while the turn ran.
	waittest.For(t, "a unit check", func() bool { return h.counted.looked.Load() > 0 })
	if got := h.row(t, c.ID); !got.Running || got.Failed {
		t.Errorf("row %+v: a healthy turn was judged failed", got)
	}
}

// A restart before the turn end catches the end up: each event reaches the meter once (nothing twice) and the end
// is set once.
func TestFollower_restartBeforeTheTurnEnd(t *testing.T) {
	h := newHarness(t)
	log, last := seededLog(t, "c1", event.TurnOutcomeCompleted)
	h.fake.Seed("c1", log, last)
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock, Running: true, FollowedSeq: 2}); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	got := h.waitRow(t, "c1", "the caught-up end", func(c Chat) bool { return !c.Running })
	if got.AnsweredSeq != last || got.Failed {
		t.Errorf("row %+v, want the end at %d", got, last)
	}
	for seq := range int64(4) {
		if n := h.meter.once(seq + 1); n > 1 {
			t.Errorf("seq %d metered %d times", seq+1, n)
		}
	}
	if h.meter.once(1) != 0 || h.meter.once(2) != 0 {
		t.Errorf("events before followed_seq were metered")
	}
}

// A sandbox stopped during an answer fails the chat, and the next question starts it again: the turn the stop left
// open is not that question's end.
func TestFollower_sandboxStopped(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.sbx.setWarm(sandboxes.ErrMayRun)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.fake.KillUnit(c.ID)
	h.sbx.setWarm(sandboxes.ErrNotWarm)
	if got := h.waitRow(t, c.ID, "the failure", func(c Chat) bool { return !c.Running }); !got.Failed || !got.Unread() {
		t.Errorf("row %+v, want failed and unread", got)
	}
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.sbx.setWarm(nil)
	if err := h.svc.Ask(t.Context(), c.ID, "And?"); err != nil {
		t.Fatal(err)
	}
	if got := h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running }); got.Failed {
		t.Errorf("row %+v: the stopped answer failed the next one", got)
	}
}

// A sandbox that is not warm but may run keeps the chat running: the follower asks again and the answer lands once it
// is back.
func TestFollower_sandboxDown(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.sbx.setWarm(sandboxes.ErrMayRun)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the follower asking again", func() bool { return h.sbx.warmCount() > 2 })
	if got := h.row(t, c.ID); !got.Running || got.Failed {
		t.Errorf("row %+v: a down sandbox failed the chat", got)
	}
	h.sbx.setWarm(nil)
	if err := h.svc.Interrupt(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
}

// seededLog is a chat's log as a start finds it: the start, the question and its turn through to the end at the
// outcome, every event numbered in order.
func seededLog(t *testing.T, id string, outcome event.TurnOutcome) ([]event.Event, int64) {
	t.Helper()
	kinds := []struct {
		kind    event.EventKind
		payload any
	}{
		{event.KindSessionStarted, event.SessionStarted{Provider: event.ProviderClaude, Model: Model,
			Effort: Effort, Mode: event.PermissionModeAuto, ProviderSessionID: id}},
		{event.KindMessageUser, event.UserMessage{MessageID: "m1", Text: "Why?", Origin: event.MessageOriginUser}},
		{event.KindTurnStarted, event.TurnStarted{}},
		{event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "Because."}},
		{event.KindTurnEnded, event.TurnEnded{Outcome: outcome, DurationMs: 10}},
	}
	var out []event.Event
	for i, k := range kinds {
		b, err := json.Marshal(k.payload)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, event.Event{V: event.Version, TS: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
			Session: id, Kind: k.kind, Data: b, Seq: int64(i + 1)})
	}
	return out, int64(len(out))
}

// A write that fails at the turn's end is retried: the pass breaks and the turn end is read again (the meter is
// idempotent by session and seq), so the chat is never stranded at running.
func TestFollower_turnEndWriteRetried(t *testing.T) {
	h := newHarness(t)
	hooked := &hookedStore{Store: h.store, failAnswer: 1}
	h.svc.Store = hooked
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	got := h.waitRow(t, c.ID, "the answer retried", func(c Chat) bool { return !c.Running })
	if got.AnsweredSeq == 0 || got.Failed {
		t.Errorf("row %+v", got)
	}
}

// A unit whose stop after the answer fails is stopped on a later try, also by the server started after this one; the
// answer does not wait for it.
func TestFollower_unitStopRetried(t *testing.T) {
	active := func(h *harness, id string) bool {
		st, err := h.fake.Session(context.Background(), id)
		return err == nil && st.Unit == flowdproto.UnitActive
	}
	for _, restart := range []bool{false, true} {
		h := newHarness(t)
		h.counted.failStops(errors.New("flowd went away"))
		h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
		ctx, cancel := context.WithCancel(context.Background())
		if err := h.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); h.svc.Wait() })
		c, err := h.svc.Create(t.Context(), "Why?")
		if err != nil {
			t.Fatal(err)
		}
		h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
		waittest.For(t, "the stop tried again", func() bool { return h.counted.stopCount() >= 2 })
		if !active(h, c.ID) {
			t.Fatal("the unit stopped though every stop failed")
		}
		if restart {
			cancel()
			h.svc.Wait()
			next := &Service{Store: h.svc.Store, Sandboxes: h.sbx, Meter: h.meter, Log: h.svc.Log, Now: h.svc.Now,
				Retry: h.svc.Retry, MaxRetry: h.svc.MaxRetry}
			nctx, ncancel := context.WithCancel(context.Background())
			if err := next.Start(nctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ncancel(); next.Wait() })
		}
		h.counted.failStops(nil)
		waittest.For(t, "the unit stopped", func() bool { return !active(h, c.ID) })
	}
}

// The retried stop spares a chat that was asked again meanwhile, and one that is gone.
func TestService_stopIfIdle(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{c.ID, "gone"} {
		if err := h.svc.stopIfIdle(t.Context(), id); err != nil {
			t.Errorf("stopIfIdle(%s) = %v", id, err)
		}
	}
	if n := h.counted.stopCount(); n != 0 {
		t.Errorf("%d stops of a chat whose answer runs", n)
	}
}

// A unit that dies before it logs anything new leaves the chat unread all the same: the owner saw the log up to
// its end. Seen then takes it back, and a chat with no event at all works alike.
func TestSetFailed_unreadWithoutANewEvent(t *testing.T) {
	for _, seq := range []int64{0, 7} {
		h := newHarness(t)
		if err := h.store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock, UpdatedAt: h.clock,
			Running: true, FollowedSeq: seq, AnsweredSeq: seq, SeenSeq: seq}); err != nil {
			t.Fatal(err)
		}
		if err := h.store.SetFailed(t.Context(), "c1", h.clock); err != nil {
			t.Fatal(err)
		}
		if got := h.row(t, "c1"); !got.Unread() || !got.Failed {
			t.Errorf("row %+v, want failed and unread", got)
		}
		if err := h.svc.Seen(t.Context(), "c1"); err != nil {
			t.Fatal(err)
		}
		if got := h.row(t, "c1"); got.Unread() {
			t.Errorf("row %+v, want read once seen", got)
		}
	}
}

// A running row whose session flowd never knew is failed at once, not redialled for ever.
func TestFollower_unitUnknown(t *testing.T) {
	h := newHarness(t)
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "ghost", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock, Running: true, FollowedSeq: 3}); err != nil {
		t.Fatal(err)
	}
	h.start(t) // the follower starts for the running row; flowd knows no such session
	got := h.waitRow(t, "ghost", "the failure", func(c Chat) bool { return !c.Running })
	if !got.Failed || !got.Unread() {
		t.Errorf("row %+v, want failed and unread", got)
	}
}

// brokenLog fails the first reads of a log.
type brokenLog struct {
	flowdproto.API
	left atomic.Int64
}

func (b *brokenLog) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if b.left.Add(-1) >= 0 {
		return func(yield func(event.Event, error) bool) { yield(event.Event{}, errors.New("flowd restarts")) }
	}
	return b.API.Events(ctx, id, after)
}

// An answered chat whose unit has stopped is not failed on a log that cannot be read just then: neither the stream nor
// the read ahead of the unit's judgment gets through, and the answer's end is still found.
func TestFollower_unreadLogJudgesNoUnit(t *testing.T) {
	h := newHarness(t)
	log, last := seededLog(t, "c1", event.TurnOutcomeCompleted)
	h.fake.Seed("c1", log, last) // no unit runs
	broken := &brokenLog{API: h.fake}
	broken.left.Store(2)
	h.sbx.api = broken
	if err := h.store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock, UpdatedAt: h.clock,
		Running: true, FollowedSeq: 2}); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if got := h.waitRow(t, "c1", "the end", func(c Chat) bool { return !c.Running }); got.Failed || got.AnsweredSeq != last {
		t.Errorf("row %+v: want it answered at %d", got, last)
	}
}

// A log that can never be read fails no chat whose unit runs, and the chat fails once the unit died: it would read as
// running for good, and every question be refused.
func TestFollower_unreadableLogOfADeadUnit(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	broken := &brokenLog{API: h.fake}
	broken.left.Store(math.MaxInt64)
	h.sbx.api = broken
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the log read again and again", func() bool {
		return math.MaxInt64-broken.left.Load() > 4*settleReads
	})
	if got := h.row(t, c.ID); !got.Running || got.Failed {
		t.Fatalf("row %+v: an unreadable log failed a chat whose unit runs", got)
	}
	h.fake.KillUnit(c.ID)
	if got := h.waitRow(t, c.ID, "the failure", func(c Chat) bool { return !c.Running }); !got.Failed {
		t.Errorf("row %+v, want failed", got)
	}
}

// A turn end that arrived before the run's own question is history: asking again after a failure whose old turn
// end is still unread never lets that end close the new answer.
func TestFollower_staleTurnEndNeverClosesALaterAnswer(t *testing.T) {
	h := newHarness(t)
	log, _ := seededLog(t, "c1", event.TurnOutcomeCompleted) // Q1's turn ended at 5, unread
	h.fake.Seed("c1", log, 5)
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock, Failed: true, FollowedSeq: 2, AnsweredSeq: 2, SeenSeq: 2}); err != nil {
		t.Fatal(err)
	}
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	if err := h.svc.Ask(t.Context(), "c1", "And?"); err != nil {
		t.Fatal(err)
	}
	got := h.waitRow(t, "c1", "the new answer", func(c Chat) bool { return !c.Running })
	if got.Failed || got.AnsweredSeq <= 5 {
		t.Errorf("row %+v: want the new question's end, not the old one at 5", got)
	}
}

// The server ended between the start of a chat's unit and the send of its question: nobody sends it any more, so the
// next server fails the run and stops the unit, and the chat can be asked again.
func TestFollower_restartQuestionNeverSent(t *testing.T) {
	h := newHarness(t)
	if err := h.store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock, UpdatedAt: h.clock,
		Running: true, WaitingMsg: "m1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fake.EnsureSession(t.Context(), flowdproto.SessionSpec{ID: "c1", Name: "c1", Chat: true,
		Provider: event.ProviderClaude, Model: Model, Effort: Effort, Mode: event.PermissionModeAuto}); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if got := h.waitRow(t, "c1", "the run's end", func(c Chat) bool { return !c.Running }); !got.Failed {
		t.Errorf("row %+v: want it failed", got)
	}
	waittest.For(t, "the unit's stop", func() bool {
		st, err := h.fake.Session(t.Context(), "c1")
		return err == nil && st.Unit == flowdproto.UnitInactive
	})
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	if err := h.svc.Ask(t.Context(), "c1", "Why?"); err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, "c1", "the answer", func(c Chat) bool { return !c.Running && !c.Failed })
}

// The turn a crash left open is logged lost at the host's next start: a follower that a restart starts while that
// end is still unread waits for the run's question all the same (its id is on the row), or the lost end fails the
// chat under the answer being produced and stops its unit.
func TestFollower_restartWaitsForItsQuestion(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t) // the first question's turn runs into a permission request: open at the crash
	ctx, cancel := context.WithCancel(context.Background())
	if err := h.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); h.svc.Wait() })
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the turn", func(c Chat) bool { return c.FollowedSeq > 0 })
	h.fake.KillUnit(c.ID) // the crash: the turn stays open in the host's bookkeeping
	h.waitRow(t, c.ID, "the failure", func(c Chat) bool { return !c.Running })

	// The next question's start logs that turn lost before the question lands. Its follower is kept from the log
	// — the server goes down before that end was processed — and the row goes on as a crash leaves it.
	h.sbx.setWarm(sandboxes.ErrMayRun)
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	if err := h.svc.Ask(t.Context(), c.ID, "And?"); err != nil {
		t.Fatal(err)
	}
	if got := h.row(t, c.ID); !got.Running || got.WaitingMsg == "" {
		t.Fatalf("row %+v: the run waits for no question", got)
	}
	cancel()
	h.svc.Wait()
	h.sbx.setWarm(nil)

	// The restart: the follower reads the lost end first and answers the question all the same.
	restart := &Service{Store: h.svc.Store, Sandboxes: h.sbx, Meter: h.meter, Log: slog.New(slog.DiscardHandler),
		Now: h.svc.Now}
	rc, rcancel := context.WithCancel(context.Background())
	if err := restart.Start(rc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rcancel(); restart.Wait() })
	got := h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	if got.Failed || got.AnsweredSeq == 0 || got.AnsweredSeq != got.FollowedSeq || got.WaitingMsg != "" {
		t.Errorf("row %+v: the crash's lost end cut the answer off", got)
	}
	if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("unit after the answer: %+v, %v", st, err)
	}
}
