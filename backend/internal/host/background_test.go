package host

import (
	"encoding/json"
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

// The adapter's count is logged only when it changes; a restarted host never carries the logged count on (the
// process that ran those tasks is gone): its 0 comes once, before session.resumed.
func TestBackground_loggedOnChangeAndZeroOnRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	for _, n := range []int{0, 1, 1, 2} {
		r.h.Draft(draft(event.KindSessionBackground, event.SessionBackground{Count: n}))
	}
	if got, want := backgroundCounts(t, r.events()), []int{1, 2}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
	r.stop()

	r = start(t, path, newFake())
	evs := r.events()
	if got, want := backgroundCounts(t, evs), []int{1, 2, 0}; !slices.Equal(got, want) {
		t.Fatalf("session.background %v, want %v", got, want)
	}
	zero, resumed := -1, -1
	for i, e := range evs {
		switch e.Kind {
		case event.KindSessionBackground:
			zero = i
		case event.KindSessionResumed:
			resumed = i
		}
	}
	if zero > resumed {
		t.Errorf("0 at %d, session.resumed at %d: %v", zero, resumed, kinds(evs))
	}
}
