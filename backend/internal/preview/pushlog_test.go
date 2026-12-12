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
	"unicode/utf8"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

// failingLogs is a flowd whose preview log calls fail with err, or for a session in only with only's error; the
// others go to the fake.
type failingLogs struct {
	*flowdfake.Fake
	mu    sync.Mutex
	err   error
	only  map[string]error
	calls int
}

func (f *failingLogs) fail(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.only != nil {
		return f.only[id]
	}
	return f.err
}

func (f *failingLogs) PutPreviewLog(ctx context.Context, id string, l flowdproto.PreviewLog) error {
	if err := f.fail(id); err != nil || f.only == nil {
		return err
	}
	return f.Fake.PutPreviewLog(ctx, id, l)
}

func (f *failingLogs) DropPreviewLog(ctx context.Context, id string) error {
	if err := f.fail(id); err != nil || f.only == nil {
		return err
	}
	return f.Fake.DropPreviewLog(ctx, id)
}

func (f *failingLogs) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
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

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waittest.For(t, what, ok)
}

// A recorded request goes into the sandbox with the log's id, the newest requests and the errors apart; a session
// flowd does not know is dropped, not retried.
func TestPushOnce(t *testing.T) {
	r := pushRig(t)
	const unknown = "0190a1b2-c3d4-7e5f-8a9b-dddddddddddd"
	r.store.m[unknown] = r.store.m[idA]
	r.rec(idA, req("/", 200))
	r.rec(idA, req("/api/x", 500))
	r.rec(unknown, req("/", 200))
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
	if r.dirty(unknown) {
		t.Error("a session flowd does not know stays dirty")
	}
	r.s.pushOnce(t.Context())
	if p, _ := r.fake.PreviewLogCalls(); p != 2 { // idA's and the refused one
		t.Errorf("%d puts, want 2: an unchanged log pushed again?", p)
	}
}

// Requests within the delay go in one push; the last one goes without a request after it.
func TestRunPush(t *testing.T) {
	r := pushRig(t)
	r.s.pushDelay = 500 * time.Millisecond
	// The burst is in before the pusher runs (the kick waits in its buffer): a stall between records cannot split it.
	for i := range 5 {
		r.rec(idA, req(fmt.Sprintf("/m%d.js", i), 200))
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		r.s.RunPush(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()
	eventually(t, "the first push", func() bool { p, _ := r.fake.PreviewLogCalls(); return p > 0 })
	time.Sleep(4 * r.s.pushDelay)
	if p, _ := r.fake.PreviewLogCalls(); p != 1 {
		t.Fatalf("%d puts for one burst, want 1", p)
	}
	if l, _ := r.fake.PreviewLog(idA); len(l.Items) != 5 {
		t.Fatalf("pushed %d items, want 5", len(l.Items))
	}
	r.rec(idA, req("/last.js", 200))
	eventually(t, "the last request", func() bool {
		l, _ := r.fake.PreviewLog(idA)
		return len(l.Items) == 6 && l.Items[5].Path == "/last.js"
	})
}

// A sandbox that is not warm gets nothing and is never started: the session stays dirty and goes after a bring-up's
// RepushAll; a drop meanwhile is moot.
func TestPushNotWarm(t *testing.T) {
	r := pushRig(t)
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	r.rec(idA, req("/", 200))
	r.rec(idB, req("/", 200))
	r.s.Forget(idB)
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
	if p, d := r.fake.PreviewLogCalls(); p != 1 || d != 0 {
		t.Errorf("%d puts, %d drops, want 1, 0", p, d)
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

// A session Flow never logged gets no drop: a read of an archived or unknown session's log, an archive.
func TestPushNoDropWithoutLog(t *testing.T) {
	r := pushRig(t)
	r.readLog(idArchived, "")
	r.readLog("0190a1b2-c3d4-7e5f-8a9b-eeeeeeeeeeee", "")
	r.s.Forget(idB)
	r.s.mu.Lock()
	drops := len(r.s.drops)
	r.s.mu.Unlock()
	if drops != 0 {
		t.Fatalf("%d drops queued for sessions without a log", drops)
	}
	r.s.pushOnce(t.Context())
	if p, d := r.fake.PreviewLogCalls(); p+d != 0 {
		t.Errorf("%d puts, %d drops", p, d)
	}
}

// RepushAll pushes every log that holds a request, none for an empty one.
func TestRepushAll(t *testing.T) {
	r := pushRig(t)
	r.rec(idA, req("/", 200))
	gen, end := r.s.begin()
	r.s.logFor(idB, gen) // made, nothing recorded
	end()
	r.s.pushOnce(t.Context())
	r.s.RepushAll()
	if r.dirty(idB) {
		t.Error("an empty log marked")
	}
	r.s.pushOnce(t.Context())
	if p, _ := r.fake.PreviewLogCalls(); p != 2 {
		t.Errorf("%d puts, want 2", p)
	}
	if _, ok := r.fake.PreviewLog(idB); ok {
		t.Error("empty log pushed")
	}
}

// A flowd without the route keeps its place in the warm cache and gets nothing more, no retry, until the next
// bring-up's RepushAll.
func TestPushUnsupported(t *testing.T) {
	r := pushRig(t)
	api := &failingLogs{Fake: r.fake, err: fmt.Errorf("%w: flowd has no route", flowdclient.ErrUnsupported)}
	r.sb.api = api
	r.rec(idA, req("/", 200))
	r.rec(idB, req("/", 200))
	if r.s.pushOnce(t.Context()) {
		t.Error("retry for an old flowd")
	}
	if n := api.count(); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
	r.s.mu.Lock()
	cached, left := r.s.warmAPI, len(r.s.dirty)
	r.s.mu.Unlock()
	if cached != api || left != 0 {
		t.Errorf("warm cache %v, %d dirty left", cached, left)
	}
	r.rec(idA, req("/again", 200))
	if r.s.pushOnce(t.Context()); api.count() != 1 {
		t.Error("pushed again to the old flowd")
	}
	api.mu.Lock()
	api.err = nil
	api.mu.Unlock()
	r.s.RepushAll()
	r.s.pushOnce(t.Context())
	if n := api.count(); n != 3 {
		t.Errorf("%d calls after the bring-up, want 3", n)
	}
}

// A session flowd refuses (invalid) is dropped and WARNed, and does not hold back the next one; it is not retried.
func TestPushRefusedSession(t *testing.T) {
	r := pushRig(t)
	var buf bytes.Buffer
	r.s.log = slog.New(slog.NewTextHandler(&buf, nil))
	api := &failingLogs{Fake: r.fake, only: map[string]error{
		idA: &flowdclient.Error{Status: 413, Body: flowdproto.ErrorBody{Code: flowdproto.CodeInvalid}}}}
	r.sb.api = api
	r.rec(idA, req("/", 200)) // idA sorts before idB
	r.rec(idB, req("/", 200))
	if r.s.pushOnce(t.Context()) {
		t.Error("retry after a refusal")
	}
	if _, ok := r.fake.PreviewLog(idB); !ok {
		t.Error("the next session held back")
	}
	if r.dirty(idA) || !strings.Contains(buf.String(), "preview log push") {
		t.Errorf("refused session dirty %v, log %q", r.dirty(idA), &buf)
	}
	if r.s.pushOnce(t.Context()); api.count() != 2 {
		t.Errorf("%d calls, want 2", api.count())
	}
}

// Another Warm error (a bring-up under way) keeps the pushes and drops for a retry.
func TestPushWarmBusy(t *testing.T) {
	r := pushRig(t)
	r.rec(idA, req("/", 200))
	r.rec(idB, req("/", 200))
	r.s.pushOnce(t.Context())
	r.s.Forget(idB)
	r.rec(idA, req("/b", 200))
	r.s.dropWarm(r.fake)
	r.sb.api, r.sb.err = nil, fmt.Errorf("%w (being brought up)", sandboxes.ErrMayRun)
	if !r.s.pushOnce(t.Context()) {
		t.Fatal("no retry while the sandbox is being brought up")
	}
	r.sb.api, r.sb.err = r.fake, nil
	r.s.pushOnce(t.Context())
	if _, ok := r.fake.PreviewLog(idB); ok {
		t.Error("drop lost")
	}
	if l, _ := r.fake.PreviewLog(idA); len(l.Items) != 2 {
		t.Errorf("push lost: %+v", l)
	}
}

// Long paths are clipped, and a log whose JSON would still exceed flowd's bound loses its oldest entries.
func TestPushSize(t *testing.T) {
	r := pushRig(t)
	long := "/" + strings.Repeat("é", 400) // 801 bytes, cut inside no rune
	r.rec(idA, req(long, 200))
	r.s.pushOnce(t.Context())
	l, _ := r.fake.PreviewLog(idA)
	if p := l.Items[0].Path; len(p) > pushPath+len("…") || !strings.HasSuffix(p, "…") || !utf8.ValidString(p) {
		t.Errorf("path %d bytes: %q", len(p), p)
	}
	// < is escaped to <: 512 of them make 3 KiB of JSON per entry, 400 entries well over the bound.
	for i := range 400 {
		r.rec(idA, req(fmt.Sprintf("/%d%s", i, strings.Repeat("<", 600)), 500))
	}
	pl, ok := snapshot(r.s.reqs[idA], time.Now())
	b, _ := json.Marshal(pl)
	if !ok || len(b) > flowdproto.MaxPreviewLog || len(pl.Items) == 0 || len(pl.Errors) == 0 {
		t.Fatalf("%d bytes, %d items, %d errors", len(b), len(pl.Items), len(pl.Errors))
	}
	if last := pl.Items[len(pl.Items)-1]; last.Seq != 401 {
		t.Errorf("newest entry lost: seq %d", last.Seq)
	}
	if err := r.fake.PutPreviewLog(t.Context(), idA, pl); err != nil {
		t.Error(err)
	}
}

// RunPush ends at once when ctx ends, also while it waits out the delay.
func TestRunPushStops(t *testing.T) {
	r := pushRig(t)
	r.s.pushDelay = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		r.s.RunPush(ctx)
		close(done)
	}()
	r.rec(idA, req("/", 200))
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(waittest.HangGuard):
		t.Fatal("RunPush did not end")
	}
}

// Any other failure puts the session back for a retry, and WARNs at most once per window.
func TestPushRetry(t *testing.T) {
	r := pushRig(t)
	var buf bytes.Buffer
	r.s.log = slog.New(slog.NewTextHandler(&buf, nil))
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	api := &failingLogs{Fake: r.fake, err: errors.New("boom")}
	r.sb.api = api
	r.rec(idA, req("/", 200))
	for range 3 {
		if !r.s.pushOnce(t.Context()) {
			t.Fatal("no retry after a failed push")
		}
		if !r.dirty(idA) {
			t.Fatal("session not put back")
		}
	}
	if n := strings.Count(buf.String(), "preview log push"); n != 1 {
		t.Fatalf("%d warnings within the window, want 1:\n%s", n, &buf)
	}
	now = now.Add(pushWarnEvery)
	r.s.pushOnce(t.Context())
	out := buf.String()
	if n := strings.Count(out, "preview log push"); n != 2 || !strings.Contains(out, "suppressed=2") {
		t.Errorf("after the window:\n%s", out)
	}
	api.mu.Lock()
	api.err = nil
	api.mu.Unlock()
	if r.s.pushOnce(t.Context()) || r.dirty(idA) {
		t.Error("still retrying after flowd recovered")
	}
}
