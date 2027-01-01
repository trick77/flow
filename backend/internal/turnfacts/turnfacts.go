// Package turnfacts reads what one turn did in one worktree of a session. Take snapshots the work tree at the turn's
// start, Facts takes the end snapshot and names the files and commits the turn added between the two.
//
// Both sides of the comparison are tree objects, not a commit against a work tree: a turn's change is "tree at start
// vs tree at end", and both include the uncommitted and untracked files the turn left behind. A tree is not what a
// worktree is, though. So each snapshot seeds a temporary index from the worktree's own, has git add the work tree to
// that index and writes the index out as a tree (`git write-tree`). The agent's own index is never the one git writes,
// and what a snapshot leaves out is a pathspec git is given, not a list of paths this package builds: git decides what
// is a change, the package only tells it what to skip.
package turnfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/gitdiff"
)

const (
	// Timeout bounds one Take or one Facts: a turn must never wait longer for its bookkeeping.
	Timeout = 5 * time.Second
	// MaxFile is the largest file a snapshot takes in, tracked or untracked. A bigger one would cost seconds and as
	// many bytes in the object store on every turn (measured: a 200 MiB build artifact took 3 s and 220 MiB of
	// objects), and hashing a 400 MB modified database on every turn would cost seconds for a result that is thrown
	// away with the temporary index. A file left out at both ends is simply not part of the turn's change.
	MaxFile = 1 << 20
	// MaxFiles caps the file list of one files.changed event: the first files by path stay, the totals speak for the
	// rest.
	MaxFiles = 500
	// MaxListBytes caps the JSON bytes of that list: it gives way from its end until the event fits.
	MaxListBytes = 256 << 10
	// maxSkipped caps Snapshot.Skipped. Past it the snapshot fails instead of correcting a cut list: a comparison that
	// leaves out the wrong files reports changes the turn did not make, and no tree is better than a wrong one.
	maxSkipped = 1000
)

// diffLimit bounds the bytes of a diff listing this package reads. A longer output counts as cut, and git's shortstat
// speaks for the whole comparison. A variable so a test can lower it instead of writing megabytes.
var diffLimit = 2 * gitdiff.MaxListBytes

// Snapshot is one work tree as a tree object.
type Snapshot struct {
	Head string // the commit HEAD names, "" in a repository without commits
	Tree string // the tree of the work tree as it stood
	// Branch is the branch HEAD names, "" when HEAD is detached.
	Branch string
	// Skipped names the paths left out for their size, tracked or untracked, at most maxSkipped of them. A path left out
	// at either end of a turn is not part of its comparison.
	Skipped []string
	// At is when the snapshot began: a push to the base since then is the turn's own (rebasedStart).
	At time.Time
}

// Base is the worktree's base: the ref (origin/<default>) and the commit it named when the worktree was made.
type Base struct{ Ref, SHA string }

// store is the side store of one worktree: the objects of its snapshot trees and the temporary indexes they are built
// in. It sits under the worktree's admin directory (`git rev-parse --absolute-git-dir`), so it goes with the worktree
// (`git worktree remove` deletes that directory with everything in it) and the repository itself stays as it was.
// Unreachable objects in the agent's own store would pile up with every turn, start its auto gc and make it warn about
// them.
type store struct {
	dir string   // <admin dir>/flow-turn: the temporary indexes live here, objects/ below it
	env []string // GIT_OBJECT_DIRECTORY and GIT_ALTERNATE_OBJECT_DIRECTORIES, both absolute
}

// openStore names the side store of the worktree in dir and creates it. The repository's own objects directory is read
// before GIT_OBJECT_DIRECTORY is set: with it set, git answers --git-path objects with the side directory.
func openStore(ctx context.Context, dir string) (store, error) {
	admin, err := gitPath(ctx, dir, "--absolute-git-dir")
	if err != nil {
		return store{}, err
	}
	objects, err := gitPath(ctx, dir, "--git-path", "objects")
	if err != nil {
		return store{}, err
	}
	sd := filepath.Join(admin, "flow-turn")
	so := filepath.Join(sd, "objects")
	if err := os.MkdirAll(so, 0o700); err != nil {
		return store{}, err
	}
	return store{dir: sd, env: []string{
		"GIT_OBJECT_DIRECTORY=" + so,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects, // the repository's own commits and trees stay readable
	}}, nil
}

// Take snapshots the work tree in dir. The index it builds is a temporary one in the worktree's side store, seeded
// from the real index, so the agent's staging is not touched: the real index is only read.
//
// A start snapshot empties the side store's objects first: once a turn takes its own start, nothing reads an earlier
// snapshot of the worktree again (a message's turn always takes one; a turn the provider began takes one only where
// no end snapshot is left to start from, and then there is none to keep), and every content version a turn hashed
// would otherwise stay there for the worktree's whole life. A provider turn that starts from the last end's snapshot
// calls no Take, so provider turns in a row grow the store until the next turn that takes a start (the next
// message's). Only one turn per worktree holds a snapshot at a time; if two could ever snapshot one worktree at once,
// this would have to prune only objects older than a bound instead. The old objects are renamed aside and deleted in
// the background: a large store deleted in place would eat the snapshot's deadline and leave the turn without facts.
func Take(ctx context.Context, dir string) (Snapshot, error) {
	st, err := openStore(ctx, dir)
	if err != nil {
		return Snapshot{}, err
	}
	objects := filepath.Join(st.dir, "objects")
	if err := os.Rename(objects, filepath.Join(st.dir, staleObjects+gitdiff.RandomHex())); err != nil {
		return Snapshot{}, err
	}
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return Snapshot{}, err
	}
	go removeStale(st.dir)
	return takeFrom(ctx, dir, st, Snapshot{})
}

// staleObjects prefixes an objects directory a start snapshot renamed aside, for removeStale to delete.
const staleObjects = "objects-old-"

// removeStale deletes every objects directory renamed aside in the side store dir, also those an earlier delete left
// (Flow stopped mid-way). A failure is left for the next start snapshot.
func removeStale(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), staleObjects) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// takeFrom is Take with the start snapshot's lists applied. The end of a turn leaves out every path the start left
// out for its size, even one that is small again, so such a path is part of neither tree; and a path the start tree
// held stays in the end tree while it is on disk, so a change of ignore rules or an unstaged removal moves no file
// between the two trees.
func takeFrom(ctx context.Context, dir string, st store, start Snapshot) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	at := time.Now()
	s, err := heads(ctx, dir)
	if err != nil {
		return Snapshot{}, err
	}
	s.At = at
	index, err := gitPath(ctx, dir, "--git-path", "index")
	if err != nil {
		return Snapshot{}, err
	}
	tmp := filepath.Join(st.dir, "index-"+gitdiff.RandomHex())
	defer func() { _ = os.Remove(tmp); _ = os.Remove(tmp + ".lock") }()
	env := append(append(make([]string, 0, len(st.env)+1), st.env...), "GIT_INDEX_FILE="+tmp)
	// A copy of the real index keeps its stat cache: only the files the turn touched are hashed again. Without one,
	// HEAD's tree stands in for it, and with no commit at all the index stays empty.
	switch err := copyIndex(tmp, index); {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		if s.Head == "" {
			break
		}
		if _, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"read-tree", "HEAD"}}); err != nil {
			return Snapshot{}, err
		}
	default:
		return Snapshot{}, err
	}
	// What the snapshot leaves out: the paths past MaxFile. One add over the whole work tree takes in the rest. A list
	// of the paths to add was the wrong way round: a directory replaced by a symlink, an unmerged path, an edit git's
	// stat cache missed, a project with its own ignore rules beyond a hand-made cap each broke it. The listing below is
	// what git itself calls changed or new; past its read bound a path is simply not measured and the add takes it in.
	skipped, over, err := tooLarge(ctx, dir, env, start)
	if err != nil {
		return Snapshot{}, err
	}
	if len(skipped) > maxSkipped {
		return Snapshot{}, fmt.Errorf("turnfacts: %d paths are too large to snapshot, over the %d a snapshot records",
			len(skipped), maxSkipped)
	}
	s.Skipped = skipped
	if err := addAll(ctx, dir, env, over, skipped); err != nil {
		return Snapshot{}, err
	}
	// A path the start tree held and that is still on disk stays in the end tree. An ignore rule written during the
	// turn, or a `git rm --cached`, otherwise read as a deletion of a file the agent never touched. The paths come from
	// the two trees themselves, so there is no list to cap: only a walk of the work tree decides which are still there.
	if start.Tree != "" {
		lost, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
			args: []string{"diff-index", "--cached", "--name-only", "--diff-filter=D", "-z", start.Tree}})
		if err != nil {
			return Snapshot{}, err
		}
		var back []string
		for _, p := range splitNUL(lost) {
			if !over[p] && onDisk(dir, p) {
				back = append(back, p)
			}
		}
		if err := addBack(ctx, dir, env, over, back); err != nil {
			return Snapshot{}, err
		}
	}
	// An unmerged entry the add left behind (a conflicted path it skipped for its size) would make the tree a
	// conflicted one.
	unmerged, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
		args: []string{"ls-files", "--unmerged", "-z"}})
	if err != nil {
		return Snapshot{}, err
	}
	if left := splitNUL(unmerged); len(left) > 0 {
		return Snapshot{}, fmt.Errorf("turnfacts: %d unmerged index entries in the work tree", len(left))
	}
	tree, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"write-tree"}})
	if err != nil {
		return Snapshot{}, err
	}
	s.Tree = strings.TrimSpace(string(tree))
	return s, nil
}

// copyIndex writes the worktree's real index to tmp and gives tmp that index's modification time. The time is the
// copy's own stat timestamp: git trusts the stat data of an entry whose file was older than the index when it was
// written, and looks again at one that is not older. A copy stamped with the moment it was written therefore misses an
// edit of the same size made in the same second as the index write (measured with git 2.54: `git ls-files -m` lists it
// on a copy with the original's time and not on a freshly stamped one).
// The content and the time come from one open file: git replaces the index by a rename, so a second lookup by name
// could stamp the copy with a newer index's time.
func copyIndex(tmp, index string) error {
	f, err := os.Open(index) //nolint:gosec // the worktree's own index, from git rev-parse --git-path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil { //nolint:gosec // the side store, a name this package made
		return err
	}
	return os.Chtimes(tmp, fi.ModTime(), fi.ModTime())
}

// heads reads the commit and the branch HEAD names: what the commits part of Facts needs, with or without a tree. A
// repository without a commit has no HEAD to name, and a detached HEAD names no branch: both are answers, not
// failures.
func heads(ctx context.Context, dir string) (Snapshot, error) {
	var s Snapshot
	var err error
	if s.Head, err = answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--verify", "HEAD^{commit}"}}); err != nil {
		return Snapshot{}, err
	}
	if s.Branch, err = answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"symbolic-ref", "-q", "--short", "HEAD"}}); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

// tooLarge names the paths a snapshot leaves out for their size: the ones the start left out (still too large, or
// large again) and the ones that are past MaxFile now. It returns them in order and as a set.
func tooLarge(ctx context.Context, dir string, env []string, start Snapshot) (skipped []string, set map[string]bool, err error) {
	set = make(map[string]bool, len(start.Skipped))
	for _, p := range start.Skipped {
		if !set[p] {
			set[p] = true
			skipped = append(skipped, p)
		}
	}
	// Tracked changes and untracked files at once: -m is what the index sees as changed, -o what no rule ignores. A
	// deleted file has no size to measure; the Lstat below passes over it.
	out, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
		args: []string{"ls-files", "--modified", "--others", "--exclude-standard", "-z"}})
	if err != nil {
		return nil, nil, err
	}
	for _, p := range splitNUL(out) {
		if set[p] {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= MaxFile {
			continue
		}
		set[p] = true
		skipped = append(skipped, p)
	}
	return skipped, set, nil
}

// answer is a git call whose non-zero exit is an answer rather than a failure: a repository without a commit has no
// HEAD to name, a detached HEAD names no branch. Only a call the context ended is an error.
func answer(ctx context.Context, c gitCall) (string, error) {
	out, err := runGit(ctx, c)
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if cerr := ctx.Err(); cerr != nil {
		return "", err
	}
	return "", nil
}

// onDisk reports whether p is still there as a file a snapshot takes in: a regular file within MaxFile or a symlink,
// with no symlink among its parent directories. A path under a directory that became a symlink is not the file the
// start tree holds: the symlink is the change, and the files below it are gone.
func onDisk(dir, p string) bool {
	parts := strings.Split(p, "/")
	cur := dir
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if i < len(parts)-1 {
			if !fi.IsDir() { // Lstat: a symlink to a directory is not one
				return false
			}
			continue
		}
		switch m := fi.Mode(); {
		case m.IsRegular():
			return fi.Size() <= MaxFile
		case m&fs.ModeSymlink != 0:
			return true
		}
	}
	return false
}

// addAll stages the whole work tree into the temporary index, minus the paths in leaveOut. --ignore-errors: a path git
// may not read costs no snapshot, it stays as it was; addRun tells that status apart from an add that failed. No
// --literal-pathspecs: it would switch the exclude magic off.
func addAll(ctx context.Context, dir string, env []string, skipped map[string]bool, leaveOut []string) error {
	in := make([]byte, 0, 32*len(leaveOut)+2)
	for _, p := range leaveOut {
		in = append(append(in, ":(exclude,literal)"...), p...)
		in = append(in, 0)
	}
	in = append(in, '.', 0)
	return addRun(ctx, dir, env, skipped, in, "add", "--all", "--ignore-errors",
		"--pathspec-from-file=-", "--pathspec-file-nul")
}

// addBack stages the paths the start tree held that the add above left out: --force, since an ignore rule written
// during the turn must not remove a file from the comparison. --literal-pathspecs: a name from a tree is a name, never
// a pattern an agent could have written.
func addBack(ctx context.Context, dir string, env []string, skipped map[string]bool, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	in := make([]byte, 0, 32*len(paths))
	for _, p := range paths {
		in = append(append(in, p...), 0)
	}
	return addRun(ctx, dir, env, skipped, in, "--literal-pathspecs", "add", "--force", "--ignore-errors",
		"--pathspec-from-file=-", "--pathspec-file-nul")
}

// addRun runs one add and tells its statuses apart. 0 is a plain success. 1 is --ignore-errors' "a path or an object
// could not be taken in", which is not yet a success: git exits 1 both for a file it may not read (that path stays as
// it was, the rest is staged) and for an object store it cannot write — an unwritable or full one (measured). The
// second stages nothing, and write-tree may then still succeed on the unchanged index and hand out a tree without the
// turn's change, which the host would read as facts about a turn that made none of them. So after a status 1 the index
// is compared with the work tree: what still differs or is still untracked has to be a path no snapshot could take in
// anyway (unreadable, or gone since the listing). Anything else means the add failed for its own reason.
func addRun(ctx context.Context, dir string, env []string, skipped map[string]bool, in []byte, args ...string) error {
	_, err := runGit(ctx, gitCall{dir: dir, env: env, stdin: in, limit: 64 << 10, args: args})
	var ge *gitError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return err // a call the context ended keeps its cause
	case !errors.As(err, &ge) || ge.code != 1:
		return err
	}
	left, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
		args: []string{"ls-files", "--modified", "--others", "--exclude-standard", "-z"}})
	if err != nil {
		return err
	}
	for _, p := range splitNUL(left) {
		if skipped[p] {
			continue
		}
		f, err := os.Open(filepath.Join(dir, p)) //nolint:gosec // a path of the work tree, from git
		if err != nil {
			continue // a file git may not read, or one that vanished: the status 1 is about this path
		}
		_ = f.Close()
		return fmt.Errorf("turnfacts: %s left out of the tree although git may read it: %s", p, firstLine(ge.msg))
	}
	return nil
}

// firstLine is git's first line of complaint: the rest of a multi-path error is a list of the paths it names.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// splitNUL splits a -z listing into its paths.
func splitNUL(b []byte) []string {
	var out []string
	for _, p := range strings.Split(string(b), "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Facts names what one turn did in the work tree of repo (owner/name): the files it changed since start, and the
// commits it added to the branch, counted against the base. It takes the end snapshot itself, so a turn that changed
// nothing gives two nils. The two answers are independent where they can be: the commits part runs also when the work
// tree cannot be compared, and both results come with the errors joined.
//
// The end snapshot comes back too, so a turn that follows can start from it: what changed between the two turns then
// counts for the later one. It is nil when the work tree could not be snapshotted; the HEAD the commits part reads has
// no tree and is no start for a turn.
func Facts(ctx context.Context, dir, repo string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded, *Snapshot, error) {
	// The commits first: they need neither a tree nor an index nor the side store, only HEAD and the branch it names,
	// while the snapshot of a large work tree can use up ctx, and no later turn counts them. A HEAD that does not read
	// here is the snapshot's error too, or is read by it.
	h, _ := heads(ctx, dir)
	commits, cerr := addedCommits(ctx, dir, repo, start, h, base)
	st, err := openStore(ctx, dir)
	if err != nil {
		return nil, commits, nil, errors.Join(err, cerr)
	}
	end, err := takeFrom(ctx, dir, st, start)
	if err != nil {
		return nil, commits, nil, errors.Join(err, cerr)
	}
	// Committed meanwhile: the next turn starts from the snapshot's HEAD, so this one counts up to it. A count that
	// fails now leaves the first.
	if end.Head != h.Head || end.Branch != h.Branch {
		var c *event.CommitsAdded
		if c, cerr = addedCommits(ctx, dir, repo, start, end, base); cerr == nil {
			commits = c
		}
	}
	from := start
	from.Tree = rebasedStart(ctx, dir, st, start, end, base)
	files, err := changedFiles(ctx, dir, st.env, repo, from, end)
	return files, commits, &end, errors.Join(err, cerr)
}

// changedFiles compares the two trees. No index, no patch: the names, the kinds and the line counts. Both trees are in
// the worktree's side store, so the comparison runs with its object environment.
func changedFiles(ctx context.Context, dir string, env []string, repo string, start, end Snapshot) (*event.FilesChanged, error) {
	limit := diffLimit
	raw, err := runGit(ctx, gitCall{dir: dir, env: env, limit: limit, args: []string{"diff", "-M", "--no-color",
		"--no-ext-diff", "--no-textconv", "--raw", "--numstat", "-z", start.Tree, end.Tree, "--"}})
	if err != nil {
		return nil, err
	}
	// Without -p there is no patch after the lists, which is what SplitDiff reads: it stops at the end of the numstat
	// entries and reports no patch.
	names, counts, _, cutList := gitdiff.SplitDiff(raw[:min(len(raw), limit)])
	var all []apitypes.DiffFile
	all, _, cutName := gitdiff.ParseNameStatus(names)
	gitdiff.ApplyNumstat(all, counts)
	// A path left out for its size at either end is not part of the comparison: its entry and its lines are dropped,
	// and the totals count without them.
	left := make(map[string]bool, len(start.Skipped)+len(end.Skipped))
	for _, p := range start.Skipped {
		left[p] = true
	}
	for _, p := range end.Skipped {
		left[p] = true
	}
	kept := make([]apitypes.DiffFile, 0, len(all))
	var dropped, droppedAdded, droppedRemoved int64
	for _, f := range all {
		if left[f.Path] || (f.OldPath != "" && left[f.OldPath]) {
			dropped++
			droppedAdded += int64(f.Added)
			droppedRemoved += int64(f.Removed)
			continue
		}
		kept = append(kept, f)
	}
	var total int
	var added, removed int64
	cut := len(raw) > limit || cutList || cutName
	if cut {
		// Git's own list ended at the read bound: how many files it would have named is unknown, so the shortstat of
		// the same comparison speaks for the whole of it.
		if total, added, removed, err = shortstat(ctx, dir, env, start.Tree, end.Tree); err != nil {
			return nil, err
		}
		added, removed = added-droppedAdded, removed-droppedRemoved
		total -= int(min(dropped, int64(total)))
	} else {
		total = len(kept)
		for _, f := range kept {
			added += int64(f.Added)
			removed += int64(f.Removed)
		}
	}
	if total == 0 {
		return nil, nil
	}
	list := kept[:min(len(kept), MaxFiles)]
	if cut && len(list) > 0 {
		// The read bound cut git's output before or inside the numstat section: the listed files take their counts from
		// a second call over just their paths, so no listed file reads +0 −0 while the totals say otherwise.
		if err := numstatFor(ctx, dir, env, start.Tree, end.Tree, list); err != nil {
			return nil, err
		}
	}
	files := make([]event.FileChange, 0, len(list))
	for _, f := range list {
		files = append(files, event.FileChange{Path: f.Path, OldPath: f.OldPath, Change: event.FileChangeKind(string(f.Change)),
			Added: f.Added, Removed: f.Removed, Binary: f.Binary})
	}
	out := &event.FilesChanged{Repo: repo, Added: added, Removed: removed}
	// The list keeps git's order (by path) and gives way from its end until the event fits the byte budget too: the
	// totals stay the turn's, so a reader sees what the list leaves out.
	for {
		out.Files = files
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		if len(b) <= MaxListBytes || len(files) == 0 {
			break
		}
		files = files[:len(files)-1]
	}
	if len(files) < total {
		out.TotalFiles = total
	}
	return out, nil
}

var (
	shortFiles   = regexp.MustCompile(`(\d+) files? changed`)
	shortAdded   = regexp.MustCompile(`(\d+) insertions?\(\+\)`)
	shortRemoved = regexp.MustCompile(`(\d+) deletions?\(-\)`)
)

// numstatFor fills in the line counts of the files one event lists, from a second call over just their paths: the
// first call's output was cut, and a listed file must not read +0 −0 while the totals say otherwise. Literal
// pathspecs, since a name from a tree is a name, and a rename's old path is named too so git still sees both sides.
func numstatFor(ctx context.Context, dir string, env []string, from, to string, files []apitypes.DiffFile) error {
	args := []string{"--literal-pathspecs", "diff", "-M", "--no-ext-diff", "--no-textconv", "--numstat", "-z",
		from, to, "--"}
	for _, f := range files {
		args = append(args, f.Path)
		if f.OldPath != "" {
			args = append(args, f.OldPath)
		}
	}
	raw, err := runGit(ctx, gitCall{dir: dir, env: env, limit: diffLimit, args: args})
	if err != nil {
		return err
	}
	// By path, not by position: the order of a listing over several pathspecs is git's, not the pathspecs'.
	counts := make(map[string]gitdiff.NumstatEntry)
	for e := range gitdiff.Numstat(raw) {
		if e.Path != "" { // a rename whose new path the listing ends before names no file
			counts[e.Path] = e
		}
	}
	for i, f := range files {
		if c, ok := counts[f.Path]; ok {
			files[i].Added, files[i].Removed, files[i].Binary = c.Added, c.Removed, c.Binary
		}
	}
	return nil
}

// shortstat reads git's one-line summary of a comparison: the files, insertions and deletions over all of them. The
// flags are the ones the listed diff runs with, so the summary speaks for the same comparison, and LC_ALL=C keeps its
// words English.
func shortstat(ctx context.Context, dir string, env []string, from, to string) (files int, added, removed int64, err error) {
	out, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"diff", "-M", "--no-ext-diff",
		"--no-textconv", "--shortstat", from, to, "--"}})
	if err != nil {
		return 0, 0, 0, err
	}
	num := func(re *regexp.Regexp) int64 {
		if m := re.FindSubmatch(out); m != nil {
			n, _ := strconv.ParseInt(string(m[1]), 10, 64)
			return n
		}
		return 0
	}
	return int(num(shortFiles)), num(shortAdded), num(shortRemoved), nil
}

// renamedTo reports whether the reflog of branch to records git branch -m from from ("Branch: renamed refs/heads/<from>
// to refs/heads/<to>"). No reflog (logAllRefUpdates off) reads as no rename.
func renamedTo(ctx context.Context, dir, from, to string) bool {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 16,
		args: []string{"log", "-g", "--format=%gs", "refs/heads/" + to, "--"}})
	if err != nil {
		return false
	}
	want := "Branch: renamed refs/heads/" + from + " to refs/heads/" + to
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// addedCommits counts the commits the branch gained in the turn. start.Head empty: the repository had no commit, so
// whatever the turn committed is the branch's first, and there is no commit the turn added on top of another.
func addedCommits(ctx context.Context, dir, repo string, start, end Snapshot, base Base) (*event.CommitsAdded, error) {
	if start.Head == "" || end.Head == "" || end.Head == start.Head {
		return nil, nil
	}
	// A turn that switched branches added no commit to this one: the other branch's commits are not the turn's, and
	// the counts would speak for a branch the caller did not ask about. A renamed branch is the same branch (flowd
	// renames a session's branch to its helper title): the start's name is gone then, and the end branch's reflog
	// says it was renamed from it. A gone start name alone is no proof: a checkout of another branch and a branch -D
	// of the first leave the same refs. A branch name that begins with a dash is no rename flowd made; git would read
	// it as an option.
	if start.Branch != end.Branch {
		if start.Branch == "" || end.Branch == "" || strings.HasPrefix(start.Branch, "-") ||
			strings.HasPrefix(end.Branch, "-") {
			return nil, nil
		}
		if _, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", "--quiet", "refs/heads/" + start.Branch}}); err == nil {
			return nil, nil
		}
		if !renamedTo(ctx, dir, start.Branch, end.Branch) {
			return nil, nil
		}
	}
	b, err := baseCommit(ctx, dir, base)
	if err != nil {
		return nil, err
	}
	if b == "" {
		b = start.Head // no base at all: the branch has what it had when the turn began
	}
	count, err := revCount(ctx, dir, end.Head, "--not", start.Head, b)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, nil // the branch went backwards (a reset): nothing was added
	}
	ahead, err := revCount(ctx, dir, end.Head, "--not", b)
	if err != nil {
		return nil, err
	}
	return &event.CommitsAdded{Repo: repo, Count: count, Ahead: ahead, Head: end.Head}, nil
}

// baseCommit is the commit the base names now, "" without one. The ref as it stands now is the base, not the commit
// stored when the worktree was made: a branch rebased onto the moved ref does not then count the base branch's commits
// or files as its own. The stored SHA stands in only for a ref that no longer resolves here (a fetch that never
// reached this worktree).
func baseCommit(ctx context.Context, dir string, base Base) (string, error) {
	// The two base strings reach git as arguments: one that begins with a dash would be read as its option.
	for _, s := range []string{base.Ref, base.SHA} {
		if strings.HasPrefix(s, "-") {
			return "", fmt.Errorf("turnfacts: base %q begins with a dash", s)
		}
	}
	b := base.SHA
	if base.Ref != "" {
		if out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", base.Ref + "^{commit}"}}); err == nil {
			b = strings.TrimSpace(string(out))
		}
	}
	return b, nil
}

// rebasedStart is the start tree moved onto the base the end stands on. A turn that rebased onto, merged or pulled a
// moved base brings in the base branch's own changes: compared with the plain start tree they read as the turn's
// (a one-line session once showed 101 files, all of them master's).
//
// The moved start is the start with the base taken in: a three-way merge of the start tree and the end's fork point
// with the base (to), over the start's fork point (from). A file both the session and the base changed then counts
// only the turn's own lines, a file the base renamed follows the rename, and the base's own files are no change.
// A conflicted path, and one the turn ends with as it began, keep the start's content.
//
// Whatever stands in the way (no base, no fork point, a list past the read bound, a turn that moved the base itself
// by a push, a merge git refuses) leaves the plain start tree: the comparison is then as it was, never none at all.
func rebasedStart(ctx context.Context, dir string, st store, start, end Snapshot, base Base) string {
	if start.Head == "" || end.Head == "" {
		return start.Tree
	}
	// A merge the turn left uncommitted (--no-commit, or one that stopped) holds the base's changes while HEAD has
	// not moved: its other side counts as the end's.
	tips := []string{end.Head}
	if m, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "-q", "--verify", "MERGE_HEAD^{commit}"}}); err == nil && m != "" {
		tips = append(tips, m)
	}
	if len(tips) == 1 && start.Head == end.Head {
		return start.Tree
	}
	b, err := baseCommit(ctx, dir, base)
	if err != nil || b == "" {
		return start.Tree
	}
	from, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"merge-base", start.Head, b}})
	if err != nil || from == "" {
		return start.Tree
	}
	// merge-base with more than two commits: the base against a merge of the end's tips.
	to, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: append([]string{"merge-base", b}, tips...)})
	if err != nil || to == "" || to == from {
		return start.Tree
	}
	// Only a fork point that moved forward is the base's doing. One that moved back is the branch reset below the
	// base: what that reverted is the turn's change.
	if _, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10,
		args: []string{"merge-base", "--is-ancestor", from, to}}); err != nil {
		return start.Tree
	}
	// A base the turn pushed to holds the turn's own commits: taken as the base's, they would hide the turn's change.
	if pushedSince(ctx, dir, base.Ref, start.At) {
		return start.Tree
	}
	// The start with the base taken in: a merge of the start tree and to over their fork point, written to the side
	// store. merge-tree takes commits, so the start tree gets one there; it names no parent and no ref holds it.
	ident := []string{"GIT_AUTHOR_NAME=flow", "GIT_AUTHOR_EMAIL=flow@invalid", "GIT_COMMITTER_NAME=flow",
		"GIT_COMMITTER_EMAIL=flow@invalid"}
	sc, err := runGit(ctx, gitCall{dir: dir, env: append(append([]string{}, st.env...), ident...), limit: 1 << 10,
		args: []string{"commit-tree", "-m", "turn start", start.Tree}})
	if err != nil {
		return start.Tree
	}
	// The empty tree in the repository's own hash: an attribute source that holds no .gitattributes.
	emptyTree, err := answer(ctx, gitCall{dir: dir, stdin: []byte{}, limit: 1 << 10,
		args: []string{"hash-object", "-t", "tree", "--stdin"}})
	if err != nil || emptyTree == "" {
		return start.Tree
	}
	// Exit 1 is a merge with conflicts: its tree still comes first, the conflicted paths after it. The merge is the
	// package's, not the repository's: no attributes from the trees (a merge= driver would run its program at every
	// turn end), no renormalizing, and no directory renames (a file the branch added under a directory the base
	// renamed stays where the start had it, so the turn's move of it reads as a rename, not as a new file).
	merged, err := runGit(ctx, gitCall{dir: dir, env: st.env, limit: diffLimit,
		args: []string{"--attr-source=" + emptyTree, "-c", "merge.renames=true", "-c", "merge.directoryRenames=false",
			"-c", "merge.renormalize=false", "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages",
			"--merge-base=" + from, strings.TrimSpace(string(sc)), to}})
	var ge *gitError
	if (err != nil && (!errors.As(err, &ge) || ge.code != 1)) || len(merged) > diffLimit {
		return start.Tree
	}
	parts := splitNUL(merged)
	if len(parts) == 0 {
		return start.Tree
	}
	tree, conflicted := parts[0], parts[1:]
	// A conflicted path keeps the start's content: how the turn resolved it is its own change. A path the turn ends
	// with as it began keeps it too: a merge that took the base but kept the branch's whole file (-s ours, a conflict
	// resolved to its own side) changed nothing there. A path the turn edited after dropping the base's change in it
	// compares against the merged start, so the dropped lines count as the turn's: they are what its merge undid.
	// Only the paths where the merged start and the end differ are looked at, the turn's own: a list of everything
	// between start and end would grow with the base's move.
	moved, err := runGit(ctx, gitCall{dir: dir, env: st.env, limit: diffLimit,
		args: []string{"diff-tree", "-r", "-z", "--no-renames", "--name-only", tree, end.Tree}})
	if err != nil || len(moved) > diffLimit {
		return start.Tree
	}
	var keep []byte
	for _, p := range conflicted {
		keep = append(append(keep, p...), 0)
	}
	same, err := sameIn(ctx, dir, st.env, start.Tree, end.Tree, splitNUL(moved))
	if err != nil {
		return start.Tree
	}
	for _, p := range same {
		keep = append(append(keep, p...), 0)
	}
	if len(keep) == 0 {
		return tree
	}
	tmp := filepath.Join(st.dir, "index-"+gitdiff.RandomHex())
	defer func() { _ = os.Remove(tmp); _ = os.Remove(tmp + ".lock") }()
	env := append(append(make([]string, 0, len(st.env)+1), st.env...), "GIT_INDEX_FILE="+tmp)
	if _, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"read-tree", tree}}); err != nil {
		return start.Tree
	}
	// A reset over paths moves neither HEAD nor the work tree: the temporary index takes the start's entries. A path
	// the start does not hold leaves the index; one neither holds is no error (restore has no --ignore-unmatch and
	// fails on it). Literal: a name from a tree is a name.
	if _, err := runGit(ctx, gitCall{dir: dir, env: env, stdin: keep, limit: 1 << 10,
		args: []string{"--literal-pathspecs", "reset", "-q", "--no-refresh", start.Tree,
			"--pathspec-from-file=-", "--pathspec-file-nul"}}); err != nil {
		return start.Tree
	}
	out, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"write-tree"}})
	if err != nil {
		return start.Tree
	}
	return strings.TrimSpace(string(out))
}

// sameIn names the paths that a and b hold alike: the same object, or neither holds one. One cat-file over all of
// them, NUL on both sides (-z, -Z), so a name with a newline stays one name.
func sameIn(ctx context.Context, dir string, env []string, a, b string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	in := make([]byte, 0, len(paths)*(2*len(a)+64))
	for _, p := range paths {
		in = append(append(append(append(in, a...), ':'), p...), 0)
		in = append(append(append(append(in, b...), ':'), p...), 0)
	}
	out, err := runGit(ctx, gitCall{dir: dir, env: env, stdin: in, limit: 2*len(in) + 1<<10,
		args: []string{"cat-file", "-z", "-Z", "--batch-check=%(objectname)"}})
	if err != nil {
		return nil, err
	}
	// Each answer is an object id, or "<input> missing" for a path the tree does not hold.
	answers := splitNUL(out)
	if len(answers) != 2*len(paths) {
		return nil, fmt.Errorf("turnfacts: cat-file gave %d answers for %d objects", len(answers), 2*len(paths))
	}
	var same []string
	for i, p := range paths {
		x, y := answers[2*i], answers[2*i+1]
		if strings.HasSuffix(x, " missing") {
			x = ""
		}
		if strings.HasSuffix(y, " missing") {
			y = ""
		}
		if x == y {
			same = append(same, p)
		}
	}
	return same, nil
}

// pushedSince reports whether the reflog of ref records a push since t ("update by push"): the base then moved by the
// turn's own hand, not the base branch's. No reflog reads as no push.
func pushedSince(ctx context.Context, dir, ref string, t time.Time) bool {
	if ref == "" || strings.HasPrefix(ref, "-") {
		return false
	}
	out, err := runGit(ctx, gitCall{dir: dir, limit: 64 << 10,
		args: []string{"log", "-g", "-n", "200", "--date=unix", "--format=%gd%x09%gs", ref, "--"}})
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		sel, subject, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		i, j := strings.LastIndex(sel, "@{"), strings.LastIndex(sel, "}")
		if i < 0 || j < i {
			continue
		}
		sec, err := strconv.ParseInt(sel[i+2:j], 10, 64)
		if err != nil {
			continue
		}
		// Whole seconds on both sides: a push in the second the turn began still counts.
		if sec < t.Unix() {
			break // newest first: the rest is older still
		}
		if strings.HasPrefix(subject, "update by push") {
			return true
		}
	}
	return false
}

// revCount counts the commits reachable from args.
func revCount(ctx context.Context, dir string, args ...string) (int, error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: append([]string{"rev-list", "--count"}, args...)})
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count: %w", err)
	}
	return n, nil
}

// gitPath is one `git rev-parse --git-path`-style path, absolute against dir: in a worktree made by `git worktree add`
// the index sits under the main repository's .git/worktrees/<name>, not in the worktree.
func gitPath(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: append([]string{"rev-parse"}, args...)})
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(string(out))
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return p, nil
}

// gitCall is one git invocation: fixed words, never a shell.
type gitCall struct {
	dir   string
	env   []string // the side store's object and index variables, when the call works on a snapshot
	stdin []byte
	limit int // stdout bytes kept, at most limit+1: a longer result was cut
	args  []string
}

// gitError is git running and failing: its exit status and its own words. A caller tells a status it tolerates
// (--ignore-errors' partial add) from a call the context ended, and can report git's first line as the reason.
type gitError struct {
	code int // the exit status, -1 when git never exited on its own
	args []string
	msg  string // git's stderr, trimmed
	err  error
}

func (e *gitError) Error() string {
	return "git " + strings.Join(e.args, " ") + ": " + e.err.Error() + ": " + e.msg
}

func (e *gitError) Unwrap() error { return e.err }

// runGit runs one git command and returns its stdout, at most limit+1 bytes of it. A killed git must not hold the
// call: WaitDelay closes its pipes when it outlives the kill.
func runGit(ctx context.Context, c gitCall) ([]byte, error) {
	// The name is the package's own and the arguments are fixed words, object ids git returned and a base checked for
	// a leading dash.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotePath=false"}, c.args...)...) //nolint:gosec // see above
	cmd.Dir = c.dir
	cmd.Env = environ(c.env...)
	cmd.WaitDelay = time.Second
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	out, errOut := gitdiff.NewCapped(c.limit+1), gitdiff.NewCapped(4<<10)
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Run(); err != nil {
		// A call the context ended keeps its cause: the host tells a deadline or a stop apart from a git that failed on
		// its own, and the signal the process got is not that cause.
		if cerr := ctx.Err(); cerr != nil {
			return out.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(c.args, " "), cerr,
				strings.TrimSpace(errOut.String()))
		}
		e := &gitError{code: -1, args: c.args, msg: strings.TrimSpace(errOut.String()), err: err}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			e.code = ee.ExitCode()
		}
		return out.Bytes(), e
	}
	return out.Bytes(), nil
}

// environ is the process environment plus the given variables. The keys this package sets are dropped from the
// process's own first: git reads the first of two of the same name, and an inherited GIT_INDEX_FILE or
// GIT_OBJECT_DIRECTORY must never win over the ones a call names. LC_ALL=C keeps git's output English: shortstat's
// words are parsed.
func environ(vars ...string) []string {
	drop := map[string]bool{"GIT_INDEX_FILE": true, "GIT_OPTIONAL_LOCKS": true, "GIT_TERMINAL_PROMPT": true, "LC_ALL": true}
	for _, v := range vars {
		if k, _, ok := strings.Cut(v, "="); ok {
			drop[k] = true
		}
	}
	out := make([]string, 0, len(os.Environ())+len(vars)+3)
	for _, v := range os.Environ() {
		if k, _, _ := strings.Cut(v, "="); !drop[k] {
			out = append(out, v)
		}
	}
	return append(append(out, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), vars...)
}
