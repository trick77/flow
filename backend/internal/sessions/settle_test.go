package sessions

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/ship/kit/waittest"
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
	asks := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), asks, Mirror{At: long, LastSeq: 900, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	quietSince(t, r, asks, long, "done")
	r.svc.AsksOwner(t.Context(), asks, 900)
	ids["asks"] = asks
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

// An approved spec is not set aside, by the idle rule or by hand, until a build was started from it.
func TestSettle_readySpec(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.SettleAfter = 7 * day
	spec := approvedSpec(t, r, "p1")
	quietSince(t, r, spec, now.Add(-30*day), "done")
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Errorf("idle rule settled %d, %v", n, err)
	}
	if w := patch(t, r, spec, `{"settled":true}`); w.Code != http.StatusConflict {
		t.Errorf("by hand: %d %s", w.Code, w.Body)
	}
	yes := true
	if err := r.svc.Store.Update(t.Context(), spec, Patch{Settled: &yes}); !errors.Is(err, ErrBusy) {
		t.Errorf("the write's own guard: %v", err)
	}
	if settledRow(t, r, spec) {
		t.Fatal("ready spec set aside")
	}
	builtRow(t, r, spec)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 || !settledRow(t, r, spec) {
		t.Errorf("built: settled %d, %v", n, err)
	}
}

// A build that fails to start gives back the spec the idle rule set aside while it was starting.
func TestSettle_failedBuildGivesTheSpecBack(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.SettleAfter = 7 * day
	spec := approvedSpec(t, r, "p1")
	quietSince(t, r, spec, now.Add(-30*day), "done")
	r.sb.err = apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "")
	r.sb.ensuring, r.sb.proceed = make(chan struct{}), make(chan struct{})
	code := make(chan int, 1)
	go func() { code <- create(t, r, buildBody(spec, "b1")).Code }()
	waittest.Recv(t, "the bring-up", r.sb.ensuring)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 {
		t.Errorf("settled %d while the build starts, %v", n, err)
	}
	close(r.sb.proceed)
	if c := waittest.Recv(t, "the create's answer", code); c != http.StatusServiceUnavailable {
		t.Errorf("create: %d", c)
	}
	if se := row(t, r, spec); se.BuiltBy != nil || se.SettledAt != nil {
		t.Errorf("spec after the failed build: built by %v, settled at %v", se.BuiltBy, se.SettledAt)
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
