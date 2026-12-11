package sessions

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// countingAPI counts the Session calls per session id.
type countingAPI struct {
	flowdproto.API
	mu    sync.Mutex
	calls map[string]int
}

func (c *countingAPI) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	c.mu.Lock()
	c.calls[id]++
	c.mu.Unlock()
	return c.API.Session(ctx, id)
}

func (c *countingAPI) count(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[id]
}

// upgradeRig is an idleRig whose sessions' hosts start on release r1, after which flowd runs r2, with flowd's
// Session calls counted.
func upgradeRig(t *testing.T, n int) (*rig, *time.Time, *countingAPI, []string) {
	t.Helper()
	r, now := idleRig(t)
	r.sb.api.SetRelease("r1")
	ids := make([]string, n)
	for i := range ids {
		ids[i] = newSession(t, r)
	}
	r.sb.api.SetRelease("r2")
	api := &countingAPI{API: r.sb.api, calls: map[string]int{}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	idlePass(t, r) // first sight
	return r, now, api, ids
}

func running(t *testing.T, r *rig, id string) bool {
	t.Helper()
	return hostUnit(t, r, id) == flowdproto.UnitActive
}

// A host an older release started stops after upgradeStopAfter without activity, well before the idle stop; a host
// on flowd's release is asked once and then left alone, without a second question while it runs. The next message
// starts the stopped one on the new release.
func TestUpgradeStop_outdatedStoppedCurrentKept(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 2)
	outdated, current := ids[0], ids[1]
	r.sb.api.SetHostRelease(current, "r2")
	*now = now.Add(upgradeStopAfter - time.Second)
	if n := idlePass(t, r); n != 0 || api.count(outdated) != 0 || api.count(current) != 0 {
		t.Fatalf("before the period: stopped %d, asked %d/%d", n, api.count(outdated), api.count(current))
	}
	*now = now.Add(time.Second)
	if n := idlePass(t, r); n != 1 || running(t, r, outdated) || !running(t, r, current) {
		t.Fatalf("stopped %d, outdated runs %v, current runs %v", n, running(t, r, outdated), running(t, r, current))
	}
	if c := api.count(current); c != 1 {
		t.Fatalf("current host asked %d times, want 1", c)
	}
	*now = now.Add(time.Minute)
	if n := idlePass(t, r); n != 0 || !running(t, r, current) || api.count(current) != 1 {
		t.Errorf("second pass: stopped %d, current asked %d times", n, api.count(current))
	}
	if _, err := r.svc.Command(t.Context(), outdated, "c1", event.CmdMessageSend,
		event.MessageSend{Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	st, err := r.sb.api.Session(t.Context(), outdated)
	if err != nil || st.Unit != flowdproto.UnitActive || st.Release != "r2" {
		t.Errorf("restarted: %+v, %v", st, err)
	}
}

// Activity resets the period; the idle stop off leaves the upgrade stop on; the idle stop on still stops an outdated
// host whose turn waits on the owner, which the upgrade stop never does.
func TestUpgradeStop_clock(t *testing.T) {
	r, now, _, ids := upgradeRig(t, 2)
	touched, quiet := ids[0], ids[1]
	r.svc.IdleStopAfter = 0
	*now = now.Add(upgradeStopAfter / 2)
	r.svc.Touch(touched)
	*now = now.Add(upgradeStopAfter / 2)
	if n := idlePass(t, r); n != 1 || !running(t, r, touched) || running(t, r, quiet) {
		t.Fatalf("stopped %d, touched runs %v, quiet runs %v", n, running(t, r, touched), running(t, r, quiet))
	}
	*now = now.Add(upgradeStopAfter / 2)
	if n := idlePass(t, r); n != 1 || running(t, r, touched) {
		t.Errorf("touched a period ago: stopped %d, runs %v", n, running(t, r, touched))
	}

	r, now, _, ids = upgradeRig(t, 1)
	if err := r.svc.Store.ApplyMirror(t.Context(), ids[0], Mirror{Status: "approval", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(r.svc.IdleStopAfter)
	if n := idlePass(t, r); n != 1 || running(t, r, ids[0]) {
		t.Errorf("idle stop: stopped %d, runs %v", n, running(t, r, ids[0]))
	}
}

// An open turn of any kind, scheduled work and running background tasks keep an outdated host; a quiet one beside
// them stops in the same pass.
func TestUpgradeStop_keeps(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 7)
	ctx := t.Context()
	quiet, kept := ids[0], ids[1:]
	for i, status := range []string{"working", "approval", "question", "plan"} {
		if err := r.svc.Store.ApplyMirror(ctx, kept[i], Mirror{Status: status, TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
	}
	se, err := r.svc.Store.Get(ctx, kept[4])
	if err != nil {
		t.Fatal(err)
	}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{scheduleEvent(t, 1000, 1)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	one := 1
	if err := r.svc.Store.ApplyMirror(ctx, kept[5], Mirror{Background: &one}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 1 || running(t, r, quiet) {
		t.Fatalf("stopped %d, quiet runs %v", n, running(t, r, quiet))
	}
	for _, id := range kept {
		if !running(t, r, id) {
			t.Errorf("kept session %s stopped", id)
		}
		if c := api.count(id); c != 0 {
			t.Errorf("kept session %s asked %d times", id, c)
		}
	}
}

// The upgrade stop leaves the session's terminals open: the owner may work in them.
func TestUpgradeStop_leavesTerminals(t *testing.T) {
	r, now, _, ids := upgradeRig(t, 1)
	closed := 0
	r.svc.CloseTerminals = func(context.Context, flowdproto.API, string) error {
		closed++
		return nil
	}
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 1 || running(t, r, ids[0]) || closed != 0 {
		t.Errorf("stopped %d, runs %v, terminals closed %d times", n, running(t, r, ids[0]), closed)
	}
}

// The owner's open bash-mode runs (running, or detached with their leftovers) keep an outdated host, asked again
// every pass, for up to backgroundKeep; once none is left the next pass stops it.
func TestUpgradeStop_userRunsKeepHost(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 2)
	kept, quiet := ids[0], ids[1]
	r.sb.api.SetUserRuns(kept, 1)
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 1 || !running(t, r, kept) || running(t, r, quiet) || api.count(kept) != 1 {
		t.Fatalf("stopped %d, kept runs %v, quiet runs %v, kept asked %d", n, running(t, r, kept),
			running(t, r, quiet), api.count(kept))
	}
	*now = now.Add(time.Minute)
	if n := idlePass(t, r); n != 0 || !running(t, r, kept) || api.count(kept) != 2 {
		t.Fatalf("still running: stopped %d, asked %d", n, api.count(kept))
	}
	r.sb.api.SetUserRuns(kept, 0)
	if n := idlePass(t, r); n != 1 || running(t, r, kept) {
		t.Errorf("none left: stopped %d, runs %v", n, running(t, r, kept))
	}

	r, now, _, ids = upgradeRig(t, 1)
	r.sb.api.SetUserRuns(ids[0], 1)
	*now = now.Add(backgroundKeep)
	if n := idlePass(t, r); n != 1 || running(t, r, ids[0]) {
		t.Errorf("past backgroundKeep: stopped %d, runs %v", n, running(t, r, ids[0]))
	}
}

// A schedule dropped between the pass's look and the session's lock (the follower ended) leaves the host alone:
// upgradeStopOne asks again under the lock and never queries flowd.
func TestUpgradeStop_scheduleDroppedUnderLock(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 1)
	id := ids[0]
	*now = now.Add(upgradeStopAfter)
	unlock := r.svc.Lock(id)
	type result struct {
		stopped bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		stopped, err := r.svc.upgradeStopOne(t.Context(), api, id, "r2")
		done <- result{stopped, err}
	}()
	waittest.For(t, "upgradeStopOne waiting for the session's lock", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.locks[id] != nil && r.svc.locks[id].users == 2
	})
	r.svc.dropScheduled(id)
	unlock()
	res := waittest.Recv(t, "upgradeStopOne's answer", done)
	if res.err != nil || res.stopped || !running(t, r, id) || api.count(id) != 0 {
		t.Errorf("stopped %v, %v, runs %v, asked %d", res.stopped, res.err, running(t, r, id), api.count(id))
	}
}

// A host whose release flowd cannot tell is kept and asked again on the next pass, not remembered as current.
func TestUpgradeStop_unknownHostRelease(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 1)
	r.sb.api.SetHostRelease(ids[0], "")
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 0 || !running(t, r, ids[0]) || api.count(ids[0]) != 1 {
		t.Fatalf("unknown: stopped %d, runs %v, asked %d", n, running(t, r, ids[0]), api.count(ids[0]))
	}
	r.sb.api.SetHostRelease(ids[0], "r1")
	if n := idlePass(t, r); n != 1 || running(t, r, ids[0]) {
		t.Errorf("known: stopped %d, runs %v", n, running(t, r, ids[0]))
	}
}

// A flowd that names no release (a build outside a release directory) turns the upgrade stop off, without a question;
// once it names one, the next pass stops the host.
func TestUpgradeStop_noRelease(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 1)
	r.sb.api.SetRelease("")
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 0 || !running(t, r, ids[0]) || api.count(ids[0]) != 0 {
		t.Fatalf("stopped %d, runs %v, asked %d", n, running(t, r, ids[0]), api.count(ids[0]))
	}
	r.sb.api.SetRelease("r2")
	if n := idlePass(t, r); n != 1 || running(t, r, ids[0]) {
		t.Errorf("with a release: stopped %d, runs %v", n, running(t, r, ids[0]))
	}
}
