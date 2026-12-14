package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Caps on what a build session takes over from its spec session, over all its repositories together. A spec session
// writes a plan and a few mock files; a runaway one (a build output or a dependency tree it did not ignore) must not
// fill the disk of every session started from it. Files beyond either cap are skipped and the skip is logged.
const (
	specCopyMaxFiles = 1000
	specCopyMaxBytes = 64 << 20
	// specCopyListLimit bounds the git output read for the list of changed files: a list cut there is used as far as
	// it goes, as the file cap would stop the copy long before anyway.
	specCopyListLimit = 4 << 20
)

// copyBudget is what is left of the caps for one session start.
type copyBudget struct {
	files int
	bytes int64
}

func specCopyBudget() *copyBudget {
	return &copyBudget{files: specCopyMaxFiles, bytes: specCopyMaxBytes}
}

// worktreeMade reports whether the session's worktree of repo is already there (a retry, a resume): only a worktree
// this start makes takes over the spec session's files, so nothing is copied twice or over the builder's own work.
func (s *Supervisor) worktreeMade(projectDir, session, repo string) bool {
	name, ok := repoDir(repo)
	if !ok {
		return false
	}
	_, err := os.Lstat(s.p(layout.Worktree(projectDir, session, name) + "/.git"))
	return err == nil
}

// copyFromSpec copies the spec session's (sp.SpecID) uncommitted work in repo into the new worktree st, as plain
// uncommitted files: the builder starts with the mocks the spec session wrote. Never fails the start: a spec session
// that is gone, of another project or without that repository copies nothing, and a failure is logged (and returned,
// for CopySpecFiles).
func (s *Supervisor) copyFromSpec(ctx context.Context, sp flowdproto.SessionSpec, st flowdproto.WorktreeState,
	b *copyBudget) error {
	src, base, ok := s.specWorktree(sp, st.Repo)
	if !ok {
		return nil
	}
	copied, kept, skipped, err := s.copyChanged(ctx, s.p(src), s.p(st.Path), base, b)
	if err != nil {
		s.o.Log.Warn("copying the spec session's files", "session", sp.ID, "spec", sp.SpecID, "repo", st.Repo,
			"err", err)
	}
	if len(copied) > 0 {
		s.o.Log.Info("copied the spec session's files", "session", sp.ID, "spec", sp.SpecID, "repo", st.Repo,
			"files", copied)
	}
	if len(kept) > 0 {
		s.o.Log.Warn("spec session's files not copied: the build's base changed them since the spec's base, "+
			"its edits there are for the builder to redo", "session", sp.ID, "spec", sp.SpecID, "repo", st.Repo,
			"files", kept)
	}
	if skipped > 0 {
		s.o.Log.Warn("spec session's files not copied", "session", sp.ID, "spec", sp.SpecID, "repo", st.Repo,
			"skipped", skipped)
		if err == nil {
			err = fmt.Errorf("%s: %d files not copied", st.Repo, skipped)
		}
	}
	return err
}

// CopySpecFiles implements flowdproto.API: copyFromSpec from spec session c.Spec into every worktree session id works
// in, its own or, for one that works in another session (a build forked from its spec session), that one's while it
// still holds its directory. Under id's unit lock, as a start that makes worktrees.
func (s *Supervisor) CopySpecFiles(ctx context.Context, id string, c flowdproto.SpecFilesCopy) error {
	if !layout.ValidName(id) || !layout.ValidName(c.Spec) {
		return invalid("session id %q or spec %q", id, c.Spec)
	}
	defer s.lock(layout.HostUnit(id))()
	sp, err := s.readSpec(id)
	if err != nil {
		return err
	}
	owner, wts := id, sp.Worktrees
	if sp.Session.WorkIn != "" {
		other, err := s.readSpec(sp.Session.WorkIn)
		if err != nil {
			return err
		}
		owner, wts = sp.Session.WorkIn, other.Worktrees
		sp = other
	}
	// Worktrees in a directory another session claims by now are not this session's to write into.
	b, err := os.ReadFile(s.p(layout.SessionClaim(sp.Session.ProjectDir, sp.Session.Name))) //nolint:gosec // layout path
	if err != nil || strings.TrimSpace(string(b)) != owner {
		return fmt.Errorf("session %s: its working directory is not held by %s", id, owner)
	}
	in := sp.Session
	in.ID, in.SpecID = id, c.Spec
	budget := specCopyBudget()
	var errs []error
	for _, w := range wts {
		if err := s.copyFromSpec(ctx, in, w, budget); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// specWorktree is the spec session's worktree of repo (root-relative) and its base commit, from the spec flowd stored
// for it. Its directory is taken from the layout, not from the stored path, and only while the spec session still
// holds its directory: an archived one's name may be another session's by now.
func (s *Supervisor) specWorktree(sp flowdproto.SessionSpec, repo string) (dir, base string, ok bool) {
	if sp.SpecID == "" || sp.SpecID == sp.ID {
		return "", "", false
	}
	other, err := s.readSpec(sp.SpecID)
	if err != nil {
		s.o.Log.Info("spec session's files not copied: no spec of it", "session", sp.ID, "spec", sp.SpecID, "err", err)
		return "", "", false
	}
	if other.Session.ProjectDir != sp.ProjectDir || other.Session.WorkIn != "" {
		return "", "", false
	}
	b, err := os.ReadFile(s.p(layout.SessionClaim(other.Session.ProjectDir, other.Session.Name))) //nolint:gosec // layout path
	if err != nil || strings.TrimSpace(string(b)) != sp.SpecID {
		s.o.Log.Info("spec session's files not copied: its directory is gone", "session", sp.ID, "spec", sp.SpecID)
		return "", "", false
	}
	name, ok := repoDir(repo)
	if !ok {
		return "", "", false
	}
	dir = layout.Worktree(other.Session.ProjectDir, other.Session.Name, name)
	i := slices.IndexFunc(other.Worktrees, func(w flowdproto.WorktreeState) bool { return w.Repo == repo && w.Path == dir })
	if i < 0 {
		return "", "", false
	}
	return dir, other.Worktrees[i].BaseSHA, true
}

// copyChanged copies every file of the worktree src that is untracked (not ignored), changed against HEAD, or changed
// in a commit after base, to the same name in the worktree dst; deletions are not replayed. Both trees are the
// agent's and are opened as os.Roots, so no name or link leads out of them; a file is read only when it is a regular
// file the agent owns outside .git (openServable), and a link is made only when it points inside the tree. One
// failing file is skipped (counted) and the rest go on.
//
// dst is cut from a base fetched now, possibly newer than the spec session's: a whole file written over it would be
// an uncommitted edit reverting what upstream changed since, committed by the builder's next `git add -A`. So a file
// the spec's base holds is copied only while dst's HEAD holds it unchanged, and a file new in the spec session only
// where dst has nothing; the others are kept, dst's version stays.
func (s *Supervisor) copyChanged(ctx context.Context, src, dst, base string, b *copyBudget) (copied, kept []string, skipped int, err error) {
	names, err := s.changedFiles(ctx, src, base)
	if err != nil {
		return nil, nil, 0, err
	}
	if len(names) == 0 {
		return nil, nil, 0, nil
	}
	if base == "" {
		base = "HEAD"
	}
	// Both worktrees share the checkout's object store, and an id is its content anyway: equal ids, same file.
	was, err := s.treeEntries(ctx, src, base, names)
	if err != nil {
		return nil, nil, 0, err
	}
	now, err := s.treeEntries(ctx, dst, "HEAD", names)
	if err != nil {
		return nil, nil, 0, err
	}
	uid := agentFileUID()
	from, err := openOwnedRoot(src, uid)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = from.Close() }()
	to, err := openOwnedRoot(dst, uid)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = to.Close() }()
	var errs []error
	for _, name := range names {
		if !safeRel(name) {
			skipped++
			continue
		}
		if old, tracked := was[name]; tracked {
			if now[name] != old {
				kept = append(kept, name)
				continue
			}
		} else if _, err := to.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			// There, or its parent is a file: upstream added it since, never written over.
			kept = append(kept, name)
			continue
		}
		if b.files <= 0 {
			skipped++
			continue
		}
		ok, err := copyOne(from, to, name, uid, b)
		switch {
		case err != nil:
			skipped++
			if len(errs) < 5 {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		case ok:
			b.files--
			copied = append(copied, name)
		default:
			skipped++
		}
	}
	return copied, kept, skipped, errors.Join(errs...)
}

// treeEntries maps each of names that the commit rev of the worktree dir holds as a file or link to its mode and
// object id; a name it lacks, or holds as a directory, is not in the map.
func (s *Supervisor) treeEntries(ctx context.Context, dir, rev string, names []string) (map[string]string, error) {
	m := make(map[string]string, len(names))
	// Chunked: a thousand long names in one call could pass the kernel's limit on a command line.
	for chunk := range slices.Chunk(names, 200) {
		args := append([]string{"--literal-pathspecs", "ls-tree", "-z", "--full-tree", rev, "--"}, chunk...)
		out, err := s.gitList(ctx, dir, args...)
		if err != nil {
			return nil, err
		}
		for e := range bytes.SplitSeq(out, []byte{0}) {
			// "<mode> <type> <id>\t<name>"
			meta, name, ok := bytes.Cut(e, []byte{'\t'})
			f := strings.Fields(string(meta))
			if !ok || len(f) != 3 || f[1] != "blob" {
				continue
			}
			m[string(name)] = f[0] + " " + f[2]
		}
	}
	return m, nil
}

// changedFiles lists, sorted and once each, the names git reports as new or changed in the worktree dir (untracked
// ones included, ignored ones not), and those changed by commits after base (a spec session commits nothing, but one
// that did anyway keeps that work too). Deleted ones are left out.
func (s *Supervisor) changedFiles(ctx context.Context, dir, base string) ([]string, error) {
	out, err := s.gitList(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames",
		"--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for e := range bytes.SplitSeq(out, []byte{0}) {
		// "XY name": X the index's state, Y the worktree's; D on either side is a deletion.
		if len(e) < 4 || e[2] != ' ' || e[0] == 'D' || e[1] == 'D' {
			continue
		}
		set[string(e[3:])] = true
	}
	if base != "" {
		out, err := s.gitList(ctx, dir, "diff", "--name-only", "-z", "--no-renames", "--diff-filter=d",
			"--ignore-submodules=all", base, "HEAD", "--")
		if err != nil {
			return nil, err
		}
		for e := range bytes.SplitSeq(out, []byte{0}) {
			if len(e) > 0 {
				set[string(e)] = true
			}
		}
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

// gitList runs a git command whose -z output is a list, as the agent, and returns it untrimmed (s.git trims, which
// would eat the leading blank of a porcelain line); an output cut at the limit keeps its whole entries only.
func (s *Supervisor) gitList(ctx context.Context, dir string, args ...string) ([]byte, error) {
	out, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: args, Dir: dir, AsAgent: true,
		Env: []string{"GIT_TERMINAL_PROMPT=0"}, Limit: specCopyListLimit})
	if err != nil {
		return nil, err
	}
	if len(out) > specCopyListLimit {
		out = out[:bytes.LastIndexByte(out[:specCopyListLimit], 0)+1]
	}
	return out, nil
}

// safeRel reports whether name is a clean relative name inside the tree and in no .git.
func safeRel(name string) bool {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for c := range strings.SplitSeq(name, "/") {
		if c == ".." || strings.EqualFold(c, ".git") {
			return false
		}
	}
	return true
}

// copyOne copies name from root from to root to: a regular file with its permission bits, a link only when its target
// stays inside the tree. False without an error for anything else (a directory, a FIFO, a link out) and for a file
// beyond the byte budget, which it then does not touch.
func copyOne(from, to *os.Root, name string, uid int, b *copyBudget) (bool, error) {
	fi, err := from.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // gone since git listed it
	}
	if err != nil {
		return false, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return copyLink(from, to, name)
	}
	if !fi.Mode().IsRegular() {
		return false, nil
	}
	f, fi, err := openServable(from, name, uid)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if fi.Size() > b.bytes {
		return false, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, b.bytes+1))
	if err != nil {
		return false, err
	}
	if int64(len(data)) > b.bytes { // grew since the stat
		return false, nil
	}
	if err := mkdirParents(to, name); err != nil {
		return false, err
	}
	owner, group := -1, -1
	if asRoot() {
		owner, group = layout.AgentUID, layout.AgentGID
	}
	if err := writeInRoot(to, name, string(data), fi.Mode().Perm(), owner, group); err != nil {
		return false, err
	}
	b.bytes -= int64(len(data))
	return true, nil
}

// copyLink makes the link name in to as it is in from, when its target is relative and stays inside the tree outside
// .git; false for any other.
func copyLink(from, to *os.Root, name string) (bool, error) {
	target, err := from.Readlink(name)
	if err != nil {
		return false, err
	}
	if target == "" || path.IsAbs(target) || !safeRel(path.Join(path.Dir(name), target)) {
		return false, nil
	}
	if err := mkdirParents(to, name); err != nil {
		return false, err
	}
	if err := to.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := to.Symlink(target, name); err != nil {
		return false, err
	}
	if asRoot() {
		if err := to.Lchown(name, layout.AgentUID, layout.AgentGID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// mkdirParents makes the missing directories above name in root, the agent's when flowd is root; one that is there
// must be a real directory, not a link.
func mkdirParents(root *os.Root, name string) error {
	dir := path.Dir(name)
	if dir == "." {
		return nil
	}
	parts := strings.Split(dir, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		err := root.Mkdir(p, 0o755)
		if err == nil {
			if asRoot() {
				if err := root.Lchown(p, layout.AgentUID, layout.AgentGID); err != nil {
					return err
				}
			}
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		fi, err := root.Lstat(p)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is a link or not a directory", p)
		}
	}
	return nil
}
