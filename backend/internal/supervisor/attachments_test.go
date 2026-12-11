package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

var (
	testPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 56)...)
	testGIF = append([]byte("GIF89a"), bytes.Repeat([]byte{2}, 42)...)
)

func attachmentAt(r *rig, id string) string {
	return filepath.Join(r.root, layout.AttachmentFile("s1", id))
}

func pendingAt(r *rig, id string) string {
	return filepath.Join(r.root, layout.AttachmentPendingFile("s1", id))
}

func sendWith(t *testing.T, r *rig, msgID string, ids ...string) error {
	t.Helper()
	m := event.MessageSend{MessageID: msgID, Text: "look", Origin: event.MessageOriginUser}
	for _, id := range ids {
		m.Attachments = append(m.Attachments, event.Attachment{ID: id, Name: id + ".png", MediaType: "image/png",
			Size: int64(len(testPNG))})
	}
	_, err := r.api.Command(context.Background(), command(t, msgID, event.CmdMessageSend, m))
	return err
}

func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p) //nolint:gosec // test path
	if err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	return b
}

// Refusals write nothing.
func TestPutAttachment_refusals(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for _, c := range []struct {
		name, session, id string
		data              []byte
		want              error
	}{
		{"empty", "s1", "a1", nil, flowdproto.ErrInvalid},
		{"too large", "s1", "a1", append(bytes.Clone(testPNG), make([]byte, flowdproto.MaxAttachment)...),
			flowdproto.ErrInvalid},
		{"not an image", "s1", "a1", []byte("<html><script>alert(1)</script></html>"), flowdproto.ErrInvalid},
		{"svg", "s1", "a1", []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`),
			flowdproto.ErrInvalid},
		{"bad id", "s1", ".pending", testPNG, flowdproto.ErrInvalid},
		{"upper id", "s1", "A1", testPNG, flowdproto.ErrInvalid},
		{"bad session", "S1", "a1", testPNG, flowdproto.ErrInvalid},
		{"unknown session", "nobody", "a1", testPNG, flowdproto.ErrNotFound},
	} {
		if _, err := r.api.PutAttachment(ctx, c.session, c.id, c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.AttachmentsDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused put left the attachments directory: %v", err)
	}
	// Exactly the limit is taken.
	full := append(bytes.Clone(testPNG), make([]byte, flowdproto.MaxAttachment-len(testPNG))...)
	if info, err := r.api.PutAttachment(ctx, "s1", "full", full); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: flowdproto.MaxAttachment}) {
		t.Errorf("put at the limit: %+v, %v", info, err)
	}
}

// A put is pending, a repeat replaces it, a message.send commits it before the host sees it; a later put of the id
// keeps the committed bytes, and a resend or a second message referencing it is fine.
func TestAttachment_pendingAndCommit(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if info, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: int64(len(testPNG))}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	if !bytes.Equal(fileBytes(t, pendingAt(r, "a1")), testPNG) {
		t.Fatal("pending file differs from the put")
	}
	if fi, err := os.Lstat(pendingAt(r, "a1")); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("pending file: %v, %v", fi.Mode(), err)
	}
	for _, d := range []string{filepath.Dir(pendingAt(r, "a1")), filepath.Dir(attachmentAt(r, "a1"))} {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
			t.Errorf("%s: %v, %v, want a directory 0750", d, fi.Mode(), err)
		}
	}
	if _, err := r.api.Attachment(ctx, "s1", "a1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read of a pending attachment: %v", err)
	}
	if info, err := r.api.PutAttachment(ctx, "s1", "a1", testGIF); err != nil || info.MediaType != "image/gif" {
		t.Fatalf("repeat put: %+v, %v", info, err)
	}
	if !bytes.Equal(fileBytes(t, pendingAt(r, "a1")), testGIF) {
		t.Fatal("a repeat put did not replace the pending file")
	}
	if entries, _ := os.ReadDir(filepath.Dir(pendingAt(r, "a1"))); len(entries) != 1 {
		t.Errorf("%d entries pending, want 1 (no temp files left)", len(entries))
	}
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pendingAt(r, "a1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending file left after the commit: %v", err)
	}
	got, err := r.api.Attachment(ctx, "s1", "a1")
	if err != nil || !bytes.Equal(got, testGIF) {
		t.Fatalf("read after the commit: %d bytes, %v", len(got), err)
	}
	// A put after the commit never replaces it.
	if info, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "image/gif", Size: int64(len(testGIF))}) {
		t.Errorf("put after the commit: %+v, %v", info, err)
	}
	if !bytes.Equal(fileBytes(t, attachmentAt(r, "a1")), testGIF) {
		t.Error("a put after the commit replaced the committed bytes")
	}
	if _, err := os.Lstat(pendingAt(r, "a1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a put after the commit left a pending file: %v", err)
	}
	collect(t, r.api, 0, kindIs(event.KindMessageUser))
	// The same command again and a second message referencing it: both commit nothing new and are fine.
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Errorf("resend: %v", err)
	}
	if err := sendWith(t, r, "m2", "a1"); err != nil {
		t.Errorf("second message: %v", err)
	}
}

// A message.send referencing an id never uploaded, too many ids or a bad one is refused before the host sees it.
func TestCommand_attachmentRefusals(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	many := make([]string, flowdproto.MaxAttachments+1)
	for i := range many {
		many[i] = "a1"
	}
	for _, ids := range [][]string{{"a1", "never"}, many, {"a1", "../x"}} {
		if err := sendWith(t, r, "m1", ids...); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("send with %v: %v, want invalid", ids, err)
		}
	}
	for _, e := range logOf(t, r, "s1") {
		if e.Kind == event.KindMessageUser || e.Kind == event.KindTurnStarted || e.Kind == event.KindMessageQueued {
			t.Errorf("a refused message reached the host: %s", e.Kind)
		}
	}
}

// Pending attachments older than AttachmentPendingAge go on the next put and on every stop; committed ones stay.
func TestAttachment_prune(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for _, id := range []string{"old", "new", "kept"} {
		if _, err := r.api.PutAttachment(ctx, "s1", id, testPNG); err != nil {
			t.Fatal(err)
		}
	}
	if err := sendWith(t, r, "m1", "kept"); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-flowdproto.AttachmentPendingAge - time.Hour)
	for _, p := range []string{pendingAt(r, "old"), attachmentAt(r, "kept")} {
		if err := os.Chtimes(p, stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "another", testPNG); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pendingAt(r, "old")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an old pending attachment survived a put: %v", err)
	}
	if _, err := os.Lstat(pendingAt(r, "new")); err != nil {
		t.Errorf("a fresh pending attachment went: %v", err)
	}
	if err := os.Chtimes(pendingAt(r, "new"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pendingAt(r, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an old pending attachment survived the stop: %v", err)
	}
	if _, err := os.Lstat(pendingAt(r, "another")); err != nil {
		t.Errorf("a fresh pending attachment went on the stop: %v", err)
	}
	if _, err := r.api.Attachment(ctx, "s1", "kept"); err != nil {
		t.Errorf("an old committed attachment went: %v", err)
	}
}

// A committed attachment stays readable after an archive, with no host and the session's directory gone; the
// archive drops the pending ones. DropSessionLog then removes the committed ones with the log directory.
func TestAttachment_goneAfterArchive(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	// A fresh upload no message used goes with the archive, whatever its age.
	if _, err := r.api.PutAttachment(ctx, "s1", "unsent", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	got, err := r.api.Attachment(ctx, "s1", "a1")
	if err != nil || !bytes.Equal(got, testPNG) {
		t.Errorf("read after the archive: %d bytes, %v", len(got), err)
	}
	if _, err := os.Lstat(filepath.Dir(pendingAt(r, "unsent"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending directory left after the archive: %v", err)
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Fatal(err)
	}
	if got, err := r.api.Attachment(ctx, "s1", "a1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read after the drop of the log: %d bytes, %v, want ErrNotFound", len(got), err)
	}
}

// A plain stop keeps a fresh pending upload (only the 24 h prune applies).
func TestAttachment_stopKeepsFreshPending(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	checkPending(t, r, "after a stop", []string{"a1"}, nil)
}

// A session holds at most MaxPendingAttachments unsent uploads; a repeat of one of them is fine, and a commit makes
// room.
func TestPutAttachment_pendingLimit(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for i := range flowdproto.MaxPendingAttachments {
		if _, err := r.api.PutAttachment(ctx, "s1", "p"+strconv.Itoa(i), testPNG); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "over", testPNG); !errors.Is(err, flowdproto.ErrInvalid) ||
		!strings.Contains(err.Error(), strconv.Itoa(flowdproto.MaxPendingAttachments)) {
		t.Errorf("put beyond the limit: %v", err)
	}
	if _, err := os.Lstat(pendingAt(r, "over")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused put left a file: %v", err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "p0", testGIF); err != nil {
		t.Errorf("repeat at the limit: %v", err)
	}
	if err := sendWith(t, r, "m1", "p0"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "over", testPNG); err != nil {
		t.Errorf("put after a commit made room: %v", err)
	}
}

// A message whose attachments' real sizes sum above MaxAttachmentsTotal is refused and nothing moves.
func TestCommand_attachmentsTotal(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	big := append(bytes.Clone(testPNG), make([]byte, flowdproto.MaxAttachment-len(testPNG))...)
	var ids []string
	for i := range 6 {
		id := "b" + strconv.Itoa(i)
		ids = append(ids, id)
		if _, err := r.api.PutAttachment(ctx, "s1", id, big); err != nil {
			t.Fatal(err)
		}
	}
	if err := sendWith(t, r, "m1", ids...); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("six at the limit: %v, want invalid", err)
	}
	checkPending(t, r, "after the refusal", ids, nil)
	if err := sendWith(t, r, "m2", ids[:5]...); err != nil {
		t.Errorf("five at the limit: %v", err)
	}
	checkPending(t, r, "after five", ids[5:], ids[:5])
}

// A link the agent planted at the attachments directory or at a committed file is never followed: a put fails and
// writes nothing where it points, a read is not found.
func TestAttachment_plantedLinks(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	// A link at a committed file, to an image outside.
	outsideFile := filepath.Join(t.TempDir(), "img.png")
	if err := os.WriteFile(outsideFile, testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, attachmentAt(r, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.Attachment(ctx, "s1", "linked"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read through a linked file: %v", err)
	}
	// A link at the committed file to another committed one inside the directory too.
	if err := os.Symlink("a1", attachmentAt(r, "inside")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.Attachment(ctx, "s1", "inside"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read through a link inside: %v", err)
	}
	// A link at the attachments directory itself.
	dir := filepath.Join(r.root, layout.AttachmentsDir("s1"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "a2"), testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "a3", testPNG); err == nil {
		t.Error("put through a linked attachments directory succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Errorf("%d entries where the link points, want the 1 planted", len(entries))
	}
	if _, err := r.api.Attachment(ctx, "s1", "a2"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read through a linked attachments directory: %v", err)
	}
}

// The GET route answers the detected type, nosniff and no-store; the supervisor refuses bad names below HTTP too.
func TestAttachment_routeAndNames(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testGIF); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.URL+"/v1/sessions/s1/attachments/a1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/gif" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" ||
		!bytes.Equal(body, testGIF) {
		t.Errorf("GET: %d, headers %v, %d bytes", resp.StatusCode, resp.Header, len(body))
	}
	s := New(Options{Root: r.root, Log: slog.New(slog.DiscardHandler)})
	refused := func(err error) bool {
		var ce *codeError
		return errors.As(err, &ce) && ce.code == flowdproto.CodeInvalid
	}
	for _, c := range [][2]string{{"s1", ""}, {"s1", "."}, {"s1", ".."}, {"s1", "../escape"}, {"s1", "a/b"},
		{"", "a1"}, {"..", "a1"}} {
		if _, err := s.PutAttachment(ctx, c[0], c[1], testPNG); !refused(err) {
			t.Errorf("put %q/%q: %v", c[0], c[1], err)
		}
		if _, err := s.Attachment(ctx, c[0], c[1]); !refused(err) {
			t.Errorf("get %q/%q: %v", c[0], c[1], err)
		}
		if _, err := s.commitAttachments(c[0], []event.Attachment{{ID: c[1]}}); !refused(err) {
			t.Errorf("commit %q/%q: %v", c[0], c[1], err)
		}
	}
}

func sendAs(t *testing.T, r *rig, cmdID, msgID string, ids ...string) error {
	t.Helper()
	m := event.MessageSend{MessageID: msgID, Text: "look", Origin: event.MessageOriginUser}
	for _, id := range ids {
		m.Attachments = append(m.Attachments, event.Attachment{ID: id, Name: id + ".png", MediaType: "image/png",
			Size: int64(len(testPNG))})
	}
	c, err := event.NewCommand(cmdID, "s1", event.CmdMessageSend, m)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.api.Command(context.Background(), c)
	return err
}

func checkPending(t *testing.T, r *rig, what string, pending, committed []string) {
	t.Helper()
	for _, id := range pending {
		if _, err := os.Lstat(pendingAt(r, id)); err != nil {
			t.Errorf("%s: %s not pending: %v", what, id, err)
		}
		if _, err := os.Lstat(attachmentAt(r, id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %s still committed: %v", what, id, err)
		}
	}
	for _, id := range committed {
		if _, err := os.Lstat(attachmentAt(r, id)); err != nil {
			t.Errorf("%s: %s not committed: %v", what, id, err)
		}
		if _, err := os.Lstat(pendingAt(r, id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %s pending too: %v", what, id, err)
		}
	}
}

// A message the host refuses moves the attachments it committed back to pending, never ones an earlier message
// committed; the same message sent again commits them.
func TestCommand_hostRefusalUncommits(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for _, id := range []string{"a1", "a2", "a3"} {
		if _, err := r.api.PutAttachment(ctx, "s1", id, testPNG); err != nil {
			t.Fatal(err)
		}
	}
	if err := sendAs(t, r, "m1", "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	// The host refuses a command without an id.
	if err := sendAs(t, r, "", "m2", "a1", "a2", "a3"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Fatalf("command without an id: %v, want the host's refusal", err)
	}
	checkPending(t, r, "after the refusal", []string{"a2", "a3"}, []string{"a1"})
	if err := sendAs(t, r, "m2", "m2", "a1", "a2", "a3"); err != nil {
		t.Fatal(err)
	}
	checkPending(t, r, "after the send", nil, []string{"a1", "a2", "a3"})
	// A duplicate the host answers keeps everything committed.
	if err := sendAs(t, r, "m2", "m2", "a1", "a2", "a3"); err != nil {
		t.Fatal(err)
	}
	checkPending(t, r, "after the duplicate", nil, []string{"a1", "a2", "a3"})
}

// A message to a session whose host is down moves the attachments it committed back to pending; sent again once the
// host runs, it commits them.
func TestCommand_hostDownUncommits(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for _, id := range []string{"a1", "a2"} {
		if _, err := r.api.PutAttachment(ctx, "s1", id, testPNG); err != nil {
			t.Fatal(err)
		}
	}
	if err := sendAs(t, r, "m1", "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if err := sendAs(t, r, "m2", "m2", "a1", "a2"); err == nil {
		t.Fatal("a message to a stopped host was taken")
	}
	checkPending(t, r, "host down", []string{"a2"}, []string{"a1"})
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := sendAs(t, r, "m2", "m2", "a1", "a2"); err != nil {
		t.Fatal(err)
	}
	checkPending(t, r, "host up again", nil, []string{"a1", "a2"})
}

// A host that reads the command and drops the connection without a reply may have taken it: the attachments the
// message committed stay committed, since its turn would fail on a missing file.
func TestCommand_lostReplyKeepsCommitted(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(r.root, layout.HostSocket("s1"))
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadBytes('\n') // the whole request, then no reply
			_ = conn.Close()
		}
	}()
	if err := sendAs(t, r, "m1", "m1", "a1"); err == nil {
		t.Fatal("a command without a reply succeeded")
	}
	checkPending(t, r, "reply lost", nil, []string{"a1"})
}
