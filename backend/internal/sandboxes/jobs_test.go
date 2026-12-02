package sandboxes

import (
	"errors"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// AnyWarm never starts a sandbox: none warm is ErrNotWarm; once one is warm, its flowd runs the config sync.
func TestAnyWarmAndRunJob(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.AnyWarm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Fatalf("none warm: %v", err)
	}
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	api, err := r.m.AnyWarm(ctx)
	if err != nil || api == nil {
		t.Fatalf("one warm: %v", err)
	}
	// Without the cache it is found through the records.
	r.m.Forget(pid)
	if api, err = r.m.AnyWarm(ctx); err != nil || api == nil {
		t.Fatalf("one warm, not cached: %v", err)
	}
	// A second warm sandbox serves when the first stopped behind Flow's back (its connection still cached); with both
	// stopped, no cached connection is handed out unchecked.
	r.twoRepoProject(t)
	if _, err := r.m.Ensure(ctx, pidTwo); err != nil {
		t.Fatal(err)
	}
	_ = r.rt.Stop(ctx, InstanceName(pid), time.Second)
	if _, err := r.m.AnyWarm(ctx); err != nil {
		t.Fatalf("one of two stopped: %v", err)
	}
	_ = r.rt.Stop(ctx, InstanceName(pidTwo), time.Second)
	if _, err := r.m.AnyWarm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Fatalf("both stopped behind the cache: %v", err)
	}
	if d := r.m.Describe(ctx, pid); d.State != "stopped" {
		t.Errorf("a stopped sandbox AnyWarm looked at is %s", d.State)
	}
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	st, err := r.m.RunJob(ctx, api, flowdproto.JobSpec{ID: layout.ConfigSyncJobID("1"), Kind: flowdproto.JobConfigSync,
		Repo: "dev/agent-config", TimeoutSeconds: 120})
	if err != nil || !st.Done || st.ExitCode != 0 || st.Commit != "a3f9c21" || st.Files != 1036 {
		t.Fatalf("job %+v, %v", st, err)
	}
}
