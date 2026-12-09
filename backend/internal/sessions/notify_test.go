package sessions

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// sendHeld is the quiet time passing for the held note of s1: told while the stored row still has its status.
func (s *Service) sendHeld(ctx context.Context, ns *noteState) {
	ns.mu.Lock()
	what, d := s.heldDueLocked(ctx, "s1", ns)
	ns.mu.Unlock()
	s.tell("s1", what, d)
}

// failingMirror refuses every ApplyMirror.
type failingMirror struct{ SQL }

func (failingMirror) ApplyMirror(context.Context, string, Mirror) error {
	return errors.New("disk full")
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

// noteRig is a rig with one session (status idle) whose Notify calls are recorded.
func noteRig(t *testing.T) (*rig, Session, *noted) {
	t.Helper()
	r := newRig(t)
	r.svc.Now = func() time.Time { return noteNow }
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

func permission(t *testing.T, seq int64, k event.PermissionKind) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "q", Tool: "x", Kind: k,
		Mode: event.PermissionModeAuto})
}

func turnStarted(t *testing.T, seq int64) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindTurnStarted, event.TurnStarted{})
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
		}, want(NoteApproval)},
		{"secret", func(t *testing.T) []event.Event {
			return []event.Event{permission(t, 1, event.PermissionKindSecret), status(t, 2, event.SessionStatusApproval)}
		}, want(NoteSecret)},
		{"a request of another kind after the secret", func(t *testing.T) []event.Event {
			return []event.Event{permission(t, 1, event.PermissionKindSecret), permission(t, 2, event.PermissionKindEdit),
				status(t, 3, event.SessionStatusApproval)}
		}, want(NoteApproval)},
		{"a status consumes the secret", func(t *testing.T) []event.Event {
			return []event.Event{permission(t, 1, event.PermissionKindSecret), status(t, 2, event.SessionStatusApproval),
				status(t, 3, event.SessionStatusWorking), status(t, 4, event.SessionStatusApproval)}
		}, want(NoteSecret, NoteApproval)},
		{"question", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusQuestion)}
		}, want(NoteQuestion)},
		{"plan", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusPlan)}
		}, want(NotePlan)},
		{"done", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeCompleted), status(t, 2, event.SessionStatusDone)}
		}, want(NoteDone)},
		{"done, then the next queued turn", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusDone), turnStarted(t, 2)}
		}, nil},
		{"done, then working", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusDone), status(t, 2, event.SessionStatusWorking)}
		}, nil},
		{"done is not sent on the next fresh event", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusDone),
				ev(t, 2, 0, event.KindPermissionRequested, event.PermissionRequested{}),
				status(t, 3, event.SessionStatusFailed)}
		}, want(NoteFailed)},
		{"failed", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeError), status(t, 2, event.SessionStatusFailed)}
		}, want(NoteFailed)},
		{"working and the same status again are no news", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusWorking), status(t, 2, event.SessionStatusIdle),
				status(t, 3, event.SessionStatusDone), status(t, 4, event.SessionStatusDone)}
		}, want(NoteDone)},
		{"two statuses in one pass", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusApproval), status(t, 2, event.SessionStatusWorking),
				status(t, 3, event.SessionStatusApproval), status(t, 4, event.SessionStatusDone)}
		}, want(NoteApproval, NoteApproval, NoteDone)},
		{"a lost turn is the sandbox's news", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeLost), status(t, 2, event.SessionStatusFailed)}
		}, nil},
		{"a turn started after the lost one", func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 1, event.TurnOutcomeLost), turnStarted(t, 2),
				status(t, 3, event.SessionStatusFailed)}
		}, want(NoteFailed)},
		{"old done is history", func(t *testing.T) []event.Event {
			return []event.Event{oldStatus(t, 1, event.SessionStatusDone), status(t, 2, event.SessionStatusWorking)}
		}, nil},
		{"old approval, then old done", func(t *testing.T) []event.Event {
			return []event.Event{oldStatus(t, 1, event.SessionStatusApproval), oldStatus(t, 2, event.SessionStatusDone),
				turnStarted(t, 3)}
		}, nil},
		{"old approval, then a fresh question", func(t *testing.T) []event.Event {
			return []event.Event{oldStatus(t, 1, event.SessionStatusApproval), status(t, 2, event.SessionStatusQuestion)}
		}, want(NoteQuestion)},
		{"old approval still open once caught up", func(t *testing.T) []event.Event {
			return []event.Event{oldStatus(t, 1, event.SessionStatusApproval),
				ev(t, 2, noteMaxAge+time.Second, event.KindPermissionRequested, event.PermissionRequested{}),
				turnStarted(t, 3), turnStarted(t, 4)}
		}, want(NoteApproval)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, se, n := noteRig(t)
			ns := &noteState{}
			r.svc.mirrorPass(t.Context(), scripted{evs: tc.events(t)}, se, map[string]bool{}, map[string]toolInfo{}, ns)
			r.svc.sendHeld(t.Context(), ns) // the stream stayed quiet
			if got := n.list(); !slices.Equal(got, tc.want) {
				t.Errorf("notified %q, want %q", got, tc.want)
			}
		})
	}
}

func text(t *testing.T, seq int64, s string) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindAssistantText, event.AssistantText{BlockID: "b", Text: s})
}

// A note's detail is what the follower saw of its event: the turn's last reply (not a subagent's) with its duration
// and error code, the approval's command, a secret's name alone, the question, the plan's first line; a held note
// keeps the detail it was held with.
func TestMirror_noteDetail(t *testing.T) {
	subagent := text(t, 3, "a subagent's report")
	subagent.ParentTool = "tool-1"
	for _, tc := range []struct {
		name   string
		events func(t *testing.T) []event.Event
		what   string
		want   NoteDetail
	}{
		{"done", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), text(t, 2, "All 42 tests pass."),
				ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 240000}),
				status(t, 4, event.SessionStatusDone)}
		}, NoteDone, NoteDetail{DurationMs: 240000, Excerpt: "All 42 tests pass."}},
		{"a new turn resets the text", func(t *testing.T) []event.Event {
			return []event.Event{text(t, 1, "the last turn's"), turnStarted(t, 2),
				ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 5000}),
				status(t, 4, event.SessionStatusDone)}
		}, NoteDone, NoteDetail{DurationMs: 5000}},
		{"a subagent's text is skipped", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), text(t, 2, "the reply"), subagent,
				ev(t, 4, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 1000}),
				status(t, 5, event.SessionStatusDone)}
		}, NoteDone, NoteDetail{DurationMs: 1000, Excerpt: "the reply"}},
		{"failed", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), text(t, 2, "giving up"),
				ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, DurationMs: 720000,
					ErrorCode: "max_turns"}),
				status(t, 4, event.SessionStatusFailed)}
		}, NoteFailed, NoteDetail{DurationMs: 720000, ErrorCode: "max_turns", Excerpt: "giving up"}},
		{"approval", func(t *testing.T) []event.Event {
			return []event.Event{text(t, 1, "let me build"), ev(t, 2, 0, event.KindPermissionRequested,
				event.PermissionRequested{RequestID: "q", Tool: "Bash", Kind: event.PermissionKindCommand,
					Command: "npm run build", Path: "/w", Mode: event.PermissionModeAuto}),
				status(t, 3, event.SessionStatusApproval)}
		}, NoteApproval, NoteDetail{Excerpt: "Bash: npm run build"}},
		{"approval of a path", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "q",
				Tool: "Edit", Kind: event.PermissionKindEdit, Path: "src/a.go", Mode: event.PermissionModeAuto}),
				status(t, 2, event.SessionStatusApproval)}
		}, NoteApproval, NoteDetail{Excerpt: "Edit: src/a.go"}},
		{"secret", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "q",
				Tool: "secret", Kind: event.PermissionKindSecret, Command: "never this",
				Input: []byte(`{"name":"NPM_TOKEN","purpose":"never this either"}`), Mode: event.PermissionModeAuto}),
				status(t, 2, event.SessionStatusApproval)}
		}, NoteSecret, NoteDetail{Excerpt: "NPM_TOKEN"}},
		{"question", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q",
				Questions: []event.Question{{ID: "1", Text: "Which port?"}, {ID: "2", Text: "Which host?"}}}),
				status(t, 2, event.SessionStatusQuestion)}
		}, NoteQuestion, NoteDetail{Excerpt: "Which port?"}},
		{"plan", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "q",
				Plan: "\n  \n# Move the API\n\n1. step"}), status(t, 2, event.SessionStatusPlan)}
		}, NotePlan, NoteDetail{Excerpt: "# Move the API"}},
		{"a plan in a code fence", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "q",
				Plan: "```markdown\n# Move the API\n```"}), status(t, 2, event.SessionStatusPlan)}
		}, NotePlan, NoteDetail{Excerpt: "# Move the API"}},
		{"a plan after front matter", func(t *testing.T) []event.Event {
			return []event.Event{ev(t, 1, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "q",
				Plan: "---\n\n***\n___\n===\nTitle line\n---"}), status(t, 2, event.SessionStatusPlan)}
		}, NotePlan, NoteDetail{Excerpt: "Title line"}},
		{"a held done keeps its detail", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), text(t, 2, "held with this"),
				ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 3000}),
				status(t, 4, event.SessionStatusDone), text(t, 5, "said later")}
		}, NoteDone, NoteDetail{DurationMs: 3000, Excerpt: "held with this"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, se, n := noteRig(t)
			ns := &noteState{}
			r.svc.mirrorPass(t.Context(), scripted{evs: tc.events(t)}, se, map[string]bool{}, map[string]toolInfo{}, ns)
			r.svc.sendHeld(t.Context(), ns) // the stream stayed quiet
			if got, d := n.list(), n.detailList(); !slices.Equal(got, want(tc.what)) || d[0] != tc.want {
				t.Errorf("notified %q %+v, want %q %+v", got, d, tc.what, tc.want)
			}
		})
	}
}

// A done or failed without a turn (the host's after a gate run) does not reuse the told turn's reply, duration or
// error code.
func TestMirror_noteDetailOncePerTurn(t *testing.T) {
	r, se, n := noteRig(t)
	evs := []event.Event{turnStarted(t, 1), text(t, 2, "giving up"),
		ev(t, 3, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, DurationMs: 720000,
			ErrorCode: "max_turns"}),
		status(t, 4, event.SessionStatusFailed), status(t, 5, event.SessionStatusWorking),
		status(t, 6, event.SessionStatusFailed)}
	r.svc.mirrorPass(t.Context(), scripted{evs: evs}, se, map[string]bool{}, map[string]toolInfo{}, &noteState{})
	got, d := n.list(), n.detailList()
	if !slices.Equal(got, want(NoteFailed, NoteFailed)) ||
		d[0] != (NoteDetail{DurationMs: 720000, ErrorCode: "max_turns", Excerpt: "giving up"}) || d[1] != (NoteDetail{}) {
		t.Errorf("notified %q %+v", got, d)
	}
}

// The secret and lost marks outlive a broken stream: the next pass reads them.
func TestMirror_flagsSurviveAPassBreak(t *testing.T) {
	passes := func(t *testing.T, r *rig, ns *noteState, evs ...[]event.Event) {
		t.Helper()
		for _, pass := range evs {
			se, err := r.svc.Store.Get(t.Context(), "s1")
			if err != nil {
				t.Fatal(err)
			}
			r.svc.mirrorPass(t.Context(), scripted{evs: pass}, se, map[string]bool{}, map[string]toolInfo{}, ns)
		}
	}
	r, _, n := noteRig(t)
	passes(t, r, &noteState{}, []event.Event{permission(t, 1, event.PermissionKindSecret)},
		[]event.Event{status(t, 2, event.SessionStatusApproval)})
	if got := n.list(); !slices.Equal(got, want(NoteSecret)) {
		t.Errorf("secret: %q", got)
	}

	r, _, n = noteRig(t)
	ns := &noteState{}
	passes(t, r, ns, []event.Event{turnEnded(t, 1, event.TurnOutcomeLost)},
		[]event.Event{status(t, 2, event.SessionStatusFailed)})
	if got := n.list(); len(got) != 0 {
		t.Errorf("lost: %q", got)
	}
	// A failed outside a turn (a check that failed) after the lost one was consumed is news.
	passes(t, r, ns, []event.Event{status(t, 3, event.SessionStatusIdle), status(t, 4, event.SessionStatusFailed)})
	if got := n.list(); !slices.Equal(got, want(NoteFailed)) {
		t.Errorf("failed after the lost one: %q", got)
	}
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
	deadline := time.Now().Add(5 * time.Second)
	for len(n.list()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if got := n.list(); !slices.Equal(got, want(NoteApproval)) {
		t.Errorf("notified %q", got)
	}
	if ns.timer != nil || ns.held != "" {
		t.Errorf("left %+v", ns)
	}
}

// A held note is kept across a pass break, and sent only while the stored row still waits with its status: not
// once the status moved on, not after an archive.
func TestMirror_heldNoteRechecksTheRow(t *testing.T) {
	r, se, n := noteRig(t)
	ns := &noteState{}
	r.svc.mirrorPass(t.Context(), scripted{evs: []event.Event{oldStatus(t, 1, event.SessionStatusApproval)}}, se,
		map[string]bool{}, map[string]toolInfo{}, ns)
	if ns.held != NoteApproval || ns.timer != nil || len(n.list()) != 0 {
		t.Fatalf("after the pass: held %q, timer %v, notified %q", ns.held, ns.timer, n.list())
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{Status: "working"}); err != nil {
		t.Fatal(err)
	}
	r.svc.sendHeld(t.Context(), ns)
	if got := n.list(); len(got) != 0 || ns.held != "" {
		t.Errorf("moved on: notified %q, held %q", got, ns.held)
	}

	if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{Status: "approval"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(t.Context(), "s1", false); err != nil {
		t.Fatal(err)
	}
	ns.held, ns.heldStatus = NoteApproval, "approval"
	r.svc.sendHeld(t.Context(), ns)
	if got := n.list(); len(got) != 0 {
		t.Errorf("archived: notified %q", got)
	}
}

// A done the session keeps through the quiet time is told by the timer once; one the row no longer has is not.
func TestMirror_doneAfterTheQuietTime(t *testing.T) {
	r, se, n := noteRig(t)
	r.svc.doneQuiet = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.svc.mirrorPass(ctx, following{scripted{evs: []event.Event{status(t, 1, event.SessionStatusDone)}}}, se,
			map[string]bool{}, map[string]toolInfo{}, &noteState{})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(n.list()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if got := n.list(); !slices.Equal(got, want(NoteDone)) {
		t.Errorf("notified %q", got)
	}

	r, se, n = noteRig(t)
	ns := &noteState{}
	r.svc.mirrorPass(t.Context(), scripted{evs: []event.Event{status(t, 1, event.SessionStatusDone)}}, se,
		map[string]bool{}, map[string]toolInfo{}, ns)
	if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{Status: "working"}); err != nil {
		t.Fatal(err)
	}
	r.svc.sendHeld(t.Context(), ns)
	if got := n.list(); len(got) != 0 {
		t.Errorf("the row moved on: notified %q", got)
	}
}

// flakyRead fails Get while fails is above 0, counting down.
type flakyRead struct {
	SQL
	mu    sync.Mutex
	fails int
}

func (f *flakyRead) Get(ctx context.Context, id string) (Session, error) {
	f.mu.Lock()
	if f.fails > 0 {
		f.fails--
		f.mu.Unlock()
		return Session{}, errors.New("database is locked")
	}
	f.mu.Unlock()
	return f.SQL.Get(ctx, id)
}

// A held note survives a failed read of the row and is sent on the next try (the quiet timer tries again by
// itself); after maxHeldFails failed reads it is dropped with a warning.
func TestMirror_heldNoteSurvivesAFailedRead(t *testing.T) {
	r, se, n := noteRig(t)
	ns := &noteState{}
	r.svc.mirrorPass(t.Context(), scripted{evs: []event.Event{oldStatus(t, 1, event.SessionStatusApproval)}}, se,
		map[string]bool{}, map[string]toolInfo{}, ns)
	flaky := &flakyRead{SQL: r.svc.Store.(SQL), fails: 1}
	r.svc.Store = flaky
	r.svc.sendHeld(t.Context(), ns)
	if ns.held != NoteApproval || len(n.list()) != 0 {
		t.Fatalf("after a failed read: held %q, notified %q", ns.held, n.list())
	}
	r.svc.sendHeld(t.Context(), ns)
	if got := n.list(); !slices.Equal(got, want(NoteApproval)) || ns.held != "" {
		t.Errorf("next try: notified %q, held %q", got, ns.held)
	}

	// The timer tries again by itself after a failed read.
	r.svc.noteQuiet = time.Millisecond
	flaky.mu.Lock()
	flaky.fails = 1
	flaky.mu.Unlock()
	ns = &noteState{held: NoteApproval, heldStatus: "approval"}
	r.svc.armHeld(t.Context(), "s1", ns)
	deadline := time.Now().Add(5 * time.Second)
	for len(n.list()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ns.endPass()
	if got := n.list(); len(got) != 2 {
		t.Errorf("timer retry: notified %q", got)
	}

	var logs bytes.Buffer
	r.svc.Log = slog.New(slog.NewTextHandler(&logs, nil))
	flaky.mu.Lock()
	flaky.fails = maxHeldFails
	flaky.mu.Unlock()
	ns = &noteState{held: NoteApproval, heldStatus: "approval"}
	for range maxHeldFails {
		r.svc.sendHeld(t.Context(), ns)
	}
	if ns.held != "" || strings.Count(logs.String(), "a held note dropped") != 1 || len(n.list()) != 2 {
		t.Errorf("after %d failed reads: held %q, notified %q, log %s", maxHeldFails, ns.held, n.list(), logs.String())
	}
}

// A quiet timer that fired while the pass ended (or the stream spoke) does nothing once it gets the lock.
func TestMirror_staleQuietTimer(t *testing.T) {
	r, _, n := noteRig(t)
	r.svc.noteQuiet = 10 * time.Millisecond // the lock below is taken well before
	ns := &noteState{held: NoteApproval, heldStatus: "idle"}
	r.svc.armHeld(t.Context(), "s1", ns)
	ns.mu.Lock()
	time.Sleep(40 * time.Millisecond) // the timer fires and waits for the lock
	ns.timer = nil                    // as endPass leaves it
	ns.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	ns.mu.Lock()
	held := ns.held
	ns.mu.Unlock()
	if got := n.list(); len(got) != 0 || held != NoteApproval {
		t.Errorf("a stale timer sent: %q, held %q", got, held)
	}
}

// A mirror the store refused is not news yet (the event comes again), nor is a turn a sandbox stop cut off.
func TestMirror_noNoteWithoutTheMirrorOrForACutOff(t *testing.T) {
	r, se, n := noteRig(t)
	r.svc.Store = failingMirror{SQL: r.svc.Store.(SQL)}
	r.svc.mirror(t.Context(), scripted{evs: []event.Event{status(t, 1, event.SessionStatusDone)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	if got := n.list(); len(got) != 0 {
		t.Errorf("failed mirror notified %q", got)
	}

	r, se, n = noteRig(t)
	if err := r.svc.Store.ApplyMirror(t.Context(), se.ID, Mirror{Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	se, _ = r.svc.Store.Get(t.Context(), se.ID)
	r.svc.turnCutOff(t.Context(), se)
	if se, _ := r.svc.Store.Get(t.Context(), se.ID); se.Status != "failed" || len(n.list()) != 0 {
		t.Errorf("cut off: status %s, notified %q", se.Status, n.list())
	}
}
