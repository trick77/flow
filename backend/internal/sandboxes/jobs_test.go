package sandboxes

import (
	"errors"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// AnyWarm never starts the sandbox: not warm is ErrNotWarm; once it is warm, its flowd runs the config sync.
func TestAnyWarmAndRunJob(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.AnyWarm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Fatalf("never brought up: %v", err)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	api, err := r.m.AnyWarm(ctx)
	if err != nil || api == nil {
		t.Fatalf("warm: %v", err)
	}
	// Without the cache it is found through the records.
	r.m.Forget()
	if api, err = r.m.AnyWarm(ctx); err != nil || api == nil {
		t.Fatalf("warm, not cached: %v", err)
	}
	// Stopped behind Flow's back, its connection still cached: no cached connection is handed out unchecked.
	_ = r.rt.Stop(ctx, InstanceName, time.Second)
	if _, err := r.m.AnyWarm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Fatalf("stopped behind the cache: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != "stopped" {
		t.Errorf("the stopped sandbox AnyWarm looked at is %s", d.State)
	}
	if api, err = r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := r.m.RunJob(ctx, api, flowdproto.JobSpec{ID: layout.ConfigSyncJobID("1"), Kind: flowdproto.JobConfigSync,
		Repo: "dev/agent-config", TimeoutSeconds: 120})
	if err != nil || !st.Done || st.ExitCode != 0 || st.Commit != "a3f9c21" || st.Files != 1036 {
		t.Fatalf("job %+v, %v", st, err)
	}
}
