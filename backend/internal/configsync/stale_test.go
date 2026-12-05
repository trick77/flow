package configsync

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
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

func (r *rig) clock() *clock {
	c := &clock{t: time.UnixMilli(1700000000000)}
	r.svc.Now = c.now
	return c
}

// waitIdle waits until no sync runs (a Start's run ended).
func (r *rig) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.svc.mu.Lock()
		idle := r.svc.running == nil && r.svc.follow == nil
		r.svc.mu.Unlock()
		if idle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a sync still runs")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const window = 5 * time.Minute

// SyncStale runs no job within the window after a synced run of the profile's repository, and answers the recorded
// state; past it, it syncs again. Sync and Start ignore the window; maxAge 0 is Sync.
func TestSyncStale_window(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	c := r.clock()
	ctx := t.Context()
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "synced" || r.jobs.runs.Load() != 1 {
		t.Fatalf("first SyncStale %+v, %v, %d runs", res, err, r.jobs.runs.Load())
	}
	c.add(window - time.Second)
	res, err := r.svc.SyncStale(ctx, nil, window)
	if err != nil || res != (profile.ConfigSync{State: "synced", Commit: "c0ffee1", Files: 12}) || r.jobs.runs.Load() != 1 {
		t.Fatalf("SyncStale within the window %+v, %v, %d runs", res, err, r.jobs.runs.Load())
	}
	if _, err := r.svc.SyncStale(ctx, nil, 0); err != nil || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale with no window: %v, %d runs", err, r.jobs.runs.Load())
	}
	if _, err := r.svc.Sync(ctx, nil); err != nil || r.jobs.runs.Load() != 3 {
		t.Fatalf("Sync within the window: %v, %d runs", err, r.jobs.runs.Load())
	}
	if _, ok, err := r.svc.Start(ctx, nil); !ok || err != nil {
		t.Fatalf("Start within the window: %v, %v", ok, err)
	}
	r.waitIdle(t)
	if n := r.jobs.runs.Load(); n != 4 {
		t.Fatalf("%d runs after Start, want 4", n)
	}
	c.add(window - time.Second)
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 4 {
		t.Fatalf("SyncStale within the window of the last run: %v, %d runs", err, r.jobs.runs.Load())
	}
	c.add(time.Second)
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 5 {
		t.Fatalf("SyncStale past the window: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// A failed sync leaves no mark and takes an earlier one away: the next SyncStale syncs.
func TestSyncStale_failedLeavesNoMark(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	ctx := t.Context()
	r.jobs.state = flowdproto.JobState{Done: true, ExitCode: 1}
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "failed" {
		t.Fatalf("failed sync %+v, %v", res, err)
	}
	r.jobs.state = flowdproto.JobState{Done: true, Commit: "c", Files: 1}
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "synced" || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after a failure %+v, %v, %d runs", res, err, r.jobs.runs.Load())
	}
	r.jobs.state = flowdproto.JobState{Done: true, ExitCode: 2}
	if _, err := r.svc.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	r.jobs.state = flowdproto.JobState{Done: true, Commit: "c", Files: 1}
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 4 {
		t.Fatalf("SyncStale after a later failure: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// A mark is of one repository: after the profile's changed, SyncStale syncs.
func TestSyncStale_repoChanged(t *testing.T) {
	r := newRig(t, "dev/a")
	r.clock()
	ctx := t.Context()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	repo := "dev/b"
	if _, err := r.store.Update(ctx, profile.Patch{ConfigRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after the repository changed: %v, %d runs", err, r.jobs.runs.Load())
	}
	if specs := r.jobs.specList(); specs[1].Repo != "dev/b" {
		t.Errorf("specs %+v", specs)
	}
}

// A run that ends after the repository changed under it marks nothing for the new one: its follow-up decides.
func TestSyncStale_runOfTheOldRepository(t *testing.T) {
	r := newRig(t, "dev/a")
	r.clock()
	ctx := t.Context()
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	r.jobs.answer = func(_ int, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
		if spec.Repo == "dev/b" {
			return flowdproto.JobState{Done: true, ExitCode: 1}, nil
		}
		return flowdproto.JobState{Done: true, Commit: "c"}, nil
	}
	if _, ok, err := r.svc.Start(ctx, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	repo := "dev/b"
	if _, err := r.store.Update(ctx, profile.Patch{ConfigRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	close(r.jobs.release)
	<-r.jobs.started // the follow-up of dev/b
	r.waitIdle(t)
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 3 {
		t.Fatalf("SyncStale after the old repository's run: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// A sync under way is joined and waited for, never skipped on an earlier mark.
func TestSyncStale_joinsARunningSync(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	ctx := t.Context()
	if _, err := r.svc.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	r.jobs.state = flowdproto.JobState{Done: true, Commit: "new", Files: 2}
	if _, ok, err := r.svc.Start(ctx, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	done := make(chan profile.ConfigSync, 1)
	go func() {
		res, err := r.svc.SyncStale(ctx, nil, window)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	select {
	case res := <-done:
		t.Fatalf("SyncStale did not wait for the running sync: %+v", res)
	case <-time.After(20 * time.Millisecond):
	}
	close(r.jobs.release)
	if res := <-done; res.State != "synced" || res.Commit != "new" || r.jobs.runs.Load() != 2 {
		t.Errorf("joined %+v, %d runs", res, r.jobs.runs.Load())
	}
}

// ForgetFresh drops the mark, also the one a run under way would set: the next SyncStale syncs.
func TestSyncStale_forgetFresh(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	ctx := t.Context()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	r.svc.ForgetFresh()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after ForgetFresh: %v, %d runs", err, r.jobs.runs.Load())
	}
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	if _, ok, err := r.svc.Start(ctx, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	r.svc.ForgetFresh()
	close(r.jobs.release)
	r.waitIdle(t)
	r.jobs.release = nil
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 4 {
		t.Fatalf("SyncStale after ForgetFresh under a run: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// ForgetFresh takes no lock: it returns while a run holds the mutex (its profile writes), and the next SyncStale syncs.
func TestSyncStale_forgetFreshWithoutTheMutex(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	ctx := t.Context()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	r.svc.mu.Lock()
	done := make(chan struct{})
	go func() {
		r.svc.ForgetFresh()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("ForgetFresh waited for the mutex")
	}
	r.svc.mu.Unlock()
	<-done
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after ForgetFresh: %v, %d runs", err, r.jobs.runs.Load())
	}
	// A mark set at a run's end under a generation ForgetFresh has passed since does not count.
	r.svc.mu.Lock()
	gen := r.svc.okGen
	r.svc.mu.Unlock()
	r.svc.ForgetFresh()
	if gen == r.svc.gen.Load() {
		t.Fatal("ForgetFresh left the generation")
	}
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 3 {
		t.Fatalf("SyncStale on a mark of an old generation: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// outcomeFails is a profile store whose write of a run's outcome (any state but syncing) fails while fail is set.
type outcomeFails struct {
	profile.Store
	fail atomic.Bool
}

func (o *outcomeFails) SetConfigSync(ctx context.Context, c profile.ConfigSync) error {
	if o.fail.Load() && c.State != "syncing" {
		return errors.New("disk full")
	}
	return o.Store.SetConfigSync(ctx, c)
}

// A synced outcome whose write failed leaves no mark (the row still reads syncing): the next SyncStale syncs.
func TestSyncStale_unrecordedOutcomeNoMark(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	store := &outcomeFails{Store: r.store}
	r.svc.Profile = store
	ctx := t.Context()
	store.fail.Store(true)
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	if p := r.profile(t); p.ConfigSyncState != "syncing" {
		t.Fatalf("state %s, want the unrecorded run's syncing", p.ConfigSyncState)
	}
	store.fail.Store(false)
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "synced" || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after an unrecorded outcome %+v, %v, %d runs", res, err, r.jobs.runs.Load())
	}
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil || r.jobs.runs.Load() != 2 {
		t.Fatalf("SyncStale after a recorded outcome: %v, %d runs", err, r.jobs.runs.Load())
	}
}

// getFails is a profile store whose Get fails while fail is set.
type getFails struct {
	profile.Store
	fail atomic.Bool
}

func (g *getFails) Get(ctx context.Context) (profile.Profile, error) {
	if g.fail.Load() {
		return profile.Profile{}, errors.New("database locked")
	}
	return g.Store.Get(ctx)
}

// A run whose profile is unreadable at record time leaves its row at syncing: an earlier mark goes with it, and the
// next SyncStale syncs.
func TestSyncStale_unreadableAtRecordNoMark(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.clock()
	store := &getFails{Store: r.store}
	r.svc.Profile = store
	ctx := t.Context()
	if _, err := r.svc.SyncStale(ctx, nil, window); err != nil {
		t.Fatal(err)
	}
	r.jobs.answer = func(n int, _ flowdproto.JobSpec) (flowdproto.JobState, error) {
		if n == 2 {
			store.fail.Store(true) // the run began; its record reads fail
		}
		return flowdproto.JobState{Done: true, Commit: "c", Files: 1}, nil
	}
	if _, err := r.svc.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	store.fail.Store(false)
	if p := r.profile(t); p.ConfigSyncState != "syncing" {
		t.Fatalf("state %s, want the unrecorded run's syncing", p.ConfigSyncState)
	}
	if res, err := r.svc.SyncStale(ctx, nil, window); err != nil || res.State != "synced" || r.jobs.runs.Load() != 3 {
		t.Fatalf("SyncStale after an unrecorded run %+v, %v, %d runs", res, err, r.jobs.runs.Load())
	}
}
