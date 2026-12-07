package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// loggedBranches is, per repository, the branch the session log's last worktree.added names.
func loggedBranches(t *testing.T, r *rig, id string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range logOf(t, r, id) {
		var w event.WorktreeAdded
		if e.Kind == event.KindWorktreeAdded && json.Unmarshal(e.Data, &w) == nil {
			out[w.Repo] = w.Branch
		}
	}
	return out
}

func sessionSpecOf(t *testing.T, r *rig, id string) host.Spec {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, layout.SessionSpecFile(id))) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	var sp host.Spec
	if err := json.Unmarshal(b, &sp); err != nil {
		t.Fatal(err)
	}
	return sp
}

// The branch takes the new name in every worktree on it, HEAD follows, the spec records it and the running host logs
// it; name and directories stay. The archive then deletes the renamed branch as the session's own.
func TestRenameBranch_renamesAndArchiveDeletes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	res, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/fix-login"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Worktrees) != 2 || res.Worktrees[0].Branch != "flow/fix-login" || res.Worktrees[1].Branch != "flow/fix-login" ||
		res.Worktrees[0].Path != layout.Worktree(testPD, "demo", "toolkit") {
		t.Fatalf("renamed %+v", res)
	}
	for _, repo := range []string{"toolkit", "ship"} {
		wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", repo))
		if got := gitOut(t, wt, "symbolic-ref", "--short", "HEAD"); got != "flow/fix-login" {
			t.Errorf("%s HEAD on %q", repo, got)
		}
		if got := gitOut(t, wt, "branch", "--list", "flow/demo"); got != "" {
			t.Errorf("%s kept the old branch", repo)
		}
	}
	sp := sessionSpecOf(t, r, "s1")
	if sp.Session.Name != "demo" || sp.Worktrees[0].Branch != "flow/fix-login" || sp.Worktrees[0].RenamedFrom != "flow/demo" {
		t.Errorf("spec %+v", sp.Worktrees)
	}
	if got := loggedBranches(t, r, "s1"); got["trick77/toolkit"] != "flow/fix-login" || got["trick77/ship"] != "flow/fix-login" {
		t.Errorf("logged %v", got)
	}
	// A second rename from the old name finds no worktree on it.
	if res, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/other"}); err != nil ||
		res.Worktrees[0].Branch != "flow/fix-login" {
		t.Errorf("second rename %+v %v", res, err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"toolkit", "ship"} {
		if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, repo)), "branch", "--list", "flow/fix-login"); got != "" {
			t.Errorf("renamed branch of %s kept: %q", repo, got)
		}
	}
}

// A pushed branch (an upstream) keeps its name; a name taken, locally or on origin, goes to the next free suffix.
func TestRenameBranch_upstreamAndCollision(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	toolkit := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	gitRun(t, toolkit, "push", "-q", "-u", "origin", "flow/demo")
	ship := filepath.Join(r.root, layout.Checkout(testPD, "ship"))
	gitRun(t, ship, "branch", "flow/fix-login", "origin/master")
	// Only on origin: taken as well.
	gitRun(t, ship, "update-ref", "refs/remotes/origin/flow/fix-login-2", "origin/master")
	res, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/fix-login"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Worktrees[0].Branch != "flow/demo" || res.Worktrees[1].Branch != "flow/fix-login-3" {
		t.Fatalf("renamed %+v", res)
	}
	sp := sessionSpecOf(t, r, "s1")
	if sp.Worktrees[0].RenamedFrom != "" || sp.Worktrees[1].Branch != "flow/fix-login-3" {
		t.Errorf("spec %+v", sp.Worktrees)
	}
	// The archive deletes the session's own branches, never the ones it collided with.
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, ship, "branch", "--list", "flow/fix-login*"); got != "flow/fix-login" {
		t.Errorf("ship's branches %q", got)
	}
}

// A name with a suffix whose title slugs to the taken base is already right: the branch stays, never moves on to
// the next suffix.
func TestRenameBranch_alreadyRight(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "fix-login-2", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "flow/fix-login", "origin/master")
	res, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/fix-login-2", To: "flow/fix-login"})
	if err != nil || res.Worktrees[0].Branch != "flow/fix-login-2" {
		t.Fatalf("renamed %+v %v", res, err)
	}
	if sp := sessionSpecOf(t, r, "s1"); sp.Worktrees[0].RenamedFrom != "" {
		t.Errorf("spec %+v", sp.Worktrees)
	}
}

// A spec flowd lost after a rename is rebuilt from Flow's, which names the branch flowd made: the archive still
// deletes the renamed branch as the session's own.
func TestRenameBranch_lostSpecKeepsOwnership(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/fix-login"}); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.root, layout.SessionSpecFile("s1"))); err != nil {
		t.Fatal(err)
	}
	sp := sessionSpec("s1", "demo", "trick77/toolkit")
	sp.Worktrees[0].Branch, sp.Worktrees[0].RenamedFrom = "flow/fix-login", "flow/demo"
	if _, err := r.api.EnsureSession(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if got := sessionSpecOf(t, r, "s1").Worktrees[0]; got.Branch != "flow/fix-login" || got.RenamedFrom != "flow/demo" {
		t.Fatalf("rebuilt spec %+v", got)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "--list", "flow/fix-login"); got != "" {
		t.Errorf("renamed branch kept: %q", got)
	}
}

// A host that is not running learns the new branch at its next start: the log's worktree.added names the old one.
func TestRenameBranch_stoppedHostLearnsAtStart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/fix-login"}); err != nil {
		t.Fatal(err)
	}
	if got := loggedBranches(t, r, "s1"); got["trick77/toolkit"] != "flow/demo" {
		t.Fatalf("logged with no host: %v", got)
	}
	sp := sessionSpec("s1", "demo", "trick77/toolkit")
	sp.Worktrees[0].Branch = "flow/fix-login"
	if _, err := r.api.EnsureSession(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if got := loggedBranches(t, r, "s1"); got["trick77/toolkit"] != "flow/fix-login" {
		t.Errorf("logged after the start: %v", got)
	}
}

// Refused: a branch that is no session branch, a session flowd has no spec of. A worktree the agent moved to another
// branch keeps it.
func TestRenameBranch_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/x"}); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	for _, br := range []flowdproto.BranchRename{{From: "flow/demo", To: "master"}, {From: "flow/demo", To: "flow/-x"},
		{From: "flow/demo", To: "flow/a/b"}, {From: "master", To: "flow/x"}} {
		if _, err := r.api.RenameBranch(ctx, "s1", br); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%+v: %v", br, err)
		}
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	gitRun(t, wt, "checkout", "-q", "-b", "flow/agent-own")
	res, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/x"})
	if err != nil || res.Worktrees[0].Branch != "flow/demo" {
		t.Errorf("switched worktree %+v %v", res, err)
	}
	if got := gitOut(t, wt, "branch", "--list", "flow/demo"); got == "" {
		t.Error("the branch the worktree left was renamed")
	}
}

// A spec from before renames (no renamedFrom) keeps the name rule: flow/<name> is the session's, any other branch
// is kept by the archive.
func TestOwnBranch(t *testing.T) {
	for _, tc := range []struct {
		w    flowdproto.WorktreeState
		want bool
	}{
		{flowdproto.WorktreeState{Branch: "flow/demo"}, true},
		{flowdproto.WorktreeState{Branch: "flow/other"}, false},
		{flowdproto.WorktreeState{Branch: "flow/fix-login", RenamedFrom: "flow/demo"}, true},
		{flowdproto.WorktreeState{Branch: "flow/fix-login", RenamedFrom: "flow/other"}, false},
	} {
		if got := ownBranch(tc.w, "demo"); got != tc.want {
			t.Errorf("ownBranch(%+v) = %v", tc.w, got)
		}
	}
}

func TestWorktreeOn(t *testing.T) {
	roots := []string{"/var/flow", "/private/var/flow"}
	const rel = "work/demo/.flow/sessions/a/repo"
	for _, tc := range []struct {
		name, at, branch string
		want             bool
	}{
		{"as given", "/var/flow/" + rel, "flow/a", true},
		{"below the resolved root", "/private/var/flow/" + rel, "flow/a", true},
		{"other branch", "/private/var/flow/" + rel, "flow/b", false},
		{"below the worktree", "/var/flow/" + rel + "/sub", "flow/a", false},
		{"outside both roots", "/srv/flow/" + rel, "flow/a", false},
	} {
		list := "worktree /var/flow/work/demo/checkout\nHEAD abc\nbranch refs/heads/master\n\n" +
			"worktree " + tc.at + "\nHEAD def\nbranch refs/heads/flow/a\n"
		if got := worktreeOn(list, roots, rel, tc.branch); got != tc.want {
			t.Errorf("%s: worktreeOn = %v, want %v", tc.name, got, tc.want)
		}
	}
}
