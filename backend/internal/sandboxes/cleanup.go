package sandboxes

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
)

// cleanupWait bounds the wait for one cleanup job: its time limit and the unit's grace behind it.
const cleanupWait = flowdproto.JobTimeout + setupGrace

// Cleanup runs every pending project cleanup (projects.Cleanup) in the sandbox api reaches: each run is a new attempt
// (a job id with a result never runs again), and a record goes once its job exits 0. A failure is logged; the record
// stays for the next bring-up. One pass at a time: a delete's pass and a bring-up's would otherwise start two jobs for
// one project. Called from Warmed and after a delete in a warm sandbox; it never starts a sandbox.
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
			m.Log.Warn("project cleanup failed, runs again at the next bring-up", "projectDir", c.Dir, "err", err)
		}
	}
}

func (m *Manager) cleanup(ctx context.Context, api flowdproto.API, c projects.Cleanup) error {
	n, err := m.Projects.CleanupAttempt(ctx, c.Dir)
	if err != nil {
		return err
	}
	spec := flowdproto.JobSpec{ID: layout.CleanupJobID(c.Dir, n), Kind: flowdproto.JobProjectCleanup,
		ProjectDir: c.Dir, SessionIDs: c.SessionIDs}
	ctx, cancel := context.WithTimeout(ctx, cleanupWait)
	defer cancel()
	st, err := m.waitJob(ctx, api, spec)
	if err != nil {
		return err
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
