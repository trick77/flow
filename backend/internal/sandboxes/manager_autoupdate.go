package sandboxes

import (
	"cmp"
	"context"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/sandbox"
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
//
// Its replacement is made first, beside the running sandbox and without the lock (prepareNext): unpacking the image
// is half of a rebuild's time. The moment is judged anew afterwards; one no longer good leaves the replacement for
// a later pass. Without one the sandbox stays as it is, whatever the cause: its bring-up would most likely fail the
// same way with the instance and its Docker data gone. The next pass tries again; Rebuild by hand needs none.
func (m *Manager) AutoUpdatePass(ctx context.Context) {
	sb, unlock, ok := m.autoUpdateDue(ctx)
	if !ok {
		return
	}
	if !m.nextUsable(ctx) {
		unlock()
		if !m.prepareNext(ctx) || ctx.Err() != nil {
			return
		}
		if sb, unlock, ok = m.autoUpdateDue(ctx); !ok {
			return
		}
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

// autoUpdateDue is AutoUpdatePass's judgement: ok with the sandbox's lock held (unlock) when the sandbox is to be
// rebuilt now, else the lock is free. A sandbox on the current image needs no replacement: one left over goes.
func (m *Manager) autoUpdateDue(ctx context.Context) (sb Sandbox, unlock func(), ok bool) {
	if m.AutoUpdateOn == nil || m.Quiet == nil || m.Busy() || !m.AutoUpdateOn(ctx) {
		return sb, nil, false
	}
	unlock, err := m.tryLock()
	if err != nil {
		return sb, nil, false // something works on the sandbox after all: no noise
	}
	defer func() {
		if !ok {
			unlock()
		}
	}()
	// Busy again with the lock held: an operation may have begun while this one waited (a project's setup holds no
	// sandbox lock). Before this pass's own operation begins, so it never counts itself.
	if m.Busy() {
		return sb, unlock, false
	}
	sb, err = m.Store.Get(ctx)
	if err != nil || sb.State != StateWarm {
		return sb, unlock, false
	}
	// Only a comparison of this pass may trigger: a failed one keeps the last answer, and one recorded stale from
	// before would drop the instance under a runtime that is briefly unreachable (the drop fails and settles a
	// healthy sandbox failed).
	stale, read := m.refreshImage(ctx, sb.Instance, m.Log)
	if read && !stale {
		m.dropNext(ctx)
	}
	return sb, unlock, read && stale && m.Quiet(ctx)
}

// NextInstanceName is the sandbox's replacement, made ahead by an auto-update pass and renamed by the bring-up.
const NextInstanceName = InstanceName + "-next"

// nextState is what this process knows of NextInstanceName. In memory on purpose: an instance found after a restart
// may be one whose create was cut off, so it is never used, only deleted.
type nextState int

const (
	nextUnknown nextState = iota // one may be left over
	nextNone
	nextReady // its create ended well
)

func (m *Manager) next() nextState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nextIs
}

func (m *Manager) setNext(s nextState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextIs = s
}

// nextUsable reports whether a replacement stands ready, made from the image the alias names now. One that is not,
// or could not be compared, is never used again (prepareNext and dropNext delete it). Called with the sandbox's lock.
func (m *Manager) nextUsable(ctx context.Context) bool {
	if m.next() != nextReady {
		return false
	}
	if stale, err := m.Runtime.ImageStale(ctx, NextInstanceName, m.Image); err != nil || stale {
		m.setNext(nextUnknown)
		return false
	}
	return true
}

// prepareNext makes the replacement, after deleting one left over. It holds no lock: the sandbox works on meanwhile,
// and a bring-up in that time finds none ready and makes its instance itself. No NIC and no limits yet: the address
// is the running sandbox's, and the start sets both. false when it could not be made.
func (m *Manager) prepareNext(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, bringTimeout)
	defer cancel()
	t0 := time.Now()
	m.setNext(nextUnknown) // a create that fails here may still end in Incus: dropNext must look
	err := m.removeInstance(ctx, NextInstanceName)
	if err == nil {
		err = m.Runtime.Create(ctx, sandbox.Spec{Name: NextInstanceName, Image: m.Image, Nesting: true})
	}
	if err != nil {
		m.Log.Warn("sandbox replacement not made ahead", "instance", NextInstanceName, logging.Err(err))
		return false
	}
	m.setNext(nextReady)
	m.Log.Info("sandbox replacement made ahead", "instance", NextInstanceName, "took", time.Since(t0))
	return true
}

// dropNext deletes a replacement nobody needs: the sandbox runs on the current image. Called with the sandbox's lock.
func (m *Manager) dropNext(ctx context.Context) {
	if m.next() == nextNone {
		return
	}
	m.setNext(nextUnknown)
	ctx, cancel := context.WithTimeout(ctx, removeTimeout) // the lock is held: a stalled delete must not keep it
	defer cancel()
	if err := m.removeInstance(ctx, NextInstanceName); err != nil {
		m.Log.Warn("sandbox replacement not deleted", "instance", NextInstanceName, logging.Err(err))
		return
	}
	m.setNext(nextNone)
}

// takeNext makes the replacement the sandbox's instance; false when there is none to use or the rename fails, and
// the bring-up creates one. Called with the sandbox's lock, the old instance gone.
func (m *Manager) takeNext(ctx context.Context, instance string) bool {
	if !m.nextUsable(ctx) {
		return false
	}
	m.setNext(nextUnknown)
	if err := m.Runtime.Rename(ctx, NextInstanceName, instance); err != nil {
		m.Log.Warn("sandbox replacement not taken", "instance", NextInstanceName, logging.Err(err))
		return false
	}
	m.setNext(nextNone)
	return true
}
