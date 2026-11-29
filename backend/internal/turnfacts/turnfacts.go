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
	// MaxUntracked is the largest untracked file a snapshot takes in. A bigger one would cost seconds and as many
	// bytes in the object store on every turn (measured: a 200 MiB build artifact took 3 s and 220 MiB of objects),
	// and a file left out at both ends is simply not part of the turn's change.
	MaxUntracked = 1 << 20
	// MaxFiles caps the file list of one files.changed event: the first files by path stay, the totals speak for the
	// rest.
	MaxFiles = 500
	// MaxListBytes caps the JSON bytes of that list: it gives way from its end until the event fits.
	MaxListBytes = 256 << 10
)

// Snapshot is one work tree as a tree object.
type Snapshot struct {
	Head string // the commit HEAD names, "" in a repository without commits
	Tree string // the tree of the work tree as it stood
}

// Base is the worktree's base: the ref (origin/<default>) and the commit it named when the worktree was made.
type Base struct{ Ref, SHA string }

// Take snapshots the work tree in dir. The index it builds is a temporary one beside the worktree's real index, seeded
// from it, so the agent's staging is not touched: the real index is only read.
func Take(ctx context.Context, dir string) (Snapshot, error) {
	var s Snapshot
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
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
	// Tracked changes. A repository without a commit tracks nothing yet, and git refuses an -u pathspec that matches no
	// known file.
	if seeded {
		if _, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 64 << 10, args: []string{"add", "-u", "--", "."}}); err != nil {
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
	var batch []byte
	for _, p := range strings.Split(string(others), "\x00") {
		if p == "" {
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
		if fi.Size() > MaxUntracked {
			continue // see MaxUntracked: left out at both ends, so never part of the turn's change
		}
		batch = append(append(batch, p...), 0)
	}
	if len(batch) > 0 {
		// --literal-pathspecs: a name from the work tree is a name, never a pattern an agent could have written.
		if _, err := runGit(ctx, gitCall{dir: dir, env: env, stdin: batch, limit: 64 << 10,
			args: []string{"--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"}}); err != nil {
			return Snapshot{}, err
		}
	}
	tree, err := runGit(ctx, gitCall{dir: dir, env: env, limit: 1 << 10, args: []string{"write-tree"}})
	if err != nil {
		return Snapshot{}, err
	}
	s.Tree = strings.TrimSpace(string(tree))
	return s, nil
}

// Facts names what one turn did in the work tree of repo (owner/name): the files it changed since start, and the
// commits it added to the branch, counted against the base. It takes the end snapshot itself, so a turn that changed
// nothing gives two nils. The two answers are independent where they can be: a failed commit part still comes with
// the files part, and the caller logs the error and writes no event.
func Facts(ctx context.Context, dir, repo string, start Snapshot, base Base) (*event.FilesChanged, *event.CommitsAdded, error) {
	end, err := Take(ctx, dir)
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
	const limit = 2 * gitdiff.MaxListBytes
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
	total, added, removed := len(all), int64(0), int64(0)
	for _, f := range all {
		added += int64(f.Added)
		removed += int64(f.Removed)
	}
	if cut := len(raw) > limit || cutList || cutName; cut {
		// Git's own list ended at the read bound: how many files it would have named is unknown, so the shortstat of
		// the same comparison speaks for the whole of it.
		if total, added, removed, err = shortstat(ctx, dir, start.Tree, end.Tree); err != nil {
			return nil, err
		}
	}
	if total == 0 {
		return nil, nil
	}
	files := make([]event.FileChange, 0, min(total, MaxFiles))
	for _, f := range all[:min(len(all), MaxFiles)] {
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

// shortstat reads git's one-line summary of a comparison: the files, insertions and deletions over all of them.
func shortstat(ctx context.Context, dir, from, to string) (files int, added, removed int64, err error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"diff", "--shortstat", from, to}})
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
		// Otherwise the ref no longer resolves here, so the commit stored when the worktree was made is the base. It is
		// also what stands in when the ref moved on (a fetch, and the branch rebased onto the newer base): counting
		// against the ref now would count the base branch's own commits as the turn's.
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
		return out.buf.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(c.args, " "), err,
			strings.TrimSpace(errOut.buf.String()))
	}
	return out.buf.Bytes(), nil
}

// environ is the process environment plus the given variables. The keys this package sets are dropped from the
// process's own first: git reads the first of two of the same name, and an inherited GIT_INDEX_FILE must never win
// over the temporary index a call names.
func environ(vars ...string) []string {
	drop := map[string]bool{"GIT_INDEX_FILE": true, "GIT_OPTIONAL_LOCKS": true, "GIT_TERMINAL_PROMPT": true}
	for _, v := range vars {
		if k, _, ok := strings.Cut(v, "="); ok {
			drop[k] = true
		}
	}
	out := make([]string, 0, len(os.Environ())+len(vars)+2)
	for _, v := range os.Environ() {
		if k, _, _ := strings.Cut(v, "="); !drop[k] {
			out = append(out, v)
		}
	}
	return append(append(out, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"), vars...)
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
