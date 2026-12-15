package host

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

func lastWork(t *testing.T, evs []event.Event) (event.WorkUpdated, bool) {
	t.Helper()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == event.KindWorkUpdated {
			var w event.WorkUpdated
			if err := json.Unmarshal(evs[i].Data, &w); err != nil {
				t.Fatal(err)
			}
			return w, true
		}
	}
	return event.WorkUpdated{}, false
}

func workSpec() Spec {
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	return s
}

// A session without a course logs where its work stands: git's read at start, a pull request it created, a push.
func TestWork_logsTheStateAsItChanges(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Ahead: 2})
	f := newFake()
	r := startCfg(t, Config{Spec: workSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read})
	want := func(name string, repo event.WorkRepo) {
		t.Helper()
		waittest.For(t, name, func() bool {
			w, ok := lastWork(t, r.events())
			return ok && len(w.Repos) == 1 && reflect.DeepEqual(w.Repos[0], repo)
		})
	}
	want("git's state at start", event.WorkRepo{Repo: "trick77/toolkit", Ahead: 2})

	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 2})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "t1", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push -u origin HEAD && gh pr create --title x"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "t1", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "trick77/toolkit", Number: 241}}})
	want("pushed, with its pull request", event.WorkRepo{Repo: "trick77/toolkit", Ahead: 2, Pushed: true, Pull: 241})

	// Merged by rebase: the read after it finds nothing ahead (and gives the merge its HEAD).
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 0})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "t2", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 241 --rebase"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "t2", Status: event.ToolStatusOk})
	want("merged", event.WorkRepo{Repo: "trick77/toolkit", Pushed: true, Pull: 241, Merged: true})

	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "t3", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git status"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "t3", Status: event.ToolStatusOk})
	// A change after it: nothing logged between the call that changed nothing and the commit.
	g.set(turnfacts.PushState{Head: "c2", Pushed: "c1", Ahead: 3})
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 3, Head: "c2"})
	want("a commit after the merge: new work", event.WorkRepo{Repo: "trick77/toolkit", Ahead: 3})
	evs := r.events()
	from := slices.IndexFunc(evs, func(e event.Event) bool {
		return e.Kind == event.KindToolFinished && strings.Contains(string(e.Data), `"t3"`)
	})
	to := slices.IndexFunc(evs, func(e event.Event) bool { return e.Kind == event.KindCommitsAdded })
	if from < 0 || to < from || slices.ContainsFunc(evs[from:to], func(e event.Event) bool { return e.Kind == event.KindWorkUpdated }) {
		t.Fatalf("work.updated logged with nothing changed: %v", kinds(evs))
	}
}

// The fold: a merge stands until new commits (not a rebase or checkout after it), a failed gate counts on its own
// HEAD only, a new pull request clears the merge, a merge counts in the repository its command runs in.
func TestWork_fold(t *testing.T) {
	h := &Host{work: newWork()}
	wts := []event.WorktreeAdded{{Repo: "o/a", Path: "/w/a", BaseRef: "origin/master"},
		{Repo: "o/b", Path: "/w/b", BaseRef: "origin/main"}}
	apply := func(kind event.EventKind, p any) (bool, bool) {
		t.Helper()
		e, err := event.New(sid, kind, time.Now(), p)
		if err != nil {
			t.Fatal(err)
		}
		return h.workApply(e, wts, "/w")
	}
	shell := func(id, cmd, cwd string, ok bool) bool {
		t.Helper()
		apply(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
		st := event.ToolStatusOk
		if !ok {
			st = event.ToolStatusError
		}
		moved, _ := apply(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Cwd: cwd})
		return moved
	}
	state := func() []event.WorkRepo {
		t.Helper()
		s, ok := h.work.state()
		if !ok {
			t.Fatal("no state")
		}
		return s.Repos
	}
	h.work.sawGit([]course.Git{{Repo: "o/a", Head: "a1", Ahead: 1}, {Repo: "o/b", Head: "b1", Pushed: "b1", Ahead: 3}})

	// A push to b's default branch, run in b by a cd: b merged; a failed push merges nothing.
	if !shell("p0", "cd /w/b && git push origin HEAD:main", "/w", false) {
		t.Fatal("a push does not read git again")
	}
	shell("p1", "cd /w/b/ui && git push origin HEAD:main", "/w", true)
	apply(event.KindCheckRan, event.CheckRan{Repo: "o/a", Head: "a1", Result: event.CheckResultFail,
		Steps: []event.CheckStep{{Name: "go vet", Status: event.CheckStatusPass}, {Name: "go test", Status: event.CheckStatusFail}}})
	want := []event.WorkRepo{{Repo: "o/a", Ahead: 1, GateFailed: true, GateStep: "go test"},
		{Repo: "o/b", Ahead: 3, Pushed: true, Merged: true}}
	if got := state(); !reflect.DeepEqual(got, want) {
		t.Fatalf("state %+v", got)
	}
	// The read after the push gives the merge its HEAD; a checkout after it moves HEAD and keeps the merge.
	h.work.sawGit([]course.Git{{Repo: "o/a", Head: "a1", Ahead: 1}, {Repo: "o/b", Head: "b1", Pushed: "b1", Ahead: 3}})
	h.work.sawGit([]course.Git{{Repo: "o/a", Head: "a2", Ahead: 2}, {Repo: "o/b", Head: "m9", Ahead: 0}})
	want = []event.WorkRepo{{Repo: "o/a", Ahead: 2}, {Repo: "o/b", Merged: true}}
	if got := state(); !reflect.DeepEqual(got, want) {
		t.Fatalf("state after a checkout %+v", got)
	}
	// The merged commit reported at the turn's end keeps it; a new commit is new work.
	apply(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Count: 1, Ahead: 3, Head: "b1"})
	if !h.work.repos["o/b"].merged {
		t.Fatal("the merged commit undid the merge")
	}
	apply(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Count: 1, Ahead: 1, Head: "b2"})
	if h.work.repos["o/b"].merged {
		t.Fatal("a new commit kept the merge")
	}
	// gh pr merge without a number, run in a: a's pull request, though b has one too; --auto merges nothing yet.
	apply(event.KindToolFinished, event.ToolFinished{ToolID: "x", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "o/a", Number: 7}}})
	apply(event.KindToolFinished, event.ToolFinished{ToolID: "z", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "o/b", Number: 8}}})
	shell("m0", "gh pr merge --auto --squash", "/w/a", true)
	if h.work.repos["o/a"].merged {
		t.Fatal("--auto merged")
	}
	shell("m1", "gh pr merge --squash", "/w/a", true)
	if !h.work.repos["o/a"].merged || h.work.repos["o/b"].merged {
		t.Fatalf("merged a %+v, b %+v", h.work.repos["o/a"], h.work.repos["o/b"])
	}
	// A new pull request is new work.
	apply(event.KindToolFinished, event.ToolFinished{ToolID: "y", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "o/a", Number: 9}}})
	if r := h.work.repos["o/a"]; r.merged || r.pull != 9 {
		t.Fatalf("after a new pull request: %+v", r)
	}
	if shell("l", "ls -la", "/w/a", true) {
		t.Fatal("ls reads git again")
	}
	// Another pull request merged in a's directory is not the session's.
	shell("m2", "gh pr merge 99 --rebase", "/w/a", true)
	if h.work.repos["o/a"].merged {
		t.Fatal("pull request 99 merged the session's 9")
	}
	// A logged work.updated replayed restores the merges as they stood.
	b, _ := json.Marshal(event.WorkUpdated{Repos: []event.WorkRepo{{Repo: "o/a", Merged: true}, {Repo: "o/b", Pull: 8}}})
	h.workApply(event.Event{Kind: event.KindWorkUpdated, Data: b}, wts, "/w")
	if a := h.work.repos["o/a"]; !a.merged || a.pull != 0 || h.work.repos["o/b"].pull != 8 {
		t.Fatalf("replayed state not restored: a %+v, b %+v", a, h.work.repos["o/b"])
	}
}

// Only an owner's session without a course keeps a work state.
func TestWork_on(t *testing.T) {
	s := workSpec()
	if !workOn(s) {
		t.Fatal("no work state for a standard session")
	}
	if workOn(orchestrator()) {
		t.Fatal("an orchestrator keeps a work state")
	}
	c := workSpec()
	c.Session.ParentID = "p"
	if workOn(c) {
		t.Fatal("a started session keeps a work state")
	}
	if workOn(spec()) {
		t.Fatal("a replay keeps a work state")
	}
}
