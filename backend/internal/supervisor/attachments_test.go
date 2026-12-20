package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

var (
	testPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 56)...)
	testGIF = append([]byte("GIF89a"), bytes.Repeat([]byte{2}, 42)...)
	testPDF = append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte{3}, 55)...)
)

// pdfOf is a PDF fixture of n bytes: the header, padded.
func pdfOf(n int) []byte {
	return append([]byte("%PDF-1.4\n"), make([]byte, n-len("%PDF-1.4\n"))...)
}

func attachmentAt(r *rig, id string) string {
	return filepath.Join(r.root, layout.AttachmentFile("s1", id))
}

func pendingAt(r *rig, id string) string {
	return filepath.Join(r.root, layout.AttachmentPendingFile("s1", id))
}

func sendWith(t *testing.T, r *rig, msgID string, ids ...string) error {
	t.Helper()
	return sendAs(t, r, msgID, msgID, ids...)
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
		{"png of 4 MB", "s1", "a1", append(bytes.Clone(testPNG), make([]byte, 4_000_000)...),
			flowdproto.ErrInvalid},
		{"pdf too large", "s1", "a1", pdfOf(flowdproto.MaxAttachmentPDF + 1), flowdproto.ErrInvalid},
		{"svg", "s1", "a1", []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`),
			flowdproto.ErrInvalid},
		{"bad id", "s1", ".pending", testPNG, flowdproto.ErrInvalid},
		{"unknown session", "nobody", "a1", testPNG, flowdproto.ErrNotFound},
	} {
		if _, err := r.api.PutAttachment(ctx, c.session, c.id, c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.AttachmentsDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused put left the attachments directory: %v", err)
	}
}

// A PDF is taken up to MaxAttachmentPDF: a 4 MB one is stored pending with its type detected from its bytes, and
// one of exactly MaxAttachmentPDF bytes is taken.
func TestPutAttachment_pdf(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	pdf := pdfOf(4_000_000)
	info, err := r.api.PutAttachment(ctx, "s1", "a1", pdf)
	if err != nil || info != (flowdproto.AttachmentInfo{MediaType: "application/pdf", Size: int64(len(pdf))}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	if !bytes.Equal(fileBytes(t, pendingAt(r, "a1")), pdf) {
		t.Error("the PDF was not stored pending")
	}
	if info, err := r.api.PutAttachment(ctx, "s1", "a2", pdfOf(flowdproto.MaxAttachmentPDF)); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "application/pdf", Size: flowdproto.MaxAttachmentPDF}) {
		t.Errorf("put of a PDF of exactly MaxAttachmentPDF: %+v, %v", info, err)
	}
}

// A put is pending, a repeat replaces it, a message.send commits it before the host sees it; a later put of the id
// keeps the committed bytes.
func TestAttachment_pendingAndCommit(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if info, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: int64(len(testPNG))}) {
		t.Fatalf("put: %+v, %v", info, err)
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
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	got, err := r.api.Attachment(ctx, "s1", "a1")
	if err != nil || !bytes.Equal(got, testGIF) {
		t.Fatalf("read after the commit: %d bytes, %v", len(got), err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Errorf("put after the commit: %v", err)
	}
	if !bytes.Equal(fileBytes(t, attachmentAt(r, "a1")), testGIF) {
		t.Error("a put after the commit replaced the committed bytes")
	}
	collect(t, r.api, 0, kindIs(event.KindMessageUser))
}

// A message.send referencing an id never uploaded is refused before the host sees it.
func TestCommand_attachmentRefusals(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1", "never"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("send with an unknown id: %v, want invalid", err)
	}
	for _, e := range logOf(t, r, "s1") {
		if e.Kind == event.KindMessageUser || e.Kind == event.KindTurnStarted || e.Kind == event.KindMessageQueued {
			t.Errorf("a refused message reached the host: %s", e.Kind)
		}
	}
}

// Pending attachments older than AttachmentPendingAge go on the next put; committed ones stay.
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
	if _, err := r.api.Attachment(ctx, "s1", "kept"); err != nil {
		t.Errorf("an old committed attachment went: %v", err)
	}
}

// A committed attachment, an image or a PDF, stays readable after an archive, with no host and the session's
// directory gone; the archive drops the pending ones. DropSessionLog then removes the committed ones with the log
// directory.
func TestAttachment_goneAfterArchive(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "a2", testPDF); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1", "a2"); err != nil {
		t.Fatal(err)
	}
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
	if got, err := r.api.Attachment(ctx, "s1", "a2"); err != nil || !bytes.Equal(got, testPDF) {
		t.Errorf("read of a PDF after the archive: %d bytes, %v", len(got), err)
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
	dir := filepath.Join(r.root, layout.AttachmentsDir("s1"))
	outside := t.TempDir()
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "a3", testPNG); err == nil {
		t.Error("put through a linked attachments directory succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("%d entries where the link points, want none", len(entries))
	}
}

// The GET route answers the detected type (an image's or a PDF's), nosniff and no-store.
func TestAttachment_route(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testGIF); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.PutAttachment(ctx, "s1", "p1", testPDF); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1", "p1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, mediaType string
		body          []byte
	}{
		{"a1", "image/gif", testGIF},
		{"p1", "application/pdf", testPDF},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.URL+"/v1/sessions/s1/attachments/"+c.id, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != c.mediaType ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" ||
			!bytes.Equal(body, c.body) {
			t.Errorf("GET %s: %d, headers %v, %d bytes", c.id, resp.StatusCode, resp.Header, len(body))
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
	}
	for _, id := range committed {
		if _, err := os.Lstat(attachmentAt(r, id)); err != nil {
			t.Errorf("%s: %s not committed: %v", what, id, err)
		}
	}
}

// A message the host refuses moves the attachments it committed back to pending, never ones an earlier message
// committed; the same message sent again commits them.
func TestCommand_hostRefusalUncommits(t *testing.T) {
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
	// The host refuses a command without an id.
	if err := sendAs(t, r, "", "m2", "a1", "a2"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Fatalf("command without an id: %v, want the host's refusal", err)
	}
	checkPending(t, r, "after the refusal", []string{"a2"}, []string{"a1"})
	if err := sendAs(t, r, "m2", "m2", "a1", "a2"); err != nil {
		t.Fatal(err)
	}
	checkPending(t, r, "after the send", nil, []string{"a1", "a2"})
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
