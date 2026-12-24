package sandboxes

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
)

// cleanupWait bounds the wait for one cleanup job: its time limit and the unit's grace behind it.
const cleanupWait = flowdproto.JobTimeout + setupGrace

// Cleanup runs every pending project cleanup (projects.Cleanup), then every pending repository cleanup
// (projects.RepoCleanup), in the sandbox api reaches: a new attempt once the previous one ended (a job id with a result
// never runs again; cleanupJob.run), and a record goes once its job exits 0. A failure is logged; the record stays
// for the next pass. One pass at a time: a delete's pass and a bring-up's would otherwise start two jobs for one
// project. Called from Warmed, after a delete or a repository's removal in a warm sandbox and from every janitor pass
// (a sandbox warm for weeks retries too); it never starts a sandbox.
func (m *Manager) Cleanup(ctx context.Context, api flowdproto.API) {
	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()
	list, err := m.Projects.Cleanups(ctx)
	if err != nil {
		m.Log.Error("project cleanups not read", logging.Err(err))
	}
	for _, c := range list {
		if err := m.cleanup(ctx, api, c); err != nil {
			m.Log.Warn("project cleanup failed, runs again at the next pass", "project_dir", c.Dir, logging.Err(err))
		}
	}
	repos, err := m.Projects.RepoCleanups(ctx)
	if err != nil {
		m.Log.Error("repository cleanups not read", logging.Err(err))
		return
	}
	for _, c := range repos {
		if err := m.repoCleanup(ctx, api, c); err != nil {
			m.Log.Warn("repository cleanup failed, runs again at the next pass", "project_dir", c.Dir, "repo", c.Repo,
				logging.Err(err))
		}
	}
}

// cleanupJob is one cleanup record's job: spec names attempt n, attempt is the record's last one, next counts a new
// attempt in the record and done drops it.
type cleanupJob struct {
	spec    func(n int) flowdproto.JobSpec
	attempt int
	next    func(ctx context.Context) (int, error)
	done    func(ctx context.Context) error
}

// run runs one record's job and returns its id. The previous attempt's job is asked for first, and the attempt goes
// up only once that one reported its end: one that still runs (a pass cut off by its wait, or by Flow's restart) is
// waited for rather than joined by a second job on the same directory, and one that ended well only drops the record.
// One that failed, was cut off or is unknown to flowd (a new instance) makes a new attempt.
func (j cleanupJob) run(ctx context.Context, m *Manager, api flowdproto.API) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cleanupWait)
	defer cancel()
	var spec flowdproto.JobSpec
	var st flowdproto.JobState
	if j.attempt > 0 {
		prev := j.spec(j.attempt)
		got, err := api.Job(ctx, prev.ID)
		switch {
		case errors.Is(err, flowdproto.ErrNotFound):
		case err != nil:
			return prev.ID, err
		case got.Done && got.ExitCode == 0 && !got.TimedOut:
			spec, st = prev, got
		case got.Running():
			// Its end decides; a failure makes the next pass's new attempt.
			spec = prev
			if st, err = m.RunJob(ctx, api, prev); err != nil {
				return prev.ID, err
			}
		}
	}
	if spec.ID == "" {
		n, err := j.next(ctx)
		if err != nil {
			return "", err
		}
		spec = j.spec(n)
		if st, err = m.RunJob(ctx, api, spec); err != nil {
			return spec.ID, err
		}
	}
	if st.ExitCode != 0 || st.TimedOut {
		return spec.ID, fmt.Errorf("job %s exited with status %d", spec.ID, st.ExitCode)
	}
	return spec.ID, j.done(context.WithoutCancel(ctx))
}

// cleanup runs a deleted project's job (JobProjectCleanup).
func (m *Manager) cleanup(ctx context.Context, api flowdproto.API, c projects.Cleanup) error {
	id, err := cleanupJob{
		spec: func(n int) flowdproto.JobSpec {
			return flowdproto.JobSpec{ID: layout.CleanupJobID(c.Dir, n), Kind: flowdproto.JobProjectCleanup,
				ProjectDir: c.Dir, SessionIDs: c.SessionIDs}
		},
		attempt: c.Attempt,
		next:    func(ctx context.Context) (int, error) { return m.Projects.CleanupAttempt(ctx, c.Dir) },
		done:    func(ctx context.Context) error { return m.Projects.CleanupDone(ctx, c.Dir) },
	}.run(ctx, m, api)
	if err != nil {
		return err
	}
	m.Log.Info("project cleanup done", "project_dir", c.Dir, "job", id)
	return nil
}

// repoCleanup is the pass's run of a removed repository's job under its project's lock while the project exists: a
// setup of the project could otherwise clone into the directory the job removes. The lock is only tried (LockWait):
// a setup that holds it runs the record itself before it clones that directory (syncProject), and any other record
// waits for the next pass, so one busy project never stalls the pass. The record is read again under the lock, since
// that setup may have finished it meanwhile. A project gone (its own cleanup removes the directory) needs no lock;
// the job finds no checkout and still clears the sessions.
func (m *Manager) repoCleanup(ctx context.Context, api flowdproto.API, c projects.RepoCleanup) error {
	list, err := m.Projects.List(ctx)
	if err != nil {
		return err
	}
	for _, p := range list {
		if p.Dir != c.Dir {
			continue
		}
		unlock, err := m.projectTryLock(ctx, p.ID)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			m.Log.Debug("repository cleanup waits: a setup of the project runs", "project_dir", c.Dir, "repo", c.Repo)
			return nil
		}
		defer unlock()
		// An owner's removal or delete meanwhile waits for this job rather than answering sandbox_busy.
		defer m.holdForCleanup(p.ID)()
		pending, err := m.pendingRepoCleanups(ctx, c.Dir)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(pending, func(r projects.RepoCleanup) bool { return r.ID == c.ID })
		if i < 0 {
			return nil
		}
		c = pending[i]
		break
	}
	return m.runRepoCleanup(ctx, api, c)
}

// pendingRepoCleanups are the pending repository cleanups in the project directory dir, oldest first.
func (m *Manager) pendingRepoCleanups(ctx context.Context, dir string) ([]projects.RepoCleanup, error) {
	list, err := m.Projects.RepoCleanups(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(c projects.RepoCleanup) bool { return c.Dir != dir }), nil
}

// runRepoCleanup runs one repository cleanup's job (JobRepoCleanup) and drops its record once the job is done; the
// caller holds the project's lock when the project exists. Every record has jobs of its own (layout.CleanupRecord of
// its id): a later removal of the same repository never meets the kept result of an earlier one.
func (m *Manager) runRepoCleanup(ctx context.Context, api flowdproto.API, c projects.RepoCleanup) error {
	repoDir, ok := layout.RepoDir(c.Repo)
	if !ok {
		return fmt.Errorf("repository %q names no directory", c.Repo)
	}
	record := layout.CleanupRecord(c.ID)
	id, err := cleanupJob{
		spec: func(n int) flowdproto.JobSpec {
			return flowdproto.JobSpec{ID: layout.RepoCleanupJobID(c.Dir, repoDir, record, n),
				Kind: flowdproto.JobRepoCleanup, ProjectDir: c.Dir, Repo: c.Repo, SessionIDs: c.SessionIDs}
		},
		attempt: c.Attempt,
		next:    func(ctx context.Context) (int, error) { return m.Projects.RepoCleanupAttempt(ctx, c.ID) },
		done:    func(ctx context.Context) error { return m.Projects.RepoCleanupDone(ctx, c.ID) },
	}.run(ctx, m, api)
	if err != nil {
		return err
	}
	m.Log.Info("repository cleanup done", "project_dir", c.Dir, "repo", c.Repo, "job", id)
	return nil
}

// cleanupIfWarm runs the pending cleanups in the background when the sandbox is warm; a sandbox that is not (stopped,
// or being brought up) runs them at its next bring-up (Warmed).
func (m *Manager) cleanupIfWarm() {
	m.cleaning.Add(1)
	go func() {
		defer m.cleaning.Done()
		ctx := m.base()
		api, err := m.Warm(ctx)
		if err != nil {
			m.Log.Debug("cleanup waits for the next bring-up", logging.Err(err))
			return
		}
		m.Cleanup(ctx, api)
	}()
}
