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

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Caps on what a build session takes over from its spec session's scratch directory. A spec session writes a plan and
// a few mock files; a runaway one (a build output or a dependency tree written there) must not fill the disk of
// every session started from it. Files beyond either cap are skipped and the skip is logged.
const (
	specCopyMaxFiles = 1000
	specCopyMaxBytes = 64 << 20
	// specCopyMaxEntries bounds the walk itself, directories included: a tree of files too large to copy is not read
	// to its end.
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

// copyFromSpec copies the scratch directory (layout.SessionScratch) of the spec session sp.SpecID into dst, the
// scratch directory sp's agent works beside: the builder has the mocks the spec session wrote, outside every
// worktree, where no push gate sees them. A file of the same name is replaced. Never fails a start: a spec session
// that is gone, of another project or without a scratch directory copies nothing, and a failure is logged (and
// returned, for CopySpecFiles).
func (s *Supervisor) copyFromSpec(sp flowdproto.SessionSpec, dst string, b *copyBudget) error {
	src, ok := s.specScratch(sp)
	if !ok {
		return nil
	}
	copied, skipped, err := copyTree(s.p(src), s.p(dst), b)
	if err != nil {
		s.o.Log.Warn("copying the spec session's files", "session", sp.ID, "spec", sp.SpecID, "err", err)
	}
	if len(copied) > 0 {
		s.o.Log.Info("copied the spec session's files", "session", sp.ID, "spec", sp.SpecID, "files", copied)
	}
	if skipped > 0 {
		s.o.Log.Warn("spec session's files not copied", "session", sp.ID, "spec", sp.SpecID, "skipped", skipped)
		if err == nil {
			err = fmt.Errorf("%d files not copied", skipped)
		}
	}
	return err
}

// CopySpecFiles implements flowdproto.API: copyFromSpec from spec session c.Spec into the scratch directory session id
// works beside, its own or, for one that works in another session (a build forked from its spec session), that one's
// while it still holds its directory. Under id's unit lock, as a start.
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
	dst := layout.SessionScratch(sp.Session.ProjectDir, sp.Session.Name)
	// A session started before it had one.
	if err := s.mkdirAgent(s.p(dst)); err != nil {
		return err
	}
	in := sp.Session
	in.ID, in.SpecID = id, c.Spec
	return s.copyFromSpec(in, dst, specCopyBudget())
}

// specScratch is the scratch directory of sp's spec session (root-relative), from the spec flowd stored for it. Its
// directory is taken from the layout, not from a stored path, and only while the spec session still holds its
// directory: an archived one's name may be another session's by now.
func (s *Supervisor) specScratch(sp flowdproto.SessionSpec) (dir string, ok bool) {
	if sp.SpecID == "" || sp.SpecID == sp.ID {
		return "", false
	}
	other, err := s.readSpec(sp.SpecID)
	if err != nil {
		s.o.Log.Info("spec session's files not copied: no spec of it", "session", sp.ID, "spec", sp.SpecID, "err", err)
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
	return layout.SessionScratch(other.Session.ProjectDir, other.Session.Name), true
}

// copyTree copies every file of the directory src to the same name below the directory dst, in name order; a src that
// is not there copies nothing. Both are the agent's and are opened as os.Roots, so no name or link leads out of
// them; a file is read only when it is a regular file the agent owns outside .git (openServable), and a link is made
// only when it points inside the tree. One failing file is skipped (counted) and the rest go on; the walk ends where
// the file cap or the walk's own (specCopyMaxEntries) is reached, counted as one skip.
func copyTree(src, dst string, b *copyBudget) (copied []string, skipped int, err error) {
	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	uid := agentFileUID()
	from, err := openOwnedRoot(src, uid)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = from.Close() }()
	to, err := openOwnedRoot(dst, uid)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = to.Close() }()
	var errs []error
	entries := 0
	// WalkDir reads names and follows no link: a linked directory is an entry, copied as a link or skipped.
	walkErr := fs.WalkDir(from.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if name == "." {
			return err
		}
		if entries++; entries > specCopyMaxEntries {
			skipped++
			return fs.SkipAll
		}
		if err != nil || !safeRel(name) {
			skipped++
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if b.files <= 0 {
			skipped++
			return fs.SkipAll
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
		return nil
	})
	if walkErr != nil {
		errs = append(errs, walkErr)
	}
	return copied, skipped, errors.Join(errs...)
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
