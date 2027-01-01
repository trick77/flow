package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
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

// cutRename is a Runner whose first git branch -m renames and then reports a failure, as one killed right after it.
type cutRename struct {
	ExecRunner
	cut atomic.Bool
}

func (c *cutRename) Run(ctx context.Context, cmd Cmd) ([]byte, error) {
	out, err := c.ExecRunner.Run(ctx, cmd)
	if err == nil && cmd.Name == "git" && len(cmd.Args) > 1 && cmd.Args[0] == "branch" && cmd.Args[1] == "-m" &&
		!c.cut.Swap(true) {
		return out, errors.New("signal: killed")
	}
	return out, err
}

// A rename git did and the spec never learned of is taken over by the next one, and the archive deletes the branch.
func TestRenameBranch_finishesOneCutOffBeforeTheSpec(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	r.flowdWith(&cutRename{}, "")
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	gitRun(t, checkout, "branch", "flow/new", "origin/master") // taken: the rename goes on to flow/new-2
	rename := flowdproto.BranchRename{From: "flow/demo", To: "flow/new"}
	if _, err := r.api.RenameBranch(ctx, "s1", rename); err != nil {
		t.Fatal(err)
	}
	if sp, got := sessionSpecOf(t, r, "s1"), gitOut(t, checkout, "branch", "--list", "flow/new-2"); got == "" ||
		sp.Worktrees[0].Branch != "flow/demo" {
		t.Fatalf("the cut rename left branch %q, spec %+v; want it renamed in git alone", got, sp.Worktrees)
	}
	res, err := r.api.RenameBranch(ctx, "s1", rename)
	if err != nil || res.Worktrees[0].Branch != "flow/new-2" {
		t.Errorf("the next rename %+v %v, want flow/new-2", res, err)
	}
	if w := sessionSpecOf(t, r, "s1").Worktrees[0]; w.Branch != "flow/new-2" || w.RenamedFrom != "flow/demo" {
		t.Errorf("spec %+v", w)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, checkout, "branch", "--list", "flow/*"); got != "flow/new" {
		t.Errorf("branches after the archive %q, want the other one's flow/new alone", got)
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
	for _, br := range []flowdproto.BranchRename{{From: "flow/demo", To: "master"}, {From: "master", To: "flow/x"}} {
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
