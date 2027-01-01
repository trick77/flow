package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

// failingLogs is a flowd whose preview log calls fail with err.
type failingLogs struct {
	*flowdfake.Fake
	mu  sync.Mutex
	err error
}

func (f *failingLogs) PutPreviewLog(ctx context.Context, id string, l flowdproto.PreviewLog) error {
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.Fake.PutPreviewLog(ctx, id, l)
}

// pushRig is a rig whose flowd knows idA and idB.
func pushRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	for _, id := range []string{idA, idB} {
		if _, err := r.fake.EnsureSession(t.Context(), flowdproto.SessionSpec{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func req(path string, status int) previewRequest {
	return previewRequest{at: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), method: "GET", path: path, port: 5173,
		status: status, dur: 1500 * time.Microsecond}
}

func (r *rig) dirty(id string) bool {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return r.s.dirty[id]
}

func (r *rig) logID(id string) string {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if l := r.s.reqs[id]; l != nil {
		return l.id
	}
	return ""
}

// A recorded request goes into the sandbox with the log's id, the newest requests and the errors apart; an unchanged
// log is not pushed again.
func TestPushOnce(t *testing.T) {
	r := pushRig(t)
	r.rec(idA, req("/", 200))
	r.rec(idA, req("/api/x", 500))
	if r.s.pushOnce(t.Context()) {
		t.Fatal("retry after a clean push")
	}
	l, ok := r.fake.PreviewLog(idA)
	if !ok {
		t.Fatal("no log pushed")
	}
	if l.Log != r.logID(idA) || l.AsOf.IsZero() || len(l.Items) != 2 || len(l.Errors) != 1 {
		t.Fatalf("pushed %+v", l)
	}
	want := flowdproto.PreviewLogItem{Seq: 2, At: req("", 0).at, Method: "GET", Path: "/api/x", Port: 5173,
		Status: 500, Ms: 1.5}
	if l.Items[1] != want || l.Errors[0] != want {
		t.Errorf("items %+v, errors %+v", l.Items, l.Errors)
	}
	r.s.pushOnce(t.Context())
	if p, _ := r.fake.PreviewLogCalls(); p != 1 {
		t.Errorf("%d puts, want 1: an unchanged log pushed again?", p)
	}
}

// A sandbox that is not warm gets nothing and is never started: the session stays dirty and goes after a bring-up's
// RepushAll.
func TestPushNotWarm(t *testing.T) {
	r := pushRig(t)
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	r.rec(idA, req("/", 200))
	if r.s.pushOnce(t.Context()) {
		t.Error("retry while not warm")
	}
	if p, d := r.fake.PreviewLogCalls(); p+d != 0 {
		t.Fatalf("%d puts, %d drops while not warm", p, d)
	}
	if !r.dirty(idA) {
		t.Fatal("session not kept dirty")
	}
	r.sb.api, r.sb.err = r.fake, nil
	r.s.RepushAll()
	r.s.pushOnce(t.Context())
	if _, ok := r.fake.PreviewLog(idA); !ok {
		t.Error("not pushed after the bring-up")
	}
}

// Forget sends a drop and no push after it.
func TestPushForget(t *testing.T) {
	r := pushRig(t)
	r.rec(idA, req("/", 200))
	r.s.pushOnce(t.Context())
	r.rec(idA, req("/b", 200))
	r.s.Forget(idA)
	r.s.pushOnce(t.Context())
	if _, ok := r.fake.PreviewLog(idA); ok {
		t.Error("log still there after Forget")
	}
	if p, d := r.fake.PreviewLogCalls(); p != 1 || d != 1 {
		t.Errorf("%d puts, %d drops, want 1, 1", p, d)
	}
}

// A log whose JSON would exceed flowd's bound loses its oldest entries.
func TestPushSize(t *testing.T) {
	r := pushRig(t)
	// < is escaped to <: 600 of them make over 3 KiB of JSON per entry, 400 entries well over the bound.
	for i := range 400 {
		r.rec(idA, req(fmt.Sprintf("/%d%s", i, strings.Repeat("<", 600)), 500))
	}
	pl, ok := snapshot(r.s.reqs[idA], time.Now())
	b, _ := json.Marshal(pl)
	if !ok || len(b) > flowdproto.MaxPreviewLog || len(pl.Items) == 0 || len(pl.Errors) == 0 {
		t.Fatalf("%d bytes, %d items, %d errors", len(b), len(pl.Items), len(pl.Errors))
	}
	if last := pl.Items[len(pl.Items)-1]; last.Seq != 400 {
		t.Errorf("newest entry lost: seq %d", last.Seq)
	}
}

// Failures held back by the log's window are counted when a push works again, not on a later failure's line.
func TestPush_heldFailuresCountedAtRecovery(t *testing.T) {
	r := pushRig(t)
	var buf bytes.Buffer
	r.s.log = slog.New(slog.NewTextHandler(&buf, nil))
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	api := &failingLogs{Fake: r.fake, err: errors.New("boom")}
	r.sb.api = api
	r.rec(idA, req("/", 200))
	for range 3 {
		r.s.pushOnce(t.Context())
		now = now.Add(pushDelay)
	}
	lines := func() []string { return strings.Split(strings.TrimSpace(buf.String()), "\n") }
	if got := lines(); len(got) != 1 {
		t.Fatalf("within the window: %q", got)
	}
	api.err = nil
	for range 2 {
		r.rec(idA, req("/b", 200))
		r.s.pushOnce(t.Context())
	}
	if got := lines(); len(got) != 2 || !strings.Contains(got[1], "level=INFO") || !strings.Contains(got[1], "suppressed=2") {
		t.Fatalf("after the recovery: %q", got)
	}
	now = now.Add(time.Hour)
	api.err = errors.New("another fault")
	r.rec(idA, req("/c", 200))
	r.s.pushOnce(t.Context())
	if got := lines(); len(got) != 3 || strings.Contains(got[2], "suppressed") {
		t.Errorf("a later failure: %q", got)
	}
}

// A failure puts the session back for a retry until flowd recovers.
func TestPushRetry(t *testing.T) {
	r := pushRig(t)
	api := &failingLogs{Fake: r.fake, err: errors.New("boom")}
	r.sb.api = api
	r.rec(idA, req("/", 200))
	if !r.s.pushOnce(t.Context()) || !r.dirty(idA) {
		t.Fatal("no retry after a failed push")
	}
	api.mu.Lock()
	api.err = nil
	api.mu.Unlock()
	if r.s.pushOnce(t.Context()) || r.dirty(idA) {
		t.Error("still retrying after flowd recovered")
	}
	if _, ok := r.fake.PreviewLog(idA); !ok {
		t.Error("not pushed after the retry")
	}
}
