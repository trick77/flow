package sessions

import (
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

// Quiet is the sandbox auto-update's "nothing works": an open turn or a queued session says no, everything else
// yes. Waiting on the owner, a schedule's keep, background tasks and archived sessions are no work; the look is at
// the rows only, never the sandboxes area.
func TestQuiet(t *testing.T) {
	idle := string(event.SessionStatusIdle)
	working := string(event.SessionStatusWorking)
	two := 2
	// make is a plain session row of this project's demo project.
	quietRow := func(t *testing.T, r *rig) string {
		t.Helper()
		id := store.NewID()
		if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: "q" + id,
			Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/q" + id, Status: idle}, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	mirror := func(t *testing.T, r *rig, id string, m Mirror) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(t.Context(), id, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		quiet bool
		setup func(t *testing.T, r *rig, id string)
	}{
		{"working turn", false, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: working, TurnStarted: true})
		}},
		{"queued", false, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusQueued)})
		}},
		{"waiting on approval", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusApproval), TurnStarted: true})
		}},
		{"waiting on question", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusQuestion), TurnStarted: true})
		}},
		{"waiting on plan", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusPlan), TurnStarted: true})
		}},
		{"idle", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle})
		}},
		{"background task only", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, Background: &two})
		}},
		{"schedule keep", true, func(t *testing.T, r *rig, id string) {
			r.svc.applySchedule(t.Context(), id, schedState{pending: true, at: r.svc.now()}, 0)
		}},
		{"archived working session", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: working, TurnStarted: true})
			if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(),
				`UPDATE sessions SET archived_at = ? WHERE id = ?`, store.Format(r.svc.now()), id); err != nil {
				t.Fatal(err)
			}
		}},
		{"working child session", false, func(t *testing.T, r *rig, id string) {
			child := quietRow(t, r)
			childOf(t, r, id, child)
			mirror(t, r, child, Mirror{Status: working, TurnStarted: true})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			id := quietRow(t, r)
			c.setup(t, r, id)
			got, err := r.svc.Quiet(t.Context())
			if err != nil || got != c.quiet {
				t.Errorf("Quiet = %t, %v; want %t", got, err, c.quiet)
			}
		})
	}
}
