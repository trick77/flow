package sessions

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// failingMirror refuses every ApplyMirror.
type failingMirror struct{ SQL }

func (failingMirror) ApplyMirror(context.Context, string, Mirror) error {
	return errors.New("disk full")
}

var noteNow = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// noteRig is a rig with one session (status idle) whose Notify calls are recorded.
func noteRig(t *testing.T) (*rig, Session, *[]string) {
	t.Helper()
	r := newRig(t)
	r.svc.Now = func() time.Time { return noteNow }
	if err := r.svc.Store.Create(t.Context(), Session{ID: "s1", ProjectID: "p1", Name: "s1", Title: "Fix it",
		Provider: "claude", Model: "m", Mode: "ask", Branch: "b", Status: "idle"}, nil); err != nil {
		t.Fatal(err)
	}
	se, err := r.svc.Store.Get(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	r.svc.Notify = func(se Session, what string) { got = append(got, se.ID+" "+se.Title+" "+what) }
	return r, se, &got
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

func permission(t *testing.T, seq int64, k event.PermissionKind) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "q", Tool: "x", Kind: k,
		Mode: event.PermissionModeAsk})
}

func turnEnded(t *testing.T, seq int64, o event.TurnOutcome) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindTurnEnded, event.TurnEnded{Outcome: o})
}

func TestMirror_notifies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events func(t *testing.T) []event.Event
		want   []string
	}{
		{"approval", func(t *testing.T) []event.Event {
			return []event.Event{permission(t, 1, event.PermissionKindCommand), status(t, 2, event.SessionStatusApproval)}
		}, []string{NoteApproval}},
		{"secret", func(t *testing.T) []event.Event {
			return []event.Event{permission(t, 1, event.PermissionKindSecret), status(t, 2, event.SessionStatusApproval)}
		}, []string{NoteSecret}},
		{"question", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusQuestion)}
		}, []string{NoteQuestion}},
		{"plan", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusPlan)}
		}, []string{NotePlan}},
		{"done", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeCompleted), status(t, 2, event.SessionStatusDone)}
		}, []string{NoteDone}},
		{"failed", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeError), status(t, 2, event.SessionStatusFailed)}
		}, []string{NoteFailed}},
		{"working and the same status again are no news", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusWorking), status(t, 2, event.SessionStatusIdle),
				status(t, 3, event.SessionStatusDone), status(t, 4, event.SessionStatusDone)}
		}, []string{NoteDone}},
		{"two statuses in one pass", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusApproval), status(t, 2, event.SessionStatusWorking),
				status(t, 3, event.SessionStatusApproval), status(t, 4, event.SessionStatusDone)}
		}, []string{NoteApproval, NoteApproval, NoteDone}},
		{"a lost turn is the sandbox's news", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeLost), status(t, 2, event.SessionStatusFailed)}
		}, nil},
		{"history", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, noteMaxAge+time.Second, event.KindSessionStatus,
				event.SessionStatusChanged{Status: event.SessionStatusDone}), status(t, 2, event.SessionStatusWorking)}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, se, got := noteRig(t)
			r.svc.mirror(t.Context(), scripted{evs: tc.events(t)}, se, map[string]bool{}, map[string]toolInfo{})
			var want []string
			for _, w := range tc.want {
				want = append(want, "s1 Fix it "+w)
			}
			if !slices.Equal(*got, want) {
				t.Errorf("notified %q, want %q", *got, want)
			}
		})
	}
}

// A mirror the store refused is not news yet (the event comes again), nor is a turn a sandbox stop cut off.
func TestMirror_noNoteWithoutTheMirrorOrForACutOff(t *testing.T) {
	r, se, got := noteRig(t)
	r.svc.Store = failingMirror{SQL: r.svc.Store.(SQL)}
	r.svc.mirror(t.Context(), scripted{evs: []event.Event{status(t, 1, event.SessionStatusDone)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	if len(*got) != 0 {
		t.Errorf("failed mirror notified %q", *got)
	}

	r, se, got = noteRig(t)
	if err := r.svc.Store.ApplyMirror(t.Context(), se.ID, Mirror{Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	se, _ = r.svc.Store.Get(t.Context(), se.ID)
	r.svc.turnCutOff(t.Context(), se)
	if se, _ := r.svc.Store.Get(t.Context(), se.ID); se.Status != "failed" || len(*got) != 0 {
		t.Errorf("cut off: status %s, notified %q", se.Status, *got)
	}
}
