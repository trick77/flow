package configsync

import (
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/profile"
)

// clock is a settable Service.Now.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const window = 5 * time.Minute

// SyncStale runs no job within the window after a synced run, and answers the recorded state; past it, it syncs
// again. Sync ignores the window; a failed sync and ForgetFresh leave no mark.
func TestSyncStale_window(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	c := &clock{t: time.UnixMilli(1700000000000)}
	r.svc.Now = c.now
	ctx := t.Context()
	runs := func(want int32, what string) {
		t.Helper()
		if n := r.jobs.runs.Load(); n != want {
			t.Fatalf("%s: %d runs, want %d", what, n, want)
		}
	}
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "synced" {
		t.Fatalf("first SyncStale %+v, %v", res, err)
	}
	runs(1, "first SyncStale")
	c.add(window - time.Second)
	res, err := r.svc.SyncStale(ctx, nil, window)
	if err != nil || res != (profile.ConfigSync{State: "synced", Commit: "c0ffee1", Files: 12}) {
		t.Fatalf("SyncStale within the window %+v, %v", res, err)
	}
	runs(1, "SyncStale within the window")
	if _, err := r.svc.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	runs(2, "Sync within the window")
	c.add(window)
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	runs(3, "SyncStale past the window")

	r.svc.ForgetFresh()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	runs(4, "SyncStale after ForgetFresh")

	r.jobs.state = flowdproto.JobState{Done: true, ExitCode: 1}
	if _, err := r.svc.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	r.jobs.state = flowdproto.JobState{Done: true, Commit: "c", Files: 1}
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	runs(6, "SyncStale after a failure")
}
