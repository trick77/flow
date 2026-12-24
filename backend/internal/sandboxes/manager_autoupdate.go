package sandboxes

import (
	"cmp"
	"context"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// DefaultAutoUpdateDelay is how long after Flow's start the first auto-update pass runs: the sessions' clocks start
// anew with it. The ones after follow AutoUpdateEvery.
const DefaultAutoUpdateDelay = 5 * time.Minute

// DefaultAutoUpdateEvery is the auto-update interval when AutoUpdateEvery is unset.
const DefaultAutoUpdateEvery = 5 * time.Minute

// RunAutoUpdate runs an auto-update pass (AutoUpdatePass) DefaultAutoUpdateDelay after its call and then every
// AutoUpdateEvery until ctx ends. It is independent of the janitor: JanitorEvery off does not switch it off. It
// does nothing without AutoUpdateOn or Quiet (the loop never runs for an unwired manager).
func (m *Manager) RunAutoUpdate(ctx context.Context) {
	if m.AutoUpdateOn == nil || m.Quiet == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(DefaultAutoUpdateDelay):
	}
	t := time.NewTicker(cmp.Or(m.AutoUpdateEvery, DefaultAutoUpdateEvery))
	defer t.Stop()
	for {
		m.AutoUpdatePass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GoAutoUpdate runs RunAutoUpdate in the background, held for WaitAutoUpdate. Call it once.
func (m *Manager) GoAutoUpdate(ctx context.Context) {
	m.autoUpdating.Go(func() { m.RunAutoUpdate(ctx) })
}

// WaitAutoUpdate waits, after GoAutoUpdate's ctx ended, for its loop: none of its writes lands after the database
// closed.
func (m *Manager) WaitAutoUpdate() { m.autoUpdating.Wait() }

// AutoUpdatePass rebuilds the sandbox by itself when the moment is good: the owner's switch is on, nothing works
// (Busy, Quiet) and the instance was made from an older base image than the alias names now — read in this pass
// under the lock (refreshImage), never the last answer and never the harness pins: newer pins than the published
// image would loop against it. A sandbox that is not warm is never started or touched for it. The run is recorded
// before the instance goes (a failed drop resets it, a failed bring-up keeps it: the next warm one reports the
// update rightly).
func (m *Manager) AutoUpdatePass(ctx context.Context) {
	if m.AutoUpdateOn == nil || m.Quiet == nil || m.Busy() || !m.AutoUpdateOn(ctx) {
		return
	}
	unlock, err := m.tryLock()
	if err != nil {
		return // something works on the sandbox after all: no noise
	}
	// Busy again with the lock held: an operation may have begun while this one waited (a project's setup holds no
	// sandbox lock). Before this pass's own operation begins, so it never counts itself.
	if m.Busy() {
		unlock()
		return
	}
	sb, err := m.Store.Get(ctx)
	if err != nil || sb.State != StateWarm {
		unlock()
		return
	}
	// Only a comparison of this pass may trigger: a failed one keeps the last answer, and one recorded stale from
	// before would drop the instance under a runtime that is briefly unreachable (the drop fails and settles a
	// healthy sandbox failed).
	stale, ok := m.refreshImage(ctx, sb.Instance, m.Log)
	if !ok || !stale || !m.Quiet(ctx) {
		unlock()
		return
	}
	if err := m.Store.SetAutoUpdateRun(ctx, sb.ID, sb.Harnesses); err != nil {
		unlock()
		m.Log.Warn("sandbox auto-update", "sandbox", sb.Instance, logging.Err(err))
		return
	}
	m.Log.Info("sandbox auto-update", "sandbox", sb.Instance)
	if err := m.rebuildLocked(ctx, unlock); err != nil {
		m.Log.Warn("sandbox auto-update", "sandbox", sb.Instance, logging.Err(err))
	}
}
