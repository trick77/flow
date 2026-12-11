package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/turnfacts"
)

// fakeGit is a worktree's push state the test sets.
type fakeGit struct {
	mu sync.Mutex
	s  turnfacts.PushState
}

func (g *fakeGit) set(s turnfacts.PushState) { g.mu.Lock(); g.s = s; g.mu.Unlock() }
func (g *fakeGit) read(context.Context, string) (turnfacts.PushState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.s, nil
}

func orchestrator() Spec {
	s := spec()
	s.Session.Role, s.Session.Replay, s.Session.ProjectID = claude.RoleOrchestrator, false, "p1"
	return s
}

func lastCourse(t *testing.T, evs []event.Event) event.CourseUpdated {
	t.Helper()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == event.KindCourseUpdated {
			var c event.CourseUpdated
			if err := json.Unmarshal(evs[i].Data, &c); err != nil {
				t.Fatal(err)
			}
			return c
		}
	}
	t.Fatal("no course.updated")
	return event.CourseUpdated{}
}

func TestCourse_guardRefusesThenTheOverrideLetsThrough(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true})
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read})
	if c := lastCourse(t, r.waitKind(event.KindCourseUpdated, 1)); !c.Guard {
		t.Fatalf("guard off by default: %+v", c)
	}

	// Anything but a merge never asks.
	if v := r.h.CourseCheck("go test ./..."); v.Deny {
		t.Fatal("a plain command refused")
	}
	// A commit, no code review since: the merge is refused and the refusal logged.
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	v := r.h.CourseCheck("gh pr merge 12 --rebase")
	if !v.Deny || !strings.Contains(v.Reason, "code review") {
		t.Fatalf("verdict %+v", v)
	}
	evs := r.waitKind(event.KindCourseRefused, 1)
	var ref event.CourseRefused
	for _, e := range evs {
		if e.Kind == event.KindCourseRefused {
			_ = json.Unmarshal(e.Data, &ref)
		}
	}
	if ref.Head != "c1" || len(ref.Missing) != 1 || ref.Missing[0] != event.CourseStepIdCodeReview {
		t.Fatalf("refusal %+v", ref)
	}
	if _, err := r.h.Command(cmd(t, "o1", event.CmdCourseOverride, event.CourseOverride{Head: "c1"})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindCourseOverridden, 1)
	if v := r.h.CourseCheck("gh pr merge 12 --rebase"); v.Deny {
		t.Fatalf("override not taken: %+v", v)
	}
	// A new commit the override does not cover, and the push hook skipped: both named.
	g.set(turnfacts.PushState{Head: "c2", Pushed: "c1", Hook: true})
	if v := r.h.CourseCheck("git push --no-verify origin flow/demo:master"); !v.Deny || !strings.Contains(v.Reason, "--no-verify") {
		t.Fatalf("verdict %+v", v)
	}

	// The owner turns the guard off for the project: let through, the course says so.
	b, _ := json.Marshal(map[string]any{"projects": []flowdproto.ProjectRef{{ID: "p1", Name: "p", MergeGuardOff: true}}})
	p := filepath.Join(r.root, layout.ProjectsFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if v := r.h.CourseCheck("gh pr merge 12"); v.Deny {
		t.Fatalf("guard off still refused: %+v", v)
	}
	if c := lastCourse(t, r.events()); c.Guard {
		t.Fatalf("course after the switch: %+v", c)
	}
}

func TestCourse_onlyForTheOrchestrator(t *testing.T) {
	s := spec()
	s.Session.Replay = false
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(),
		Push: (&fakeGit{}).read})
	if v := r.h.CourseCheck("gh pr merge 1"); v.Deny {
		t.Fatal("a standard session refused")
	}
	if _, err := r.h.Command(cmd(t, "o", event.CmdCourseOverride, event.CourseOverride{Head: "x"})); err == nil {
		t.Fatal("override taken without a course")
	}
	if n := count(r.events(), event.KindCourseUpdated); n != 0 {
		t.Fatalf("%d course.updated in a standard session", n)
	}
}

func TestCourse_recoveredAfterRestart(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true})
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: f, Push: g.read})
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	_, _ = r.h.Command(cmd(t, "o1", event.CmdCourseOverride, event.CourseOverride{Head: "c1"}))
	r.waitKind(event.KindCourseOverridden, 1)
	r.stop()

	r2 := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: newFake(), Push: g.read, Root: r.root})
	if v := r2.h.CourseCheck("gh pr merge 3"); v.Deny {
		t.Fatalf("override lost over the restart: %+v", v)
	}
	g.set(turnfacts.PushState{Head: "c9", Pushed: "c9", Hook: true})
	if v := r2.h.CourseCheck("gh pr merge 3"); !v.Deny {
		t.Fatal("the commit before the restart did not count")
	}
}
