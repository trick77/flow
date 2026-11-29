package turnfacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// git runs git in dir and fails the test on a non-zero exit.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=flow test", "-c", "user.email=flow@test.invalid"}, args...)...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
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

func take(t *testing.T, dir string) Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	s, err := Take(ctx, dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return s
}

func facts(t *testing.T, dir string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	files, commits, err := Facts(ctx, dir, "owner/repo", start, base)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return files, commits
}

// leftBehind reports the temporary indexes a call left in the repository's git directory.
func leftBehind(t *testing.T, dir string) []string {
	t.Helper()
	gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--git-dir"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	matches, err := filepath.Glob(filepath.Join(gitDir, "flow-turn-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestFacts_noChange(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	commit(t, dir, "one")
	s := take(t, dir)
	if s.Head == "" || s.Tree == "" {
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
	if len(s.Skipped) != 1 || s.Skipped[0] != "build.bin" || len(s.Untracked) != 0 {
		t.Fatalf("skipped %v untracked %v", s.Skipped, s.Untracked)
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
	if len(s.Skipped) != 0 || len(s.Untracked) != 1 {
		t.Fatalf("skipped %v untracked %v", s.Skipped, s.Untracked)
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
	if len(s.Untracked) != 2 {
		t.Fatalf("untracked %v", s.Untracked)
	}
	write(t, dir, ".gitignore", []byte("*.log\ndist/\n"))

	files, _ := facts(t, dir, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Path != ".gitignore" {
		t.Fatalf("%+v", files)
	}
	if files.Added != 1 || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +1 -0", files.Added, files.Removed)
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
	if files.Files[0].Path != "many/f0000.txt" || files.Files[len(files.Files)-1].Path != "many/f0499.txt" {
		t.Errorf("list %s … %s", files.Files[0].Path, files.Files[len(files.Files)-1].Path)
	}
	if files.Added != n || files.Removed != 0 {
		t.Errorf("totals +%d -%d, want +%d", files.Added, files.Removed, n)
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

	_, commits := facts(t, dir, s, base)
	if commits == nil || commits.Count != 1 || commits.Ahead != 1 {
		t.Fatalf("%+v", commits)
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
	if d := time.Since(t0); d > 2*time.Second {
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
	if _, _, err := Facts(ctx, dir, "owner/repo", Snapshot{}, Base{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Facts: %v", err)
	}
}

// A path git cannot read costs no snapshot: it stays out of the end tree and the turn's other change is still reported.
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

// A listed path that is gone before the add costs no snapshot: the call is retried without it and the rest is indexed.
func TestAddPaths_vanished(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("one\n"))
	idx := filepath.Join(t.TempDir(), "index")
	env := []string{"GIT_INDEX_FILE=" + idx}
	if err := addPaths(context.Background(), dir, env, false, []string{"a.txt", "gone.txt"}); err != nil {
		t.Fatalf("addPaths: %v", err)
	}
	out, err := runGit(context.Background(), gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"ls-files", "--cached"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "a.txt" {
		t.Errorf("indexed %q, want a.txt", got)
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
	if s.Head == "" {
		t.Fatal("no head")
	}
	write(t, wt, "a.txt", []byte("one\ntwo\n"))
	files, _ := facts(t, wt, s, Base{Ref: "refs/heads/main", SHA: s.Head})
	if files == nil || len(files.Files) != 1 || files.Files[0].Added != 1 {
		t.Fatalf("%+v", files)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".git", "worktrees", "wt", "flow-turn-*"))
	if err != nil || len(matches) != 0 {
		t.Errorf("left behind %v %v", matches, err)
	}
}
