package turnfacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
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

// gitFails runs git in dir and fails the test when it exits 0: a merge that must conflict, a command whose failure is
// the setup.
func gitFails(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCmd(dir, args...).CombinedOutput()
	if err == nil {
		t.Fatalf("git %s succeeded: %s", strings.Join(args, " "), out)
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

// takeWithin and factsWithin are take and facts with a deadline of their own: a test that makes thousands of files
// takes longer than a turn is allowed to, on a slow machine.
func takeWithin(t *testing.T, dir string, d time.Duration) Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	s, err := Take(ctx, dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return s
}

func take(t *testing.T, dir string) Snapshot {
	t.Helper()
	return takeWithin(t, dir, testTimeout)
}

func factsWithin(t *testing.T, dir string, start Snapshot, base Base, d time.Duration) (*event.FilesChanged, *event.CommitsAdded) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	files, commits, _, err := Facts(ctx, dir, "owner/repo", start, base)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return files, commits
}

func facts(t *testing.T, dir string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded) {
	t.Helper()
	return factsWithin(t, dir, start, base, testTimeout)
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

// blob reads one path out of a snapshot tree, from the side store the tree lives in.
func blob(t *testing.T, dir, tree, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	st, err := openStore(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runGit(ctx, gitCall{dir: dir, env: st.env, limit: 1 << 10,
		args: []string{"cat-file", "-p", tree + ":" + path}})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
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

// A start snapshot moves the old objects aside and deletes them after it answered, with what an earlier delete left.
func TestTake_removesStaleObjects(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.out", []byte("first build\n"))
	take(t, dir)
	side := filepath.Join(dir, ".git", "flow-turn")
	left := filepath.Join(side, staleObjects+"left")
	if err := os.MkdirAll(filepath.Join(left, "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(left, "ab", "cd"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	write(t, dir, "build.out", []byte("second build\n"))
	s := take(t, dir)
	write(t, dir, "build.out", []byte("third build\n"))
	if files, _ := facts(t, dir, s, baseAt(t, dir)); files == nil || len(files.Files) != 1 {
		t.Fatalf("files %+v", files)
	}
	waittest.For(t, "no stale objects directories left", func() bool {
		entries, err := os.ReadDir(side)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), staleObjects) {
				return false
			}
		}
		return true
	})
	if inSideStore(t, dir, "first build\n") {
		t.Error("the first turn's blob survived the next start snapshot")
	}
}

func TestFacts_noChange(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	if s.Head == "" || s.Tree == "" || s.Branch != "main" {
		t.Fatalf("snapshot %+v", s)
	}
	files, commits := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil || commits != nil {
		t.Fatalf("files %+v commits %+v", files, commits)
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
	var got []string
	for _, f := range files.Files {
		got = append(got, f.Path)
		if w, ok := want[f.Path]; !ok || f != w {
			t.Errorf("%s: got %+v, want %+v", f.Path, f, w)
		}
	}
	if strings.Join(got, ",") != "a.txt,fresh.txt,gone.txt,new.txt" {
		t.Errorf("order %v", got)
	}
	if files.Added != 4 || files.Removed != 2 {
		t.Errorf("totals +%d -%d, want +4 -2", files.Added, files.Removed)
	}
	if files.TotalFiles != 0 || files.Repo != "owner/repo" {
		t.Errorf("total %d repo %q", files.TotalFiles, files.Repo)
	}
}

func TestFacts_ignored(t *testing.T) {
	dir := repo(t)
	write(t, dir, ".gitignore", []byte("*.log\n"))
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	write(t, dir, "build.log", []byte("noise\n"))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("an ignored file is not the turn's change: %+v", files)
	}
}

// noise is content git cannot compress away: a loose object is zlib-compressed, and a run of one byte would shrink to
// almost nothing in the object store.
func noise(n int) []byte {
	b := make([]byte, n)
	x := uint32(1)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

func objectsSize(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(filepath.Join(dir, ".git", "objects"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		n += fi.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A build artifact past MaxFile stays out of the snapshot, at both ends, and costs the object store nothing.
func TestFacts_largeUntracked(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.bin", noise(MaxFile+1))
	before := objectsSize(t, dir)
	s := take(t, dir)
	if len(s.Skipped) != 1 || s.Skipped[0] != "build.bin" {
		t.Fatalf("skipped %v", s.Skipped)
	}
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("an oversized untracked file is not the turn's change: %+v", files)
	}
	if grew := objectsSize(t, dir) - before; grew > MaxFile/16 {
		t.Errorf("the object store grew by %d bytes for a %d byte untracked file", grew, MaxFile+1)
	}
}

// An untracked file that crosses the cap between the two snapshots is not the turn's change: the end leaves it out, so
// the end tree lacks it, and the entry that would call it deleted is dropped with the totals counting without it.
func TestFacts_untrackedGrowsPastCap(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.bin", noise(MaxFile/10*9))
	s := take(t, dir)
	if len(s.Skipped) != 0 {
		t.Fatalf("skipped %v", s.Skipped)
	}
	write(t, dir, "build.bin", noise(MaxFile/10*11))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("a file left out at the end is not the turn's change: %+v", files)
	}
}

// The other way round: a file too large at the start stays out of the end tree even when it is small again, so the turn
// reports neither a change nor a deletion.
func TestFacts_untrackedShrinksBelowCap(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "build.bin", noise(MaxFile/10*11))
	s := take(t, dir)
	if len(s.Skipped) != 1 {
		t.Fatalf("skipped %v", s.Skipped)
	}
	write(t, dir, "build.bin", noise(MaxFile/10*9))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("a file left out at the start is not the turn's change: %+v", files)
	}
}

// A modified tracked file past the cap is left at its index version instead of being hashed on every turn: no change is
// reported for it, and the object store does not grow by its size.
func TestFacts_largeTracked(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	write(t, dir, "db.bin", noise(1024))
	commit(t, dir, "one")
	s := take(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	write(t, dir, "db.bin", noise(MaxFile+4096))
	before := objectsSize(t, dir)
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "a.txt" {
		t.Fatalf("%+v", files)
	}
	if grew := objectsSize(t, dir) - before; grew > MaxFile/16 {
		t.Errorf("the object store grew by %d bytes for a %d byte tracked file", grew, MaxFile+4096)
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

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != ".gitignore" {
		t.Fatalf("%+v", files)
	}
	if files.Added != 1 || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +1 -0", files.Added, files.Removed)
	}
}

// A rule written during the turn over more files than any list of the package ever held: the start tree's files come
// back from the trees themselves, so none of them reads as deleted and only the .gitignore is the turn's change.
func TestFacts_ignoreRuleOverManyFiles(t *testing.T) {
	dir := repo(t)
	write(t, dir, ".gitignore", []byte("*.log\n"))
	commit(t, dir, "one")
	const n = 6000
	for i := range n {
		write(t, dir, filepath.Join("dist", fmt.Sprintf("f%04d.txt", i)), []byte("x\n"))
	}
	s := takeWithin(t, dir, 2*time.Minute)
	write(t, dir, ".gitignore", []byte("*.log\ndist/\n"))

	files, _ := factsWithin(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head}, 2*time.Minute)
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != ".gitignore" {
		t.Fatalf("%+v", files)
	}
	if files.TotalFiles != 0 || files.Removed != 0 {
		t.Errorf("total %d -%d, want 1 and 0", files.TotalFiles, files.Removed)
	}
}

// A tracked file removed from the index while it stays on disk is not the turn's change, whether or not a rule covers
// it: the file the start tree held is still there.
func TestFacts_removeFromIndex(t *testing.T) {
	dir := repo(t)
	write(t, dir, ".gitignore", []byte("*.bin\n"))
	write(t, dir, "a.txt", []byte("one\n"))
	write(t, dir, "data.bin", []byte("x\n"))
	commit(t, dir, "one")
	git(t, dir, "add", "-f", "data.bin")
	git(t, dir, "commit", "-qm", "the ignored file is tracked")
	s := take(t, dir)
	git(t, dir, "rm", "-q", "--cached", "a.txt")
	git(t, dir, "rm", "-q", "--cached", "data.bin")

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files != nil {
		t.Fatalf("a file that is still on disk is not deleted: %+v", files)
	}
}

// What was already changed when the turn began is not the turn's change, and a file changed before and again during
// the turn reports only the later lines.
func TestFacts_beforeTake(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	s := take(t, dir)
	if files, commits := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head}); files != nil || commits != nil {
		t.Fatalf("files %+v commits %+v", files, commits)
	}
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\n"))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 {
		t.Fatalf("%+v", files)
	}
	if f := files.Files[0]; f.Added != 1 || f.Removed != 0 || f.Change != event.FileChangeKindModified {
		t.Errorf("%+v", f)
	}
}

// An edit of the same size within the same second as the index write is still a change: the index copy keeps the real
// index's time, so git checks the entry again instead of trusting its stat data.
func TestFacts_editInSameSecond(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("aaaa\n"))
	commit(t, dir, "one")
	write(t, dir, "staged.txt", []byte("s\n"))
	git(t, dir, "add", "staged.txt") // the index is written now
	index := filepath.Join(dir, ".git", "index")
	fi, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", []byte("bbbb\n"))
	// The same second, and no difference in size left: the state a copy stamped with its own time would not look at.
	if err := os.Chtimes(filepath.Join(dir, "a.txt"), fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}

	s := take(t, dir)
	if got := blob(t, dir, s.Tree, "a.txt"); got != "bbbb\n" {
		t.Fatalf("the start tree holds %q, want the edit", got)
	}
	write(t, dir, "a.txt", []byte("cccc\n"))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Added != 1 || files.Files[0].Removed != 1 {
		t.Fatalf("%+v", files)
	}
}

// The copy carries the real index's modification time: that is the time git weighs an entry's stat data against, and
// the moment the copy was written would not be it.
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
	want, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(tmp); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the copy is not the index: %v", err)
	}
}

// The agent's staging survives a snapshot: the real index is only read, and no temporary one stays behind. Nothing of
// a snapshot is written into the repository: the objects go to the side store beside its admin directory.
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
	if files.Files[0].Path != "many/f0000.txt" || files.Files[len(files.Files)-1].Path != "many/f0499.txt" {
		t.Errorf("list %s … %s", files.Files[0].Path, files.Files[len(files.Files)-1].Path)
	}
	if files.Added != n || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +%d", files.Added, files.Removed, n)
	}
}

// A tracked directory the turn replaces with a symlink is one change git records whole: the link is added and the
// files below it are gone, with no path list to get either wrong.
func TestFacts_dirReplacedBySymlink(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	write(t, dir, "dir/file.txt", []byte("x\n"))
	commit(t, dir, "a directory")
	s := take(t, dir)

	outside := t.TempDir()
	write(t, outside, "elsewhere.txt", []byte("y\n"))
	if err := os.RemoveAll(filepath.Join(dir, "dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "dir")); err != nil {
		t.Fatal(err)
	}

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil {
		t.Fatal("no files event")
	}
	want := map[string]event.FileChangeKind{
		"dir":          event.FileChangeKindAdded,
		"dir/file.txt": event.FileChangeKindDeleted,
	}
	if len(files.Files) != len(want) {
		t.Fatalf("%+v", files.Files)
	}
	for _, f := range files.Files {
		if w, ok := want[f.Path]; !ok || f.Change != w {
			t.Errorf("%s: %+v, want %v", f.Path, f, w)
		}
	}
}

// A merge conflict the turn leaves unresolved is no special case: git resolves the entries with the add, so the end
// tree is a tree, and the conflicted file is the turn's change.
func TestFacts_unresolvedConflict(t *testing.T) {
	dir := repo(t)
	write(t, dir, "shared.txt", []byte("base\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	git(t, dir, "checkout", "-q", "-b", "other")
	write(t, dir, "shared.txt", []byte("other\n"))
	commit(t, dir, "other")
	git(t, dir, "checkout", "-q", "main")
	write(t, dir, "shared.txt", []byte("main\n"))
	commit(t, dir, "main")
	gitFails(t, dir, "merge", "other")
	if out := git(t, dir, "ls-files", "-u"); out == "" {
		t.Fatal("the merge left no conflict")
	}

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "shared.txt" {
		t.Fatalf("%+v", files)
	}
}

// The same conflict at the turn's start: the snapshot resolves the entries it reads, so the agent gets its turn.
func TestTake_conflictedIndex(t *testing.T) {
	dir := repo(t)
	write(t, dir, "shared.txt", []byte("base\n"))
	commit(t, dir, "one")
	git(t, dir, "checkout", "-q", "-b", "other")
	write(t, dir, "shared.txt", []byte("other\n"))
	commit(t, dir, "other")
	git(t, dir, "checkout", "-q", "main")
	write(t, dir, "shared.txt", []byte("main\n"))
	commit(t, dir, "main")
	gitFails(t, dir, "merge", "other")
	if out := git(t, dir, "ls-files", "-u"); out == "" {
		t.Fatal("the merge left no conflict")
	}

	s := take(t, dir)
	if s.Tree == "" || s.Branch != "main" {
		t.Fatalf("snapshot %+v", s)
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

// One commit on the branch the turn began on is one commit added.
func TestFacts_oneCommit(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 {
		t.Fatalf("%+v", commits)
	}
}

// An amended commit is one commit added, not two.
func TestFacts_amended(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	git(t, dir, "commit", "-q", "--amend", "-m", "two, again")

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 {
		t.Fatalf("%+v", commits)
	}
}

// A branch reset backwards added no commit; the files it reverted are the turn's change.
func TestFacts_resetBack(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	base := baseAt(t, dir)
	s := take(t, dir)
	git(t, dir, "reset", "-q", "--hard", "HEAD~1")

	files, commits := facts(t, dir, s, base)
	if commits != nil {
		t.Errorf("a reset added no commit: %+v", commits)
	}
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" ||
		files.Files[0].Change != event.FileChangeKindDeleted {
		t.Fatalf("%+v", files)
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

// movedBase makes a repository whose base branch gains a commit after the start snapshot: it edits a.txt, adds c.txt
// and deletes d.txt. The work branch edits b.txt in the turn.
func movedBase(t *testing.T) (string, Snapshot, Base) {
	t.Helper()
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
	return dir, s, base
}

func paths(files *event.FilesChanged) []string {
	if files == nil {
		return nil
	}
	var out []string
	for _, f := range files.Files {
		out = append(out, f.Path)
	}
	return out
}

// A merge of the moved base brings its edits, additions and deletions: none of them is the turn's.
func TestFacts_mergedBase(t *testing.T) {
	dir, s, base := movedBase(t)
	git(t, dir, "merge", "-q", "--no-edit", "base")

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "b.txt" {
		t.Fatalf("%v", got)
	}
}

// The base moved but the turn never took it in: its changes are not in the work tree, and nothing is moved.
func TestFacts_baseMovedNotTaken(t *testing.T) {
	dir, s, base := movedBase(t)

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "b.txt" {
		t.Fatalf("%v", got)
	}
}

// A file the branch had changed before the turn and the base changed too: a turn that only rebased took in the
// base's lines, its own were there already, so it changed nothing.
func TestFacts_rebasedBothChanged(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\nthree\nmine\n"))
	commit(t, dir, "mine")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "a.txt", []byte("theirs\none\ntwo\nthree\n"))
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "theirs")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "rebase", "-q", "base")

	if files, _ := facts(t, dir, s, base); files != nil {
		t.Fatalf("%+v", files)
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
	if got := paths(files); len(got) != 1 || got[0] != "a.css" || files.Added != 1 || files.Removed != 1 {
		t.Fatalf("%v %+v", got, files)
	}
}

// A conflict the turn resolved is its own change on that path: the path compares against the start. The branch's
// change is in the start, so the merged start conflicts on it too.
func TestFacts_mergeConflictResolved(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	write(t, dir, "a.txt", []byte("mine\n"))
	commit(t, dir, "mine")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "a.txt", []byte("theirs\n"))
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "theirs")
	git(t, dir, "checkout", "-q", "main")
	gitFails(t, dir, "merge", "-q", "base")
	write(t, dir, "a.txt", []byte("both\n"))
	commit(t, dir, "resolved")

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "a.txt" || files.Added != 1 || files.Removed != 1 {
		t.Fatalf("%v %+v", got, files)
	}
}

// The base renamed the directory the branch had added a file to, and the turn moved the file along: that reads as a
// rename with no lines, not as a whole new file.
func TestFacts_baseRenamedDirectory(t *testing.T) {
	dir := repo(t)
	write(t, dir, "src/a.txt", []byte("a\n"))
	write(t, dir, "src/b.txt", []byte("b\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	var body []byte
	for i := range 50 {
		body = fmt.Appendf(body, "line %d\n", i)
	}
	write(t, dir, "src/new.txt", body)
	commit(t, dir, "new")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	git(t, dir, "mv", "src", "lib")
	commit(t, dir, "rename src")
	git(t, dir, "checkout", "-q", "main")
	// git stops on the file's location and puts it under lib/; the turn takes that.
	gitFails(t, dir, "merge", "-q", "--no-edit", "base")
	commit(t, dir, "merged")

	files, _ := facts(t, dir, s, base)
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "lib/new.txt" ||
		files.Files[0].Change != event.FileChangeKindRenamed || files.Added != 0 || files.Removed != 0 {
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

// A turn that pushed its own commit to the base moved the base itself: the commit is still the turn's change.
func TestFacts_pushedToBase(t *testing.T) {
	remote := t.TempDir()
	git(t, remote, "init", "-q", "--bare", "-b", "main", ".")
	dir := repo(t)
	git(t, dir, "remote", "add", "origin", remote)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	git(t, dir, "push", "-q", "origin", "main")
	base := Base{Ref: "refs/remotes/origin/main", SHA: head(t, dir)}
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	git(t, dir, "push", "-q", "origin", "main")

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "b.txt" {
		t.Fatalf("%v", got)
	}
}

// The base renamed a file the branch had changed: the rebase carried the branch's edit along with the rename, which
// is the base's doing, so the turn changed nothing (and never reads as the whole old file deleted).
func TestFacts_baseRenamedChangedFile(t *testing.T) {
	dir := repo(t)
	var body []byte
	for i := range 50 {
		body = fmt.Appendf(body, "line %d\n", i)
	}
	write(t, dir, "old.txt", body)
	commit(t, dir, "one")
	base := baseAt(t, dir)
	write(t, dir, "old.txt", append(append([]byte{}, body...), "mine\n"...))
	commit(t, dir, "mine")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	git(t, dir, "mv", "old.txt", "new.txt")
	commit(t, dir, "rename")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "rebase", "-q", "base")

	if files, _ := facts(t, dir, s, base); files != nil {
		t.Fatalf("%+v", files)
	}
}

// A merge of the base left uncommitted holds its changes while HEAD has not moved: they are still not the turn's.
func TestFacts_mergeNotCommitted(t *testing.T) {
	dir, s, base := movedBase(t)
	git(t, dir, "merge", "-q", "--no-commit", "--no-ff", "base")

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "b.txt" {
		t.Fatalf("%v", got)
	}
}

// A merge that records the base but keeps the branch's content took none of the base's changes: the turn reverted
// nothing.
func TestFacts_mergeOurs(t *testing.T) {
	dir, s, base := movedBase(t)
	git(t, dir, "merge", "-q", "-s", "ours", "--no-edit", "base")

	files, _ := facts(t, dir, s, base)
	if got := paths(files); len(got) != 1 || got[0] != "b.txt" {
		t.Fatalf("%v", got)
	}
}

// The branch's work landed on the base upstream (a rebase merge rewrites its commits) and the turn reset onto it:
// the work tree ends where it began, plus whatever else the base brought, so the turn changed nothing.
func TestFacts_resetOntoMergedBase(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	s := take(t, dir)

	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "other")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two, rewritten")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "reset", "-q", "--hard", "base")

	if files, _ := facts(t, dir, s, base); files != nil {
		t.Fatalf("%+v", files)
	}
}

// A branch renamed during the turn (flowd's helper title) is the same branch: its commits are still the turn's. A
// rename with no commit is no commit either.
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
	s = take(t, dir)
	git(t, dir, "branch", "-m", "flow/renamed", "flow/again")
	if _, commits := facts(t, dir, s, base); commits != nil {
		t.Errorf("a pure rename added a commit: %+v", commits)
	}
}

// A checkout of another branch and a delete of the one the turn began on is no rename: the start's name is gone, but
// the other branch was never renamed from it.
func TestFacts_branchSwitchAndDelete(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	git(t, dir, "branch", "other")
	s := take(t, dir)
	git(t, dir, "checkout", "-q", "other")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	git(t, dir, "branch", "-D", "main")
	if _, commits := facts(t, dir, s, base); commits != nil {
		t.Errorf("a switch and delete counted as a rename: %+v", commits)
	}
}

// A turn that switches branches added no commit to the branch it began on: the commits the other branch already had
// are not the turn's.
func TestFacts_branchSwitch(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	git(t, dir, "checkout", "-q", "-b", "feature")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "feature")
	git(t, dir, "checkout", "-q", "main")
	s := take(t, dir)
	git(t, dir, "checkout", "-q", "feature")

	files, commits := facts(t, dir, s, base)
	if commits != nil {
		t.Errorf("a branch switch added no commit: %+v", commits)
	}
	if files == nil {
		t.Error("the branch's file is still the turn's change")
	}
}

// A HEAD detached at both ends of the turn has no branch to leave, so the commit the turn made counts.
func TestFacts_detached(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	base := baseAt(t, dir)
	git(t, dir, "checkout", "-q", "--detach")
	s := take(t, dir)
	if s.Branch != "" || s.Head == "" {
		t.Fatalf("snapshot %+v", s)
	}
	write(t, dir, "c.txt", []byte("c\n"))
	commit(t, dir, "three")

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 {
		t.Fatalf("%+v", commits)
	}
}

// The two answers are independent: a work tree whose start tree git does not know gives no files, but the commits the
// turn added are still counted, and the error comes along.
func TestFacts_filesFailCommitsStill(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	s.Tree = "1234567890abcdef1234567890abcdef12345678" // no such tree here
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	files, commits, _, err := Facts(ctx, dir, "owner/repo", s, base)
	if err == nil {
		t.Fatal("an unknown start tree gave no error")
	}
	if files != nil {
		t.Errorf("files %+v", files)
	}
	if commits == nil || commits.Count != 1 || commits.Head != head(t, dir) {
		t.Fatalf("commits %+v", commits)
	}
}

// A side store that cannot be opened leaves no tree to compare, but the commits part needs none: the commits the turn
// added are still counted, and the error comes along.
func TestFacts_storeFailsCommitsStill(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	base := baseAt(t, dir)
	s := take(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "two")
	store := filepath.Join(dir, ".git", "flow-turn")
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	files, commits, end, err := Facts(ctx, dir, "owner/repo", s, base)
	if err == nil {
		t.Fatal("a side store that cannot be opened gave no error")
	}
	if files != nil {
		t.Errorf("files %+v", files)
	}
	if commits == nil || commits.Count != 1 || commits.Head != head(t, dir) {
		t.Fatalf("commits %+v", commits)
	}
	if end != nil {
		t.Errorf("the HEAD-only fallback came back as an end snapshot: %+v", end)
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
	files, commits, next, err := Facts(ctx, dir, "owner/repo", *end, base)
	if err != nil {
		t.Fatal(err)
	}
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" ||
		files.Files[0].Change != event.FileChangeKindAdded {
		t.Fatalf("second files %+v, want only b.txt added", files)
	}
	if commits != nil {
		t.Errorf("commits %+v", commits)
	}
	if next == nil || next.Tree == end.Tree {
		t.Errorf("second end snapshot %+v, first %+v", next, end)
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
	write(t, dir, "d.txt", []byte("d\n"))
	commit(t, dir, "four")

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 2 {
		t.Fatalf("%+v", commits)
	}
	// Three commits are ahead of the stored base, two of the turn's start: the stored commit is the base, not the start.
	if commits.Ahead != 3 {
		t.Errorf("ahead %d, want 3", commits.Ahead)
	}
}

// In a repository without a commit the snapshot still works: the turn's first commit gives files, and no commit that
// was added on top of another.
func TestFacts_noCommits(t *testing.T) {
	dir := repo(t)
	// An empty repository: no commit, no index, so nothing to seed the snapshot with.
	if empty := take(t, dir); empty.Head != "" || empty.Tree == "" {
		t.Fatalf("snapshot %+v", empty)
	}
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
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "b.txt" ||
		files.Files[0].Change != event.FileChangeKindAdded {
		t.Fatalf("%+v", files)
	}
}

func TestTake_cancelled(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t0 := time.Now()
	if _, err := Take(ctx, dir); err == nil {
		t.Fatal("a cancelled context gave no error")
	}
	if d := time.Since(t0); d > 30*time.Second {
		t.Errorf("took %v", d)
	}
	if left := leftBehind(t, dir); len(left) != 0 {
		t.Errorf("left behind %v", left)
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
	if _, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "HEAD"}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("runGit: %v", err)
	}
	if _, _, _, err := Facts(ctx, dir, "owner/repo", Snapshot{}, Base{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Facts: %v", err)
	}
}

// A path git cannot read costs no snapshot: it stays as it was, and the turn's other change is still reported.
func TestFacts_unreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root process reads a file with mode 000")
	}
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	write(t, dir, "secret.bin", []byte("shh\n"))
	if err := os.Chmod(filepath.Join(dir, "secret.bin"), 0o000); err != nil {
		t.Fatal(err)
	}
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != "a.txt" {
		t.Fatalf("%+v", files)
	}
	if f := files.Files[0]; f.Added != 1 || f.Removed != 0 {
		t.Errorf("%+v", f)
	}
}

// An add that exits 1 for a reason of its own is no snapshot. --ignore-errors exits 1 for an unreadable file and just
// as well for an object store it cannot write; only the first is a success. The second stages nothing, and the tree
// write-tree would hand back is the one before the turn: a turn's files without the turn's change.
func TestTake_fatalAdd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root process writes into a read-only directory")
	}
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	st, err := openStore(ctx, dir)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	objects := filepath.Join(st.dir, "objects")
	if err := os.Chmod(objects, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(objects, 0o700) })
	// A modified file: its new blob has nowhere to go, and the index stays the one before the turn.
	write(t, dir, "a.txt", []byte("one\ntwo\n"))

	// takeFrom, not Take: Take empties the side store first and so would make the directory writable again.
	ctx, cancel = context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := takeFrom(ctx, dir, st, Snapshot{}); err == nil {
		t.Fatal("an add that could not write its objects gave a tree")
	}
}

// A work tree with more files past MaxFile than a snapshot records fails instead of comparing a list it cut: no tree is
// better than one that leaves out the wrong files. As many as it records is still a snapshot.
func TestTake_tooManySkipped(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	// Sparse: the snapshot never reads these, only measures them.
	big := func(n int) {
		t.Helper()
		p := filepath.Join(dir, "big", fmt.Sprintf("f%04d.bin", n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(MaxFile + 1); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxSkipped {
		big(i)
	}
	if s := takeWithin(t, dir, 2*time.Minute); len(s.Skipped) != maxSkipped {
		t.Fatalf("%d paths skipped, want %d", len(s.Skipped), maxSkipped)
	}
	big(maxSkipped)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, err := Take(ctx, dir)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Take: %v", err)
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
	if files.TotalFiles != n || files.Added != 2*n || files.Removed != 0 {
		t.Fatalf("total %d, +%d -%d, want %d, +%d -0", files.TotalFiles, files.Added, files.Removed, n, 2*n)
	}
	if len(files.Files) == 0 || len(files.Files) >= n {
		t.Fatalf("%d files listed", len(files.Files))
	}
	for _, f := range files.Files {
		if f.Added != 2 || f.Removed != 0 {
			t.Errorf("%s +%d -%d, want +2 -0", f.Path, f.Added, f.Removed)
		}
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
	if fi, err := os.Stat(filepath.Join(wt, ".git")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf(".git is not a file: %v %v", fi, err)
	}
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

// A plain clone has its index in its own .git: snapshots work there as they do in a linked worktree.
func TestFacts_clone(t *testing.T) {
	src := repo(t)
	write(t, src, "a.txt", []byte("one\n"))
	commit(t, src, "one")
	dir := filepath.Join(t.TempDir(), "clone")
	git(t, t.TempDir(), "clone", "-q", src, dir)

	s := take(t, dir)
	if s.Head == "" || s.Branch != "main" {
		t.Fatalf("snapshot %+v", s)
	}
	write(t, dir, "a.txt", []byte("one\ntwo\n"))
	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Added != 1 {
		t.Fatalf("%+v", files)
	}
	if left := leftBehind(t, dir); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

// repoFiles hashes every file under root, the worktree's side store aside: a snapshot may write there and nowhere
// else.
func repoFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "flow-turn" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // the test's own repository
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// looseCount is the number of loose objects git reports for the repository itself.
func looseCount(t *testing.T, dir string) string {
	t.Helper()
	for _, line := range strings.Split(git(t, dir, "count-objects", "-v"), "\n") {
		if v, ok := strings.CutPrefix(line, "count: "); ok {
			return v
		}
	}
	t.Fatal("count-objects named no count")
	return ""
}

// A snapshot writes nothing into the repository: across Take and Facts every file of the main repository's git
// directory is the one it was, and no object of the turn's trees is among its loose ones.
func TestTake_repositoryUntouched(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, dir, "worktree", "add", "-q", "-b", "turn", wt)
	gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--absolute-git-dir"))
	before, objects := repoFiles(t, gitDir), looseCount(t, dir)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	s, err := Take(ctx, wt)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	write(t, wt, "a.txt", []byte("one\ntwo\n"))
	write(t, wt, "fresh.txt", []byte("hello\n"))
	ctx, cancel = context.WithTimeout(context.Background(), testTimeout)
	_, _, _, err = Facts(ctx, wt, "owner/repo", s, Base{Ref: "refs/heads/main", SHA: s.Head})
	cancel()
	if err != nil {
		t.Fatal(err)
	}

	after := repoFiles(t, gitDir)
	for p, h := range after {
		if old, ok := before[p]; !ok || old != h {
			t.Errorf("%s is not what it was", p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			t.Errorf("%s is gone", p)
		}
	}
	if got := looseCount(t, dir); got != objects {
		t.Errorf("%s loose objects, was %s", got, objects)
	}
	if left := leftBehind(t, wt); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}
