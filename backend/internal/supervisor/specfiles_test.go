package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// scratchOf and mocksOf are the scratch directory of the rig's session named name and the mocks in it.
func scratchOf(r *rig, name string) string {
	return filepath.Join(r.root, layout.SessionScratch(testPD, name))
}

func mocksOf(r *rig, name string) string {
	return filepath.Join(r.root, layout.SessionMocks(testPD, name))
}

// Every session gets a scratch directory beside its worktrees, and a build session's mocks are its spec session's,
// with modes and links inside the tree; a .git, links out of the tree, what else the spec session's scratch
// directory holds and whatever it left uncommitted in a worktree stay behind. The build's worktrees are clean:
// nothing a push gate would refuse.
func TestSpecFiles_copiedIntoTheScratchDir(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit", "trick77/ship"))
	if fi, err := os.Lstat(scratchOf(r, "mock")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("spec session's scratch directory: %v %v", fi, err)
	}
	src := mocksOf(r, "mock")
	writeMode(t, filepath.Join(src, "login", "index.html"), "<p>mock</p>", 0o644)
	writeMode(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o755)
	writeMode(t, filepath.Join(src, "shot.png"), "png", 0o600)
	writeMode(t, filepath.Join(src, "repo", ".git", "config"), "[core]", 0o644)
	symlink(t, "login/index.html", filepath.Join(src, "in.lnk"))
	symlink(t, "../../../../etc", filepath.Join(src, "out.lnk"))
	symlink(t, "/etc/passwd", filepath.Join(src, "abs.lnk"))
	writeMode(t, filepath.Join(scratchOf(r, "mock"), "node_modules", "x.js"), "the spec session's own", 0o644)
	writeFile(t, filepath.Join(r.root, layout.Worktree(testPD, "mock", "toolkit"), "in-tree.html"), "old place")

	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit", "trick77/ship"))
	dst := mocksOf(r, "build")
	for name, want := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"login/index.html": {"<p>mock</p>", 0o644}, "run.sh": {"#!/bin/sh\n", 0o755}, "shot.png": {"png", 0o600},
	} {
		p := filepath.Join(dst, name)
		b, err := os.ReadFile(p) //nolint:gosec // test file
		fi, serr := os.Lstat(p)
		if err != nil || serr != nil || string(b) != want.content || fi.Mode().Perm() != want.mode {
			t.Errorf("%s: %q %v, stat %v %v; want %q %v", name, b, err, fi, serr, want.content, want.mode)
		}
	}
	if target, err := os.Readlink(filepath.Join(dst, "in.lnk")); err != nil || target != "login/index.html" {
		t.Errorf("link inside: %q %v", target, err)
	}
	for _, name := range []string{"repo", "out.lnk", "abs.lnk", "../node_modules"} {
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

// CopySpecFiles brings a revision's mocks into a running build's, over the copy of the same name, beside the build's
// own files, and a forked build's into the spec session's it works beside. What the rules leave behind (a link out of
// the tree) is no error: the agent is told of files not copied only when a mock is missing. Nothing to copy is no
// error either, a session flowd does not know is.
func TestSpecFiles_copyOnRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"), sessionSpec("rv1", "rev", "trick77/toolkit"))
	writeMode(t, filepath.Join(mocksOf(r, "mock"), "mock.html"), "first", 0o644)
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"))
	fork := workIn("f1", "fork", "sp1")
	fork.SpecID, fork.ForkOf = "sp1", "sp1"
	ensure(t, r, fork)
	writeMode(t, filepath.Join(mocksOf(r, "rev"), "mock.html"), "revised", 0o644)
	writeMode(t, filepath.Join(mocksOf(r, "rev"), "mock2.html"), "new", 0o644)
	symlink(t, "/etc/passwd", filepath.Join(mocksOf(r, "rev"), "abs.lnk"))
	writeFile(t, filepath.Join(scratchOf(r, "rev"), "check.mjs"), "revision's")
	writeFile(t, filepath.Join(scratchOf(r, "build"), "check.mjs"), "build's")
	writeFile(t, filepath.Join(mocksOf(r, "build"), "own.html"), "build's")
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"mock/mock.html": "revised", "mock/mock2.html": "new", "mock/own.html": "build's", "check.mjs": "build's",
	} {
		if b, err := os.ReadFile(filepath.Join(scratchOf(r, "build"), name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("build's %s: %q %v, want %q", name, b, err, want)
		}
	}
	if err := r.api.CopySpecFiles(ctx, "f1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"mock.html": "revised", "mock2.html": "new"} {
		if b, err := os.ReadFile(filepath.Join(mocksOf(r, "mock"), name)); err != nil || string(b) != want { //nolint:gosec // test file
			t.Errorf("fork's workplace, %s: %q %v, want %q", name, b, err, want)
		}
	}
	if _, err := os.Lstat(scratchOf(r, "fork")); !os.IsNotExist(err) {
		t.Errorf("the fork's own, unused directory got a scratch directory (%v)", err)
	}
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "nope"}); err != nil {
		t.Errorf("unknown spec: %v", err)
	}
	if err := r.api.CopySpecFiles(ctx, "nobody", flowdproto.SpecFilesCopy{Spec: "rv1"}); err == nil {
		t.Error("unknown session copied")
	}
}

// The mocks are taken over once: a later start of the same session copies nothing, also after the agent removed its
// scratch directory, which the start only makes again.
func TestSpecFiles_onlyOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	src := mocksOf(r, "mock")
	writeMode(t, filepath.Join(src, "first.html"), "1", 0o644)
	b1 := fromSpecSession("b1", "build", "sp1", "trick77/toolkit")
	ensure(t, r, b1)
	if err := r.api.StopSession(ctx, "b1", false); err != nil {
		t.Fatal(err)
	}
	dst := mocksOf(r, "build")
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
	if err := r.api.StopSession(ctx, "b1", false); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(scratchOf(r, "build")); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, b1)
	if entries, err := os.ReadDir(scratchOf(r, "build")); err != nil || len(entries) != 0 {
		t.Errorf("after the agent removed it: %v %v, want made again and empty", entries, err)
	}
}

// A spec session flowd does not know, or one archived (its directory gone), copies nothing and fails no start; the
// build has its empty scratch directory all the same.
func TestSpecFiles_sourceGone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"))
	writeMode(t, filepath.Join(mocksOf(r, "mock"), "mock.html"), "m", 0o644)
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

// What makes a copy fail is an error, which a revision's delivery tells the agent: a mock that cannot be written (a
// directory lies where it goes), more files than the cap, a file where the mocks directory goes. The mocks that can
// be copied are. A spec session without mocks is none.
func TestSpecFiles_failures(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("sp1", "mock", "trick77/toolkit"), sessionSpec("rv1", "rev", "trick77/toolkit"),
		sessionSpec("rv2", "many", "trick77/toolkit"))
	ensure(t, r, fromSpecSession("b1", "build", "sp1", "trick77/toolkit"))
	if entries, err := os.ReadDir(scratchOf(r, "build")); err != nil || len(entries) != 0 {
		t.Fatalf("a spec session without mocks: %v %v", entries, err)
	}
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err != nil {
		t.Errorf("a revision without mocks: %v", err)
	}

	writeMode(t, filepath.Join(mocksOf(r, "rev"), "a.html"), "a", 0o644)
	writeMode(t, filepath.Join(mocksOf(r, "rev"), "b.html"), "b", 0o644)
	writeMode(t, filepath.Join(mocksOf(r, "build"), "a.html", "keep.txt"), "in the way", 0o644)
	err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"})
	if err == nil || !strings.Contains(err.Error(), "a.html") {
		t.Errorf("a directory where the mock goes: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(mocksOf(r, "build"), "b.html")); err != nil || string(b) != "b" { //nolint:gosec // test file
		t.Errorf("the mock beside the failing one: %q %v", b, err)
	}

	for i := range specCopyMaxFiles + 1 {
		writeMode(t, filepath.Join(mocksOf(r, "many"), "f", strconv.Itoa(i)), "x", 0o644)
	}
	err = r.api.CopySpecFiles(ctx, "sp1", flowdproto.SpecFilesCopy{Spec: "rv2"})
	if err == nil || !strings.Contains(err.Error(), "beyond the caps") {
		t.Errorf("more files than the cap: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(mocksOf(r, "mock"), "f")); err != nil || len(entries) != specCopyMaxFiles {
		t.Errorf("copied up to the cap: %d %v, want %d", len(entries), err, specCopyMaxFiles)
	}

	if err := os.RemoveAll(mocksOf(r, "build")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, mocksOf(r, "build"), "a file")
	if err := r.api.CopySpecFiles(ctx, "b1", flowdproto.SpecFilesCopy{Spec: "rv1"}); err == nil {
		t.Error("copied into a file taken for the mocks directory")
	}
}

// A source or a target that is not there is an error, never made.
func TestCopyTree_missing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := copyBudget{files: 10, bytes: 1 << 20}
	if _, _, _, err := copyTree(filepath.Join(dir, "none"), dir, &b); err == nil {
		t.Error("no source: no error")
	}
	if _, _, _, err := copyTree(dir, filepath.Join(dir, "none"), &b); err == nil {
		t.Error("no target: no error")
	}
	if _, err := os.Lstat(filepath.Join(dir, "none")); !os.IsNotExist(err) {
		t.Errorf("made (%v)", err)
	}
}

// A link the agent put where the scratch directory goes fails no start and is left as it is.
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
	elsewhere := t.TempDir()
	symlink(t, elsewhere, dir)
	ensure(t, r, s1)
	if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the agent's link: %v %v, want left as it is", fi, err)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Errorf("written through the link: %v %v", entries, err)
	}
}

// Nothing above the name is made: a session directory that is gone stays gone.
func TestMkdirOwnedIn(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	if made, err := mkdirOwnedIn(parent, ".scratch"); err != nil || !made {
		t.Fatalf("first: made %v, err %v", made, err)
	}
	if made, err := mkdirOwnedIn(parent, ".scratch"); err != nil || made {
		t.Errorf("second: made %v, err %v", made, err)
	}
	writeFile(t, filepath.Join(parent, "file"), "x")
	if _, err := mkdirOwnedIn(parent, "file"); err == nil {
		t.Error("a file taken for the directory")
	}
	gone := filepath.Join(parent, "gone")
	if _, err := mkdirOwnedIn(gone, ".scratch"); err == nil {
		t.Error("made in a directory that is not there")
	}
	if _, err := os.Lstat(gone); !os.IsNotExist(err) {
		t.Errorf("the missing parent was made (%v)", err)
	}
}

// The caps: at the file count the walk ends, and a file beyond the bytes left is passed over while a smaller one
// after it still fits; both count as cut, what the rules leave behind as left, neither as an error.
func TestCopyTree_caps(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a"), "0123456789")
	writeFile(t, filepath.Join(src, "b"), strings.Repeat("x", 100))
	writeFile(t, filepath.Join(src, "c"), "0123456789")
	writeFile(t, filepath.Join(src, "d"), "0123456789")
	symlink(t, "/etc/passwd", filepath.Join(src, "e.lnk"))
	for name, tc := range map[string]struct {
		budget    copyBudget
		copied    []string
		left, cut int
	}{
		"files": {copyBudget{files: 2, bytes: 1 << 20}, []string{"a", "b"}, 0, 1},
		"bytes": {copyBudget{files: 10, bytes: 25}, []string{"a", "c"}, 1, 2},
		"none":  {copyBudget{files: 10, bytes: 1 << 20}, []string{"a", "b", "c", "d"}, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst := t.TempDir()
			b := tc.budget
			copied, left, cut, err := copyTree(src, dst, &b)
			if err != nil || !slices.Equal(copied, tc.copied) || left != tc.left || cut != tc.cut {
				t.Errorf("copied %v, left %d, cut %d, err %v; want %v, %d, %d", copied, left, cut, err, tc.copied,
					tc.left, tc.cut)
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
