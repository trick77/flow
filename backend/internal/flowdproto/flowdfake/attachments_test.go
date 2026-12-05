package flowdfake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

var fakePNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...)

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

func TestAttachmentType(t *testing.T) {
	for in, want := range map[string]string{
		string(fakePNG):                             "image/png",
		"\xff\xd8\xff\xe0" + "0000000000":           "image/jpeg",
		"GIF87a0000000000":                          "image/gif",
		"RIFF\x10\x00\x00\x00WEBPVP8 0000000000":    "image/webp",
		"<svg xmlns='http://www.w3.org/2000/svg'/>": "",
		"<html></html>":                             "",
		"%PDF-1.7":                                  "",
	} {
		got, ok := flowdproto.AttachmentType([]byte(in))
		if got != want || ok != (want != "") {
			t.Errorf("AttachmentType(%q) = %q, %v; want %q", in[:min(len(in), 12)], got, ok, want)
		}
	}
}

func TestAttachments(t *testing.T) {
	ctx := context.Background()
	f := New()
	now := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	f.Now = func() time.Time { return now }
	if _, err := f.PutAttachment(ctx, "s1", "a1", fakePNG); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   string
		data []byte
	}{{"../x", fakePNG}, {"a1", nil}, {"a1", []byte("plain text")},
		{"a1", append(bytes.Clone(fakePNG), make([]byte, flowdproto.MaxAttachment)...)}} {
		if _, err := f.PutAttachment(ctx, "s1", c.id, c.data); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("put %q (%d bytes): %v", c.id, len(c.data), err)
		}
	}
	info, err := f.PutAttachment(ctx, "s1", "a1", fakePNG)
	if err != nil || info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: int64(len(fakePNG))}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	if _, ok := f.PendingAttachment("s1", "a1"); !ok {
		t.Error("put not pending")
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
	if err := sendAttached(t, f, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Attachment(ctx, "s1", "a1"); err != nil || !bytes.Equal(got, fakePNG) {
		t.Errorf("read after the commit: %d bytes, %v", len(got), err)
	}
	gif := append([]byte("GIF89a"), make([]byte, 10)...)
	if info, err := f.PutAttachment(ctx, "s1", "a1", gif); err != nil || info.MediaType != "image/png" {
		t.Errorf("put after the commit: %+v, %v", info, err)
	}
	var user, refused bool
	for _, e := range f.sessions["s1"].log {
		if e.Kind != event.KindMessageUser {
			continue
		}
		var m event.UserMessage
		_ = json.Unmarshal(e.Data, &m)
		user = user || (m.MessageID == "m1" && len(m.Attachments) == 1 && m.Attachments[0].ID == "a1")
		refused = refused || m.MessageID == "m0"
	}
	if !user || refused {
		t.Errorf("log: m1 with its attachment %v, refused m0 logged %v", user, refused)
	}
	// Old pending ones go on the next put and on a stop; committed ones stay.
	if _, err := f.PutAttachment(ctx, "s1", "old", fakePNG); err != nil {
		t.Fatal(err)
	}
	now = now.Add(flowdproto.AttachmentPendingAge + time.Minute)
	if _, err := f.PutAttachment(ctx, "s1", "fresh", fakePNG); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PendingAttachment("s1", "old"); ok {
		t.Error("an old pending attachment survived a put")
	}
	now = now.Add(flowdproto.AttachmentPendingAge + time.Minute)
	if err := f.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PendingAttachment("s1", "fresh"); ok {
		t.Error("an old pending attachment survived the stop")
	}
	if _, err := f.Attachment(ctx, "s1", "a1"); err != nil {
		t.Errorf("committed attachment gone after the archive: %v", err)
	}
}

// A message the fake's host refuses makes the attachments it committed pending again, not ones an earlier message
// committed; sent again, it commits them, and a duplicate keeps them committed.
func TestAttachments_refusedCommandUncommits(t *testing.T) {
	ctx := context.Background()
	f := New()
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a1", "a2"} {
		if _, err := f.PutAttachment(ctx, "s1", id, fakePNG); err != nil {
			t.Fatal(err)
		}
	}
	if err := sendAttached(t, f, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	m := event.MessageSend{MessageID: "m2", Text: "look", Origin: event.MessageOriginUser,
		Attachments: []event.Attachment{{ID: "a1"}, {ID: "a2"}}}
	c, err := event.NewCommand("m2", "s1", event.CmdMessageSend, m)
	if err != nil {
		t.Fatal(err)
	}
	newer := c
	newer.V = event.Version + 1
	if _, err := f.Command(ctx, newer); err == nil {
		t.Fatal("a command of a newer version was taken")
	}
	if _, ok := f.PendingAttachment("s1", "a2"); !ok {
		t.Error("a2 not pending after the refusal")
	}
	if _, ok := f.CommittedAttachment("s1", "a1"); !ok {
		t.Error("a1, committed by an earlier message, went back to pending")
	}
	for range 2 { // the send, then its duplicate
		if _, err := f.Command(ctx, c); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a1", "a2"} {
			if _, ok := f.CommittedAttachment("s1", id); !ok {
				t.Errorf("%s not committed after the send", id)
			}
		}
	}
}

// The fake keeps flowd's limits: at most MaxPendingAttachments unsent uploads (a repeat is fine), a message's
// attachments at most MaxAttachmentsTotal together, and an archive drops every pending one.
func TestAttachments_limitsAndArchive(t *testing.T) {
	ctx := context.Background()
	f := New()
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	big := append(bytes.Clone(fakePNG), make([]byte, flowdproto.MaxAttachment-len(fakePNG))...)
	for i := range flowdproto.MaxPendingAttachments {
		data := fakePNG
		if i < 6 {
			data = big
		}
		if _, err := f.PutAttachment(ctx, "s1", "p"+strconv.Itoa(i), data); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if _, err := f.PutAttachment(ctx, "s1", "over", fakePNG); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("put beyond the pending limit: %v", err)
	}
	if _, err := f.PutAttachment(ctx, "s1", "p0", big); err != nil {
		t.Errorf("repeat at the limit: %v", err)
	}
	if err := sendAttached(t, f, "m1", "p0", "p1", "p2", "p3", "p4", "p5"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("six at the per-image limit: %v", err)
	}
	if _, ok := f.CommittedAttachment("s1", "p0"); ok {
		t.Error("a refused message committed an attachment")
	}
	if err := sendAttached(t, f, "m2", "p0"); err != nil {
		t.Fatal(err)
	}
	if err := f.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PendingAttachment("s1", "p1"); !ok {
		t.Error("a stop dropped a fresh pending upload")
	}
	if err := f.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PendingAttachment("s1", "p1"); ok {
		t.Error("a pending upload survived the archive")
	}
	if _, ok := f.CommittedAttachment("s1", "p0"); !ok {
		t.Error("the archive dropped a committed attachment")
	}
}
