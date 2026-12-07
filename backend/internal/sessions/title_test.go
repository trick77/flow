package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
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
		"model": "m", "mode": "ask", "message": map[string]string{"clientId": "c-" + text, "text": text}})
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
	if s.Summary.Title != "ich möchte ein projekt in flow renamen" || !s.Summary.TitlePending {
		t.Fatalf("created with %q, pending %v", s.Summary.Title, s.Summary.TitlePending)
	}
	close(titles.gate)
	r.svc.titling.Wait()
	if want := s.Summary.ID + " p1 ich möchte ein projekt in flow renamen\nund zwar so"; titles.calls[0] != want {
		t.Errorf("asked %q", titles.calls[0])
	}
	se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if se.Title != "Projekt in Flow umbenennen" || se.TitleSource != "helper" || se.TitlePending ||
		se.Branch != s.Summary.Branch ||
		se.Name != "ich-m-chte-ein-projekt-in-flow-renamen" {
		t.Errorf("row %+v", se)
	}
	wts, _ := r.svc.Store.Worktrees(t.Context(), s.Summary.ID)
	if len(wts) != 1 || wts[0].Path != s.Worktrees[0].Path || wts[0].Branch != s.Summary.Branch {
		t.Errorf("worktrees %+v", wts)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-updates:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.Session != nil &&
				e.Session.Title == "Projekt in Flow umbenennen" && !e.Session.TitlePending {
				return
			}
		case <-deadline:
			t.Fatal("no session.updated with the helper's title")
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

// The other order: the helper's title first, the owner's rename after it.
func TestHelperTitle_ownerRenameAfterWins(t *testing.T) {
	r := newRig(t)
	r.svc.Titles = &fakeTitler{title: "Helper title", ok: true}
	s := createWithMessage(t, r, "rename the project")
	r.svc.titling.Wait()
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "Helper title" {
		t.Fatalf("row %+v", se)
	}
	if _, err := r.svc.Update(t.Context(), s.Summary.ID, apitypes.SessionUpdate{Title: "Owner title"}, Flags{}); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "Owner title" || se.TitleSource != "owner" {
		t.Errorf("row %+v", se)
	}
}

// No answer, an unusable one, a title the owner gave at creation, an archived session: the title stays.
func TestHelperTitle_keepsTheTitle(t *testing.T) {
	for name, tc := range map[string]struct {
		titles *fakeTitler
		want   string
	}{
		"no answer":         {&fakeTitler{ok: false}, "rename the project"},
		"control character": {&fakeTitler{title: "a\x01b", ok: true}, "rename the project"},
		"blank":             {&fakeTitler{title: "  ", ok: true}, "rename the project"},
		"bidi override":     {&fakeTitler{title: "Rename " + string(rune(0x202e)) + "eman", ok: true}, "rename the project"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.svc.Titles = tc.titles
			updates, unsub, _ := r.hub.Subscribe("")
			defer unsub()
			s := createWithMessage(t, r, "rename the project")
			r.svc.titling.Wait()
			if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != tc.want || se.TitleSource != "derived" ||
				se.TitlePending {
				t.Errorf("row %+v", se)
			}
			// Browsers drop the placeholder: the derived title stands.
			deadline := time.After(5 * time.Second)
			for {
				select {
				case e := <-updates:
					if e.Kind == apitypes.AppEventKindSessionUpdated && e.Session != nil && e.Session.ID == s.Summary.ID &&
						!e.Session.TitlePending {
						return
					}
				case <-deadline:
					t.Fatal("no session.updated ending the pending title")
				}
			}
		})
	}

	t.Run("owner's title at creation", func(t *testing.T) {
		r := newRig(t)
		titles := &fakeTitler{title: "Helper title", ok: true}
		r.svc.Titles = titles
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask",
			"title":"Mine","message":{"clientId":"c1","text":"rename the project"}}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		r.svc.titling.Wait()
		se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
		if titles.count() != 0 || se.Title != "Mine" || se.TitleSource != "owner" || se.TitlePending || s.Summary.TitlePending {
			t.Errorf("asked %d times, row %+v", titles.count(), se)
		}
		// The store's guard holds on its own as well.
		if applied, err := r.svc.Store.HelperTitle(t.Context(), s.Summary.ID, "Helper title"); applied || err != nil {
			t.Errorf("owner's title replaced: %v %v", applied, err)
		}
	})

	t.Run("archived meanwhile", func(t *testing.T) {
		r := newRig(t)
		titles := &fakeTitler{title: "Helper title", ok: true, gate: make(chan struct{})}
		r.svc.Titles = titles
		s := createWithMessage(t, r, "rename the project")
		if err := r.svc.Archive(t.Context(), s.Summary.ID); err != nil {
			t.Fatal(err)
		}
		close(titles.gate)
		r.svc.titling.Wait()
		if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "rename the project" || se.TitlePending {
			t.Errorf("row %+v", se)
		}
	})

	t.Run("no provider", func(t *testing.T) {
		r := newRig(t)
		s := createWithMessage(t, r, "rename the project")
		r.svc.titling.Wait()
		if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "rename the project" ||
			se.TitleSource != "derived" || se.TitlePending || s.Summary.TitlePending {
			t.Errorf("row %+v", se)
		}
	})
}

// titlerFunc is a Titler from a function.
type titlerFunc func(ctx context.Context, sessionID, projectID, text string) (string, bool)

func (f titlerFunc) Title(ctx context.Context, sessionID, projectID, text string) (string, bool) {
	return f(ctx, sessionID, projectID, text)
}

// At shutdown the base context ends and FlushTitles waits for the call in flight: an answer that comes only then is
// not stored, and a creation after the flush asks for no title.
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
	if !r.svc.FlushTitles(5 * time.Second) {
		t.Fatal("title call outlived the flush")
	}
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Title != "rename the project" || se.TitleSource != "derived" {
		t.Errorf("row %+v", se)
	}
	other := createWithMessage(t, r, "another one")
	r.svc.titling.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("%d title calls, want 1", n)
	}
	// Nothing answers the cut-off calls any more: the next start ends their pending state, the derived titles stand.
	next := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.hub, Log: r.svc.Log,
		Retry: r.svc.Retry}
	base2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	if err := next.Start(base2); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{s.Summary.ID, other.Summary.ID} {
		if se, _ := r.svc.Store.Get(t.Context(), id); se.TitlePending || se.TitleSource != "derived" {
			t.Errorf("after the next start %+v", se)
		}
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

// A long answer is held to the 80-byte rule.
func TestHelperTitle_cutToTheTitleRule(t *testing.T) {
	r := newRig(t)
	long := "Ein sehr langer Titel, der weit über die achtzig Bytes hinausgeht und weitergeht und weitergeht"
	r.svc.Titles = &fakeTitler{title: long, ok: true}
	s := createWithMessage(t, r, "rename the project")
	r.svc.titling.Wait()
	se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if want, _ := ownerTitle(long); se.Title != want || len(se.Title) > 80 {
		t.Errorf("title %q (%d bytes)", se.Title, len(se.Title))
	}
}
