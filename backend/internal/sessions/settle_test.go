package sessions

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

const day = 24 * time.Hour

// quietSince puts a session's last activity at, with status (the mirror's way, as a log event of that time would).
func quietSince(t *testing.T, r *rig, id string, at time.Time, status string) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{At: at, Status: status}); err != nil {
		t.Fatal(err)
	}
}

func settledRow(t *testing.T, r *rig, id string) bool {
	t.Helper()
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return se.SettledAt != nil
}

// A seen session quiet past the limit is set aside and announced; one quiet for less stays.
func TestSettleIdle_quietSessions(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.SettleAfter = 7 * day
	old, young, failed := newSession(t, r), newSession(t, r), newSession(t, r)
	quietSince(t, r, old, now.Add(-8*day), "done")
	quietSince(t, r, young, now.Add(-6*day), "idle")
	quietSince(t, r, failed, now.Add(-9*day), "failed")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	n, err := r.svc.SettleIdle(t.Context())
	if err != nil || n != 2 {
		t.Fatalf("settled %d, %v", n, err)
	}
	if !settledRow(t, r, old) || !settledRow(t, r, failed) || settledRow(t, r, young) {
		t.Errorf("rows: old %v, failed %v, young %v", settledRow(t, r, old), settledRow(t, r, failed),
			settledRow(t, r, young))
	}
	announced := map[string]int{}
	for len(updates) > 0 {
		if e := <-updates; e.Kind == apitypes.AppEventKindSessionUpdated && e.Session != nil && e.Session.Settled {
			announced[e.SessionID]++
		}
	}
	if len(announced) != 2 || announced[old] != 1 || announced[failed] != 1 {
		t.Errorf("session.updated %v", announced)
	}
	// A second pass finds nothing new.
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Errorf("second pass: %d, %v", n, err)
	}
}

// Pinned, unseen, busy, waiting for the owner or archived: never set aside, however old.
func TestSettleIdle_skips(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.SettleAfter = 7 * day
	long := now.Add(-30 * day)
	ids := map[string]string{}
	for _, status := range []string{"working", "approval", "question", "plan", "queued"} {
		id := newSession(t, r)
		quietSince(t, r, id, long, status)
		ids[status] = id
	}
	pinned := newSession(t, r)
	if w := patch(t, r, pinned, `{"pinned":true}`); w.Code != http.StatusOK {
		t.Fatalf("pin: %d %s", w.Code, w.Body)
	}
	quietSince(t, r, pinned, long, "done")
	ids["pinned"] = pinned
	unseen := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), unseen, Mirror{At: long, Status: "done", Unseen: true}); err != nil {
		t.Fatal(err)
	}
	ids["unseen"] = unseen
	archived := newSession(t, r)
	quietSince(t, r, archived, long, "idle")
	if err := r.svc.Archive(t.Context(), archived); err != nil {
		t.Fatal(err)
	}
	ids["archived"] = archived
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Errorf("settled %d, %v", n, err)
	}
	for name, id := range ids {
		if settledRow(t, r, id) {
			t.Errorf("%s set aside", name)
		}
	}
}

// A session the owner brought back stays out of the rule for SettleAfter from then, however old its activity.
func TestSettleIdle_broughtBack(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	clock := now
	r.svc.Now = func() time.Time { return clock }
	r.svc.SettleAfter = 7 * day
	id := newSession(t, r)
	quietSince(t, r, id, now.Add(-30*day), "done")
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 {
		t.Fatalf("first pass: %d, %v", n, err)
	}
	if w := patch(t, r, id, `{"settled":false}`); w.Code != http.StatusOK {
		t.Fatalf("bring back: %d %s", w.Code, w.Body)
	}
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 || settledRow(t, r, id) {
		t.Errorf("right after bringing back: %d, %v", n, err)
	}
	clock = now.Add(6 * day)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Errorf("6 days after bringing back: %d, %v", n, err)
	}
	clock = now.Add(8 * day)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 || !settledRow(t, r, id) {
		t.Errorf("8 days after bringing back: %d, %v", n, err)
	}
}

// RunSettle: off at SettleAfter 0, returning at once without a pass; on, one pass at the start, and it ends with ctx.
func TestRunSettle(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	id := newSession(t, r)
	quietSince(t, r, id, now.Add(-30*day), "idle")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	run := func(ctx context.Context) chan struct{} {
		done := make(chan struct{})
		go func() { r.svc.RunSettle(ctx); close(done) }()
		return done
	}
	returned := func(done chan struct{}) {
		t.Helper()
		waittest.Done(t, "RunSettle returns", done)
	}
	returned(run(t.Context()))
	if settledRow(t, r, id) || len(updatesOf(updates, id)) != 0 {
		t.Error("SettleAfter 0 touched a session")
	}

	r.svc.SettleAfter = 7 * day
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := run(ctx)
	select {
	case e := <-updates:
		if e.SessionID != id || e.Session == nil || !e.Session.Settled {
			t.Errorf("announced %+v", e)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no pass at the start")
	}
	if !settledRow(t, r, id) {
		t.Error("row not set aside")
	}
	cancel()
	returned(done)
}

// Opening an old unseen session counts as the owner looking: the idle rule leaves it for SettleAfter from the mark.
// A mark that clears nothing stamps nothing.
func TestSettleIdle_seenCountsFromTheMark(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	clock := now
	r.svc.Now = func() time.Time { return clock }
	r.svc.SettleAfter = 7 * day
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{At: now.Add(-30 * day), Status: "done", LastSeq: 3,
		Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.MarkSeen(t.Context(), id, 3); err != nil {
		t.Fatal(err)
	}
	seen, _ := r.svc.Store.Get(t.Context(), id)
	if seen.Unseen || seen.UnsettledAt == nil {
		t.Fatalf("after the mark: unseen %v, unsettled_at %v", seen.Unseen, seen.UnsettledAt)
	}
	if err := r.svc.Store.MarkSeen(t.Context(), id, 3); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); !se.UnsettledAt.Equal(*seen.UnsettledAt) {
		t.Errorf("a mark that cleared nothing moved unsettled_at: %v -> %v", seen.UnsettledAt, se.UnsettledAt)
	}
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Errorf("right after the mark: %d, %v", n, err)
	}
	clock = now.Add(8 * day)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 || !settledRow(t, r, id) {
		t.Errorf("8 days after the mark: %d, %v", n, err)
	}
}

// A parent is not set aside while a child it started is busy; with a quiet one it is. A child never is.
func TestSettleIdle_liveChildKeepsTheParent(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.SettleAfter = 7 * day
	long := now.Add(-30 * day)
	mk := func(id string, parent *string) {
		t.Helper()
		if err := s.Create(t.Context(), Session{ID: id, ProjectID: "p1", ParentID: parent, Name: id, Provider: "claude",
			Model: "m", Mode: "auto", Branch: "b-" + id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		parent, child string
		m             Mirror
	}{
		{"p-unseen", "c-unseen", Mirror{At: long, Status: "done", Unseen: true}},
		{"p-working", "c-working", Mirror{At: long, Status: "working"}},
		{"p-quiet", "c-quiet", Mirror{At: long, Status: "done"}},
	} {
		parent := c.parent
		mk(c.parent, nil)
		mk(c.child, &parent)
		quietSince(t, r, c.parent, long, "done")
		if err := s.ApplyMirror(t.Context(), c.child, c.m); err != nil {
			t.Fatal(err)
		}
	}
	// A mark and a set-aside flag left on a child's row keep nothing: only its status counts.
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET unseen = 1 WHERE id = 'c-unseen'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET settled_at = ? WHERE id = 'c-working'`,
		store.Format(long)); err != nil {
		t.Fatal(err)
	}
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 2 {
		t.Errorf("settled %d, %v", n, err)
	}
	for id, want := range map[string]bool{"p-unseen": true, "c-unseen": false, "p-working": false, "p-quiet": true,
		"c-quiet": false} {
		if got := settledRow(t, r, id); got != want {
			t.Errorf("%s: settled %v, want %v", id, got, want)
		}
	}
}
