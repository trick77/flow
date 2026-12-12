package configsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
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
	warmErr  error
	release  chan struct{}
	started  chan struct{} // told on every RunJob, when set
	runs     atomic.Int32
	warms    atomic.Int32
	mu       sync.Mutex
	specs    []flowdproto.JobSpec
	gotAPIOK bool
	// answer, when set, answers instead of state and err (n counts the RunJob calls from 1).
	answer func(n int, spec flowdproto.JobSpec) (flowdproto.JobState, error)
}

// specList is the jobs started so far.
func (f *fakeJobs) specList() []flowdproto.JobSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]flowdproto.JobSpec(nil), f.specs...)
}

func (f *fakeJobs) RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
	n := int(f.runs.Add(1))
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
		return f.answer(n, spec)
	}
	return f.state, f.err
}

func (f *fakeJobs) AnyWarm(context.Context) (flowdproto.API, error) {
	f.warms.Add(1)
	if f.warmErr != nil {
		return nil, f.warmErr
	}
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
// repository, a new id each time, and both changes are published.
func TestSync_synced(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	res, err := r.svc.Sync(t.Context(), nil)
	if err != nil || res.State != "synced" || res.Commit != "c0ffee1" || res.Files != 12 || res.ErrorCode != "" {
		t.Fatalf("sync %+v, %v", res, err)
	}
	p := r.profile(t)
	if p.ConfigSyncState != "synced" || p.ConfigCommit != "c0ffee1" || p.ConfigFiles != 12 || p.ConfigSyncedAt == nil ||
		p.ConfigErrorCode != "" {
		t.Errorf("profile %+v", p)
	}
	if r.jobs.warms.Load() != 1 || !r.jobs.gotAPIOK {
		t.Error("the job did not run on a warm sandbox")
	}
	if n := r.events.Load(); n != 2 {
		t.Errorf("%d profile.updated events, want 2 (syncing, synced)", n)
	}
	if _, err := r.svc.Sync(t.Context(), flowdfake.New()); err != nil {
		t.Fatal(err)
	}
	specs := r.jobs.specs
	if len(specs) != 2 || specs[0].ID != layout.ConfigSyncJobID("1700000000000") || specs[0].ID == specs[1].ID ||
		specs[0].Kind != flowdproto.JobConfigSync || specs[0].Repo != "dev/agent-config" || specs[0].TimeoutSeconds != 120 ||
		!strings.HasPrefix(specs[1].ID, layout.ConfigSyncJobPrefix) {
		t.Errorf("specs %+v", specs)
	}
	if r.jobs.warms.Load() != 1 {
		t.Error("a sync given a sandbox looked for another")
	}
}

// A failed sync keeps the last good commit and files.
func TestSync_failures(t *testing.T) {
	for _, c := range []struct {
		name    string
		state   flowdproto.JobState
		err     error
		warmErr error
		code    string
	}{
		{"no fast-forward", flowdproto.JobState{Done: true, ExitCode: 2}, nil, nil, "conflict"},
		{"git failed", flowdproto.JobState{Done: true, ExitCode: 1}, nil, nil, "upstream"},
		{"timed out", flowdproto.JobState{Done: true, ExitCode: -1, TimedOut: true}, nil, nil, "upstream"},
		{"flowd away", flowdproto.JobState{}, fmt.Errorf("waiting: %w", flowdproto.ErrUnavailable), nil, "sandbox_unavailable"},
		{"old flowd", flowdproto.JobState{}, fmt.Errorf("job: %w", flowdproto.ErrNotImplemented), nil, "not_implemented"},
		{"other error", flowdproto.JobState{}, errors.New("boom"), nil, "upstream"},
		{"none warm", flowdproto.JobState{}, nil, errors.New("not warm"), "sandbox_unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "dev/agent-config")
			if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "old", Files: 3}); err != nil {
				t.Fatal(err)
			}
			r.jobs.state, r.jobs.err, r.jobs.warmErr = c.state, c.err, c.warmErr
			res, err := r.svc.Sync(t.Context(), nil)
			if err != nil || res.State != "failed" || res.ErrorCode != c.code || res.Commit != "old" || res.Files != 3 {
				t.Fatalf("sync %+v, %v", res, err)
			}
			if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigErrorCode != c.code || p.ConfigCommit != "old" ||
				p.ConfigFiles != 3 || p.ConfigSyncedAt == nil {
				t.Errorf("profile %+v", p)
			}
		})
	}
}

// No repository set: nothing runs, nothing is recorded.
func TestSync_noRepo(t *testing.T) {
	r := newRig(t, "")
	if res, ok, err := r.svc.Start(t.Context(), nil); ok || err != nil || res != (profile.ConfigSync{}) {
		t.Fatalf("start %+v %v %v", res, ok, err)
	}
	if res, err := r.svc.Sync(t.Context(), nil); err != nil || res != (profile.ConfigSync{}) {
		t.Fatalf("sync %+v %v", res, err)
	}
	if r.jobs.runs.Load() != 0 || r.jobs.warms.Load() != 0 || r.events.Load() != 0 {
		t.Error("a sync without a repository did something")
	}
	if p := r.profile(t); p.ConfigSyncState != "never" {
		t.Errorf("state %s", p.ConfigSyncState)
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
	if p := r.profile(t); p.ConfigSyncState != "syncing" {
		t.Errorf("state while running %s", p.ConfigSyncState)
	}
	close(r.jobs.release)
	// Waited on the recorded outcome, not by a Sync: one called after the release may find the job ended and run
	// another, rightly.
	waittest.For(t, "the outcome recorded", func() bool { return r.profile(t).ConfigSyncState == "synced" })
	if n := r.jobs.runs.Load(); n != 1 {
		t.Errorf("%d jobs ran, want 1", n)
	}
}

// A caller that stops waiting leaves the sync to finish: its outcome is recorded.
func TestSync_callerGivesUp(t *testing.T) {
	r := newRig(t, "dev/agent-config")
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		res, err := r.svc.Sync(ctx, nil)
		if res.State != "syncing" {
			err = fmt.Errorf("state %s, %w", res.State, err)
		}
		done <- err
	}()
	<-r.jobs.started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("sync after the caller left: %v", err)
	}
	close(r.jobs.release)
	waittest.For(t, "the outcome recorded after the caller left", func() bool {
		return r.profile(t).ConfigSyncState == "synced"
	})
}

// A repository cleared after a sync is unlinked (a job with no repository) and recorded never: no commit, files or
// time. Once never, nothing runs.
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
	if specs := r.jobs.specList(); len(specs) != 1 || specs[0].Repo != "" || specs[0].Kind != flowdproto.JobConfigSync {
		t.Errorf("specs %+v", specs)
	}
	if p := r.profile(t); p.ConfigSyncState != "never" || p.ConfigCommit != "" || p.ConfigFiles != 0 ||
		p.ConfigSyncedAt != nil || p.ConfigErrorCode != "" {
		t.Errorf("profile %+v", p)
	}
	if n := r.events.Load(); n != 2 {
		t.Errorf("%d events, want 2", n)
	}
	if _, ok, err := r.svc.Start(t.Context(), nil); ok || err != nil || r.jobs.runs.Load() != 1 {
		t.Errorf("a second sync after the unlink ran (%v, %v)", ok, err)
	}
	// A failed unlink keeps the state that asks for another.
	if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "old", Files: 3}); err != nil {
		t.Fatal(err)
	}
	r.jobs.state = flowdproto.JobState{Done: true, ExitCode: 1}
	if res, err := r.svc.Sync(t.Context(), nil); err != nil || res.State != "failed" || res.Commit != "old" {
		t.Errorf("failed unlink %+v, %v", res, err)
	}
}

// A sync asked for while one of another repository runs does not join it: the running one's outcome is dropped, a
// follow-up syncs the profile's repository, and a caller waiting waits for the follow-up.
func TestSync_followUpAfterRepoChange(t *testing.T) {
	r := newRig(t, "dev/a")
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	r.jobs.answer = func(_ int, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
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
	type outcome struct {
		res profile.ConfigSync
		err error
	}
	waited := make(chan outcome, 2)
	for range 2 {
		go func() {
			res, err := r.svc.Sync(t.Context(), nil)
			waited <- outcome{res, err}
		}()
	}
	waittest.For(t, "both callers joined the follow-up", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.follow != nil && r.svc.followJoined == 2
	})
	close(r.jobs.release)
	for range 2 {
		o := <-waited
		if o.err != nil || o.res.State != "synced" || o.res.Commit != "of dev/b" {
			t.Errorf("waited for %+v, %v; want the follow-up's", o.res, o.err)
		}
	}
	if specs := r.jobs.specList(); len(specs) != 2 || specs[0].Repo != "dev/a" || specs[1].Repo != "dev/b" {
		t.Errorf("specs %+v", specs)
	}
	if p := r.profile(t); p.ConfigSyncState != "synced" || p.ConfigCommit != "of dev/b" {
		t.Errorf("profile %+v", p)
	}
}

// A repository changed under a running sync with nobody asking still gets its sync: the state never stays syncing.
func TestSync_repoChangedWithoutAsking(t *testing.T) {
	r := newRig(t, "dev/a")
	r.jobs.release, r.jobs.started = make(chan struct{}), make(chan struct{}, 10)
	r.jobs.answer = func(_ int, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
		return flowdproto.JobState{Done: true, Commit: "of " + spec.Repo}, nil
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
	waittest.For(t, "the follow-up of dev/b synced", func() bool {
		p := r.profile(t)
		return p.ConfigSyncState == "synced" && p.ConfigCommit == "of dev/b"
	})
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
	if p := r.profile(t); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "internal" || p.ConfigCommit != "old" ||
		p.ConfigFiles != 3 {
		t.Errorf("profile %+v", p)
	}
	if err := r.store.SetConfigSync(t.Context(), profile.ConfigSync{State: "synced", Commit: "new", Files: 4}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := r.profile(t); p.ConfigSyncState != "synced" || p.ConfigCommit != "new" {
		t.Errorf("Recover touched a finished sync: %+v", p)
	}
}

// A warm sandbox's flowd that went away under the job is asked for once more; a flowd the caller gave is not.
func TestSync_anotherWarmSandbox(t *testing.T) {
	r := newRig(t, "dev/a")
	r.jobs.answer = func(n int, _ flowdproto.JobSpec) (flowdproto.JobState, error) {
		if n == 1 {
			return flowdproto.JobState{}, fmt.Errorf("waiting: %w", flowdproto.ErrUnavailable)
		}
		return flowdproto.JobState{Done: true, Commit: "c", Files: 1}, nil
	}
	if res, err := r.svc.Sync(t.Context(), nil); err != nil || res.State != "synced" || r.jobs.warms.Load() != 2 {
		t.Fatalf("sync %+v, %v, %d AnyWarm calls", res, err, r.jobs.warms.Load())
	}
	r.jobs.runs.Store(0)
	if res, err := r.svc.Sync(t.Context(), flowdfake.New()); err != nil || res.State != "failed" ||
		res.ErrorCode != "sandbox_unavailable" || r.jobs.warms.Load() != 2 {
		t.Fatalf("sync on a given flowd %+v, %v", res, err)
	}
}
