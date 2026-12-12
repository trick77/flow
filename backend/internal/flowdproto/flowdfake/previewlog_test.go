package flowdfake

import (
	"context"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// The fake keeps its own copy of a put log; an archive clears it without counting as a drop.
func TestPreviewLog(t *testing.T) {
	ctx := context.Background()
	f := New()
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	log := flowdproto.PreviewLog{Log: "l1", Items: []flowdproto.PreviewLogItem{{Seq: 1, Path: "/", Status: 200}}}
	if err := f.PutPreviewLog(ctx, "s1", log); err != nil {
		t.Fatal(err)
	}
	log.Items[0].Path = "/changed"
	if got, ok := f.PreviewLog("s1"); !ok || got.Log != "l1" || got.Items[0].Path != "/" {
		t.Errorf("kept log %+v, %v", got, ok)
	}
	if err := f.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.PreviewLog("s1"); ok {
		t.Error("archive kept the log")
	}
	if puts, drops := f.PreviewLogCalls(); puts != 1 || drops != 0 {
		t.Errorf("calls: %d puts, %d drops, want 1 and 0", puts, drops)
	}
}
