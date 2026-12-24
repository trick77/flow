package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// fakeTitler answers title with ok; gate, when set, holds each call until it is closed.
type fakeTitler struct {
	title string
	ok    bool
	gate  chan struct{}
	mu    sync.Mutex
	calls []string
}

func (f *fakeTitler) Title(_ context.Context, sessionID, projectID, text string) (string, bool) {
	f.mu.Lock()
	f.calls = append(f.calls, sessionID+" "+projectID+" "+text)
	f.mu.Unlock()
	if f.gate != nil {
		<-f.gate
	}
	return f.title, f.ok
}

func (f *fakeTitler) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func createWithMessage(t *testing.T, r *rig, text string) apitypes.Session {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"projectId": "p1", "repoIds": []string{"r1"}, "provider": "claude",
		"model": "m", "mode": "auto", "message": map[string]string{"clientId": "c-" + text, "text": text}})
	w := create(t, r, string(body))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return s
}

// The session is made at once with the derived title; the helper's replaces it, reaches open browsers as
// session.updated, and leaves name, branch and worktree directory as they were.
func TestHelperTitle_replacesTheDerivedTitle(t *testing.T) {
	r := newRig(t)
	titles := &fakeTitler{title: "Projekt in Flow umbenennen", ok: true, gate: make(chan struct{})}
	r.svc.Titles = titles
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	s := createWithMessage(t, r, "ich möchte ein projekt in flow renamen\nund zwar so")
	if s.Summary.Title != "ich möchte ein projekt in flow renamen" || !s.Summary.TitlePending ||
		s.Summary.Branch != "flow/ich-moechte-ein-projekt-in-flow-renamen" {
		t.Fatalf("created with %q, pending %v, branch %q", s.Summary.Title, s.Summary.TitlePending, s.Summary.Branch)
	}
	close(titles.gate)
	r.svc.titling.Wait()
	if want := s.Summary.ID + " p1 ich möchte ein projekt in flow renamen\nund zwar so"; titles.calls[0] != want {
		t.Errorf("asked %q", titles.calls[0])
	}
	if got := r.sb.api.Renames(); len(got) != 1 || got[0].From != s.Summary.Branch ||
		got[0].To != "flow/projekt-in-flow-umbenennen" {
		t.Errorf("renames %+v", got)
	}
	se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if se.Title != "Projekt in Flow umbenennen" || se.TitleSource != "helper" || se.TitlePending ||
		se.Branch != "flow/projekt-in-flow-umbenennen" || se.Name != "ich-moechte-ein-projekt-in-flow-renamen" {
		t.Errorf("row %+v", se)
	}
	wts, _ := r.svc.Store.Worktrees(t.Context(), s.Summary.ID)
	if len(wts) != 1 || wts[0].Path != s.Worktrees[0].Path || wts[0].Branch != "flow/projekt-in-flow-umbenennen" {
		t.Errorf("worktrees %+v", wts)
	}
	// The next start's spec names the renamed branch, in the directory of the name.
	// It names the branch flowd made too: a spec flowd lost rebuilds the archive's ownership from it.
	if spec, err := r.svc.Spec(t.Context(), se); err != nil || spec.Name != se.Name ||
		spec.Worktrees[0].Branch != "flow/projekt-in-flow-umbenennen" ||
		spec.Worktrees[0].RenamedFrom != "flow/ich-moechte-ein-projekt-in-flow-renamen" {
		t.Errorf("spec %+v %v", spec, err)
	}
	deadline := time.After(waittest.HangGuard)
	for {
		select {
		case e := <-updates:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.Session != nil &&
				e.Session.Title == "Projekt in Flow umbenennen" && !e.Session.TitlePending &&
				e.Session.Branch == "flow/projekt-in-flow-umbenennen" {
				return
			}
		case <-deadline:
			t.Fatal("no session.updated with the helper's title and branch")
		}
	}
}

// A title the owner changed while the helper was asked stays: the store's guard refuses the late answer.
func TestHelperTitle_ownerRenameFirstWins(t *testing.T) {
	r := newRig(t)
	titles := &fakeTitler{title: "Helper title", ok: true, gate: make(chan struct{})}
	r.svc.Titles = titles
	s := createWithMessage(t, r, "rename the project")
	if _, err := r.svc.Update(t.Context(), s.Summary.ID, apitypes.SessionUpdate{Title: "Owner title"}, Flags{}); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.TitlePending {
		t.Errorf("still pending after the owner's rename: %+v", se)
	}
	close(titles.gate)
	r.svc.titling.Wait()
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "Owner title" || se.TitleSource != "owner" ||
		se.TitlePending {
		t.Errorf("row %+v", se)
	}
}

// The owner's title and the helper's pass one rule: no control, bidi or invisible formatting character but the
// joiners, not blank.
func TestOwnerTitle(t *testing.T) {
	r := func(c rune) string { return string(c) }
	for in, want := range map[string]bool{
		"Projekt umbenennen":              true,
		"Grüezi 🚀":                        true,
		"":                                false,
		"a\tb":                            false,
		"a" + r(0x85) + "b":               false, // C1 control
		"Rename " + r(0x202e) + "eman":    false,
		"a" + r(0x2066) + "b" + r(0x2069): false,
		"a" + r(0x200e) + "b":             false,
		"a" + r(0x200b) + "b":             false,
		"a" + r(0x2060) + "b":             false,
		r(0xfeff) + "Title":               false,
		r(0x200b) + r(0x200d):             false,

		"Fix 👩" + r(0x200d) + "💻 onboarding": true, // emoji sequence
		"می" + r(0x200c) + "خواهم":           true, // Persian
	} {
		if _, ok := ownerTitle(in); ok != want {
			t.Errorf("ownerTitle(%q) ok %v, want %v", in, ok, want)
		}
	}
}

// A rename flowd made that the rows missed (the store failed after it) is taken from flowd's answer at the next
// host start.
func TestHostStart_takesTheBranchFlowdRenamed(t *testing.T) {
	r := newRig(t)
	s := createWithMessage(t, r, "rename the project")
	id := s.Summary.ID
	if _, err := r.sb.api.RenameBranch(t.Context(), id, flowdproto.BranchRename{From: s.Summary.Branch,
		To: "flow/helper-title"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	se, _ := r.svc.Store.Get(t.Context(), id)
	wts, _ := r.svc.Store.Worktrees(t.Context(), id)
	if se.Branch != "flow/helper-title" || len(wts) != 1 || wts[0].Branch != "flow/helper-title" {
		t.Errorf("row %q, worktrees %+v", se.Branch, wts)
	}
}

// A push in the background goes on after its turn: the branch keeps its name until the last background task ended.
func TestHelperTitle_branchWaitsForBackgroundTasks(t *testing.T) {
	r := newRig(t)
	titles := &fakeTitler{title: "Better name", ok: true, gate: make(chan struct{})}
	r.svc.Titles = titles
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	s := createWithMessage(t, r, "rename the project")
	id := s.Summary.ID
	// Only now: with a base the create starts a follower, which mirrors the fake host's turn beside this test.
	r.svc.mu.Lock()
	r.svc.base = t.Context()
	r.svc.mu.Unlock()
	mirror := func(n int) {
		t.Helper()
		se, err := r.svc.Store.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{backgroundEvent(t, se.LastSeq+1, n)}}, se,
			map[string]bool{}, map[string]toolInfo{})
		if se, _ = r.svc.Store.Get(t.Context(), id); se.BackgroundTasks != n || se.TurnStartedAt != nil {
			t.Fatalf("row %d background tasks, turn since %v", se.BackgroundTasks, se.TurnStartedAt)
		}
	}
	mirror(1)
	close(titles.gate)
	r.svc.titling.Wait()
	if got := r.sb.api.Renames(); len(got) != 0 {
		t.Fatalf("renamed while a background task ran: %+v", got)
	}
	mirror(0)
	guard := time.After(waittest.HangGuard)
	for {
		select {
		case e := <-updates:
			if e.Session != nil && e.SessionID == id && e.Session.Branch == "flow/better-name" {
				return
			}
		case <-guard:
			t.Fatalf("not renamed after the background task, renames %+v", r.sb.api.Renames())
		}
	}
}

// titlerFunc is a Titler from a function.
type titlerFunc func(ctx context.Context, sessionID, projectID, text string) (string, bool)

func (f titlerFunc) Title(ctx context.Context, sessionID, projectID, text string) (string, bool) {
	return f(ctx, sessionID, projectID, text)
}

// At shutdown the base context ends and FlushTitles waits for the call in flight: an answer that comes only then is
// not stored, and a creation after the flush asks for no title. The next start ends the cut-off calls' pending state.
func TestHelperTitle_flushAtShutdown(t *testing.T) {
	r := newRig(t)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(base); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan struct{}, 2)
	r.svc.Titles = titlerFunc(func(ctx context.Context, _, _, _ string) (string, bool) {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return "Late title", true
	})
	s := createWithMessage(t, r, "rename the project")
	<-started
	cancel()
	if !r.svc.FlushTitles(waittest.HangGuard) {
		t.Fatal("title call outlived the flush")
	}
	other := createWithMessage(t, r, "another one")
	r.svc.titling.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("%d title calls, want 1", n)
	}
	next := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.hub, Log: r.svc.Log,
		Retry: r.svc.Retry}
	base2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	if err := next.Start(base2); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{s.Summary.ID, other.Summary.ID} {
		if se, _ := r.svc.Store.Get(t.Context(), id); se.Title == "Late title" || se.TitlePending ||
			se.TitleSource != "derived" {
			t.Errorf("after the next start %+v", se)
		}
	}
}
