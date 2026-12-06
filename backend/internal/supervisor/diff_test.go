package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// The diff covers commits on the branch, uncommitted edits and untracked files against the base the worktree was
// cut from, summarizes a binary file, leaves ignored files out and never touches the agent's own index.
func TestDiff(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A clean worktree has no files: an empty array, never null (the contract's files is a required array).
	clean, err := r.api.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(clean); !strings.Contains(string(b), `"files":[]`) {
		t.Errorf("clean worktree: %s", b)
	}
	write("committed.txt", "one\ntwo\n")
	gitRun(t, wt, "add", "committed.txt")
	gitRun(t, wt, "commit", "--quiet", "-m", "work")
	write("README", "changed\n")
	write("new.txt", "fresh\n")
	write("blob.bin", "\x00\x01\x02binary")
	write(".gitignore", "ignored.log\n")
	write("ignored.log", "noise\n")
	write("staged.txt", "staged\n")
	gitRun(t, wt, "add", "staged.txt")
	before := gitOut(t, wt, "status", "--porcelain")

	d, err := r.api.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if d.Repo != "trick77/toolkit" || d.BaseRef != "origin/master" || len(d.BaseSHA) != 40 || d.Truncated {
		t.Errorf("diff header %+v", d)
	}
	byPath := map[string]apitypes.DiffFile{}
	for _, f := range d.Files {
		byPath[f.Path] = f
	}
	if f := byPath["README"]; f.Change != apitypes.FileChangeKindModified || f.Added != 1 || f.Removed != 1 ||
		len(f.Hunks) != 1 || !strings.Contains(strings.Join(f.Hunks[0].Lines, "\n"), "+changed") {
		t.Errorf("README %+v", f)
	}
	if f := byPath["committed.txt"]; f.Change != apitypes.FileChangeKindAdded || f.Added != 2 || len(f.Hunks) != 1 ||
		f.Hunks[0].NewStart != 1 || f.Hunks[0].NewLines != 2 {
		t.Errorf("committed.txt %+v", f)
	}
	for _, p := range []string{"new.txt", "staged.txt", ".gitignore"} {
		if f := byPath[p]; f.Change != apitypes.FileChangeKindAdded {
			t.Errorf("%s %+v", p, f)
		}
	}
	if f := byPath["blob.bin"]; !f.Binary || len(f.Hunks) != 0 {
		t.Errorf("blob.bin %+v", f)
	}
	if _, ok := byPath["ignored.log"]; ok {
		t.Error("an ignored file is in the diff")
	}
	if after := gitOut(t, wt, "status", "--porcelain"); after != before {
		t.Errorf("the worktree's index changed:\n%s\nwas\n%s", after, before)
	}
	if left, _ := filepath.Glob(filepath.Join(r.root, "home", "flow", "work", "toolkit", ".git", "worktrees", "*", "flow-diff-*")); len(left) != 0 {
		t.Errorf("temporary index left: %v", left)
	}
	if _, err := r.api.Diff(ctx, "s1", "trick77/ship"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("diff of a repository the session lacks: %v", err)
	}

	// A base file turned symlink: git patches the type change as two sections under one name-status entry, which
	// must not shift the hunks of the files after it. The base is moved to HEAD for this by moving origin/master there.
	gitRun(t, wt, "add", "-A")
	gitRun(t, wt, "commit", "--quiet", "-m", "all")
	gitRun(t, wt, "update-ref", "refs/remotes/origin/master", "HEAD")
	_ = os.Remove(filepath.Join(wt, "new.txt"))
	if err := os.Symlink("README", filepath.Join(wt, "new.txt")); err != nil {
		t.Fatal(err)
	}
	write("zz-last.txt", "last\n")
	d, err = r.api.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Files[0].Path != "new.txt" || d.Files[1].Path != "zz-last.txt" ||
		len(d.Files[1].Hunks) != 1 || strings.Join(d.Files[1].Hunks[0].Lines, ",") != "+last" {
		t.Errorf("after a type change: %+v", d.Files)
	}
}

// A branch rebased onto a newer master diffs against that master: only its own work, not what was merged meanwhile.
// Without the base ref the cut commit stands in.
func TestDiff_afterRebase(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	if err := os.WriteFile(filepath.Join(wt, "mine.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, wt, "add", "mine.txt")
	gitRun(t, wt, "commit", "--quiet", "-m", "mine")
	other := filepath.Join(t.TempDir(), "other")
	gitRun(t, "", "clone", "--quiet", filepath.Join(r.base, "trick77/toolkit.git"), other)
	if err := os.WriteFile(filepath.Join(other, "theirs.txt"), []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, other, "add", "theirs.txt")
	gitRun(t, other, "commit", "--quiet", "-m", "theirs")
	gitRun(t, other, "push", "--quiet", "origin", "HEAD:master")
	gitRun(t, wt, "fetch", "--quiet", "origin")
	gitRun(t, wt, "rebase", "--quiet", "origin/master")

	paths := func(d apitypes.Diff) []string {
		var out []string
		for _, f := range d.Files {
			out = append(out, f.Path)
		}
		return out
	}
	d, err := r.api.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(d); !slices.Equal(got, []string{"mine.txt"}) {
		t.Errorf("after a rebase: %v", got)
	}
	if want := gitOut(t, wt, "rev-parse", "origin/master"); d.BaseSHA != want {
		t.Errorf("base %s, want origin/master %s", d.BaseSHA, want)
	}

	gitRun(t, wt, "update-ref", "-d", "refs/remotes/origin/master")
	sp, err := New(Options{Root: r.root}).readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	d, err = r.api.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if cut := sp.Worktrees[0].BaseSHA; cut == "" || d.BaseSHA != cut {
		t.Errorf("without origin/master: base %s, want the cut commit %s", d.BaseSHA, cut)
	}
	if got := paths(d); !slices.Equal(got, []string{"mine.txt", "theirs.txt"}) {
		t.Errorf("without origin/master: %v", got)
	}
}

// A base ref with no common history, or no base at all, is an error, never a diff against some other commit.
func TestDiff_baseErrors(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	orphan := gitOut(t, wt, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", "HEAD^{tree}", "-m",
		"orphan")
	gitRun(t, wt, "update-ref", "refs/remotes/origin/master", orphan)
	if _, err := r.api.Diff(ctx, "s1", "trick77/toolkit"); err == nil ||
		!strings.Contains(err.Error(), "merge-base of HEAD and origin/master") {
		t.Errorf("unrelated base: %v", err)
	}

	gitRun(t, wt, "update-ref", "-d", "refs/remotes/origin/master")
	s := New(Options{Root: r.root})
	sp, err := s.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	sp.Worktrees[0].BaseSHA = ""
	if err := s.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.Diff(ctx, "s1", "trick77/toolkit"); err == nil ||
		!strings.Contains(err.Error(), "resolve origin/master") {
		t.Errorf("no base: %v", err)
	}
}

// changing edits a file of the base in the work tree right after the first `git diff`, as an agent working during a review
// refresh does.
type changing struct {
	ExecRunner
	wt   string
	done bool
}

func (c *changing) Run(ctx context.Context, cmd Cmd) ([]byte, error) {
	out, err := c.ExecRunner.Run(ctx, cmd)
	if cmd.Name == "git" && slices.Contains(cmd.Args, "diff") && !c.done {
		c.done = true
		_ = os.WriteFile(filepath.Join(c.wt, "README"), []byte("agent\n"), 0o644)
	}
	return out, err
}

// A work tree changing while the diff is read never puts one file's hunks under another's name.
func TestDiff_oneSnapshot(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	if err := os.WriteFile(filepath.Join(wt, "b.txt"), []byte("bee\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: r.root, Run: &changing{wt: wt}})
	d, err := s.Diff(ctx, "s1", "trick77/toolkit")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) == 0 {
		t.Fatal("no files")
	}
	for _, f := range d.Files {
		want := map[string]string{"README": "+agent", "b.txt": "+bee"}[f.Path]
		if len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, want) || f.Added != 1 {
			t.Errorf("%s: %+v", f.Path, f)
		}
	}
}
