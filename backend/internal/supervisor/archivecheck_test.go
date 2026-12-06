package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func archiveCheck(t *testing.T, r *rig, id string) flowdproto.ArchiveLoss {
	t.Helper()
	l, err := r.api.ArchiveCheck(context.Background(), id)
	if err != nil {
		t.Fatalf("archive check: %v", err)
	}
	return l
}

// A fresh session loses nothing; one without a spec neither.
func TestArchiveCheck_clean(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.api.EnsureSession(context.Background(), sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if l := archiveCheck(t, r, "s1"); !l.Empty() {
		t.Errorf("fresh session: %+v", l)
	}
	if l := archiveCheck(t, r, "nope"); !l.Empty() {
		t.Errorf("unknown session: %+v", l)
	}
}

// Changed and untracked files count per worktree, commits of the branch's own that no remote holds too.
func TestArchiveCheck_dirtyAndOwnCommits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.api.EnsureSession(context.Background(),
		sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	writeFile(t, filepath.Join(wt, "a.txt"), "a")
	gitRun(t, wt, "add", "a.txt")
	gitRun(t, wt, "commit", "--quiet", "-m", "a")
	writeFile(t, filepath.Join(wt, "b.txt"), "b")
	gitRun(t, wt, "add", "b.txt")
	gitRun(t, wt, "commit", "--quiet", "-m", "b")
	writeFile(t, filepath.Join(wt, "README"), "edited")
	writeFile(t, filepath.Join(wt, "notes.txt"), "unsaved")
	l := archiveCheck(t, r, "s1")
	want := flowdproto.RepoLoss{Repo: "trick77/toolkit", ChangedFiles: 2, UnpushedCommits: 2}
	if len(l.Repos) != 1 || l.Repos[0] != want || l.Stray != 0 {
		t.Errorf("loss %+v, want only %+v", l, want)
	}
	// Pushed, the commits are safe.
	gitRun(t, wt, "push", "--quiet", "origin", "HEAD:refs/heads/flow/demo")
	l = archiveCheck(t, r, "s1")
	want.UnpushedCommits = 0
	if len(l.Repos) != 1 || l.Repos[0] != want {
		t.Errorf("after the push %+v, want %+v", l, want)
	}
}

// A branch merged upstream by rebase (new SHAs on the base, the remote branch deleted) loses nothing: its commit's
// patch is in the base.
func TestArchiveCheck_rebaseMergedUpstream(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.api.EnsureSession(context.Background(), sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	writeFile(t, filepath.Join(wt, "feature.txt"), "feature")
	gitRun(t, wt, "add", "feature.txt")
	gitRun(t, wt, "commit", "--quiet", "-m", "feature")
	// Upstream: the same change lands on master as a commit of its own, after another one.
	up := filepath.Join(t.TempDir(), "up")
	gitRun(t, "", "clone", "--quiet", filepath.Join(r.base, "trick77/toolkit.git"), up)
	writeFile(t, filepath.Join(up, "other.txt"), "other")
	gitRun(t, up, "add", "other.txt")
	gitRun(t, up, "commit", "--quiet", "-m", "other")
	writeFile(t, filepath.Join(up, "feature.txt"), "feature")
	gitRun(t, up, "add", "feature.txt")
	gitRun(t, up, "commit", "--quiet", "-m", "feature (rebased)")
	gitRun(t, up, "push", "--quiet", "origin", "HEAD:master")
	if l := archiveCheck(t, r, "s1"); len(l.Repos) != 1 || l.Repos[0].UnpushedCommits != 1 {
		t.Fatalf("before the fetch the commit is the branch's own: %+v", l)
	}
	gitRun(t, wt, "fetch", "--quiet", "origin")
	if l := archiveCheck(t, r, "s1"); !l.Empty() {
		t.Errorf("rebase-merged branch: %+v", l)
	}
}

// Files beside the worktrees in the session directory are lost with it.
func TestArchiveCheck_strayFiles(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.api.EnsureSession(context.Background(),
		sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.root, layout.SessionDir(testPD, "demo"))
	writeFile(t, filepath.Join(dir, "plan.md"), "plan")
	if err := os.Mkdir(filepath.Join(dir, "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	if l := archiveCheck(t, r, "s1"); l.Stray != 2 || len(l.Repos) != 0 {
		t.Errorf("loss %+v, want 2 stray entries", l)
	}
}

// A directory another session claims is not this archive's to drop: nothing counts.
func TestArchiveCheck_claimOfAnotherSession(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.api.EnsureSession(context.Background(), sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"), "x.txt"), "x")
	writeFile(t, filepath.Join(r.root, layout.SessionClaim(testPD, "demo")), "s2\n")
	if l := archiveCheck(t, r, "s1"); !l.Empty() {
		t.Errorf("another session's directory: %+v", l)
	}
}
