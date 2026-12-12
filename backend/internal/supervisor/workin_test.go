package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// workIn is the spec of session id that works in session other.
func workIn(id, name, other string) flowdproto.SessionSpec {
	sp := sessionSpec(id, name)
	sp.WorkIn = other
	return sp
}

// ensure starts the sessions, in order.
func ensure(t *testing.T, r *rig, specs ...flowdproto.SessionSpec) {
	t.Helper()
	for _, sp := range specs {
		if _, err := r.api.EnsureSession(context.Background(), sp); err != nil {
			t.Fatalf("session %s: %v", sp.ID, err)
		}
	}
}

// The agent runs where the other session's does, its one worktree or its session directory with several or none; the
// session gets its own (empty) directory and claim, and no worktree.
func TestWorkIn_runsInTheOthersDir(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		repos []string
		want  string
	}{
		"one worktree": {[]string{"trick77/toolkit"}, layout.Worktree(testPD, "lead", "toolkit")},
		"several":      {[]string{"trick77/toolkit", "trick77/ship"}, layout.SessionDir(testPD, "lead")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ensure(t, r, sessionSpec("s1", "lead", tc.repos...), workIn("s2", "impl", "s1"))
			sp := sessionSpecOf(t, r, "s2")
			if sp.Cwd != tc.want || sp.Dir != layout.SessionDir(testPD, "impl") || len(sp.Worktrees) != 0 {
				t.Errorf("spec cwd %q, dir %q, worktrees %+v; want cwd %q", sp.Cwd, sp.Dir, sp.Worktrees, tc.want)
			}
			if ents, err := os.ReadDir(filepath.Join(r.root, sp.Dir)); err != nil || len(ents) != 0 {
				t.Errorf("own directory: %v, %v; want it empty", ents, err)
			}
		})
	}
}

// A session that cannot lend a directory fails the start before anything of the new one is made.
func TestWorkIn_refused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	otherProject := workIn("x", "x", "s1")
	otherProject.ProjectDir = "other-abc123"
	for name, tc := range map[string]struct {
		sp   flowdproto.SessionSpec
		want string
	}{
		"unknown":         {workIn("x", "x", "nope"), "does not know"},
		"other project":   {otherProject, "another project"},
		"a third session": {workIn("x", "x", "s2"), "of its own"},
	} {
		_, err := r.api.EnsureSession(context.Background(), tc.sp)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.SessionDir(tc.sp.ProjectDir, "x"))); !os.IsNotExist(err) {
			t.Errorf("%s: session directory made (%v)", name, err)
		}
	}
}

// Archiving the session loses nothing and leaves the other's worktree, branch and files as they are, while the own
// directory and claim go.
func TestWorkIn_archiveLeavesTheOther(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	wt := filepath.Join(r.root, layout.Worktree(testPD, "lead", "toolkit"))
	writeFile(t, filepath.Join(wt, "notes.txt"), "unsaved")
	if l := archiveCheck(t, r, "s2"); !l.Empty() {
		t.Errorf("loss %+v, want none", l)
	}
	if err := r.api.StopSession(ctx, "s2", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, "notes.txt")); err != nil {
		t.Errorf("the other's file: %v", err)
	}
	for _, p := range []string{layout.SessionDir(testPD, "impl"), layout.SessionClaim(testPD, "impl")} {
		if _, err := os.Lstat(filepath.Join(r.root, p)); !os.IsNotExist(err) {
			t.Errorf("%s left: %v", p, err)
		}
	}
}

// A stored working directory outside the project's session directories is no valid spec, WorkIn or not; another
// session's is one only with WorkIn.
func TestWorkIn_storedCwd(t *testing.T) {
	t.Parallel()
	lead := layout.SessionDir(testPD, "lead")
	for cwd, want := range map[string]bool{
		"": true, lead: true, lead + "/toolkit": true, layout.SessionDir(testPD, "impl"): true,
		"/etc": false, lead + "/a/b": false, lead + "/..": false, lead + "/../lead": false, "lead": false,
		layout.SessionsRoot(testPD): false, layout.SessionDir("other-abc123", "lead"): false,
		layout.Checkout(testPD, "toolkit"): false,
	} {
		sp := host.Spec{Session: workIn("s2", "impl", "s1"), Dir: layout.SessionDir(testPD, "impl"), Cwd: cwd}
		if got := validCwd(sp); got != want {
			t.Errorf("cwd %q: %v, want %v", cwd, got, want)
		}
		sp.Session.WorkIn = ""
		if got := validCwd(sp); got != (cwd == "" || cwd == sp.Dir) {
			t.Errorf("without WorkIn, cwd %q: %v", cwd, got)
		}
	}
}
