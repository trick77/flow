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
	"syscall"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Attachments live beside the session's log (layout.AttachmentsDir), a directory the agent owns: the host writes
// events.jsonl there. Every step goes through an os.Root on the work volume's log directory, and every name flowd
// writes, renames or reads is checked with Lstat first, so a link the agent plants is refused, never followed out.

// Names below the session's log directory, relative to it.
var (
	attachmentsRel = path.Base(layout.AttachmentsDir("x"))
	pendingRel     = attachmentsRel + "/" + path.Base(path.Dir(layout.AttachmentPendingFile("x", "y")))
)

func committedRel(id string) string   { return attachmentsRel + "/" + id }
func pendingFileRel(id string) string { return pendingRel + "/" + id }

// PutAttachment implements flowdproto.API: the image is written to layout.AttachmentPendingFile, agent-owned 0640,
// replacing a pending one of that id atomically. A committed one (layout.AttachmentFile) is never replaced: its info
// is returned as it is. The session must be one flowd knows (its spec).
func (s *Supervisor) PutAttachment(_ context.Context, sessionID, attachmentID string,
	data []byte) (flowdproto.AttachmentInfo, error) {
	if err := checkAttachmentNames(sessionID, attachmentID); err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	if len(data) == 0 || len(data) > flowdproto.MaxAttachment {
		return flowdproto.AttachmentInfo{}, invalid("attachment %s: %d bytes, want 1 to %d", attachmentID, len(data),
			flowdproto.MaxAttachment)
	}
	mediaType, ok := flowdproto.AttachmentType(data)
	if !ok {
		return flowdproto.AttachmentInfo{}, invalid("attachment %s: not a PNG, JPEG, GIF or WebP image", attachmentID)
	}
	defer s.lock(attachmentsLock(sessionID))()
	if _, err := s.readSpec(sessionID); err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	root, err := s.openLogRoot(sessionID)
	if err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.Lstat(committedRel(attachmentID)); err == nil {
		b, err := readAttachment(root, attachmentID)
		if err != nil {
			return flowdproto.AttachmentInfo{}, invalid("attachment %s already committed, unreadable", attachmentID)
		}
		t, _ := flowdproto.AttachmentType(b)
		return flowdproto.AttachmentInfo{MediaType: t, Size: int64(len(b))}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return flowdproto.AttachmentInfo{}, err
	}
	s.pruneIn(root, sessionID)
	n, repeat, err := countPending(root, attachmentID)
	if err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	if !repeat && n >= flowdproto.MaxPendingAttachments {
		return flowdproto.AttachmentInfo{}, invalid("session %s holds %d unsent attachments, at most %d", sessionID, n,
			flowdproto.MaxPendingAttachments)
	}
	if err := stageAttachment(root, attachmentID, data); err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	return flowdproto.AttachmentInfo{MediaType: mediaType, Size: int64(len(data))}, nil
}

// countPending counts the session's pending attachments (temp files of a failed put left aside) and reports whether
// id is one of them.
func countPending(root *os.Root, id string) (n int, has bool, err error) {
	fi, err := root.Lstat(pendingRel)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !fi.IsDir() {
		return 0, false, fmt.Errorf("%s is not a directory", pendingRel)
	}
	dir, err := root.Open(pendingRel)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return 0, false, err
	}
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}
		n++
		has = has || name == id
	}
	return n, has, nil
}

// stageAttachment writes data to the pending file of id: a new file (O_EXCL), chowned through its descriptor and
// renamed over the name, so a reader sees the old bytes or the new.
func stageAttachment(root *os.Root, id string, data []byte) error {
	privileged := asRoot()
	for _, dir := range []string{attachmentsRel, pendingRel} {
		if err := agentDirIn(root, dir, privileged); err != nil {
			return err
		}
	}
	tmp := pendingRel + "/.tmp-" + id
	_ = root.Remove(tmp) // one a failed put left; puts of a session are serialised
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	err = f.Chmod(0o640)
	if err == nil && privileged {
		err = f.Chown(layout.AgentUID, layout.AgentGID)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, pendingFileRel(id))
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// agentDirIn makes dir below root a directory with mode 0750, the agent's when flowd is root; a link or anything
// else at its place is refused.
func agentDirIn(root *os.Root, dir string, privileged bool) error {
	if err := root.Mkdir(dir, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := root.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if privileged {
		if err := root.Lchown(dir, layout.AgentUID, layout.AgentGID); err != nil {
			return err
		}
	}
	return root.Chmod(dir, 0o750)
}

// Attachment implements flowdproto.API: a committed attachment's bytes. It needs no host and no spec, so an archived
// session's images stay readable. A missing, pending, linked or non-image file is ErrNotFound alike.
func (s *Supervisor) Attachment(_ context.Context, sessionID, attachmentID string) ([]byte, error) {
	if err := checkAttachmentNames(sessionID, attachmentID); err != nil {
		return nil, err
	}
	notFound := fmt.Errorf("%w: attachment %s of session %s", flowdproto.ErrNotFound, attachmentID, sessionID)
	root, err := s.openLogRoot(sessionID)
	if err != nil {
		return nil, notFound
	}
	defer func() { _ = root.Close() }()
	b, err := readAttachment(root, attachmentID)
	if err != nil {
		return nil, notFound
	}
	return b, nil
}

// readAttachment reads the committed attachment id: a regular file with one link, reached through a real
// directory, at most MaxAttachment bytes, an image by its bytes. The name is checked with Lstat and the opened file
// must be the one checked, so a link planted at either place is never followed.
func readAttachment(root *os.Root, id string) ([]byte, error) {
	dir, err := root.Lstat(attachmentsRel)
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() {
		return nil, errors.New("attachments is not a directory")
	}
	name := committedRel(id)
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	got, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, got) || !got.Mode().IsRegular() {
		return nil, errors.New("file changed under the read")
	}
	if st, ok := got.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		return nil, errors.New("a hard link")
	}
	b, err := io.ReadAll(io.LimitReader(f, flowdproto.MaxAttachment+1))
	if err != nil {
		return nil, err
	}
	if len(b) > flowdproto.MaxAttachment {
		return nil, errors.New("too large")
	}
	if _, ok := flowdproto.AttachmentType(b); !ok {
		return nil, errors.New("not an image")
	}
	return b, nil
}

// commitAttachments makes the pending attachments a message.send references committed, before the command reaches
// the host: one committed already is fine (a resent command), one never uploaded refuses the command. moved lists the
// ids this call moved from pending, also when it fails part way, so the caller can move them back (uncommit). Every
// id is checked and the files' sizes summed against MaxAttachmentsTotal before anything moves.
func (s *Supervisor) commitAttachments(sessionID string, atts []event.Attachment) (moved []string, err error) {
	if len(atts) > flowdproto.MaxAttachments {
		return nil, invalid("%d attachments, at most %d", len(atts), flowdproto.MaxAttachments)
	}
	for _, a := range atts {
		if err := checkAttachmentNames(sessionID, a.ID); err != nil {
			return nil, err
		}
	}
	defer s.lock(attachmentsLock(sessionID))()
	root, err := s.openLogRoot(sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var toMove []string
	var total int64
	seen := make(map[string]bool, len(atts))
	for _, a := range atts {
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		if fi, err := root.Lstat(committedRel(a.ID)); err == nil {
			if !fi.Mode().IsRegular() {
				return nil, invalid("attachment %s is not a file", a.ID)
			}
			total += fi.Size()
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		fi, err := root.Lstat(pendingFileRel(a.ID))
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.Mode().IsRegular()) {
			return nil, invalid("attachment %s not uploaded", a.ID)
		}
		if err != nil {
			return nil, err
		}
		total += fi.Size()
		toMove = append(toMove, a.ID)
	}
	if total > flowdproto.MaxAttachmentsTotal {
		return nil, invalid("attachments of %d bytes together, at most %d", total, flowdproto.MaxAttachmentsTotal)
	}
	for _, id := range toMove {
		if err := root.Rename(pendingFileRel(id), committedRel(id)); err != nil {
			return moved, err
		}
		moved = append(moved, id)
	}
	return moved, nil
}

// dropPendingAttachments removes the session's whole pending directory, whatever its age: an archived session sends
// no message that could commit one. Committed ones stay with the log. A failure is logged.
func (s *Supervisor) dropPendingAttachments(sessionID string) {
	defer s.lock(attachmentsLock(sessionID))()
	dir := path.Dir(layout.AttachmentPendingFile(sessionID, "x"))
	// The log directory is the agent's: never through a link it planted on the way.
	if err := removeTreeNoFollow(s.o.Root, dir); err != nil {
		s.o.Log.Warn("archive: pending attachments not removed", "session", sessionID, "err", err)
	}
}

// uncommitAttachments moves ids a commitAttachments call moved back to pending: the command that committed them did
// not reach the host, so no event references them and the pending prune may remove them again. Best effort; a
// failure is logged. Two concurrent sends naming one pending id could race here; the UI gives every message its own ids.
func (s *Supervisor) uncommitAttachments(sessionID string, ids []string) {
	if len(ids) == 0 {
		return
	}
	defer s.lock(attachmentsLock(sessionID))()
	root, err := s.openLogRoot(sessionID)
	if err != nil {
		s.o.Log.Warn("attachments not moved back to pending", "session", sessionID, "err", err)
		return
	}
	defer func() { _ = root.Close() }()
	for _, id := range ids {
		if err := root.Rename(committedRel(id), pendingFileRel(id)); err != nil {
			s.o.Log.Warn("attachment not moved back to pending", "session", sessionID, "attachment", id, "err", err)
		}
	}
}

// pruneAttachments removes the session's pending attachments older than AttachmentPendingAge; failures are logged.
func (s *Supervisor) pruneAttachments(sessionID string) {
	if !layout.ValidName(sessionID) {
		return
	}
	defer s.lock(attachmentsLock(sessionID))()
	root, err := s.openLogRoot(sessionID)
	if err != nil {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			s.o.Log.Warn("pending attachments not pruned", "session", sessionID, "err", err)
		}
		return
	}
	defer func() { _ = root.Close() }()
	s.pruneIn(root, sessionID)
}

// pruneIn is pruneAttachments on an open log directory; callers hold the session's attachments lock.
func (s *Supervisor) pruneIn(root *os.Root, sessionID string) {
	fi, err := root.Lstat(pendingRel)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil && !fi.IsDir() {
		err = fmt.Errorf("%s is not a directory", pendingRel)
	}
	var entries []fs.DirEntry
	if err == nil {
		var dir *os.File
		if dir, err = root.Open(pendingRel); err == nil {
			entries, err = dir.ReadDir(-1)
			_ = dir.Close()
		}
	}
	if err != nil {
		s.o.Log.Warn("pending attachments not pruned", "session", sessionID, "err", err)
		return
	}
	cutoff := time.Now().Add(-flowdproto.AttachmentPendingAge)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := root.Remove(pendingRel + "/" + e.Name()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.o.Log.Warn("pending attachment not pruned", "session", sessionID, "file", e.Name(), "err", err)
		}
	}
}

// openLogRoot opens the session's log directory as an os.Root, reached through an os.Root on layout.Logs: the
// directory is the agent's, and a link at its name must not lead flowd off the work volume's logs. A missing one is
// ErrNotFound.
func (s *Supervisor) openLogRoot(sessionID string) (*os.Root, error) {
	logs, err := os.OpenRoot(s.p(layout.Logs))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
		}
		return nil, err
	}
	defer func() { _ = logs.Close() }()
	name := path.Base(layout.SessionLogDir(sessionID))
	fi, err := logs.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("session log directory %s is not a directory", name)
	}
	return logs.OpenRoot(name)
}

func checkAttachmentNames(sessionID, attachmentID string) error {
	if !layout.ValidName(sessionID) {
		return invalid("session id %q", sessionID)
	}
	if !layout.ValidName(attachmentID) {
		return invalid("attachment id %q", attachmentID)
	}
	return nil
}

// attachmentsLock serialises a session's attachment writes, commits and prunes.
func attachmentsLock(sessionID string) string { return "attachments:" + sessionID }
