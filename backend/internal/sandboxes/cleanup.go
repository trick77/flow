package sandboxes

import (
	"context"
	"errors"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
)

// cleanupWait bounds the wait for one cleanup job: its time limit and the unit's grace behind it.
const cleanupWait = flowdproto.JobTimeout + setupGrace

// Cleanup runs every pending project cleanup (projects.Cleanup) in the sandbox api reaches: a new attempt once the
// previous one ended (a job id with a result never runs again; cleanup), and a record goes once its job exits 0. A
// failure is logged; the record stays for the next pass. One pass at a time: a delete's pass and a bring-up's would
// otherwise start two jobs for one project. Called from Warmed, after a delete in a warm sandbox and from every
// janitor pass (a sandbox warm for weeks retries too); it never starts a sandbox.
func (m *Manager) Cleanup(ctx context.Context, api flowdproto.API) {
	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()
	list, err := m.Projects.Cleanups(ctx)
	if err != nil {
		m.Log.Error("project cleanups not read", "err", err)
		return
	}
	for _, c := range list {
		if err := m.cleanup(ctx, api, c); err != nil {
			m.Log.Warn("project cleanup failed, runs again at the next pass", "projectDir", c.Dir, "err", err)
		}
	}
}

// cleanup runs one record's job. The previous attempt's job is asked for first, and the attempt goes up only once
// that one reported its end: one that still runs (a pass cut off by its wait, or by Flow's restart) is waited for
// rather than joined by a second job on the same directory, and one that ended well only drops the record. One that
// failed, was cut off or is unknown to flowd (a new instance) makes a new attempt.
func (m *Manager) cleanup(ctx context.Context, api flowdproto.API, c projects.Cleanup) error {
	ctx, cancel := context.WithTimeout(ctx, cleanupWait)
	defer cancel()
	specOf := func(n int) flowdproto.JobSpec {
		return flowdproto.JobSpec{ID: layout.CleanupJobID(c.Dir, n), Kind: flowdproto.JobProjectCleanup,
			ProjectDir: c.Dir, SessionIDs: c.SessionIDs}
	}
	var spec flowdproto.JobSpec
	var st flowdproto.JobState
	if c.Attempt > 0 {
		prev := specOf(c.Attempt)
		got, err := api.Job(ctx, prev.ID)
		switch {
		case errors.Is(err, flowdproto.ErrNotFound):
		case err != nil:
			return err
		case got.Done && got.ExitCode == 0 && !got.TimedOut:
			spec, st = prev, got
		case got.Running():
			// Its end decides; a failure makes the next pass's new attempt.
			spec = prev
			if st, err = m.waitJob(ctx, api, prev); err != nil {
				return err
			}
		}
	}
	if spec.ID == "" {
		n, err := m.Projects.CleanupAttempt(ctx, c.Dir)
		if err != nil {
			return err
		}
		spec = specOf(n)
		if st, err = m.waitJob(ctx, api, spec); err != nil {
			return err
		}
	}
	if st.ExitCode != 0 || st.TimedOut {
		return fmt.Errorf("job %s exited with status %d", spec.ID, st.ExitCode)
	}
	if err := m.Projects.CleanupDone(context.WithoutCancel(ctx), c.Dir); err != nil {
		return err
	}
	m.Log.Info("project cleanup done", "projectDir", c.Dir, "job", spec.ID)
	return nil
}

// cleanupIfWarm runs the pending cleanups in the background when the sandbox is warm; a sandbox that is not (stopped,
// or being brought up) runs them at its next bring-up (Warmed).
func (m *Manager) cleanupIfWarm() {
	m.cleaning.Add(1)
	go func() {
		defer m.cleaning.Done()
		ctx := context.Background()
		api, err := m.Warm(ctx)
		if err != nil {
			m.Log.Debug("project cleanup waits for the next bring-up", "err", err)
			return
		}
		m.Cleanup(ctx, api)
	}()
}
