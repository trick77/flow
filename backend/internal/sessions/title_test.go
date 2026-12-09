package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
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

// A session without a repository takes the helper's title; it has no branch to rename.
func TestHelperTitle_noRepos(t *testing.T) {
	r := newRig(t)
	r.svc.Titles = &fakeTitler{title: "Fix login", ok: true}
	s, err := r.svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude", Model: "m", Mode: "auto",
		Message: &apitypes.MessageCreate{ClientID: "c1", Text: "the login is broken"}})
	if err != nil {
		t.Fatal(err)
	}
	r.svc.titling.Wait()
	se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if err != nil || se.Title != "Fix login" || se.TitlePending || se.Branch != "" {
		t.Errorf("row %+v %v", se, err)
	}
	if got := r.sb.api.Renames(); len(got) != 0 {
		t.Errorf("renames %+v", got)
	}
}

// A later session named like a renamed branch takes the next name: flowd would meet that branch in use.
func TestHelperTitle_renamedBranchTakesTheName(t *testing.T) {
	r := newRig(t)
	r.svc.Titles = &fakeTitler{title: "Fix login", ok: true}
	first := createWithMessage(t, r, "the login is broken")
	r.svc.titling.Wait()
	if se, _ := r.svc.Store.Get(t.Context(), first.Summary.ID); se.Branch != "flow/fix-login" {
		t.Fatalf("first %+v", se)
	}
	r.svc.Titles = nil
	second := createWithMessage(t, r, "fix login")
	if second.Summary.Branch != "flow/fix-login-2" {
		t.Errorf("second on %q", second.Summary.Branch)
	}
}

// The branch is renamed only where it can be: a stopped sandbox is not started for it, a flowd failure keeps the
// branch, a worktree flowd leaves on its branch (pushed) keeps the session's. The title is the helper's either way.
func TestHelperTitle_branchKeptWhenNotRenamed(t *testing.T) {
	for name, tc := range map[string]struct {
		set       func(r *rig)
		renames   int
		repos     []string
		worktrees []string
		// publishes counts the session.updated after the helper's answer: its title, and the branches only when
		// something moved.
		publishes int
	}{
		"sandbox stopped": {set: func(r *rig) { r.sb.warmErr = sandboxes.ErrNotWarm }, repos: []string{"r1"},
			worktrees: []string{"flow/rename-the-project"}, publishes: 1},
		"flowd fails": {set: func(r *rig) { r.sb.api.RenameErr = errors.New("git: lock held") }, renames: 1,
			repos: []string{"r1"}, worktrees: []string{"flow/rename-the-project"}, publishes: 1},
		"flowd too old": {set: func(r *rig) { r.sb.api.RenameErr = fmt.Errorf("%w: no route", flowdclient.ErrUnsupported) },
			renames: 1, repos: []string{"r1"}, worktrees: []string{"flow/rename-the-project"}, publishes: 1},
		"one worktree pushed": {set: func(r *rig) { r.sb.api.KeepBranches = map[string]bool{"trick77/ship": true} },
			renames: 1, repos: []string{"r1", "r2"}, worktrees: []string{"flow/helper-title", "flow/rename-the-project"},
			publishes: 2},
		"every worktree pushed": {set: func(r *rig) {
			r.sb.api.KeepBranches = map[string]bool{"trick77/toolkit": true, "trick77/ship": true}
		}, renames: 1, repos: []string{"r1", "r2"}, worktrees: []string{"flow/rename-the-project", "flow/rename-the-project"},
			publishes: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			titles := &fakeTitler{title: "Helper title", ok: true, gate: make(chan struct{})}
			r.svc.Titles = titles
			body, _ := json.Marshal(map[string]any{"projectId": "p1", "repoIds": tc.repos, "provider": "claude",
				"model": "m", "mode": "auto", "message": map[string]string{"clientId": "c1", "text": "rename the project"}})
			w := create(t, r, string(body))
			if w.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", w.Code, w.Body)
			}
			var s apitypes.Session
			_ = json.Unmarshal(w.Body.Bytes(), &s)
			ensures := r.sb.ensures.Load()
			tc.set(r)
			updates, unsub, _ := r.hub.Subscribe("")
			defer unsub()
			close(titles.gate)
			r.svc.titling.Wait()
			if n := len(r.sb.api.Renames()); n != tc.renames {
				t.Errorf("%d renames", n)
			}
			if n := sessionUpdates(updates, s.Summary.ID, tc.publishes); n != tc.publishes {
				t.Errorf("%d session.updated, want %d", n, tc.publishes)
			}
			if r.sb.ensures.Load() != ensures {
				t.Error("the sandbox was started for a branch")
			}
			se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
			if se.Title != "Helper title" || se.Branch != "flow/rename-the-project" {
				t.Errorf("row %+v", se)
			}
			wts, _ := r.svc.Store.Worktrees(t.Context(), s.Summary.ID)
			var got []string
			for _, w := range wts {
				got = append(got, w.Branch)
			}
			if !slices.Equal(got, tc.worktrees) {
				t.Errorf("worktree branches %v", got)
			}
		})
	}
}

// A helper title whose branch another session of the project is on takes the next free one: flowd sees only its
// checkouts, and an archived session's branch is gone from them.
func TestHelperTitle_branchSkipsTakenNames(t *testing.T) {
	r := newRig(t)
	r.svc.Titles = &fakeTitler{title: "Fix login", ok: true}
	first := createWithMessage(t, r, "the login is broken")
	r.svc.titling.Wait()
	second := createWithMessage(t, r, "login fails again")
	r.svc.titling.Wait()
	for id, want := range map[string]string{first.Summary.ID: "flow/fix-login", second.Summary.ID: "flow/fix-login-2"} {
		if se, _ := r.svc.Store.Get(t.Context(), id); se.Branch != want {
			t.Errorf("%s on %q, want %q", id, se.Branch, want)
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

// sessionUpdates counts the session.updated of id: it waits for want of them, then takes a short look for more.
func sessionUpdates(ch <-chan apitypes.AppEvent, id string, want int) int {
	n := 0
	guard := time.After(waittest.HangGuard)
	for n < want {
		select {
		case e := <-ch:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.SessionID == id {
				n++
			}
		case <-guard:
			return n
		}
	}
	for {
		select {
		case e := <-ch:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.SessionID == id {
				n++
			}
		case <-time.After(50 * time.Millisecond):
			return n
		}
	}
}

// A helper title that arrives while a turn runs renames the branch only at the turn's end: a commit racing the rename
// could bring the old ref back, and the agent knows the old name for the turn.
func TestHelperTitle_branchRenamedAtTurnEnd(t *testing.T) {
	r := newRig(t)
	r.sb.api.Script = func(string) []event.EventDraft {
		d, _ := json.Marshal(event.PermissionRequested{RequestID: "p1", Tool: "Bash", Kind: event.PermissionKindCommand,
			Mode: event.PermissionModeAuto})
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: d}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	titles := &fakeTitler{title: "Fix login", ok: true, gate: make(chan struct{})}
	r.svc.Titles = titles
	s := createWithMessage(t, r, "the login is broken")
	id := s.Summary.ID
	waitRow(t, r, id, func(se Session) bool { return se.TurnStartedAt != nil && se.Status == "approval" })
	close(titles.gate)
	r.svc.titling.Wait()
	if got := r.sb.api.Renames(); len(got) != 0 {
		t.Fatalf("renamed mid-turn: %+v", got)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.Title != "Fix login" || se.Branch != "flow/the-login-is-broken" {
		t.Fatalf("row %+v", se)
	}
	if _, err := r.svc.Command(ctx, id, "r1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1",
		Decision: event.ReplyDecisionAllowOnce}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Branch == "flow/fix-login" })
	if got := r.sb.api.Renames(); len(got) != 1 || got[0].From != "flow/the-login-is-broken" {
		t.Errorf("renames %+v", got)
	}
}

// A queued message whose turn starts right after the waited-for turn ended keeps the rename waiting for its end too.
func TestHelperTitle_branchRenameWaitsForAQueuedTurn(t *testing.T) {
	r := newRig(t)
	n := 0
	r.sb.api.Script = func(string) []event.EventDraft {
		n++
		d, _ := json.Marshal(event.PermissionRequested{RequestID: fmt.Sprintf("p%d", n), Tool: "Bash",
			Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto})
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: d}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	titles := &fakeTitler{title: "Fix login", ok: true, gate: make(chan struct{})}
	r.svc.Titles = titles
	id := createWithMessage(t, r, "the login is broken").Summary.ID
	waitRow(t, r, id, func(se Session) bool { return se.Status == "approval" })
	if _, err := r.svc.Command(ctx, id, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "and then",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	close(titles.gate)
	r.svc.titling.Wait()
	reply := func(req string) {
		if _, err := r.svc.Command(ctx, id, "r-"+req, event.CmdPermissionReply, event.PermissionReply{RequestID: req,
			Decision: event.ReplyDecisionAllowOnce}); err != nil {
			t.Fatal(err)
		}
	}
	reply("p1")
	waitRow(t, r, id, func(se Session) bool { return se.TurnEndSeq > 0 && se.TurnStartedAt != nil })
	time.Sleep(renameQuiet + 500*time.Millisecond)
	if got := r.sb.api.Renames(); len(got) != 0 {
		t.Fatalf("renamed while the queued turn ran: %+v", got)
	}
	reply("p2")
	waitRow(t, r, id, func(se Session) bool { return se.Branch == "flow/fix-login" })
}

// After a clash on the name, the next free one is chosen above the clashing suffix, past renamed branches too.
func TestUniqueName_afterSkipsRenamedBranches(t *testing.T) {
	r := newRig(t)
	r.svc.Titles = &fakeTitler{title: "Fix login 3", ok: true}
	first := createWithMessage(t, r, "something else")
	r.svc.titling.Wait()
	if se, _ := r.svc.Store.Get(t.Context(), first.Summary.ID); se.Branch != "flow/fix-login-3" {
		t.Fatalf("first %+v", se)
	}
	if name, suffix, err := r.svc.uniqueName(t.Context(), "p1", "fix-login", 2); err != nil || name != "fix-login-4" ||
		suffix != 4 {
		t.Errorf("uniqueName %q %d %v", name, suffix, err)
	}
	if name, _, _ := r.svc.uniqueName(t.Context(), "p1", "fix-login", 0); name != "fix-login" {
		t.Errorf("uniqueName from the start %q", name)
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
			deadline := time.After(waittest.HangGuard)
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
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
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
	if !r.svc.FlushTitles(waittest.HangGuard) {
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
