package supervisor

import (
	"context"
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

// scratchOf is the scratch directory of the rig's session named name.
func scratchOf(r *rig, name string) string {
	return filepath.Join(r.root, layout.SessionScratch(testPD, name))
}

// Every session gets a scratch directory beside its worktrees, and a build session's holds what its spec session's
// did, with modes and links inside the tree; a .git, links out of the tree and whatever the spec session left
// uncommitted in a worktree stay behind. The build's worktrees are clean: nothing a push gate would refuse.
func TestSpecFiles_copiedIntoTheScratchDir(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit", "trick77/ship"))
	src := scratchOf(r, "mock")
	if fi, err := os.Lstat(src); err != nil || !fi.IsDir() {
		t.Fatalf("spec session's scratch directory: %v %v", fi, err)
	}
	writeMode(t, filepath.Join(src, "mock", "index.html"), "<p>mock</p>", 0o644)
	writeMode(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o755)
	writeMode(t, filepath.Join(src, "shot.png"), "png", 0o600)
	writeMode(t, filepath.Join(src, "repo", ".git", "config"), "[core]", 0o644)
	symlink(t, "mock/index.html", filepath.Join(src, "in.lnk"))
	symlink(t, "../../../../etc", filepath.Join(src, "out.lnk"))
	symlink(t, "/etc/passwd", filepath.Join(src, "abs.lnk"))
	writeFile(t, filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"), "in-tree.html"), "old place")

	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit", "trick77/ship"))
	dst := scratchOf(r, "build")
	for name, want := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"mock/index.html": {"<p>mock</p>", 0o644}, "run.sh": {"#!/bin/sh\n", 0o755}, "shot.png": {"png", 0o600},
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
	for _, name := range []string{"repo", "out.lnk", "abs.lnk"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("%s copied (%v)", name, err)
		}
	}
	for _, repo := range []string{"toolkit", "ship"} {
		if st := gitOut(t, filepath.Join(r.root, layout.Worktree(testPD, "build", repo)), "status", "--porcelain"); st != "" {
			t.Errorf("build's %s: status %q, want clean", repo, st)
		}
	}
}

// CopySpecFiles brings a revision's files into a running build's scratch directory, over the copy of the same name
// and beside the build's own, and a forked build's into the spec session's it works beside. Nothing to copy is no
// error, a session flowd does not know is.
func TestSpecFiles_copyOnRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"), sessionSpec("rv1", "rev", "trick77/toolkit"))
	writeFile(t, filepath.Join(scratchOf(r, "mock"), "mock.html"), "first")
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"))
	fork := workIn("f1", "fork", "sp1")
	fork.SpecID, fork.ForkOf = "sp1", "sp1"
	ensure(t, r, fork)
	writeFile(t, filepath.Join(scratchOf(r, "rev"), "mock.html"), "revised")
	writeFile(t, filepath.Join(scratchOf(r, "rev"), "mock2.html"), "new")
	build := scratchOf(r, "build")
	writeFile(t, filepath.Join(build, "own.html"), "build's")
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"mock.html": "revised", "mock2.html": "new", "own.html": "build's"} {
		if b, err := os.ReadFile(filepath.Join(build, name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("build's %s: %q %v, want %q", name, b, err, want)
		}
	}
	if err := r.api.CopySpecFiles(ctx, "f1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"mock.html": "revised", "mock2.html": "new"} {
		if b, err := os.ReadFile(filepath.Join(scratchOf(r, "mock"), name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("fork's workplace, %s: %q %v, want %q", name, b, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(scratchOf(r, "fork"), "mock2.html")); !os.IsNotExist(err) {
		t.Errorf("copied into the fork's own, unused directory (%v)", err)
	}
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "nope"}); err != nil {
		t.Errorf("unknown spec: %v", err)
	}
	if err := r.api.CopySpecFiles(ctx, "nobody", flowdproto.SpecFilesCopy{Spec: "rv1"}); err == nil {
		t.Error("unknown session copied")
	}
}

// Only the start that makes the scratch directory takes the files: a later start of the same session copies nothing.
func TestSpecFiles_onlyOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	src := scratchOf(r, "mock")
	writeFile(t, filepath.Join(src, "first.html"), "1")
	b1 := fromSpecSession("b1", "build", "sp1", "trick77/toolkit")
	ensure(t, r, b1)
	if err := r.api.StopSession(ctx, "b1", false); err != nil {
		t.Fatal(err)
	}
	dst := scratchOf(r, "build")
	if err := os.Remove(filepath.Join(dst, "first.html")); err != nil {
		t.Fatalf("not copied at the first start: %v", err)
	}
	writeFile(t, filepath.Join(src, "second.html"), "2")
	ensure(t, r, b1)
	for _, name := range []string{"first.html", "second.html"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("%s copied on the second start (%v)", name, err)
		}
	}
}

// A spec session flowd does not know, or one archived (its directory gone), copies nothing and fails no start; the
// build has its empty scratch directory all the same.
func TestSpecFiles_sourceGone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	writeFile(t, filepath.Join(scratchOf(r, "mock"), "mock.html"), "m")
	if err := r.api.StopSession(context.Background(), "sp1", true); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"),
		fromSpecSession("b2", "other", "nope", "trick77/toolkit"))
	for _, name := range []string{"build", "other"} {
		entries, err := os.ReadDir(scratchOf(r, name))
		if err != nil || len(entries) != 0 {
			t.Errorf("%s: scratch directory %v %v, want there and empty", name, entries, err)
		}
	}
}

// A file or a link the agent put where the scratch directory goes fails no start.
func TestScratchDir_nameTaken(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s1 := sessionSpec("s1", "demo", "trick77/toolkit")
	ensure(t, r, s1)
	if err := r.api.StopSession(context.Background(), "s1", false); err != nil {
		t.Fatal(err)
	}
	dir := scratchOf(r, "demo")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	symlink(t, t.TempDir(), dir)
	ensure(t, r, s1)
	if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the agent's link: %v %v, want left as it is", fi, err)
	}
}

// The caps: at the file count the walk ends, and a file beyond the bytes left is skipped while a smaller one after
// it still fits. A source that is not there copies nothing.
func TestCopyTree_caps(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a"), "0123456789")
	writeFile(t, filepath.Join(src, "b"), strings.Repeat("x", 100))
	writeFile(t, filepath.Join(src, "c"), "0123456789")
	writeFile(t, filepath.Join(src, "d"), "0123456789")
	for name, tc := range map[string]struct {
		budget  copyBudget
		copied  []string
		skipped int
	}{
		"files": {copyBudget{files: 2, bytes: 1 << 20}, []string{"a", "b"}, 1},
		"bytes": {copyBudget{files: 10, bytes: 25}, []string{"a", "c"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst := t.TempDir()
			b := tc.budget
			copied, skipped, err := copyTree(src, dst, &b)
			if err != nil || !slices.Equal(copied, tc.copied) || skipped != tc.skipped {
				t.Errorf("copied %v, skipped %d, err %v; want %v, %d", copied, skipped, err, tc.copied, tc.skipped)
			}
			for _, n := range tc.copied {
				if _, err := os.Stat(filepath.Join(dst, n)); err != nil {
					t.Errorf("%s: %v", n, err)
				}
			}
		})
	}
	b := copyBudget{files: 10, bytes: 1 << 20}
	if copied, skipped, err := copyTree(filepath.Join(src, "none"), t.TempDir(), &b); err != nil || copied != nil || skipped != 0 {
		t.Errorf("no source: copied %v, skipped %d, err %v", copied, skipped, err)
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
