package supervisor

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/layout"
)

// Paths flowd (root) creates, writes, renames or reads below the work and home volumes pass through directories the
// agent owns (work/<proj>, sessions/<id>, cache/<x>): the agent can rename such a directory and put a link in its
// place. Every such operation follows no link in any component below the volume's root (root's): the target's parent
// is opened without following links (openRootNoFollow), and only its last name is acted on through that directory.
// Staying inside the volume is not enough: the volumes hold root's own directories too (the session claims in
// session-dirs, the janitor's trash), and a link work/<proj> -> ../session-dirs would have root create or write
// agent-owned entries there. No path flowd builds there legitimately holds a link.

// errPlantedPath marks a path the no-follow openers refuse because a link or something that is no directory sits
// where they need a directory (openRootNoFollow, removeTreeNoFollow, anchor): flowd made neither there, so the path
// holds nothing of flowd's. A caller that only reads or removes treats it like a path that is not there; one that
// starts or ensures a session fails on it.
var errPlantedPath = errors.New("a link or a non-directory on the way")

// anchoredVolumes are the root-owned volumes an agent-owned path is anchored at.
var anchoredVolumes = []string{layout.WorkVolume, layout.HomeVolume}

// volumeOf names the volume p lies below and p relative to it (slash form); ok is false for a path below no volume,
// or the volume itself.
func (s *Supervisor) volumeOf(p string) (vol, rel string, ok bool) {
	for _, v := range anchoredVolumes {
		vol := s.p(v)
		if rel, ok := relBelow(vol, p); ok {
			return vol, rel, true
		}
	}
	return "", "", false
}

// relBelow is p relative to vol (slash form); ok is false for a path not below vol, or vol itself.
func relBelow(vol, p string) (rel string, ok bool) {
	r, err := filepath.Rel(vol, p)
	if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(r), true
}

// anchor opens the directory holding p as an *os.Root, no link followed below p's volume, and returns p's last name
// in it; ok is false (no root, no error) for a path below no volume, or the volume itself. The caller closes root.
// A link among p's parents fails with an error naming the parent (errPlantedPath).
func (s *Supervisor) anchor(p string) (root *os.Root, name string, ok bool, err error) {
	vol, _, ok := s.volumeOf(p)
	if !ok {
		return nil, "", false, nil
	}
	return anchorBelow(vol, p)
}

// anchorBelow is anchor for the one volume vol: ok is false (no root, no error) for a path not below vol, or vol
// itself.
func anchorBelow(vol, p string) (root *os.Root, name string, ok bool, err error) {
	rel, ok := relBelow(vol, p)
	if !ok {
		return nil, "", false, nil
	}
	parent, name := path.Dir(rel), path.Base(rel)
	if parent == "." {
		root, err = os.OpenRoot(vol)
	} else {
		root, err = openRootNoFollow(vol, parent)
	}
	if err != nil {
		return nil, "", true, fmt.Errorf("opening %s without following a link: %w", filepath.Dir(p), err)
	}
	return root, name, true, nil
}

// mustAnchor is anchor for a path that always lies below a volume (layout's session and work paths).
func (s *Supervisor) mustAnchor(p string) (*os.Root, string, error) {
	root, name, ok, err := s.anchor(p)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", fmt.Errorf("%s lies below no volume", p)
	}
	return root, name, nil
}

// rootRel is p relative to the supervisor's root, the form removeTreeNoFollow takes.
func (s *Supervisor) rootRel(p string) (string, error) {
	base := s.o.Root
	if base == "" {
		base = "/"
	}
	r, err := filepath.Rel(base, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s lies outside the root", p)
	}
	return filepath.ToSlash(r), nil
}

// renameAnchored renames from to to, two names in one directory below a volume, through that directory (anchor).
func (s *Supervisor) renameAnchored(from, to string) error {
	if filepath.Dir(from) != filepath.Dir(to) {
		return fmt.Errorf("%s and %s lie in different directories", from, to)
	}
	root, name, err := s.mustAnchor(from)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.Rename(name, filepath.Base(to))
}

// writeAnchored writes content to p through its directory (anchor): a new file (O_EXCL, so never a planted name)
// beside p, its mode and owner (uid >= 0) set through the descriptor, renamed over p, so a link or hard link at p
// is replaced, never written through.
func (s *Supervisor) writeAnchored(p, content string, mode fs.FileMode, uid, gid int) error {
	root, name, err := s.mustAnchor(p)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return writeInRoot(root, name, content, mode, uid, gid)
}

// writeInRoot writes content to name in root (a slash path below it): a new file (O_EXCL) beside it, its mode and
// owner (uid >= 0) set through the descriptor, renamed over name, so a link or hard link at name is replaced, never
// written through, and a reader sees the old bytes or the new.
func writeInRoot(root *os.Root, name, content string, mode fs.FileMode, uid, gid int) error {
	var (
		f   *os.File
		tmp string
		err error
	)
	for range 10 {
		tmp = path.Join(path.Dir(name), ".tmp-"+rand.Text())
		f, err = root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return err
	}
	err = f.Chmod(mode)
	if err == nil && uid >= 0 {
		err = f.Chown(uid, gid)
	}
	if err == nil {
		_, err = f.WriteString(content)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// openLeafNoFollow opens name, one component, in the directory dir with flag and O_NOFOLLOW, relative to dir's
// descriptor: a link at name fails the open (ELOOP). os.Root.OpenFile would follow such a link inside dir.
func openLeafNoFollow(dir *os.Root, name string, flag int) (*os.File, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	rc, err := d.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd, oerr := -1, error(nil)
	if err := rc.Control(func(dfd uintptr) {
		fd, oerr = unix.Openat(int(dfd), name, flag|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}); err != nil {
		return nil, err
	}
	if oerr != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: oerr}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// mkdirNoFollow makes the directory rel (slash form) below the volume vol, one component at a time: each missing
// one is made in the directory reached so far (parents with parentMode, the last with mode), and each is checked to
// be a directory, not a link, before it is entered; the descriptor entered must be the directory checked, so a link
// swapped in between is refused too. The last component is opened the same way (O_DIRECTORY, no link followed) and
// must be the directory checked; a mode is set through that descriptor when this call made it (umask-proof), and last
// gets the descriptor for what the caller does to it (a chown); it is closed afterwards.
func mkdirNoFollow(vol, rel string, parentMode, mode fs.FileMode, last func(*os.File) error) error {
	cur, err := os.OpenRoot(vol)
	if err != nil {
		return err
	}
	defer func() { _ = cur.Close() }()
	parts := strings.Split(rel, "/")
	for i, c := range parts {
		at := filepath.Join(vol, filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		m := parentMode
		if i == len(parts)-1 {
			m = mode
		}
		merr := cur.Mkdir(c, m)
		if merr != nil && !errors.Is(merr, fs.ErrExist) {
			return merr
		}
		fi, err := cur.Lstat(c)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("%s is a link or not a directory", at)
		}
		if i == len(parts)-1 {
			return mkdirLeaf(cur, c, at, fi, merr == nil, m, last)
		}
		next, err := cur.OpenRoot(c)
		if err != nil {
			return err
		}
		nfi, err := next.Stat(".")
		if err != nil || !os.SameFile(fi, nfi) {
			_ = next.Close()
			if err == nil {
				err = fmt.Errorf("%s was replaced while entered", at)
			}
			return err
		}
		_ = cur.Close()
		cur = next
	}
	return nil
}

// mkdirLeaf is mkdirNoFollow's last component name in parent (at its full path for errors, fi its Lstat): opened
// without following a link, it must be the directory fi found; made says this call made it, so mode is set.
func mkdirLeaf(parent *os.Root, name, at string, fi fs.FileInfo, made bool, mode fs.FileMode,
	last func(*os.File) error) error {
	f, err := openLeafNoFollow(parent, name, os.O_RDONLY|syscall.O_DIRECTORY)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("%s is a link or not a directory", at)
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	ffi, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(fi, ffi) {
		return fmt.Errorf("%s was replaced while opened", at)
	}
	if made {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	return last(f)
}

// eventLogReader is the reader of session id's event log. The log and its directory are the agent's: the file is
// opened through openEventLog, never through a link.
func (s *Supervisor) eventLogReader(id string) *eventlog.Reader {
	p := s.p(layout.EventLog(id))
	return eventlog.NewReaderOpen(p, func() (*os.File, error) { return s.openEventLog(id, p) })
}

// errEventLog marks an event log flowd refuses to read; its text is fixed, never content of the file.
var errEventLog = errors.New("not a readable event log")

// openEventLog opens the event log p of session id for reading as root: its directory through anchor (no link in
// any component below the volume), the file itself with O_NOFOLLOW (a link at its name fails the open) and
// O_NONBLOCK (a FIFO does not block the reader), and only a regular file with no second name is returned (a hard
// link could name any file root can read; checkEventLog). A missing file or directory, or a file removed since the
// open, is os.ErrNotExist, a log not there yet.
func (s *Supervisor) openEventLog(id, p string) (*os.File, error) {
	root, name, err := s.mustAnchor(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	lfi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if lfi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("event log of session %s: %w: a link", id, errEventLog)
	}
	f, err := openLeafNoFollow(root, name, os.O_RDONLY|syscall.O_NONBLOCK)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("event log of session %s: %w: a link", id, errEventLog)
	}
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		err = checkEventLog(id, lfi, fi)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// checkEventLog judges an opened event log by its descriptor's fi (lfi: the Lstat before the open): the file the
// Lstat found, a regular file, with no second name. One with no name left was removed since the open:
// os.ErrNotExist, a log not there.
func checkEventLog(id string, lfi, fi fs.FileInfo) error {
	refuse := func(class string) error {
		return fmt.Errorf("event log of session %s: %w: %s", id, errEventLog, class)
	}
	switch {
	case !os.SameFile(lfi, fi):
		return refuse("replaced while opened")
	case !fi.Mode().IsRegular():
		return refuse("not a regular file")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !ok || st.Nlink > 1:
		return refuse("a hard link")
	case st.Nlink == 0:
		return fmt.Errorf("event log of session %s: %w", id, os.ErrNotExist)
	}
	return nil
}
