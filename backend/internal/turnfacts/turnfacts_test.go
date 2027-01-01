package turnfacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// repo makes a repository in a directory of its own. The machine's global git config plays no part, and every commit
// the tests make carries its own identity, so nothing is written to a user's config.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main", ".")
	return dir
}

// gitCmd builds a git command in dir that carries the test identity, so no call depends on one git could derive from
// the host.
func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-c", "user.name=flow test", "-c", "user.email=flow@test.invalid"}, args...)...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	return cmd
}

// git runs git in dir and fails the test on a non-zero exit.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCmd(dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func write(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, dir, msg string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", msg)
}

func head(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
}

// baseAt records the base the way a session does: a ref on the commit the worktree was cut from, and that commit.
func baseAt(t *testing.T, dir string) Base {
	t.Helper()
	git(t, dir, "branch", "-f", "base")
	return Base{Ref: "refs/heads/base", SHA: head(t, dir)}
}

// testTimeout bounds a test's Take or Facts: only a hang guard, never the turn's own Timeout, which a loaded
// machine may exceed.
const testTimeout = waittest.HangGuard

func take(t *testing.T, dir string) Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	s, err := Take(ctx, dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return s
}

func facts(t *testing.T, dir string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	files, commits, _, err := Facts(ctx, dir, "owner/repo", start, base)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return files, commits
}

// leftBehind reports the temporary indexes a call left in the worktree's side store.
func leftBehind(t *testing.T, dir string) []string {
	t.Helper()
	gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--absolute-git-dir"))
	matches, err := filepath.Glob(filepath.Join(gitDir, "flow-turn", "index-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// inSideStore says whether the blob of content sits as a loose object in the worktree's side store.
func inSideStore(t *testing.T, dir, content string) bool {
	t.Helper()
	gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--absolute-git-dir"))
	p := filepath.Join(dir, "hash.tmp")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(p) }()
	id := strings.TrimSpace(git(t, dir, "hash-object", "--no-filters", p))
	_, err := os.Stat(filepath.Join(gitDir, "flow-turn", "objects", id[:2], id[2:]))
	return err == nil
}

// A start snapshot drops the objects earlier turns left in the side store; the turn it starts still reads its own.
func TestTake_prunesSideStore(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.out", []byte("first build\n"))
	s := take(t, dir)
	write(t, dir, "build.out", []byte("second build\n"))
	if files, _ := facts(t, dir, s, baseAt(t, dir)); files == nil {
		t.Fatal("no files.changed for the first turn")
	}
	if !inSideStore(t, dir, "first build\n") || !inSideStore(t, dir, "second build\n") {
		t.Fatal("the first turn's blobs are not in the side store")
	}

	write(t, dir, "build.out", []byte("third build\n"))
	s = take(t, dir)
	if inSideStore(t, dir, "first build\n") || inSideStore(t, dir, "second build\n") {
		t.Error("the first turn's blobs survived the next start snapshot")
	}
	if !inSideStore(t, dir, "third build\n") {
		t.Error("the new start snapshot's blob is missing")
	}
	write(t, dir, "build.out", []byte("fourth build\n"))
	files, _ := facts(t, dir, s, baseAt(t, dir))
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "build.out" {
		t.Fatalf("files %+v", files)
	}
}

// The list names every kind of change with its line counts, in git's order, and the totals are the sums over it.
func TestFacts_files(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("1\n2\n3\n4\n"))
	write(t, dir, "gone.txt", []byte("bye\n"))
	write(t, dir, "old.txt", []byte("renamed content\nline two\n"))
	commit(t, dir, "three files")
	s := take(t, dir)

	write(t, dir, "a.txt", []byte("1\n2\nTHREE\n4\n5\n"))
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "old.txt"), filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "fresh.txt", []byte("hello\nworld\n"))

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil {
		t.Fatal("no files event")
	}
	want := map[string]event.FileChange{
		"a.txt":     {Path: "a.txt", Change: event.FileChangeKindModified, Added: 2, Removed: 1},
		"fresh.txt": {Path: "fresh.txt", Change: event.FileChangeKindAdded, Added: 2},
		"gone.txt":  {Path: "gone.txt", Change: event.FileChangeKindDeleted, Removed: 1},
		"new.txt":   {Path: "new.txt", OldPath: "old.txt", Change: event.FileChangeKindRenamed},
	}
	if len(files.Files) != len(want) {
		t.Fatalf("%+v", files.Files)
	}
	for _, f := range files.Files {
		if w, ok := want[f.Path]; !ok || f != w {
			t.Errorf("%s: got %+v, want %+v", f.Path, f, w)
		}
	}
	if files.Added != 4 || files.Removed != 2 {
		t.Errorf("totals +%d -%d, want +4 -2", files.Added, files.Removed)
	}
	if files.TotalFiles != 0 || files.Repo != "owner/repo" {
		t.Errorf("total %d repo %q", files.TotalFiles, files.Repo)
	}
}

// A build artifact past MaxFile stays out of the snapshot, at both ends.
func TestFacts_largeUntracked(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.bin", make([]byte, MaxFile+1))
	s := take(t, dir)
	if len(s.Skipped) != 1 || s.Skipped[0] != "build.bin" {
		t.Fatalf("skipped %v", s.Skipped)
	}
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("an oversized untracked file is not the turn's change: %+v", files)
	}
}

// A rule written during the turn moves no file: the two untracked files the start held are still on disk, so the end
// tree holds them too, and the list names the .gitignore alone instead of calling them deleted.
func TestFacts_ignoreRuleAdded(t *testing.T) {
	dir := repo(t)
	write(t, dir, ".gitignore", []byte("*.log\n"))
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "dist/a.txt", []byte("a\n"))
	write(t, dir, "dist/b.txt", []byte("b\n"))
	s := take(t, dir)
	write(t, dir, ".gitignore", []byte("*.log\ndist/\n"))
	write(t, dir, "build.log", []byte("noise\n"))

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != ".gitignore" {
		t.Fatalf("%+v", files)
	}
	if files.Added != 1 || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +1 -0", files.Added, files.Removed)
	}
}

// The copy carries the real index's modification time: that is the time git weighs an entry's stat data against, and
// the moment the copy was written would not be it (an edit of the same size in the same second would go unseen).
func TestCopyIndex_keepsMtime(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	index := filepath.Join(dir, ".git", "index")
	real := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(index, real, real); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "index")
	if err := copyIndex(tmp, index); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(real) {
		t.Errorf("the copy is stamped %v, want the index's %v", fi.ModTime(), real)
	}
}

// The agent's staging survives a snapshot: the real index is only read, and no temporary one stays behind.
func TestTake_leavesIndex(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "staged.txt", []byte("staged\n"))
	git(t, dir, "add", "staged.txt")
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	index := filepath.Join(dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	s := take(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\n"))
	if files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head}); files == nil {
		t.Error("the turn's change is missing")
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the real index changed")
	}
	if left := leftBehind(t, dir); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

// A turn can change more files than one event carries: the list is cut, the totals are the turn's own.
func TestFacts_manyFiles(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	const n = MaxFiles + 100
	for i := range n {
		write(t, dir, filepath.Join("many", fmt.Sprintf("f%04d.txt", i)), []byte("x\n"))
	}
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil {
		t.Fatal("no files event")
	}
	if len(files.Files) != MaxFiles || files.TotalFiles != n {
		t.Fatalf("%d files, total %d, want %d and %d", len(files.Files), files.TotalFiles, MaxFiles, n)
	}
	if files.Added != n || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +%d", files.Added, files.Removed, n)
	}
}

// A turn over more files than git's list holds in one read still gives every listed file its own counts: the second
// call over just their paths fills them in.
func TestFacts_cutCounts(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	const n = 20
	for i := range n {
		write(t, dir, filepath.Join("many", fmt.Sprintf("f%02d.txt", i)), []byte("x\ny\n"))
	}
	old := diffLimit
	diffLimit = 800 // low enough that the 20 files do not fit in one read
	t.Cleanup(func() { diffLimit = old })

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil {
		t.Fatal("no files event")
	}
	if files.TotalFiles != n || files.Added != 2*n || len(files.Files) == 0 || len(files.Files) >= n {
		t.Fatalf("total %d, +%d, %d listed", files.TotalFiles, files.Added, len(files.Files))
	}
	for _, f := range files.Files {
		if f.Added != 2 || f.Removed != 0 {
			t.Errorf("%s +%d -%d, want +2 -0", f.Path, f.Added, f.Removed)
		}
	}
}

// An add that exits 1 for a reason of its own is no snapshot: an object store it cannot write stages nothing, and the
// tree write-tree would hand back is the one before the turn.
func TestTake_fatalAdd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root process writes into a read-only directory")
	}
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	st, err := openStore(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	objects := filepath.Join(st.dir, "objects")
	if err := os.Chmod(objects, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(objects, 0o700) })
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	// takeFrom, not Take: Take empties the side store first and so would make the directory writable again.
	if _, err := takeFrom(ctx, dir, st, Snapshot{}); err == nil {
		t.Fatal("an add that could not write its objects gave a tree")
	}
}

func TestFacts_commits(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	commit(t, dir, "two")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "three")

	files, commits := facts(t, dir, s, base)
	if files == nil {
		t.Error("no files event")
	}
	if commits == nil {
		t.Fatal("no commits event")
	}
	if commits.Count != 2 || commits.Ahead != 2 || commits.Head != head(t, dir) || commits.Repo != "owner/repo" {
		t.Errorf("%+v", commits)
	}
}

// The base branch moved on and the work branch was rebased onto it: the commits the base branch brought are not the
// turn's, so the base is the ref as it stands now, not the commit stored when the worktree was made.
func TestFacts_rebased(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "three")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "rebase", "-q", "base")

	files, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 {
		t.Fatalf("%+v", commits)
	}
	// c.txt came with the base, not with the turn.
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" || files.Added != 1 || files.Removed != 0 {
		t.Fatalf("%+v", files)
	}
}

// The base branch gains a commit after the start snapshot (it edits a.txt, adds c.txt, deletes d.txt) and the work
// branch edits b.txt in the turn. Whether the turn merged the base, merged it keeping its own content (-s ours) or
// never took it in, only b.txt is the turn's.
func TestFacts_movedBase(t *testing.T) {
	for _, merge := range [][]string{nil, {"merge", "-q", "--no-edit", "base"},
		{"merge", "-q", "-s", "ours", "--no-edit", "base"}} {
		t.Run(fmt.Sprint(merge), func(t *testing.T) {
			dir := repo(t)
			write(t, dir, "a.txt", []byte("one\n"))
			write(t, dir, "d.txt", []byte("d\n"))
			commit(t, dir, "one")
			base := baseAt(t, dir)
			s := take(t, dir)
			write(t, dir, "b.txt", []byte("b\n"))
			commit(t, dir, "two")

			git(t, dir, "checkout", "-q", "base")
			write(t, dir, "a.txt", []byte("one\nmore\n"))
			write(t, dir, "c.txt", []byte("c\n"))
			git(t, dir, "rm", "-q", "d.txt")
			commit(t, dir, "three")
			git(t, dir, "checkout", "-q", "main")
			if merge != nil {
				git(t, dir, merge...)
			}

			files, _ := facts(t, dir, s, base)
			if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" {
				t.Fatalf("%+v", files)
			}
		})
	}
}

// The session that showed 101 files: the base moved, also in the file the turn edits, and the turn committed one
// line and rebased. Only that line is the turn's.
func TestFacts_turnAndBaseEditOneFile(t *testing.T) {
	dir := repo(t)
	var body []byte
	for i := range 40 {
		body = fmt.Appendf(body, "line %d\n", i)
	}
	write(t, dir, "a.css", body)
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "a.css", bytes.Replace(body, []byte("line 30\n"), []byte("mine\n"), 1))
	commit(t, dir, "mine")

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "a.css", bytes.Replace(body, []byte("line 3\n"), []byte("theirs\nmore\n"), 1))
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "theirs")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "rebase", "-q", "base")

	files, _ := facts(t, dir, s, base)
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "a.css" || files.Added != 1 || files.Removed != 1 {
		t.Fatalf("%+v", files)
	}
}

// A merge driver the repository names in .gitattributes is not run for the facts: the merge is the package's own.
func TestFacts_noMergeDriver(t *testing.T) {
	dir := repo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	git(t, dir, "config", "merge.probe.driver", "touch "+marker+"; cp %B %A")
	write(t, dir, ".gitattributes", []byte("*.txt merge=probe\n"))
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\nmine\n"))
	commit(t, dir, "mine")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "a.txt", []byte("theirs\none\ntwo\nthree\n"))
	commit(t, dir, "theirs")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "-c", "merge.probe.driver=true", "rebase", "-q", "base")

	facts(t, dir, s, base)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the repository's merge driver ran")
	}
}

// An end snapshot that uses up the whole deadline costs the turn its files, not its commits: no later turn would
// count them. The context ends once the snapshot's `git add` has begun, so the machine's speed plays no part.
func TestFacts_slowSnapshotKeepsCommits(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	start := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	end := head(t, dir)

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	began := filepath.Join(bin, "add-began")
	script := "#!/bin/sh\nfor a in \"$@\"; do\n\tif [ \"$a\" = add ]; then : >'" + began + "'; exec sleep 600; fi\ndone\n" +
		"exec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		files   *event.FilesChanged
		commits *event.CommitsAdded
		err     error
	}
	done := make(chan result, 1)
	go func() {
		files, commits, _, err := Facts(ctx, dir, "owner/repo", start, base)
		done <- result{files, commits, err}
	}()
	waittest.For(t, "the end snapshot's add", func() bool { _, err := os.Stat(began); return err == nil })
	cancel()
	got := waittest.Recv(t, "the facts", done)
	if got.files != nil || got.err == nil {
		t.Errorf("files %+v, err %v; want the snapshot to have failed", got.files, got.err)
	}
	if got.commits == nil || got.commits.Count != 1 || got.commits.Head != end {
		t.Errorf("commits %+v, want the turn's one at %s", got.commits, end)
	}
}

// A branch renamed during the turn (flowd's helper title) is the same branch: its commits are still the turn's.
func TestFacts_branchRenamed(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	git(t, dir, "branch", "-m", "main", "flow/renamed")

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 || commits.Head != head(t, dir) {
		t.Fatalf("%+v", commits)
	}
}

// Facts hands back its end snapshot, and a later Facts from it sees only what changed after it: a turn that starts
// where the last one ended.
func TestFacts_endSnapshot(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\n"))

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	files, _, end, err := Facts(ctx, dir, "owner/repo", s, base)
	if err != nil {
		t.Fatal(err)
	}
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "a.txt" {
		t.Fatalf("first files %+v", files)
	}
	if end == nil || end.Tree == "" || end.Head != s.Head {
		t.Fatalf("end snapshot %+v", end)
	}

	write(t, dir, "b.txt", []byte("b\n"))
	files, _, _, err = Facts(ctx, dir, "owner/repo", *end, base)
	if err != nil {
		t.Fatal(err)
	}
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" {
		t.Fatalf("second files %+v, want only b.txt", files)
	}
}

// A base ref that does not resolve here (a fetch that never reached this worktree) falls back to the stored commit.
func TestFacts_baseSHA(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	stored := head(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	s := take(t, dir)
	base := Base{Ref: "refs/remotes/origin/main", SHA: stored}
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "three")

	_, commits := facts(t, dir, s, base)
	// One commit is the turn's, two are ahead of the stored base: the stored commit is the base, not the start.
	if commits == nil || commits.Count != 1 || commits.Ahead != 2 {
		t.Fatalf("%+v", commits)
	}
}

// In a repository without a commit the snapshot still works: the turn's first commit gives files, and no commit that
// was added on top of another.
func TestFacts_noCommits(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	s := take(t, dir)
	if s.Head != "" || s.Tree == "" {
		t.Fatalf("snapshot %+v", s)
	}
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "first")

	files, commits := facts(t, dir, s, Base{})
	if commits != nil {
		t.Errorf("%+v", commits)
	}
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" {
		t.Fatalf("%+v", files)
	}
}

// A deadline that ended a call keeps its cause: the host tells a timeout apart from a git that failed on its own.
func TestTake_deadline(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := Take(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Take: %v", err)
	}
	if _, _, _, err := Facts(ctx, dir, "owner/repo", Snapshot{}, Base{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Facts: %v", err)
	}
	if left := leftBehind(t, dir); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

// A worktree made by `git worktree add` has a .git file and its index under the main repository: snapshots work there
// like anywhere else, and no temporary index stays behind.
func TestFacts_worktree(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, dir, "worktree", "add", "-q", "-b", "turn", wt)
	s := take(t, wt)
	if s.Head == "" || s.Branch != "turn" {
		t.Fatalf("snapshot %+v", s)
	}
	write(t, wt, "a.txt", []byte("one\ntwo\n"))
	files, _ := facts(t, wt, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Added != 1 {
		t.Fatalf("%+v", files)
	}
	if left := leftBehind(t, wt); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}
