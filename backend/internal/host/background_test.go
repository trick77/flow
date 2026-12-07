package host

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// backgroundCounts are the session.background counts the log holds, in order.
func backgroundCounts(t *testing.T, evs []event.Event) []int {
	t.Helper()
	var out []int
	for _, e := range evs {
		if e.Kind != event.KindSessionBackground {
			continue
		}
		var p event.SessionBackground
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Count)
	}
	return out
}

func background(n int) event.EventDraft {
	return draft(event.KindSessionBackground, event.SessionBackground{Count: n})
}

// The adapter's count is logged only when it changes.
func TestBackground_loggedOnChange(t *testing.T) {
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), newFake())
	for _, n := range []int{0, 1, 1, 2, 0, 0} {
		r.h.Draft(background(n))
	}
	if got, want := backgroundCounts(t, r.events()), []int{1, 2, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}

// A restarted host never carries the logged count on: the process that ran those tasks is gone. Its 0 comes once,
// before session.resumed, also when the turn was open and is logged lost; a later restart writes none.
func TestBackground_restartWritesZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	r.h.Draft(background(2))
	r.stop()

	r = start(t, path, newFake())
	evs := r.events()
	if got, want := backgroundCounts(t, evs), []int{2, 0}; !slices.Equal(got, want) {
		t.Fatalf("session.background %v, want %v", got, want)
	}
	zero, lost, resumed := -1, -1, -1
	for i, e := range evs {
		switch e.Kind {
		case event.KindSessionBackground:
			zero = i
		case event.KindTurnEnded:
			var te event.TurnEnded
			_ = json.Unmarshal(e.Data, &te)
			if te.Outcome == event.TurnOutcomeLost {
				lost = i
			}
		case event.KindSessionResumed:
			resumed = i
		}
	}
	if lost < 0 || zero > resumed {
		t.Errorf("0 at %d, lost turn at %d, session.resumed at %d: %v", zero, lost, resumed, kinds(evs))
	}
	r.stop()

	r = start(t, path, newFake())
	if got, want := backgroundCounts(t, r.events()), []int{2, 0}; !slices.Equal(got, want) {
		t.Errorf("after a second restart session.background %v, want %v", got, want)
	}
}

// A host that stops (idle stop, archive, host.shutdown) takes the provider process along: its last count is 0, not
// the one the next start would only correct.
func TestBackground_gracefulStopWritesZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	r.h.Draft(background(1))
	r.stop()
	if got, want := backgroundCounts(t, r.events()), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}

// An adapter that dies takes the provider process and its tasks along.
func TestBackground_adapterDeathWritesZero(t *testing.T) {
	f := newFake()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	h, err := New(Config{Spec: spec(), LogPath: path, Adapter: f, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	f.out <- background(1)
	close(f.out)
	if err := h.Pump(context.Background()); err == nil {
		t.Fatal("Pump returned nil for a dead adapter")
	}
	r := &rig{t: t, h: h, path: path}
	if got, want := backgroundCounts(t, r.events()), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}
