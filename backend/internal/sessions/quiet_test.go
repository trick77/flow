package sessions

import (
	"context"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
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

// quietProbe asks Quiet at every call that starts a host or sends it something, and keeps the calls that found it quiet.
type quietProbe struct {
	flowdproto.API
	svc   *Service
	calls int
	quiet []string
}

func (q *quietProbe) ask(ctx context.Context, call string) {
	q.calls++
	if ok, err := q.svc.Quiet(ctx); err != nil || ok {
		q.quiet = append(q.quiet, call)
	}
}

func (q *quietProbe) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	q.ask(ctx, "ensure")
	return q.API.EnsureSession(ctx, s)
}

func (q *quietProbe) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	q.ask(ctx, "command")
	return q.API.Command(ctx, c)
}

func (q *quietProbe) PutAttachment(ctx context.Context, id, att string, data []byte) (flowdproto.AttachmentInfo, error) {
	q.ask(ctx, "attachment")
	return q.API.PutAttachment(ctx, id, att, data)
}

// Every path that may start a host counts, from the start to the host's answer, and nothing stays counted after it.
func TestQuiet_everyHostStart(t *testing.T) {
	settings := func(r *rig, id string, api flowdproto.API) error {
		_, _, err := r.svc.CommandHeld(t.Context(), id, "set1", event.CmdSettingsSet, event.SettingsSet{Model: "m2"}, true, true)
		return err
	}
	for name, start := range map[string]func(r *rig, id string, api flowdproto.API) error{
		"create": func(r *rig, _ string, _ flowdproto.API) error {
			_, err := r.svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
				Provider: "claude", Model: "m", Mode: "auto", Title: "new"})
			return err
		},
		"held command": settings,
		"attachment": func(r *rig, id string, _ flowdproto.API) error {
			_, err := r.svc.PutAttachment(t.Context(), id, "a1", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...))
			return err
		},
		"lost turn": func(r *rig, id string, api flowdproto.API) error {
			if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: string(event.SessionStatusFailed),
				TurnStarted: true}); err != nil {
				return err
			}
			r.svc.CloseLostTurns(t.Context(), api)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := quietRow(t, r)
			q := &quietProbe{API: r.sb.api, svc: r.svc}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: q}
			if err := start(r, id, q); err != nil {
				t.Fatal(err)
			}
			if q.calls == 0 || len(q.quiet) != 0 {
				t.Errorf("%d calls, quiet at %v", q.calls, q.quiet)
			}
			if got, err := r.svc.Quiet(t.Context()); err != nil || !got {
				t.Errorf("Quiet afterwards = %t, %v; want true", got, err)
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
