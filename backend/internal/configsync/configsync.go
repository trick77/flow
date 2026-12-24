// Package configsync runs the owner's agent config sync: flowd's config_sync job (flowdproto.JobConfigSync) on the
// home volume the sandbox mounts, its outcome recorded in the profile (owner: profile and settings area,
// docs/ownership.md).
package configsync

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/profile"
)

// Jobs is what a sync needs of the sandboxes area (*sandboxes.Manager is one).
type Jobs interface {
	// RunJob starts the job on api and waits until it ended or ctx did.
	RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error)
	// AnyWarm returns the sandbox's flowd when it is warm, never starting it; an error when it is not.
	AnyWarm(ctx context.Context) (flowdproto.API, error)
}

// Sync states as the profile records them (apitypes.ConfigSyncState).
const (
	stateNever   = string(apitypes.ConfigSyncStateNever)
	stateSyncing = string(apitypes.ConfigSyncStateSyncing)
	stateSynced  = string(apitypes.ConfigSyncStateSynced)
	stateFailed  = string(apitypes.ConfigSyncStateFailed)
)

// Exit codes of the config_sync job (flowdproto.JobConfigSync).
const exitNoFastForward = 2

// jobTimeout is the job's own limit in flowd; runTimeout bounds a whole run past it (flowd ends the job at its limit
// and needs a moment to record the result).
const (
	jobTimeout = 2 * time.Minute
	runTimeout = 3 * time.Minute
	// recordTimeout bounds writing the outcome.
	recordTimeout = 10 * time.Second
)

// Service runs one sync at a time, sandbox-wide: the home volume holds one checkout. A sync of the profile's
// repository fetches it; one after the repository was cleared unlinks it (a job with no repository: flowd removes
// the memory file Flow wrote and keeps the checkout) and records the state never.
type Service struct {
	Profile profile.Store
	Jobs    Jobs
	// Publish sends an app event (profile.updated); nil: none.
	Publish func(apitypes.AppEvent)
	Log     *slog.Logger
	// Now is the clock of the job ids and of SyncStale's age; nil: time.Now.
	Now func() time.Time

	mu sync.Mutex
	// running is the sync under way, nil when none. follow is the run marked to start when it ends, because the
	// profile's repository changed under it (followAPI the flowd last offered for it, nil: the warm sandbox's).
	running   *run
	follow    *run
	followAPI flowdproto.API
	// lastSeq is the last job id's number given out.
	lastSeq int64
	// okAt is when the last run that was recorded ended not failed, okRepo the repository it synced, okGen the gen
	// its run began under (SyncStale); zero okAt: none, or the last recorded one failed. The mark counts only while
	// okGen is gen.
	okAt   time.Time
	okRepo string
	okGen  uint64
	// gen counts ForgetFresh calls; atomic, outside mu: ForgetFresh never waits for a run's profile writes.
	gen atomic.Uint64
}

// run is one sync of repo ("": the unlink). done is closed once it ended; result is its outcome, recorded only
// when the profile's repository was still repo. gen is the Service's gen at its launch.
type run struct {
	repo   string
	gen    uint64
	start  profile.ConfigSync
	done   chan struct{}
	result profile.ConfigSync
	// next is the follow-up that started as this run ended: a caller waiting for this run waits for it instead.
	next *run
}

// Start begins a sync on api (nil: Jobs.AnyWarm) unless one of the same repository runs; it returns at once with
// the state to show ("syncing"), or (zero, false, nil) when there is nothing to do: no repository set and none
// synced before.
func (s *Service) Start(ctx context.Context, api flowdproto.API) (profile.ConfigSync, bool, error) {
	r, err := s.begin(ctx, api)
	if err != nil || r == nil {
		return profile.ConfigSync{}, false, err
	}
	return r.start, true, nil
}

// Sync starts (or joins) a sync and waits for its end, or its follow-up's, or ctx's, whichever comes first. A caller
// that stops waiting leaves the sync running: its outcome is recorded all the same. Nothing to do: (zero, nil).
func (s *Service) Sync(ctx context.Context, api flowdproto.API) (profile.ConfigSync, error) {
	r, err := s.begin(ctx, api)
	if err != nil || r == nil {
		return profile.ConfigSync{}, err
	}
	for {
		select {
		case <-r.done:
			if r.next != nil {
				r = r.next
				continue
			}
			return r.result, nil
		case <-ctx.Done():
			return r.start, ctx.Err()
		}
	}
}

// SyncStale is Sync unless the last recorded run ended synced (not failed) for the profile's current repository
// less than maxAge ago: then it returns the profile's state without a run. A sync under way is joined as Sync joins
// it. maxAge <= 0 is Sync.
func (s *Service) SyncStale(ctx context.Context, api flowdproto.API, maxAge time.Duration) (profile.ConfigSync, error) {
	if maxAge > 0 {
		s.mu.Lock()
		p, err := s.Profile.Get(ctx)
		fresh := err == nil && s.running == nil && !s.okAt.IsZero() && s.okGen == s.gen.Load() &&
			s.okRepo == p.ConfigRepo && s.now().Sub(s.okAt) < maxAge
		s.mu.Unlock()
		if fresh {
			return profile.ConfigSync{State: p.ConfigSyncState, Commit: p.ConfigCommit, Files: p.ConfigFiles}, nil
		}
	}
	return s.Sync(ctx, api)
}

// ForgetFresh drops SyncStale's mark, also the one a run under way would set: the next SyncStale syncs (a new sandbox
// instance may hold no checkout). It takes no lock: it runs where waiting is not allowed (Manager.FreshDropped).
func (s *Service) ForgetFresh() {
	s.gen.Add(1)
}

// Recover ends a sync the last process left recorded as running: it can never finish, so it becomes failed
// (internal), keeping the last good commit and files. Called once before serving.
func (s *Service) Recover(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running != nil {
		return nil
	}
	p, err := s.Profile.Get(ctx)
	if err != nil || p.ConfigSyncState != stateSyncing {
		return err
	}
	s.log().Warn("config sync cut off by a restart: recorded failed")
	return s.Profile.SetConfigSync(ctx, profile.ConfigSync{State: stateFailed, Commit: p.ConfigCommit,
		Files: p.ConfigFiles, ErrorCode: string(apitypes.ErrorCodeInternal)})
}

// needed reports whether the profile asks for a run: a repository to sync, or one cleared after a sync (the unlink).
func needed(p profile.Profile) bool {
	return p.ConfigRepo != "" || p.ConfigSyncState != stateNever || p.ConfigCommit != ""
}

// syncing is the state shown while a run for p runs: the last good commit and files stay.
func syncing(p profile.Profile) profile.ConfigSync {
	return profile.ConfigSync{State: stateSyncing, Commit: p.ConfigCommit, Files: p.ConfigFiles}
}

// begin returns the run of the profile's repository under way, the follow-up marked when another one runs, or a new
// run; nil when there is nothing to do.
func (s *Service) begin(ctx context.Context, api flowdproto.API) (*run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.Profile.Get(ctx)
	if err != nil {
		return nil, err
	}
	if s.running != nil {
		if s.running.repo == p.ConfigRepo {
			return s.running, nil
		}
		if s.follow == nil {
			s.follow = &run{start: syncing(p), done: make(chan struct{})}
		}
		if api != nil {
			s.followAPI = api
		}
		return s.follow, nil
	}
	if !needed(p) {
		return nil, nil
	}
	r := &run{done: make(chan struct{})}
	if err := s.launch(ctx, r, api, p); err != nil {
		return nil, err
	}
	return r, nil
}

// launch records "syncing" and starts r for p's repository. The caller holds mu.
func (s *Service) launch(ctx context.Context, r *run, api flowdproto.API, p profile.Profile) error {
	r.repo, r.start, r.gen = p.ConfigRepo, syncing(p), s.gen.Load()
	if err := s.Profile.SetConfigSync(ctx, r.start); err != nil {
		return err
	}
	s.publish()
	seq := s.now().UnixMilli()
	if seq <= s.lastSeq {
		seq = s.lastSeq + 1 // every sync is a new job
	}
	s.lastSeq = seq
	s.running = r
	spec := flowdproto.JobSpec{ID: layout.ConfigSyncJobID(strconv.FormatInt(seq, 10)), Kind: flowdproto.JobConfigSync,
		Repo: p.ConfigRepo, TimeoutSeconds: int(jobTimeout / time.Second)}
	prev := profile.ConfigSync{Commit: p.ConfigCommit, Files: p.ConfigFiles}
	// Detached from the caller: one that stops waiting (a session's start) must never leave the state at syncing.
	go s.run(context.WithoutCancel(ctx), r, api, spec, prev)
	return nil
}

// run runs the job, records its outcome when the profile's repository is still the one it synced, publishes it and
// starts the follow-up marked meanwhile.
func (s *Service) run(ctx context.Context, r *run, api flowdproto.API, spec flowdproto.JobSpec, prev profile.ConfigSync) {
	jctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	t0 := time.Now()
	res := s.job(jctx, api, spec, prev)
	// Recorded on a bound of its own: a job that used up runTimeout still leaves its outcome.
	rctx, rcancel := context.WithTimeout(ctx, recordTimeout)
	defer rcancel()
	s.mu.Lock()
	// Every run's end clears the mark: launch recorded syncing, and an outcome not recorded below (the profile
	// unreadable, the write failed) leaves the row there, which an earlier mark must not answer from.
	s.okAt, s.okRepo, s.okGen = time.Time{}, "", 0
	p, rerr := s.Profile.Get(rctx)
	current := rerr == nil && p.ConfigRepo == r.repo
	if rerr != nil {
		// Unknown whether the repository changed: no follow-up for it, but the row must not stay at syncing.
		res = s.fail(rctx, r.start)
	}
	if current {
		werr := s.Profile.SetConfigSync(rctx, res)
		if werr != nil {
			s.log().Error("config sync not recorded", "job", spec.ID, logging.Err(werr))
		}
		// Only a recorded outcome marks: SyncStale answers from the profile row, which must not still read syncing.
		if werr == nil && res.State != stateFailed && r.gen == s.gen.Load() {
			// Under r.gen: a ForgetFresh from here on still voids it.
			s.okAt, s.okRepo, s.okGen = s.now(), r.repo, r.gen
		}
	}
	r.result = res
	s.running = nil
	if rerr == nil && !current && s.follow == nil {
		// Nobody asked for the new repository yet: the state must not stay at syncing.
		s.follow = &run{start: r.start, done: make(chan struct{})}
	}
	if f := s.follow; f != nil {
		r.next = f
		s.startFollow(rctx, f)
	}
	s.mu.Unlock()
	attrs := []any{"job", spec.ID, "repo", spec.Repo, "state", res.State, "commit", res.Commit, "files", res.Files,
		"took", time.Since(t0)}
	switch {
	case rerr != nil:
		s.publish()
		s.log().Error("config sync outcome not recorded: profile unreadable", append(attrs, logging.Err(rerr))...)
	case !current:
		s.log().Info("config sync outcome dropped: the repository changed meanwhile", attrs...)
	case res.State == stateFailed:
		s.publish()
		s.log().Warn("config sync", append(attrs, "error_code", res.ErrorCode)...)
	default:
		s.publish()
		s.log().Info("config sync", attrs...)
	}
	// After the publish: a caller Sync releases finds a recorded outcome already announced.
	close(r.done)
}

// startFollow starts the follow-up f for the profile's repository as it is now. The caller holds mu.
func (s *Service) startFollow(ctx context.Context, f *run) {
	api := s.followAPI
	s.follow, s.followAPI = nil, nil
	p, err := s.Profile.Get(ctx)
	if err == nil && !needed(p) {
		f.result = profile.ConfigSync{State: stateNever}
		close(f.done)
		return
	}
	if err == nil {
		err = s.launch(context.WithoutCancel(ctx), f, api, p)
	}
	if err != nil {
		s.log().Error("config sync follow-up not started", logging.Err(err))
		// The row reads syncing (the run before did not record its outcome): failed, as Recover would at a restart.
		f.result = s.fail(ctx, f.start)
		s.publish()
		close(f.done)
	}
}

// fail records start as failed (internal), its last good commit and files kept, and is that state; a write that
// fails too is logged. The caller holds mu.
func (s *Service) fail(ctx context.Context, start profile.ConfigSync) profile.ConfigSync {
	res := start
	res.State, res.ErrorCode = stateFailed, string(apitypes.ErrorCodeInternal)
	if err := s.Profile.SetConfigSync(ctx, res); err != nil {
		s.log().Error("config sync failure not recorded", logging.Err(err))
	}
	return res
}

// job runs the sync on api (nil: the warm sandbox's flowd, asked once more when the one it gave is gone) and is its
// outcome. A failure keeps prev's commit and files: the last good checkout stays in use. A finished unlink (no
// repository) is the state never.
func (s *Service) job(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec, prev profile.ConfigSync) profile.ConfigSync {
	failed := func(code apitypes.ErrorCode, err error) profile.ConfigSync {
		if err != nil {
			s.log().Warn("config sync failed", "job", spec.ID, logging.Err(err))
		}
		return profile.ConfigSync{State: stateFailed, Commit: prev.Commit, Files: prev.Files, ErrorCode: string(code)}
	}
	anyWarm := api == nil
	if anyWarm {
		var err error
		if api, err = s.Jobs.AnyWarm(ctx); err != nil {
			return failed(apitypes.ErrorCodeSandboxUnavailable, err)
		}
	}
	st, err := s.Jobs.RunJob(ctx, api, spec)
	if anyWarm && errors.Is(err, flowdproto.ErrUnavailable) {
		if again, werr := s.Jobs.AnyWarm(ctx); werr == nil {
			st, err = s.Jobs.RunJob(ctx, again, spec)
		}
	}
	switch {
	case errors.Is(err, flowdproto.ErrNotImplemented):
		return failed(apitypes.ErrorCodeNotImplemented, err)
	case errors.Is(err, flowdproto.ErrUnavailable):
		return failed(apitypes.ErrorCodeSandboxUnavailable, err)
	case err != nil:
		return failed(apitypes.ErrorCodeUpstream, err)
	case st.TimedOut:
		return failed(apitypes.ErrorCodeUpstream, nil)
	case st.ExitCode == 0 && spec.Repo == "":
		return profile.ConfigSync{State: stateNever}
	case st.ExitCode == 0:
		return profile.ConfigSync{State: stateSynced, Commit: st.Commit, Files: st.Files}
	case st.ExitCode == exitNoFastForward:
		return failed(apitypes.ErrorCodeConflict, nil)
	default:
		return failed(apitypes.ErrorCodeUpstream, nil)
	}
}

func (s *Service) publish() {
	if s.Publish != nil {
		s.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProfileUpdated})
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
