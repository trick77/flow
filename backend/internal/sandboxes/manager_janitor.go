package sandboxes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

// janitorLog is the janitor's logger: JanitorLog, else the manager's.
func (m *Manager) janitorLog() *slog.Logger {
	if m.JanitorLog != nil {
		return m.JanitorLog
	}
	return m.Log
}

// janitorRun is a pass's short id, so a log viewer can group its records.
func janitorRun() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// DefaultJanitorDelay is how long after Flow's start the first janitor pass runs: past the reconnects and bring-ups a
// start sets off.
const DefaultJanitorDelay = 5 * time.Minute

// RunJanitor runs a janitor pass on the sandbox while it runs (JanitorPass) JanitorDelay after its call and then every
// JanitorEvery until ctx ends; at once returns while JanitorEvery is 0.
func (m *Manager) RunJanitor(ctx context.Context) {
	if m.JanitorEvery <= 0 {
		return
	}
	delay := m.JanitorDelay
	if delay <= 0 {
		delay = DefaultJanitorDelay
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}
	t := time.NewTicker(m.JanitorEvery)
	defer t.Stop()
	for {
		m.JanitorPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GoJanitor runs RunJanitor in the background and returns the bring-up hook (JanitorAfterStart's work, for the
// Warmed hook), both held for WaitJanitor. Call it once. The hook does nothing while JanitorEvery is 0 (the janitor
// is off) or once ctx has ended (shutdown began); a call it lets through is counted before shutdown can end the wait,
// so WaitJanitor also waits for it.
func (m *Manager) GoJanitor(ctx context.Context) (afterStart func(api flowdproto.API)) {
	m.janitoring.Go(func() { m.RunJanitor(ctx) })
	g := &janitorGate{}
	// Holds the count above zero until the gate is closed, so a hook's Add never meets a Wait at zero.
	m.janitoring.Go(func() {
		<-ctx.Done()
		g.mu.Lock()
		g.closed = true
		g.mu.Unlock()
	})
	return func(api flowdproto.API) {
		if m.JanitorEvery <= 0 {
			return
		}
		g.mu.Lock()
		if g.closed || ctx.Err() != nil {
			g.mu.Unlock()
			return
		}
		m.janitoring.Add(1)
		g.mu.Unlock()
		defer m.janitoring.Done()
		m.JanitorAfterStart(ctx, api)
	}
}

// janitorGate closes GoJanitor's bring-up hook once its ctx ended.
type janitorGate struct {
	mu     sync.Mutex
	closed bool
}

// WaitJanitor waits, after GoJanitor's ctx ended, for its RunJanitor and every bring-up call its hook let through:
// no write of theirs lands after the database closed.
func (m *Manager) WaitJanitor() { m.janitoring.Wait() }

// JanitorPass runs flowd's janitor on the sandbox when it is warm and running; a stopped one is never started for
// it. Two calls: the releases and OpenCode retries under the lock (fast; skipped while a bring-up holds the lock),
// then Docker without it, since a prune may take minutes and must not hold up a session's start. One log record
// (logJanitor). Then the pending project cleanups (Cleanup). Last, whatever the rest did, the base image comparison
// (janitorRefreshImage), stopped sandbox included: a base image published since the last bring-up shows outdated
// here.
func (m *Manager) JanitorPass(ctx context.Context) {
	defer m.janitorRefreshImage(ctx)
	run := janitorRun()
	api, err := m.Warm(ctx)
	if err != nil {
		if !errors.Is(err, ErrNotWarm) && !errors.Is(err, ErrMayRun) && !errors.Is(err, ErrNotFound) &&
			ctx.Err() == nil {
			m.janitorLog().Warn("janitor: sandbox not reached", "run", run, "sandbox", InstanceName, "err", err)
		}
		return
	}
	t0 := time.Now()
	r, err := m.janitorLocked(ctx, api, true)
	if err == nil || !errors.Is(err, ErrMayRun) {
		d, derr := api.Janitor(ctx, flowdproto.JanitorOptions{SkipReleases: true})
		r.Docker = d.Docker
		err = errors.Join(err, derr)
	}
	m.logJanitor(ctx, run, InstanceName, r, time.Since(t0), err)
	// A deleted project's cleanup that failed retries here too, not only at the next bring-up.
	m.Cleanup(ctx, api)
}

// janitorRefreshImage is the janitor's base image comparison (refreshImage), under the lock: unlocked, a read of the
// old instance could land after a rebuild cleared the flag and set it again. Skipped while a bring-up holds the lock
// (ErrMayRun); that bring-up compares at its end.
func (m *Manager) janitorRefreshImage(ctx context.Context) {
	unlock, err := m.lockCtx(ctx, true)
	if err != nil {
		return
	}
	defer unlock()
	m.refreshImage(ctx, InstanceName, m.janitorLog())
}

// JanitorAfterStart runs flowd's janitor without Docker on a sandbox just brought up: right after a start every
// container without a restart policy is exited, so only the releases and the OpenCode retries go. It checks neither
// JanitorEvery nor shutdown and is not waited for: the Warmed hook calls it through GoJanitor's hook, which does both.
func (m *Manager) JanitorAfterStart(ctx context.Context, api flowdproto.API) {
	t0 := time.Now()
	r, err := m.janitorLocked(ctx, api, false)
	m.logJanitor(ctx, "start", InstanceName, r, time.Since(t0), err)
}

// janitorLocked makes flowd's releases call ({SkipDocker}) under the lock, the one a delivery holds, so no release
// arrives while flowd decides which to keep. warm: give up at once (ErrMayRun) while a bring-up holds the lock
// instead of waiting for it.
func (m *Manager) janitorLocked(ctx context.Context, api flowdproto.API, warm bool) (flowdproto.JanitorReport, error) {
	unlock, err := m.lockCtx(ctx, warm)
	if err != nil {
		return flowdproto.JanitorReport{}, err
	}
	defer unlock()
	return api.Janitor(ctx, flowdproto.JanitorOptions{SkipDocker: true})
}

// logJanitor writes one janitor run's record, with fields a log viewer filters on. run is the pass's id, "start"
// after a bring-up.
func (m *Manager) logJanitor(ctx context.Context, run, instance string, r flowdproto.JanitorReport,
	took time.Duration, err error) {
	attrs := []any{"run", run, "sandbox", instance,
		"releases_removed", len(r.ReleasesRemoved), "freed_bytes", r.FreedBytes, "docker", r.Docker, "opencode_dropped", r.OpenCodeDropped,
		"duration_ms", took.Milliseconds()}
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelWarn
		attrs = append(attrs, "err", err)
	}
	m.janitorLog().Log(ctx, level, "janitor", attrs...)
}

// Orphans logs one warning per instance in Flow's Incus project that no sandbox row names. Never removes one: a dev
// and a production Flow may share the project, so an instance unknown here may be the other's.
func (m *Manager) Orphans(ctx context.Context) {
	states, err := m.Runtime.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			m.janitorLog().Warn("janitor: listing instances", "err", err)
		}
		return
	}
	known := map[string]bool{}
	switch sb, err := m.Store.Get(ctx); {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		if ctx.Err() == nil {
			m.janitorLog().Warn("janitor: reading the sandbox", "err", err)
		}
		return
	default:
		known[sb.Instance] = true
	}
	for _, st := range states {
		if !known[st.Name] {
			m.janitorLog().Warn("janitor: orphan instance", "instance", st.Name, "status", st.Status,
				"hint", "no sandbox row: not Flow's or left over; remove it by hand if it is")
		}
	}
}
