package flowdfake

import (
	"context"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

func TestPreviewLog(t *testing.T) {
	ctx := context.Background()
	f := New()
	log := flowdproto.PreviewLog{Log: "l1", Items: []flowdproto.PreviewLogItem{{Seq: 1, Path: "/", Status: 200}}}
	if err := f.PutPreviewLog(ctx, "s1", log); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.PutPreviewLog(ctx, "../x", log); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("bad id: %v", err)
	}
	if err := f.PutPreviewLog(ctx, "s1", log); err != nil {
		t.Fatal(err)
	}
	log.Items[0].Path = "/changed" // the fake keeps its own copy
	got, ok := f.PreviewLog("s1")
	if !ok || got.Log != "l1" || len(got.Items) != 1 || got.Items[0].Path != "/" {
		t.Errorf("kept log %+v, %v", got, ok)
	}
	for range 2 {
		if err := f.DropPreviewLog(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := f.PreviewLog("s1"); ok {
		t.Error("log kept after drop")
	}
	if puts, drops := f.PreviewLogCalls(); puts != 3 || drops != 2 {
		t.Errorf("calls: %d puts, %d drops, want 3 and 2", puts, drops)
	}
}

// An archive clears the session's log without counting as a drop; a plain stop keeps it.
func TestPreviewLog_stop(t *testing.T) {
	ctx := context.Background()
	f := New()
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.PutPreviewLog(ctx, "s1", flowdproto.PreviewLog{Log: "l1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PreviewLog("s1"); !ok {
		t.Error("plain stop dropped the log")
	}
	if err := f.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PreviewLog("s1"); ok {
		t.Error("archive kept the log")
	}
	if _, drops := f.PreviewLogCalls(); drops != 0 {
		t.Errorf("archive counted as %d drops, want 0", drops)
	}
}
