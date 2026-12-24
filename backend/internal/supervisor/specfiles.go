package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Caps on what a build session takes over from its spec session's mocks. A spec session writes a plan and a few
// mock files; a runaway one (a build output or a dependency tree written there) must not fill the disk of every
// session started from it. Files beyond either cap are not copied, which is logged and an error.
const (
	specCopyMaxFiles = 1000
	specCopyMaxBytes = 64 << 20
	// specCopyMaxEntries ends the walk, directories included: a tree with far more files than are copied is not
	// walked to its end. It bounds the entries visited, not one directory's listing, which is read whole.
	specCopyMaxEntries = 10 * specCopyMaxFiles
)

// copyBudget is what is left of the caps for one copy.
type copyBudget struct {
	files int
	bytes int64
}

func specCopyBudget() *copyBudget {
	return &copyBudget{files: specCopyMaxFiles, bytes: specCopyMaxBytes}
}

// errOverBudget is copyOne's answer for a file larger than the bytes the copy has left.
var errOverBudget = errors.New("larger than the bytes the copy has left")

// copyFromSpec copies the mocks (layout.SessionMocks) of the spec session sp.SpecID into those of the session
// directory name of projectDir, the one sp's agent works in: the builder has the mocks the spec session wrote, outside
// every worktree, where no push gate sees them. A file of the same name is replaced; whatever else either scratch
// directory holds is left alone. Never fails a start: a spec session that is gone, of another project or without
// mocks copies nothing, and a failure is logged (and returned, for CopySpecFiles). What is never copied by rule (a
// .git, a link out of the tree, a FIFO) is logged and no failure; a file that could not be read or written, or that
// the caps left behind, is one.
func (s *Supervisor) copyFromSpec(sp flowdproto.SessionSpec, projectDir, name string) error {
	src, ok := s.specMocks(sp)
	if !ok {
		return nil
	}
	if _, err := os.Lstat(s.p(src)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	dst := layout.SessionMocks(projectDir, name)
	// The scratch directory too: a session started before it had one.
	for _, d := range []string{path.Dir(dst), dst} {
		if _, err := mkdirOwnedIn(s.p(path.Dir(d)), path.Base(d)); err != nil {
			s.o.Log.Warn("copying the spec session's files", "session", sp.ID, "spec", sp.SpecID, logging.Err(err))
			return err
		}
	}
	copied, left, cut, err := copyTree(s.p(src), s.p(dst), specCopyBudget())
	if err != nil {
		s.o.Log.Warn("copying the spec session's files", "session", sp.ID, "spec", sp.SpecID, logging.Err(err))
	}
	if len(copied) > 0 || left > 0 {
		s.o.Log.Info("copied the spec session's files", "session", sp.ID, "spec", sp.SpecID, "files", copied,
			"left_by_rule", left)
	}
	if cut > 0 {
		s.o.Log.Warn("spec session's files not copied: beyond the caps", "session", sp.ID, "spec", sp.SpecID,
			"at_least", cut)
		if err == nil {
			err = fmt.Errorf("%d files or more not copied: beyond the caps", cut)
		}
	}
	return err
}

// CopySpecFiles implements flowdproto.API: copyFromSpec from spec session c.Spec into the mocks of the session
// directory session id works in, its own or, for one that works in another session (a build forked from its spec
// session), that one's while it still holds its directory. Under id's unit lock, as a start.
func (s *Supervisor) CopySpecFiles(_ context.Context, id string, c flowdproto.SpecFilesCopy) error {
	if !layout.ValidName(id) || !layout.ValidName(c.Spec) {
		return invalid("session id %q or spec %q", id, c.Spec)
	}
	defer s.lock(layout.HostUnit(id))()
	sp, err := s.readSpec(id)
	if err != nil {
		return err
	}
	owner := id
	if sp.Session.WorkIn != "" {
		other, err := s.readSpec(sp.Session.WorkIn)
		if err != nil {
			return err
		}
		owner, sp = sp.Session.WorkIn, other
	}
	// A directory another session claims by now is not this session's to write into.
	b, err := os.ReadFile(s.p(layout.SessionClaim(sp.Session.ProjectDir, sp.Session.Name))) //nolint:gosec // layout path
	if err != nil || strings.TrimSpace(string(b)) != owner {
		return fmt.Errorf("session %s: its working directory is not held by %s", id, owner)
	}
	in := sp.Session
	in.ID, in.SpecID = id, c.Spec
	return s.copyFromSpec(in, sp.Session.ProjectDir, sp.Session.Name)
}

// specMocks is the mocks directory of sp's spec session (root-relative), from the spec flowd stored for it. Its
// directory is taken from the layout, not from a stored path, and only while the spec session still holds its
// directory: an archived one's name may be another session's by now.
func (s *Supervisor) specMocks(sp flowdproto.SessionSpec) (dir string, ok bool) {
	if sp.SpecID == "" || sp.SpecID == sp.ID {
		return "", false
	}
	other, err := s.readSpec(sp.SpecID)
	if err != nil {
		s.o.Log.Info("spec session's files not copied: no spec of it", "session", sp.ID, "spec", sp.SpecID, logging.Err(err))
		return "", false
	}
	if other.Session.ProjectDir != sp.ProjectDir || other.Session.WorkIn != "" {
		return "", false
	}
	b, err := os.ReadFile(s.p(layout.SessionClaim(other.Session.ProjectDir, other.Session.Name))) //nolint:gosec // layout path
	if err != nil || strings.TrimSpace(string(b)) != sp.SpecID {
		s.o.Log.Info("spec session's files not copied: its directory is gone", "session", sp.ID, "spec", sp.SpecID)
		return "", false
	}
	return layout.SessionMocks(other.Session.ProjectDir, other.Session.Name), true
}

// mkdirOwnedIn makes the directory name in parent, the agent's when flowd is root, and reports whether it was
// missing. parent must be there, a real directory and the agent's (openOwnedRoot): nothing above name is made, so a
// session directory that is gone stays gone. A name that is there must be a real directory, not a link.
func mkdirOwnedIn(parent, name string) (made bool, err error) {
	root, err := openOwnedRoot(parent, agentFileUID())
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir(name, 0o750); err == nil {
		// The mode whatever the umask, as mkdirAgent sets it.
		if err := root.Chmod(name, 0o750); err != nil {
			return true, err
		}
		if asRoot() {
			if err := root.Lchown(name, layout.AgentUID, layout.AgentGID); err != nil {
				return true, err
			}
		}
		return true, nil
	} else if !errors.Is(err, fs.ErrExist) {
		return false, err
	}
	fi, err := root.Lstat(name)
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s in %s is a link or not a directory", name, parent)
	}
	return false, nil
}

// copyTree copies every file of the directory src to the same name below the directory dst, in name order. Both are
// the agent's and are opened as os.Roots, so no name or link leads out of them; a file is read only when it is a
// regular file the agent owns outside .git (openServable), and a link is made only when it points inside the tree.
// left counts what is never copied by rule (a .git, a link out of the tree, a FIFO); cut what the caps left behind: a
// file beyond the bytes left is passed over while a smaller one after it still fits, and the walk ends where the file
// cap or the walk's own (specCopyMaxEntries) is reached, counted once. A file that fails is in err, and the rest go
// on.
func copyTree(src, dst string, b *copyBudget) (copied []string, left, cut int, err error) {
	uid := agentFileUID()
	from, err := openOwnedRoot(src, uid)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = from.Close() }()
	to, err := openOwnedRoot(dst, uid)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = to.Close() }()
	var errs []error
	failed := func(name string, err error) {
		if len(errs) < 5 {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	entries := 0
	// WalkDir reads names and follows no link: a linked directory is an entry, copied as a link or left.
	walkErr := fs.WalkDir(from.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if name == "." {
			return err
		}
		if entries++; entries > specCopyMaxEntries {
			cut++
			return fs.SkipAll
		}
		if err != nil {
			failed(name, err)
			return nil
		}
		if !safeRel(name) {
			left++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if b.files <= 0 {
			cut++
			return fs.SkipAll
		}
		ok, err := copyOne(from, to, name, uid, b)
		switch {
		case errors.Is(err, errOverBudget):
			cut++
		case err != nil:
			failed(name, err)
		case ok:
			b.files--
			copied = append(copied, name)
		default:
			left++
		}
		return nil
	})
	if walkErr != nil {
		errs = append(errs, walkErr)
	}
	return copied, left, cut, errors.Join(errs...)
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
// stays inside the tree. False without an error for anything else (a directory, a FIFO, a link out, a file gone
// since); errOverBudget for a file beyond the byte budget, which it then does not touch.
func copyOne(from, to *os.Root, name string, uid int, b *copyBudget) (bool, error) {
	fi, err := from.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // gone since the walk listed it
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
		return false, errOverBudget
	}
	data, err := io.ReadAll(io.LimitReader(f, b.bytes+1))
	if err != nil {
		return false, err
	}
	if int64(len(data)) > b.bytes { // grew since the stat
		return false, errOverBudget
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
