// Package turnfacts reads what one turn did in one worktree of a session. Take snapshots the work tree at the turn's
// start, Facts takes the end snapshot and names the files and commits the turn added between the two.
//
// Both sides of the comparison are tree objects, not a commit against a work tree: a turn's change is "tree at start
// vs tree at end", and both include the uncommitted and untracked files the turn left behind. A tree is not what a
// worktree is, though. So each snapshot seeds a temporary index from the worktree's own, adds the work tree to that
// index and writes the index out as a tree (`git write-tree`). The agent's own index is never the one git writes.
package turnfacts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	// maxPaths caps Snapshot.Skipped and Snapshot.Untracked. Past it the paths are not recorded, and the corrections
	// that read them are simply not applied: the turn then reports an oversized file as changed.
	maxPaths = 5000
)

// diffLimit bounds the bytes of a diff listing this package reads. A longer output counts as cut, and git's shortstat
// speaks for the whole comparison. A variable so a test can lower it instead of writing megabytes.
var diffLimit = 2 * gitdiff.MaxListBytes

// Snapshot is one work tree as a tree object.
type Snapshot struct {
	Head string // the commit HEAD names, "" in a repository without commits
	Tree string // the tree of the work tree as it stood
	// Skipped names the paths left out for their size, tracked or untracked, at most maxPaths of them. A path left out
	// at either end of a turn is not part of its comparison.
	Skipped []string
	// Untracked names the untracked paths the snapshot took in, at most maxPaths of them: a later snapshot adds those
	// back even when an ignore rule written meanwhile covers them.
	Untracked []string
}

// Base is the worktree's base: the ref (origin/<default>) and the commit it named when the worktree was made.
type Base struct{ Ref, SHA string }

// Take snapshots the work tree in dir. The index it builds is a temporary one beside the worktree's real index, seeded
// from it, so the agent's staging is not touched: the real index is only read.
func Take(ctx context.Context, dir string) (Snapshot, error) {
	return takeFrom(ctx, dir, Snapshot{})
}

// takeFrom is Take with the start snapshot's lists applied. The end of a turn leaves out every path the start left
// out for its size, even one that is small again, so such a path is part of neither tree; and it takes the start's
// untracked files back in, so a change of ignore rules moves no file between the two trees.
func takeFrom(ctx context.Context, dir string, start Snapshot) (Snapshot, error) {
	var s Snapshot
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	leaveOut := make(map[string]bool, len(start.Skipped))
	for _, p := range start.Skipped {
		leaveOut[p] = true
	}
	leftOut := func(p string) {
		if len(s.Skipped) < maxPaths { // see maxPaths: past the cap the correction is not applied
			s.Skipped = append(s.Skipped, p)
		}
	}
	head, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--verify", "HEAD^{commit}"}})
	if err != nil {
		// A repository without a commit is a work tree like any other: its files are all new, and the index starts
		// empty. Anything else (no repository, no git) is the caller's error.
		if _, dirErr := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--git-dir"}}); dirErr != nil {
			return Snapshot{}, err
		}
	} else {
		s.Head = strings.TrimSpace(string(head))
	}
	index, err := indexPath(ctx, dir)
	if err != nil {
		return Snapshot{}, err
	}
	tmp := filepath.Join(filepath.Dir(index), "flow-turn-"+randomHex()+".index")
	defer func() { _ = os.Remove(tmp); _ = os.Remove(tmp + ".lock") }()
	env := []string{"GIT_INDEX_FILE=" + tmp}
	// A copy of the real index keeps its stat cache: only the files the turn touched are hashed again. Without one,
	// HEAD's tree stands in for it, and with no commit at all the index stays empty.
	seeded := false
	switch b, err := os.ReadFile(index); { //nolint:gosec // the worktree's own index, from git rev-parse --git-path
	case err == nil:
		if err := os.WriteFile(tmp, b, 0o600); err != nil { //nolint:gosec // beside that index, a name this package made
			return Snapshot{}, err
		}
		seeded = true
	case !errors.Is(err, fs.ErrNotExist):
		return Snapshot{}, err
	case s.Head != "":
		if _, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"read-tree", "HEAD"}}); err != nil {
			return Snapshot{}, err
		}
		seeded = true
	}
	// Tracked changes. Only the paths that differ from the index: a repository without a commit tracks nothing yet,
	// and a file past MaxFile stays at its index version in the tree.
	if seeded {
		mod, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
			args: []string{"ls-files", "--modified", "--deleted", "-z"}})
		if err != nil {
			return Snapshot{}, err
		}
		var tracked []string
		for _, p := range splitNUL(mod) {
			if leaveOut[p] {
				leftOut(p) // see Snapshot.Skipped: left out at the other end too
				continue
			}
			fi, err := os.Lstat(filepath.Join(dir, p))
			if err != nil {
				tracked = append(tracked, p) // gone from the work tree: the deletion is the turn's
				continue
			}
			switch m := fi.Mode(); {
			case m.IsRegular():
			case m&fs.ModeSymlink != 0:
			default: // a file replaced by a directory: the index version stays in the tree
				continue
			}
			if fi.Size() > MaxFile {
				leftOut(p)
				continue
			}
			tracked = append(tracked, p)
		}
		if err := addPaths(ctx, dir, env, false, tracked); err != nil {
			return Snapshot{}, err
		}
	}
	// Ignored files are the agent's own build output, never the turn's change. The list is read generously: a path
	// beyond the bound is one the Lstat below does not find, so it is left out like any other file that is not there.
	others, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 2 * gitdiff.MaxListBytes,
		args: []string{"ls-files", "--others", "--exclude-standard", "-z"}})
	if err != nil {
		return Snapshot{}, err
	}
	var batch []string
	for _, p := range splitNUL(others) {
		if leaveOut[p] {
			leftOut(p)
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil {
			continue
		}
		switch m := fi.Mode(); {
		case m.IsRegular():
		case m&fs.ModeSymlink != 0:
		default: // a directory (a submodule), a socket, a device: nothing git would take in as a file
			continue
		}
		if fi.Size() > MaxFile {
			leftOut(p) // see MaxFile: left out at both ends, so never part of the turn's change
			continue
		}
		batch = append(batch, p)
	}
	if err := addPaths(ctx, dir, env, false, batch); err != nil {
		return Snapshot{}, err
	}
	s.Untracked = append(s.Untracked, batch...)
	// A change of ignore rules moves no file: every path the start had untracked stays in the end tree while it is on
	// disk and within the cap, even when a rule written during the turn now covers it. The other direction (a rule
	// removed in the turn makes long-ignored files appear as added) is not corrected.
	inBatch := make(map[string]bool, len(batch))
	for _, p := range batch {
		inBatch[p] = true
	}
	var back []string
	for _, p := range start.Untracked {
		if leaveOut[p] {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil {
			continue
		}
		switch m := fi.Mode(); {
		case m.IsRegular():
		case m&fs.ModeSymlink != 0:
		default:
			continue
		}
		if fi.Size() > MaxFile {
			leftOut(p)
			continue
		}
		if len(back) < maxPaths {
			back = append(back, p)
		}
		if !inBatch[p] {
			s.Untracked = append(s.Untracked, p)
		}
	}
	if err := addPaths(ctx, dir, env, true, back); err != nil {
		return Snapshot{}, err
	}
	if len(s.Untracked) > maxPaths {
		s.Untracked = s.Untracked[:maxPaths]
	}
	tree, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"write-tree"}})
	if err != nil {
		return Snapshot{}, err
	}
	s.Tree = strings.TrimSpace(string(tree))
	return s, nil
}

// addPaths stages paths into the temporary index. A path git cannot take in (one it may not read, one that vanished
// between the listing and the add) costs no snapshot: the call ignores those errors, a failure is retried once without
// the paths that are gone, and what is left out is simply not in the tree. Only a call the context ended is an error.
// force: the paths the start tree held are added even when an ignore rule now covers them.
func addPaths(ctx context.Context, dir string, env []string, force bool, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	add := func(paths []string) error {
		var batch []byte
		for _, p := range paths {
			batch = append(append(batch, p...), 0)
		}
		args := []string{"--literal-pathspecs", "add", "--all", "--ignore-errors"}
		if force {
			args = append(args, "--force")
		}
		// --literal-pathspecs: a name from the work tree is a name, never a pattern an agent could have written.
		args = append(args, "--pathspec-from-file=-", "--pathspec-file-nul")
		_, err := runGit(ctx, gitCall{dir: dir, env: env, stdin: batch, limit: 64 << 10, args: args})
		return err
	}
	err := add(paths)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// Git can refuse the whole pathspec file for one path that is not there: the snapshot keeps the paths that are.
	var live []string
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
			live = append(live, p)
		}
	}
	if len(live) == len(paths) || len(live) == 0 {
		return nil
	}
	if err := add(live); err != nil && ctx.Err() != nil {
		return err
	}
	return nil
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
// nothing gives two nils. The two answers are independent where they can be: a failed commit part still comes with
// the files part, and the caller logs the error and writes no event.
func Facts(ctx context.Context, dir, repo string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded, error) {
	end, err := takeFrom(ctx, dir, start)
	if err != nil {
		return nil, nil, err
	}
	files, err := changedFiles(ctx, dir, repo, start, end)
	if err != nil {
		return nil, nil, err
	}
	commits, err := addedCommits(ctx, dir, repo, start, end, base)
	return files, commits, err
}

// changedFiles compares the two trees. No index, no patch: the names, the kinds and the line counts.
func changedFiles(ctx context.Context, dir, repo string, start, end Snapshot) (*event.FilesChanged, error) {
	limit := diffLimit
	raw, err := runGit(ctx, gitCall{dir: dir, limit: limit, args: []string{"diff", "-M", "--no-color", "--no-ext-diff",
		"--no-textconv", "--raw", "--numstat", "-z", start.Tree, end.Tree, "--"}})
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
		if total, added, removed, err = shortstat(ctx, dir, start.Tree, end.Tree); err != nil {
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
		if err := numstatFor(ctx, dir, start.Tree, end.Tree, list); err != nil {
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
func numstatFor(ctx context.Context, dir, from, to string, files []apitypes.DiffFile) error {
	args := []string{"--literal-pathspecs", "diff", "-M", "--no-ext-diff", "--no-textconv", "--numstat", "-z",
		from, to, "--"}
	for _, f := range files {
		args = append(args, f.Path)
		if f.OldPath != "" {
			args = append(args, f.OldPath)
		}
	}
	raw, err := runGit(ctx, gitCall{dir: dir, limit: diffLimit, args: args})
	if err != nil {
		return err
	}
	counts := numstatCounts(raw)
	for i, f := range files {
		if c, ok := counts[f.Path]; ok {
			files[i].Added, files[i].Removed, files[i].Binary = c.added, c.removed, c.binary
		}
	}
	return nil
}

// numstatCount is one file's line counts from a numstat listing.
type numstatCount struct {
	added, removed int
	binary         bool
}

// numstatCounts reads `git diff --numstat -z` into the counts per path: "added\tremoved\tpath", or for a rename
// "added\tremoved\t" and the old and new path after it. By path, not by position: the order of a listing over several
// pathspecs is git's, not the pathspecs'.
func numstatCounts(b []byte) map[string]numstatCount {
	out := make(map[string]numstatCount)
	f := bytes.Split(b, []byte{0})
	for i := 0; i < len(f); i++ {
		parts := strings.SplitN(string(f[i]), "\t", 3)
		if len(parts) != 3 {
			continue
		}
		var c numstatCount
		if parts[0] == "-" && parts[1] == "-" {
			c.binary = true
		} else {
			c.added, _ = strconv.Atoi(parts[0])
			c.removed, _ = strconv.Atoi(parts[1])
		}
		p := parts[2]
		if p == "" { // a rename: old and new path follow
			if i+2 >= len(f) {
				break
			}
			p = string(f[i+2])
			i += 2
		}
		out[p] = c
	}
	return out
}

// shortstat reads git's one-line summary of a comparison: the files, insertions and deletions over all of them. The
// flags are the ones the listed diff runs with, so the summary speaks for the same comparison, and LC_ALL=C keeps its
// words English.
func shortstat(ctx context.Context, dir, from, to string) (files int, added, removed int64, err error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"diff", "-M", "--no-ext-diff",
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

// addedCommits counts the commits the branch gained in the turn. start.Head empty: the repository had no commit, so
// whatever the turn committed is the branch's first, and there is no commit the turn added on top of another.
func addedCommits(ctx context.Context, dir, repo string, start, end Snapshot, base Base) (*event.CommitsAdded, error) {
	if start.Head == "" || end.Head == "" || end.Head == start.Head {
		return nil, nil
	}
	// The two base strings reach git as arguments: one that begins with a dash would be read as its option.
	for _, s := range []string{base.Ref, base.SHA} {
		if strings.HasPrefix(s, "-") {
			return nil, fmt.Errorf("turnfacts: base %q begins with a dash", s)
		}
	}
	b := base.SHA
	if base.Ref != "" {
		if out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", base.Ref + "^{commit}"}}); err == nil {
			b = strings.TrimSpace(string(out))
		}
		// The ref as it stands now is the base, not the commit stored when the worktree was made: a branch rebased onto
		// the moved ref does not then count the base branch's commits as its own. The stored SHA stands in only for a
		// ref that no longer resolves here (a fetch that never reached this worktree).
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

// indexPath is the path of the worktree's real index, absolute against dir: in a worktree made by `git worktree add` it
// sits under the main repository's .git/worktrees/<name>, not in the worktree.
func indexPath(ctx context.Context, dir string) (string, error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--git-path", "index"}})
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
	env   []string // GIT_INDEX_FILE when the call works on a temporary index
	stdin []byte
	limit int // stdout bytes kept, at most limit+1: a longer result was cut
	args  []string
}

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
	out, errOut := &capped{max: c.limit + 1}, &capped{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Run(); err != nil {
		// A call the context ended keeps its cause: the host tells a deadline or a stop apart from a git that failed on
		// its own, and the signal the process got is not that cause.
		if cerr := ctx.Err(); cerr != nil {
			return out.buf.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(c.args, " "), cerr,
				strings.TrimSpace(errOut.buf.String()))
		}
		return out.buf.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(c.args, " "), err,
			strings.TrimSpace(errOut.buf.String()))
	}
	return out.buf.Bytes(), nil
}

// environ is the process environment plus the given variables. The keys this package sets are dropped from the
// process's own first: git reads the first of two of the same name, and an inherited GIT_INDEX_FILE must never win
// over the temporary index a call names. LC_ALL=C keeps git's output English: shortstat's words are parsed.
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

// capped keeps the first max bytes written to it and drops the rest, so git's output is read bounded and git never
// blocks on a full pipe.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func randomHex() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
