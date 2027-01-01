package sessions

import (
	"context"
	"iter"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// sendHeld is the quiet time passing for the held note of s1: told while the stored row still has its status.
func (s *Service) sendHeld(ctx context.Context, ns *noteState) {
	ns.mu.Lock()
	what, d := s.heldDueLocked(ctx, "s1", ns)
	ns.mu.Unlock()
	s.tell("s1", what, d)
}

// following streams a fixed list of events, then follows live: it blocks until the pass's context ends.
type following struct{ scripted }

func (f following) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		for e, err := range f.scripted.Events(ctx, id, after) {
			if !yield(e, err) {
				return
			}
		}
		<-ctx.Done()
		yield(event.Event{}, ctx.Err())
	}
}

var noteNow = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// noted records the Notify calls, from the follower and its quiet timer alike.
type noted struct {
	mu      sync.Mutex
	got     []string
	details []NoteDetail
}

func (n *noted) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.got)
}

// detailList is the NoteDetail of each recorded call.
func (n *noted) detailList() []NoteDetail {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.details)
}

// noteRig is a rig with one session (status idle) whose Notify calls are recorded. Its quiet timers never fire during
// a test: one that is slow would otherwise be told a held note it does not expect.
func noteRig(t *testing.T) (*rig, Session, *noted) {
	t.Helper()
	r := newRig(t)
	r.svc.Now = func() time.Time { return noteNow }
	r.svc.noteQuiet, r.svc.doneQuiet = time.Hour, time.Hour
	if err := r.svc.Store.Create(t.Context(), Session{ID: "s1", ProjectID: "p1", Name: "s1", Title: "Fix it",
		Provider: "claude", Model: "m", Mode: "auto", Branch: "b", Status: "idle"}, nil); err != nil {
		t.Fatal(err)
	}
	se, err := r.svc.Store.Get(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	n := &noted{}
	r.svc.Notify = func(id, what string, d NoteDetail) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.got = append(n.got, id+" "+what)
		n.details = append(n.details, d)
	}
	return r, se, n
}

// want is what noted holds after notes of s1.
func want(whats ...string) []string {
	var out []string
	for _, w := range whats {
		out = append(out, "s1 "+w)
	}
	return out
}

// ev is an event of the session at seq, at noteNow less age.
func ev(t *testing.T, seq int64, age time.Duration, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e, err := event.New("s1", kind, noteNow.Add(-age), payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = seq
	return e
}

func status(t *testing.T, seq int64, s event.SessionStatus) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindSessionStatus, event.SessionStatusChanged{Status: s})
}

// oldStatus is a status event older than noteMaxAge.
func oldStatus(t *testing.T, seq int64, s event.SessionStatus) event.Event {
	t.Helper()
	return ev(t, seq, noteMaxAge+time.Second, event.KindSessionStatus, event.SessionStatusChanged{Status: s})
}

func turnStarted(t *testing.T, seq int64) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindTurnStarted, event.TurnStarted{})
}

func turnEnded(t *testing.T, seq int64, o event.TurnOutcome) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindTurnEnded, event.TurnEnded{Outcome: o})
}

func text(t *testing.T, seq int64, s string) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindAssistantText, event.AssistantText{BlockID: "b", Text: s})
}

// The follower tells the owner what a session waits for or how its turn ended, with the detail it saw of the event:
// the turn's last reply with its duration, the approval's command, a secret's name alone, the plan's first line. A
// done the next status took back and a turn a sandbox stop lost are no news.
func TestMirror_notifies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events func(t *testing.T) []event.Event
		want   []string
		detail NoteDetail
	}{
		{"done", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), text(t, 2, "All 42 tests pass."),
				ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 240000}),
				status(t, 4, event.SessionStatusDone)}
		}, want(NoteDone), NoteDetail{DurationMs: 240000, Excerpt: "All 42 tests pass."}},
		{"approval", func(t *testing.T) []event.Event {
			return []event.Event{text(t, 1, "let me build"), ev(t, 2, 0, event.KindPermissionRequested,
				event.PermissionRequested{RequestID: "q", Tool: "Bash", Kind: event.PermissionKindCommand,
					Command: "npm run build", Path: "/w", Mode: event.PermissionModeAuto}),
				status(t, 3, event.SessionStatusApproval)}
		}, want(NoteApproval), NoteDetail{Excerpt: "Bash: npm run build"}},
		{"secret", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "q",
				Tool: "secret", Kind: event.PermissionKindSecret, Command: "never this",
				Input: []byte(`{"name":"NPM_TOKEN","purpose":"never this either"}`), Mode: event.PermissionModeAuto}),
				status(t, 2, event.SessionStatusApproval)}
		}, want(NoteSecret), NoteDetail{Excerpt: "NPM_TOKEN"}},
		{"plan", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "q",
				Plan: "\n  \n# Move the API\n\n1. step"}), status(t, 2, event.SessionStatusPlan)}
		}, want(NotePlan), NoteDetail{Excerpt: "# Move the API"}},
		{"done, then working", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusDone), status(t, 2, event.SessionStatusWorking)}
		}, nil, NoteDetail{}},
		{"a lost turn is the sandbox's news", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeLost), status(t, 2, event.SessionStatusFailed)}
		}, nil, NoteDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, se, n := noteRig(t)
			ns := &noteState{}
			r.svc.mirrorPass(t.Context(), scripted{evs: tc.events(t)}, se, map[string]bool{}, map[string]toolInfo{}, ns)
			r.svc.sendHeld(t.Context(), ns) // the stream stayed quiet
			got, d := n.list(), n.detailList()
			if !slices.Equal(got, tc.want) || (len(d) > 0 && d[0] != tc.detail) {
				t.Errorf("notified %q %+v, want %q %+v", got, d, tc.want, tc.detail)
			}
		})
	}
}

// A held done becomes an asks note once the decision model said, within the quiet time, that the turn's reply asks the
// owner; background work of the session's own, an earlier turn's answer or none leave it a done.
func TestMirror_doneThatAsks(t *testing.T) {
	for _, tc := range []struct {
		name       string
		asked      int64
		background int
		want       string
	}{
		{"asks", 3, 0, NoteAsks},
		{"no answer yet", 0, 0, NoteDone},
		{"an earlier turn asked", 1, 0, NoteDone},
		{"background work", 3, 1, NoteDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, se, n := noteRig(t)
			ns := &noteState{}
			evs := []event.Event{turnStarted(t, 1), text(t, 2, "Merge it?"), turnEnded(t, 3, event.TurnOutcomeCompleted),
				ev(t, 4, 0, event.KindSessionBackground, event.SessionBackground{Count: tc.background}),
				status(t, 5, event.SessionStatusDone)}
			r.svc.mirrorPass(t.Context(), scripted{evs: evs}, se, map[string]bool{}, map[string]toolInfo{}, ns)
			if tc.asked > 0 {
				r.svc.AsksOwner(t.Context(), "s1", tc.asked)
			}
			r.svc.sendHeld(t.Context(), ns)
			if got, d := n.list(), n.detailList(); !slices.Equal(got, want(tc.want)) || d[0].Excerpt != "Merge it?" {
				t.Errorf("notified %q %+v, want %q", got, d, tc.want)
			}
		})
	}
}

// A done Flow stopped on within its quiet time is told after the next start; one the owner has seen or an old one is
// not, nor is any other status.
func TestStart_tellsTheDoneHeldAtTheStop(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	r.svc.WaitFollowers()
	n := &noted{}
	start := func(quiet time.Duration) (*Service, func()) {
		svc := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.sb, Hub: r.hub, Log: r.svc.Log,
			Retry: 10 * time.Millisecond, doneQuiet: quiet, Notify: func(_, what string, _ NoteDetail) {
				n.mu.Lock()
				defer n.mu.Unlock()
				n.got = append(n.got, what)
			}}
		ctx, cancel := context.WithCancel(t.Context())
		stop := func() { cancel(); svc.WaitFollowers() }
		t.Cleanup(stop)
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return svc, stop
	}
	one, stop := start(time.Hour)
	if _, err := one.Command(t.Context(), id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "hi",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Status == "done" && se.Unseen })
	stop()
	if got := n.list(); len(got) > 0 {
		t.Fatalf("notified %q before the quiet time passed", got)
	}
	for name, change := range map[string]func(se *Session){
		"seen":    func(se *Session) { se.Unseen = false },
		"old":     func(se *Session) { se.StatusAt = se.StatusAt.Add(-time.Hour) },
		"working": func(se *Session) { se.Status = string(event.SessionStatusWorking) },
	} {
		se, ns := row(t, r, id), &noteState{}
		change(&se)
		if one.holdUntold(ns, se); ns.held != "" {
			t.Errorf("%s: %q held", name, ns.held)
		}
	}
	start(5 * time.Millisecond)
	waittest.For(t, "the held done", func() bool { return slices.Equal(n.list(), []string{NoteDone}) })
}

// An old approval with the stream quiet after it is sent once the quiet passes, while the session still waits;
// the timer ends with the pass.
func TestMirror_heldNoteSentWhenQuiet(t *testing.T) {
	r, se, n := noteRig(t)
	r.svc.noteQuiet = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	ns := &noteState{}
	go func() {
		defer close(done)
		r.svc.mirrorPass(ctx, following{scripted{evs: []event.Event{oldStatus(t, 1, event.SessionStatusApproval)}}}, se,
			map[string]bool{}, map[string]toolInfo{}, ns)
	}()
	waittest.For(t, "a notification", func() bool { return len(n.list()) > 0 })
	cancel()
	<-done
	if got := n.list(); !slices.Equal(got, want(NoteApproval)) {
		t.Errorf("notified %q", got)
	}
	if ns.timer != nil || ns.held != "" {
		t.Errorf("left %+v", ns)
	}
}
