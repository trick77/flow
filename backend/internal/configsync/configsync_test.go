package configsync

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/store"
)

// fakeJobs answers RunJob with state and err, after release is closed when it is set.
type fakeJobs struct {
	state    flowdproto.JobState
	err      error
	release  chan struct{}
	started  chan struct{} // told on every RunJob, when set
	runs     atomic.Int32
	warms    atomic.Int32
	mu       sync.Mutex
	specs    []flowdproto.JobSpec
	gotAPIOK bool
	// answer, when set, answers instead of state and err.
	answer func(spec flowdproto.JobSpec) (flowdproto.JobState, error)
}

// specList is the jobs started so far.
func (f *fakeJobs) specList() []flowdproto.JobSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]flowdproto.JobSpec(nil), f.specs...)
}

func (f *fakeJobs) RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
	f.runs.Add(1)
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.gotAPIOK = api != nil
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return flowdproto.JobState{}, ctx.Err()
		}
	}
	if f.answer != nil {
		return f.answer(spec)
	}
	return f.state, f.err
}

func (f *fakeJobs) AnyWarm(context.Context) (flowdproto.API, error) {
	f.warms.Add(1)
	return flowdfake.New(), nil
}

type rig struct {
	svc    *Service
	jobs   *fakeJobs
	store  profile.SQL
	events atomic.Int32
}

func newRig(t *testing.T, repo string) *rig {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &rig{jobs: &fakeJobs{state: flowdproto.JobState{Done: true, Commit: "c0ffee1", Files: 12}},
		store: profile.SQL{DB: db}}
	if _, err := r.store.Update(t.Context(), profile.Patch{ConfigRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	r.svc = &Service{Profile: r.store, Jobs: r.jobs, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.UnixMilli(1700000000000) },
		Publish: func(e apitypes.AppEvent) {
			if e.Kind == apitypes.AppEventKindProfileUpdated {
				r.events.Add(1)
			}
		}}
	return r
}

func (r *rig) profile(t *testing.T) profile.Profile {
	t.Helper()
	p, err := r.store.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A sync records synced with the job's commit and files and the time; the job runs on the warm sandbox with the
// repository, and both changes are published.
func TestSync_synced(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	res, err := r.svc.Sync(t.Context(), nil)
	if err != nil || res.State != "synced" || res.Commit != "c0ffee1" || res.Files != 12 || res.ErrorCode != "" {
		t.Fatalf("sync %+v, %v", res, err)
	}
	p := r.profile(t)
	if p.ConfigSyncState != "synced" || p.ConfigCommit != "c0ffee1" || p.ConfigFiles != 12 || p.ConfigSyncedAt == nil {
		t.Errorf("profile %+v", p)
	}
	if r.jobs.warms.Load() != 1 || !r.jobs.gotAPIOK {
		t.Error("the job did not run on a warm sandbox")
	}
	if n := r.events.Load(); n != 2 {
		t.Errorf("%d profile.updated events, want 2 (syncing, synced)", n)
	}
	specs := r.jobs.specList()
	if len(specs) != 1 || specs[0].ID != layout.ConfigSyncJobID("1700000000000") ||
		specs[0].Kind != flowdproto.JobConfigSync || specs[0].Repo != "dev/agent-config" {
		t.Errorf("specs %+v", specs)
	}
}

// A failed sync keeps the last good commit and files.
func TestSync_failures(t *testing.T) {
	for _, c := range []struct {
		name  string
		state flowdproto.JobState
		err   error
		code  string
	}{
		{"no fast-forward", flowdproto.JobState{Done: true, ExitCode: 2}, nil, "conflict"},
		{"flowd away", flowdproto.JobState{}, fmt.Errorf("waiting: %w", flowdproto.ErrUnavailable), "sandbox_unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "dev/agent-config")
			if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "old", Files: 3}); err != nil {
				t.Fatal(err)
			}
			r.jobs.state, r.jobs.err = c.state, c.err
			res, err := r.svc.Sync(t.Context(), flowdfake.New())
			if err != nil || res.State != "failed" || res.ErrorCode != c.code || res.Commit != "old" || res.Files != 3 {
				t.Fatalf("sync %+v, %v", res, err)
			}
			if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigCommit != "old" {
				t.Errorf("profile %+v", p)
			}
		})
	}
}

// Concurrent starts run one job; a start answers syncing at once.
func TestStart_oneAtATime(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			res, ok, err := r.svc.Start(t.Context(), nil)
			if !ok || err != nil || res.State != "syncing" {
				t.Errorf("start %+v %v %v", res, ok, err)
			}
		})
	}
	wg.Wait()
	<-r.jobs.started
	close(r.jobs.release)
	waittest.For(t, "the outcome recorded", func() bool { return r.profile(t).ConfigSyncState == "synced" })
	if n := r.jobs.runs.Load(); n != 1 {
		t.Errorf("%d jobs ran, want 1", n)
	}
}

// A repository cleared after a sync is unlinked (a job with no repository) and recorded never.
func TestSync_unlinkAfterClear(t *testing.T) {
	r := newRig(t, "")
	if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "old", Files: 3}); err != nil {
		t.Fatal(err)
	}
	r.jobs.state = flowdproto.JobState{Done: true}
	res, err := r.svc.Sync(t.Context(), nil)
	if err != nil || res != (profile.ConfigSync{State: "never"}) {
		t.Fatalf("unlink %+v, %v", res, err)
	}
	if specs := r.jobs.specList(); len(specs) != 1 || specs[0].Repo != "" {
		t.Errorf("specs %+v", specs)
	}
	if _, ok, err := r.svc.Start(t.Context(), nil); ok || err != nil || r.jobs.runs.Load() != 1 {
		t.Errorf("a second sync after the unlink ran (%v, %v)", ok, err)
	}
}

// A sync asked for while one of another repository runs does not join it: a follow-up syncs the profile's
// repository, and the caller waits for the follow-up.
func TestSync_followUpAfterRepoChange(t *testing.T) {
	r := newRig(t, "dev/a")
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	r.jobs.answer = func(spec flowdproto.JobSpec) (flowdproto.JobState, error) {
		return flowdproto.JobState{Done: true, Commit: "of " + spec.Repo, Files: 1}, nil
	}
	if _, ok, err := r.svc.Start(t.Context(), nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	repo := "dev/b"
	if _, err := r.store.Update(t.Context(), profile.Patch{ConfigRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	close(r.jobs.release)
	res, err := r.svc.Sync(t.Context(), nil)
	if err != nil || res.State != "synced" || res.Commit != "of dev/b" {
		t.Errorf("waited for %+v, %v; want the follow-up's", res, err)
	}
	if p := r.profile(t); p.ConfigSyncState != "synced" || p.ConfigCommit != "of dev/b" {
		t.Errorf("profile %+v", p)
	}
}

// A sync the last process left at syncing is failed (internal) at start, its last good checkout kept.
func TestRecover(t *testing.T) {
	r := newRig(t, "dev/a")
	if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "syncing", Commit: "old", Files: 3}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "internal" || p.ConfigCommit != "old" {
		t.Errorf("profile %+v", p)
	}
}

// brokenGets is the profile store whose Gets fail once armed, after skip more of them succeeded.
type brokenGets struct {
	profile.SQL
	mu    sync.Mutex
	armed bool
	skip  int
}

func (b *brokenGets) arm(skip int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed, b.skip = true, skip
}

func (b *brokenGets) Get(ctx context.Context) (profile.Profile, error) {
	b.mu.Lock()
	fail := b.armed && b.skip == 0
	if b.armed && b.skip > 0 {
		b.skip--
	}
	b.mu.Unlock()
	if fail {
		return profile.Profile{}, fmt.Errorf("disk gone")
	}
	return b.SQL.Get(ctx)
}

// A run whose profile cannot be read at its end records failed (internal) instead of leaving syncing, and starts no
// follow-up: it does not know the repository changed.
func TestSync_profileUnreadableAtEnd(t *testing.T) {
	r := newRig(t, "dev/a")
	b := &brokenGets{SQL: r.store}
	r.svc.Profile = b
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "old", Files: 3}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.svc.Start(t.Context(), nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	b.arm(0)
	close(r.jobs.release)
	waittest.For(t, "the failure recorded", func() bool { return r.profile(t).ConfigSyncState != "syncing" })
	if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "internal" || p.ConfigCommit != "old" {
		t.Errorf("profile %+v", p)
	}
	waittest.For(t, "the failure published", func() bool { return r.events.Load() >= 2 })
	if n := r.jobs.runs.Load(); n != 1 {
		t.Errorf("%d jobs ran, want 1", n)
	}
}

// A follow-up whose profile cannot be read records failed (internal): the row does not stay at syncing until a
// restart.
func TestSync_followUpProfileUnreadable(t *testing.T) {
	r := newRig(t, "dev/a")
	b := &brokenGets{SQL: r.store}
	r.svc.Profile = b
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	if _, ok, err := r.svc.Start(t.Context(), nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-r.jobs.started
	repo := "dev/b"
	if _, err := r.store.Update(t.Context(), profile.Patch{ConfigRepo: &repo}); err != nil {
		t.Fatal(err)
	}
	b.arm(1) // the run's own read sees dev/b; the follow-up's fails
	close(r.jobs.release)
	waittest.For(t, "the failure recorded", func() bool { return r.profile(t).ConfigSyncState != "syncing" })
	if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "internal" {
		t.Errorf("profile %+v", p)
	}
	if n := r.jobs.runs.Load(); n != 1 {
		t.Errorf("%d jobs ran, want 1", n)
	}
}
