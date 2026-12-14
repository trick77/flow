package supervisor

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// fromSpecSession is the spec of build session id started from the spec session spec.
func fromSpecSession(id, name, spec string, repos ...string) flowdproto.SessionSpec {
	sp := sessionSpec(id, name, repos...)
	sp.FromSpec, sp.SpecID = true, spec
	return sp
}

func writeMode(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, content)
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

// The build session's new worktrees get the spec session's new and changed files, committed ones too, as plain
// uncommitted files with their modes; ignored files, deletions and links out of the tree stay behind.
func TestSpecFiles_copiedIntoNewWorktrees(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit", "trick77/ship"))
	src := filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"))
	writeMode(t, filepath.Join(src, "mock", "index.html"), "<p>mock</p>", 0o644)
	writeMode(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o755)
	writeMode(t, filepath.Join(src, "README"), "changed", 0o600)
	writeMode(t, filepath.Join(src, ".gitignore"), "dist/\n", 0o644)
	writeMode(t, filepath.Join(src, "dist", "out.js"), "built", 0o644)
	writeMode(t, filepath.Join(src, "committed.txt"), "committed", 0o644)
	gitRun(t, src, "add", "committed.txt")
	gitRun(t, src, "commit", "--quiet", "-m", "anyway")
	symlink(t, "mock/index.html", filepath.Join(src, "in.lnk"))
	symlink(t, "../../../../etc", filepath.Join(src, "out.lnk"))
	symlink(t, "/etc/passwd", filepath.Join(src, "abs.lnk"))
	if err := os.Remove(filepath.Join(r.root, layout.Worktree(testPD, "mock", "ship"), "README")); err != nil {
		t.Fatal(err)
	}

	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit", "trick77/ship"))
	dst := filepath.Join(r.root, layout.Worktree(testPD, "build", "toolkit"))
	for name, want := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"mock/index.html": {"<p>mock</p>", 0o644}, "run.sh": {"#!/bin/sh\n", 0o755}, "README": {"changed", 0o600},
		".gitignore": {"dist/\n", 0o644}, "committed.txt": {"committed", 0o644},
	} {
		p := filepath.Join(dst, name)
		b, err := os.ReadFile(p) //nolint:gosec // test file
		fi, serr := os.Lstat(p)
		if err != nil || serr != nil || string(b) != want.content || fi.Mode().Perm() != want.mode {
			t.Errorf("%s: %q %v, stat %v %v; want %q %v", name, b, err, fi, serr, want.content, want.mode)
		}
	}
	if target, err := os.Readlink(filepath.Join(dst, "in.lnk")); err != nil || target != "mock/index.html" {
		t.Errorf("link inside: %q %v", target, err)
	}
	for _, name := range []string{"dist", "out.lnk", "abs.lnk"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("%s copied (%v)", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "build", "ship"), "README")); err != nil {
		t.Errorf("deletion replayed: %v", err)
	}
	if staged := gitOut(t, dst, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged: %q", staged)
	}
	if n := gitOut(t, dst, "rev-list", "--count", "HEAD"); n != "1" {
		t.Errorf("commits %s, want the base only", n)
	}
	if st := gitOut(t, dst, "status", "--porcelain"); !strings.Contains(st, "M README") ||
		!strings.Contains(st, "?? committed.txt") {
		t.Errorf("status %q", st)
	}
}

// pushUpstream commits files (name → content) to master of the rig's remote repo.
func pushUpstream(t *testing.T, r *rig, repo string, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, "", "clone", "--quiet", filepath.Join(r.base, repo+".git"), work)
	for name, content := range files {
		writeMode(t, filepath.Join(work, name), content, 0o644)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "--quiet", "-m", "upstream")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
}

// A build cut from a base newer than the spec session's takes no file upstream changed or added since: the spec
// session's whole file would revert upstream's change. What upstream left alone is copied, and the kept files are
// logged by name.
func TestSpecFiles_upstreamMoved(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	logs := &syncBuffer{}
	r.log = slog.New(slog.NewTextHandler(logs, nil))
	r.flowd()
	if err := r.api.PutEnv(context.Background(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	pushUpstream(t, r, "trick77/toolkit", map[string]string{"same.txt": "base"})
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	src := filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"))
	for name, content := range map[string]string{
		"README": "spec edit", "same.txt": "spec edit", "new.html": "spec new", "src/routes.ts": "spec new",
	} {
		writeMode(t, filepath.Join(src, name), content, 0o644)
	}
	writeMode(t, filepath.Join(src, "committed.txt"), "spec committed", 0o644)
	gitRun(t, src, "add", "committed.txt")
	gitRun(t, src, "commit", "--quiet", "-m", "anyway")
	pushUpstream(t, r, "trick77/toolkit", map[string]string{
		"README": "upstream", "src/routes.ts": "upstream", "committed.txt": "upstream",
	})

	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"))
	dst := filepath.Join(r.root, layout.Worktree(testPD, "build", "toolkit"))
	for name, want := range map[string]string{
		"README": "upstream", "src/routes.ts": "upstream", "committed.txt": "upstream",
		"same.txt": "spec edit", "new.html": "spec new",
	} {
		if b, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("%s: %q %v, want %q", name, b, err, want)
		}
	}
	if st := gitOut(t, dst, "status", "--porcelain"); st != "M same.txt\n?? new.html" {
		t.Errorf("status %q", st)
	}
	if l := logs.String(); !strings.Contains(l, "files=\"[README committed.txt src/routes.ts]\"") {
		t.Errorf("kept files not logged:\n%s", l)
	}
}

// CopySpecFiles brings a revision's files into a running build's worktrees by the same rules (a file the build changed
// stays its own), and a forked build's into the spec session's worktree it works in. Nothing to copy is no error, a
// session flowd does not know is.
func TestSpecFiles_copyOnRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"), sessionSpec("rv1", "rev", "trick77/toolkit"))
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"))
	fork := workIn("f1", "fork", "sp1")
	fork.SpecID, fork.ForkOf = "sp1", "sp1"
	ensure(t, r, fork)
	rev := filepath.Join(r.root, layout.Worktree(testPD, "rev", "toolkit"))
	writeFile(t, filepath.Join(rev, "mock2.html"), "revised")
	writeFile(t, filepath.Join(rev, "own.html"), "revision's")
	build := filepath.Join(r.root, layout.Worktree(testPD, "build", "toolkit"))
	writeFile(t, filepath.Join(build, "own.html"), "build's")
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"mock2.html": "revised", "own.html": "build's"} {
		if b, err := os.ReadFile(filepath.Join(build, name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("build's %s: %q %v, want %q", name, b, err, want)
		}
	}
	if err := r.api.CopySpecFiles(ctx, "f1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"))
	if b, err := os.ReadFile(filepath.Join(spec, "mock2.html")); err != nil || string(b) != "revised" { //nolint:gosec // test file
		t.Errorf("fork's workplace: %q %v", b, err)
	}
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "nope"}); err != nil {
		t.Errorf("unknown spec: %v", err)
	}
	if err := r.api.CopySpecFiles(ctx, "nobody", flowdproto.SpecFilesCopy{Spec: "rv1"}); err == nil {
		t.Error("unknown session copied")
	}
}

// Only a worktree this start makes takes the files: a later start of the same session copies nothing.
func TestSpecFiles_onlyOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	src := filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"))
	writeFile(t, filepath.Join(src, "first.html"), "1")
	b1 := fromSpecSession("b1", "build", "sp1", "trick77/toolkit")
	ensure(t, r, b1)
	if err := r.api.StopSession(ctx, "b1", false); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(r.root, layout.Worktree(testPD, "build", "toolkit"))
	if err := os.Remove(filepath.Join(dst, "first.html")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, "second.html"), "2")
	ensure(t, r, b1)
	for _, name := range []string{"first.html", "second.html"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("%s copied on the second start (%v)", name, err)
		}
	}
}

// A spec session flowd does not know, or one archived (its worktrees gone), copies nothing and fails no start.
func TestSpecFiles_sourceGone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	writeFile(t, filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"), "mock.html"), "m")
	if err := r.api.StopSession(context.Background(), "sp1", true); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"),
		fromSpecSession("b2", "other", "nope", "trick77/toolkit"))
	for _, name := range []string{"build", "other"} {
		dst := filepath.Join(r.root, layout.Worktree(testPD, name, "toolkit"))
		if st := gitOut(t, dst, "status", "--porcelain"); st != "" {
			t.Errorf("%s: status %q, want clean", name, st)
		}
	}
}

// The caps: past the file count everything is skipped, and a file beyond the bytes left is skipped while a smaller
// one after it still fits.
func TestSpecFiles_caps(t *testing.T) {
	t.Parallel()
	s := New(Options{Root: t.TempDir(), Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	repo := func() string {
		dir := t.TempDir()
		gitRun(t, dir, "init", "--quiet")
		gitRun(t, dir, "commit", "--quiet", "--allow-empty", "-m", "base")
		return dir
	}
	src := repo()
	writeFile(t, filepath.Join(src, "a"), "0123456789")
	writeFile(t, filepath.Join(src, "b"), strings.Repeat("x", 100))
	writeFile(t, filepath.Join(src, "c"), "0123456789")
	writeFile(t, filepath.Join(src, "d"), "0123456789")
	for name, tc := range map[string]struct {
		budget  copyBudget
		copied  []string
		skipped int
	}{
		"files": {copyBudget{files: 2, bytes: 1 << 20}, []string{"a", "b"}, 2},
		"bytes": {copyBudget{files: 10, bytes: 25}, []string{"a", "c"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst := repo()
			b := tc.budget
			copied, kept, skipped, err := s.copyChanged(context.Background(), src, dst, "", &b)
			if err != nil || !slices.Equal(copied, tc.copied) || len(kept) != 0 || skipped != tc.skipped {
				t.Errorf("copied %v, skipped %d, err %v; want %v, %d", copied, skipped, err, tc.copied, tc.skipped)
			}
			for _, n := range tc.copied {
				if _, err := os.Stat(filepath.Join(dst, n)); err != nil {
					t.Errorf("%s: %v", n, err)
				}
			}
		})
	}
}

func TestSafeRel(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"a": true, "a/b.html": true, ".gitignore": true, "": false, "/etc/passwd": false, "../x": false,
		"a/../../x": false, "./a": false, ".git/config": false, "a/.GIT/x": false, "a//b": false,
	} {
		if got := safeRel(name); got != want {
			t.Errorf("safeRel(%q) = %v, want %v", name, got, want)
		}
	}
}
