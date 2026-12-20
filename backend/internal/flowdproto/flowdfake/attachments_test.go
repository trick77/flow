package flowdfake

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

var (
	fakePNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...)
	fakePDF = append([]byte("%PDF-1.4\n"), make([]byte, 24)...)
)

func sendAttached(t *testing.T, f *Fake, msgID string, ids ...string) error {
	t.Helper()
	m := event.MessageSend{MessageID: msgID, Text: "look", Origin: event.MessageOriginUser}
	for _, id := range ids {
		m.Attachments = append(m.Attachments, event.Attachment{ID: id, Name: "x.png", MediaType: "image/png",
			Size: int64(len(fakePNG))})
	}
	c, err := event.NewCommand(msgID, "s1", event.CmdMessageSend, m)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Command(context.Background(), c)
	return err
}

// Only raster images and PDFs pass: an SVG or HTML upload could run script where it is shown.
func TestAttachmentType(t *testing.T) {
	for in, want := range map[string]string{
		string(fakePNG):                             "image/png",
		"\xff\xd8\xff\xe0" + "0000000000":           "image/jpeg",
		string(fakePDF):                             "application/pdf",
		"hello %PDF-1.4":                            "",
		"<svg xmlns='http://www.w3.org/2000/svg'/>": "",
		"<html></html>":                             "",
	} {
		got, ok := flowdproto.AttachmentType([]byte(in))
		if got != want || ok != (want != "") {
			t.Errorf("AttachmentType(%q) = %q, %v; want %q", in[:min(len(in), 12)], got, ok, want)
		}
	}
}

// An upload is pending until a message names it, then committed and readable; a send naming one never uploaded is
// refused and commits nothing; an archive keeps committed ones.
func TestAttachments(t *testing.T) {
	ctx := context.Background()
	f := New()
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PutAttachment(ctx, "s1", "a1", []byte("plain text")); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("put of no image: %v", err)
	}
	info, err := f.PutAttachment(ctx, "s1", "a1", fakePNG)
	if err != nil || info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: int64(len(fakePNG))}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	big := append([]byte("%PDF-1.4\n"), make([]byte, flowdproto.MaxAttachmentPDF)...)
	if _, err := f.PutAttachment(ctx, "s1", "p1", big); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("put of a PDF past MaxAttachmentPDF: %v", err)
	}
	pdf := append([]byte("%PDF-1.4\n"), make([]byte, 64)...)
	if info, err := f.PutAttachment(ctx, "s1", "p1", pdf); err != nil ||
		info != (flowdproto.AttachmentInfo{MediaType: "application/pdf", Size: int64(len(pdf))}) {
		t.Fatalf("put of a PDF: %+v, %v", info, err)
	}
	if _, err := f.Attachment(ctx, "s1", "a1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("read of a pending attachment: %v", err)
	}
	if err := sendAttached(t, f, "m0", "a1", "never"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("send with an id never uploaded: %v", err)
	}
	if _, ok := f.CommittedAttachment("s1", "a1"); ok {
		t.Error("a refused send committed an attachment")
	}
	if err := sendAttached(t, f, "m1", "a1", "p1"); err != nil {
		t.Fatal(err)
	}
	if err := f.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Attachment(ctx, "s1", "a1"); err != nil || !bytes.Equal(got, fakePNG) {
		t.Errorf("read after the commit and archive: %d bytes, %v", len(got), err)
	}
	if got, err := f.Attachment(ctx, "s1", "p1"); err != nil || !bytes.Equal(got, pdf) {
		t.Errorf("read of a PDF after the commit and archive: %d bytes, %v", len(got), err)
	}
}
