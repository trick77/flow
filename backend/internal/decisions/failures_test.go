package decisions

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/metering"
)

var errDown = errors.New("the database is down")

// downStore fails every write but Ask, which fails only when noAsk is set.
type downStore struct {
	*memStore
	noAsk bool
}

func (d downStore) Ask(ctx context.Context, q Decision) (int64, bool, error) {
	if d.noAsk {
		return 0, false, errDown
	}
	return d.memStore.Ask(ctx, q)
}
func (downStore) Answer(context.Context, Decision) error               { return errDown }
func (downStore) Fail(context.Context, int64, string, time.Time) error { return errDown }
func (downStore) Forget(context.Context, time.Time) (int64, error)     { return 0, errDown }
func (downStore) Interrupt(context.Context, time.Time) (int64, error)  { return 0, errDown }

// What cannot be written is told and holds nothing up: a sure yes still reaches the owner, and Observe never fails
// the follower.
func TestObserver_storeDown(t *testing.T) {
	t.Parallel()
	const question = "All tests pass. Shall I merge it?"
	setup := func(noAsk bool, a *asker, lookupErr error) (*fixture, *logtest.Log, *[]int64) {
		log, lines := logtest.New()
		var told []int64
		m := newMem()
		o := &Observer{Store: downStore{m, noAsk}, Asker: a, Log: log, Now: func() time.Time { return fixtureNow },
			Lookup:    func(context.Context, string) (Info, error) { return Info{}, lookupErr },
			AsksOwner: func(_ context.Context, _ string, seq int64) { told = append(told, seq) }}
		return &fixture{o: o, store: m, ask: a, se: metering.Session{ID: "s1", ProjectID: "p1"}}, lines, &told
	}
	warned := func(t *testing.T, lines *logtest.Log, msg string, kv ...string) {
		t.Helper()
		lines.Want(t, slog.LevelWarn, msg, append(kv, "err", errDown.Error())...)
	}
	j := job{id: 7, sessionID: "s1", projectID: "p1", seq: 3, input: question}
	t.Run("answer not recorded", func(t *testing.T) {
		t.Parallel()
		f, lines, told := setup(false, &asker{answer: decide.Answer{Probability: 0.99}}, nil)
		f.o.ask(t.Context(), j)
		warned(t, lines, "recording an answer", "id", "7")
		if len(*told) != 1 || (*told)[0] != 3 {
			t.Errorf("told the owner of %v, want the question at 3", *told)
		}
	})
	t.Run("failed question not recorded", func(t *testing.T) {
		t.Parallel()
		f, lines, told := setup(false, &asker{err: errors.New("no model")}, nil)
		f.o.ask(t.Context(), j)
		warned(t, lines, "recording a failed question", "id", "7")
		if len(*told) != 0 {
			t.Errorf("told the owner of %v", *told)
		}
	})
	t.Run("start and daily pass", func(t *testing.T) {
		t.Parallel()
		f, lines, _ := setup(false, nil, nil)
		f.o.init()
		warned(t, lines, "closing an earlier run's pending questions")
		f.o.forget(t.Context())
		warned(t, lines, "forgetting old texts")
	})
	t.Run("question not recorded", func(t *testing.T) {
		t.Parallel()
		f, lines, _ := setup(true, nil, nil)
		f.t = t
		seq := f.turn(question)
		warned(t, lines, "recording a question", "session", "s1", "seq", "3")
		if seq != 3 || len(f.o.queue) != 0 {
			t.Errorf("%d questions queued without a row", len(f.o.queue))
		}
	})
	t.Run("dropped question not recorded", func(t *testing.T) {
		t.Parallel()
		f, lines, _ := setup(false, nil, nil)
		f.t = t
		f.o.init()
		for range queueLen {
			f.o.queue <- job{}
		}
		f.turn(question)
		warned(t, lines, "recording a dropped question", "id", "1")
	})
	t.Run("session unreadable", func(t *testing.T) {
		t.Parallel()
		f, lines, _ := setup(false, nil, errDown)
		f.t = t
		f.send(event.KindTurnStarted, event.TurnStarted{})
		lines.Want(t, slog.LevelDebug, "reading the session", "session", "s1", "err", errDown.Error())
		if len(f.o.live) != 0 {
			t.Error("the session is kept as read: it would never be asked again")
		}
	})
}
