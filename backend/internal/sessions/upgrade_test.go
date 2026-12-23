package sessions

import (
	"context"
	"sync"
	"testing"
	"time"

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

// An open turn of any kind, scheduled work, running background tasks and the owner's bash-mode runs keep an outdated
// host; a quiet one beside them stops in the same pass.
func TestUpgradeStop_keeps(t *testing.T) {
	r, now, api, ids := upgradeRig(t, 8)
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
	r.sb.api.SetUserRuns(kept[6], 1)
	*now = now.Add(upgradeStopAfter)
	if n := idlePass(t, r); n != 1 || running(t, r, quiet) {
		t.Fatalf("stopped %d, quiet runs %v", n, running(t, r, quiet))
	}
	for i, id := range kept {
		if !running(t, r, id) {
			t.Errorf("kept session %s stopped", id)
		}
		// Asked once with a schedule or background tasks (clearDeadHost: does the host still run) and for its runs.
		if c, want := api.count(id), map[bool]int{true: 1}[i >= 4]; c != want {
			t.Errorf("kept session %s asked %d times, want %d", id, c, want)
		}
	}
}
