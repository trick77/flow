package sessions

import (
	"context"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/store"
)

// quietRow is a plain idle session row of the rig's demo project, known to have nothing scheduled.
func quietRow(t *testing.T, r *rig) string {
	t.Helper()
	id := store.NewID()
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: "q" + id,
		Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/q" + id, Status: "idle"}, nil); err != nil {
		t.Fatal(err)
	}
	r.svc.knownNew(id)
	return id
}

// Quiet is the sandbox auto-update's "nothing works": an open turn, a queued session, background tasks and scheduled
// work say no, everything else yes. Waiting on the owner and archived or ended sessions are no work; the look is at
// the rows and the service's own state only, never the sandboxes area.
func TestQuiet(t *testing.T) {
	idle := string(event.SessionStatusIdle)
	working := string(event.SessionStatusWorking)
	two := 2
	later := func(r *rig, d time.Duration) {
		at := r.svc.now().Add(d)
		r.svc.Now = func() time.Time { return at }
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
		{"turn cut off by a stop", true, func(t *testing.T, r *rig, id string) {
			// failed with turn_started_at kept: running nowhere (turnCutOff), as the summary says.
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusFailed), TurnStarted: true})
		}},
		{"idle", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle})
		}},
		{"background task only", false, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, Background: &two, At: r.svc.now()})
		}},
		{"background task of a failed turn", false, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: string(event.SessionStatusFailed), Background: &two, At: r.svc.now()})
		}},
		{"stale background count", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, Background: &two, At: r.svc.now()})
			later(r, backgroundKeep)
			r.svc.Touch(id) // the idle clock, which starts anew with Flow, does not count
		}},
		{"schedule keep", false, func(t *testing.T, r *rig, id string) {
			r.svc.applySchedule(t.Context(), id, schedState{pending: true, at: r.svc.now()}, 0)
		}},
		{"schedule older than any it holds", true, func(t *testing.T, r *rig, id string) {
			r.svc.applySchedule(t.Context(), id, schedState{pending: true, at: r.svc.now()}, 0)
			later(r, scheduleExpiry)
		}},
		{"schedule not read back yet", false, func(_ *testing.T, r *rig, id string) {
			r.svc.forgetSession(id)
			later(r, 2*backgroundKeep)
		}},
		{"no running host after a restart", true, func(t *testing.T, r *rig, id string) {
			r.svc.forgetSession(id)
			r.svc.recoverScheduled(t.Context(), r.sb.api, id)
		}},
		{"unreadable log", false, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, At: r.svc.now()})
			r.svc.forgetSession(id)
			r.svc.recoverRetry = map[string]*recoverBackoff{id: {wait: recoverRetryFirst}}
		}},
		{"unreadable log, quiet for a day", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, At: r.svc.now()})
			r.svc.forgetSession(id)
			r.svc.recoverRetry = map[string]*recoverBackoff{id: {wait: recoverRetryFirst}}
			later(r, backgroundKeep)
		}},
		{"ended session", true, func(t *testing.T, r *rig, id string) {
			mirror(t, r, id, Mirror{Status: idle, Background: &two, At: r.svc.now()})
			r.svc.forgetSession(id)
			childOf(t, r, quietRow(t, r), id) // only a started session ends
			if err := r.svc.Store.End(t.Context(), id); err != nil {
				t.Fatal(err)
			}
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

// The work of a host that died without a word holds nothing: the idle pass finds the host gone, with the idle stop
// off too. A running host's stays.
func TestQuiet_deadHost(t *testing.T) {
	r, now := idleRig(t)
	r.svc.IdleStopAfter = 0
	ctx := t.Context()
	id := newSession(t, r)
	two := 2
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{Status: string(event.SessionStatusIdle), Background: &two,
		At: *now}); err != nil {
		t.Fatal(err)
	}
	r.svc.applySchedule(ctx, id, schedState{pending: true, at: *now}, 0)
	quiet := func() bool {
		t.Helper()
		idlePass(t, r)
		ok, err := r.svc.Quiet(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	quiet() // first sight: the clock starts
	*now = now.Add(upgradeStopAfter)
	if quiet() {
		t.Error("quiet with the host running")
	}
	r.sb.api.KillUnit(id)
	if !quiet() {
		t.Error("not quiet with the host dead")
	}
	if se, err := r.svc.Store.Get(ctx, id); err != nil || se.BackgroundTasks != 0 {
		t.Errorf("row %d background tasks, %v", se.BackgroundTasks, err)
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
	settings := func(r *rig, id string, _ flowdproto.API) error {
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
