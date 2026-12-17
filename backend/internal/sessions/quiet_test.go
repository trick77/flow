package sessions

import (
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

// quietRow is a plain idle session row of the rig's demo project.
func quietRow(t *testing.T, r *rig) string {
	t.Helper()
	id := store.NewID()
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: "q" + id,
		Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/q" + id, Status: "idle"}, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// Quiet is the sandbox auto-update's "nothing works": an open turn or a queued session says no, everything else
// yes. Waiting on the owner, a schedule's keep, background tasks and archived sessions are no work; the look is at
// the rows only, never the sandboxes area.
func TestQuiet(t *testing.T) {
	idle := string(event.SessionStatusIdle)
	working := string(event.SessionStatusWorking)
	two := 2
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
		{"turn cut off by a stop", true, func(t *testing.T, r *rig, id string) {
			// failed with turn_started_at kept: running nowhere (turnCutOff), as the summary says.
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusFailed), TurnStarted: true})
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

// A send under way is work: its message may just be starting the host (ProjectReady, the boot, the command) while
// the row is still idle, and the sandbox auto-update must not rebuild the instance under it. What remains is a
// message to an already running host: its turn is on the row only once the host logs it.
func TestQuiet_sendUnderWay(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := quietRow(t, r)
	r.sb.ensuring = make(chan struct{}, 1)
	r.sb.proceed = make(chan struct{})
	sent := make(chan error, 1)
	go func() {
		_, err := r.svc.Command(ctx, id, "c1", event.CmdMessageSend,
			event.MessageSend{MessageID: "m1", Text: "go", Origin: event.MessageOriginUser})
		sent <- err
	}()
	<-r.sb.ensuring // the send is in its host start
	if got, err := r.svc.Quiet(ctx); err != nil || got {
		t.Errorf("Quiet during a start = %t, %v; want false", got, err)
	}
	close(r.sb.proceed)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if got, err := r.svc.Quiet(ctx); err != nil || !got {
		t.Errorf("Quiet after the send = %t, %v; want true", got, err)
	}
}
