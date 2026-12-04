package sandboxes

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandbox/sandboxfake"
)

// A bring-up that fails tells Failed once with its code; an outcome failed again on a failed sandbox does not, and
// Reconcile's repair at startup stays silent.
func TestFailed_toldOnEnteringFailed(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var codes []string
	r.m.Failed = func(code string) { codes = append(codes, code) }
	r.rt.ExecFunc = func(string, sandbox.Command) (sandbox.Result, error) {
		return sandbox.Result{ExitCode: 1, Stderr: []byte("no systemd")}, nil
	}
	r.m.Version = "other"
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Fatal("Ensure: no error")
	}
	if len(codes) != 1 || codes[0] != "sandbox_unavailable" {
		t.Fatalf("codes %v", codes)
	}
	sb, err := r.m.Store.Get(ctx)
	if err != nil || sb.State != StateFailed {
		t.Fatalf("row %+v, %v", sb, err)
	}
	r.m.settle(ctx, &sb, StateFailed, "sandbox_unavailable")
	if len(codes) != 1 {
		t.Errorf("failed to failed told it again: %v", codes)
	}
	if err := r.m.Store.SetState(ctx, sb.ID, StateSetup, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if sb, _ := r.m.Store.Get(ctx); sb.State != StateFailed || len(codes) != 1 {
		t.Errorf("Reconcile: state %s, codes %v", sb.State, codes)
	}
}

// failingStop refuses every Stop.
type failingStop struct{ *sandboxfake.Runtime }

func (failingStop) Stop(context.Context, string, time.Duration) error {
	return errors.New("incus away")
}

// Failed counts the state before the operation, not the setup or stopping it wrote: a retry of a failed sandbox
// that fails again, its setup mark (Setup) and a stop of it that fails are no news; a failure after it was warm
// again is.
func TestFailed_retriesOfAFailedSandboxAreSilent(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var codes []string
	r.m.Failed = func(code string) { codes = append(codes, code) }
	failing := func(string, sandbox.Command) (sandbox.Result, error) {
		return sandbox.Result{ExitCode: 1, Stderr: []byte("no systemd")}, nil
	}
	r.rt.ExecFunc = failing
	r.m.Version = "other"
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Fatal("Ensure: no error")
	}
	if _, err := r.m.Ensure(ctx); err == nil || len(codes) != 1 {
		t.Fatalf("retry: %v, codes %v", err, codes)
	}
	r.m.markSetup() // a start's setup mark over the failed row, then the bring-up
	if _, err := r.m.Ensure(ctx); err == nil || len(codes) != 1 {
		t.Fatalf("start after the mark: %v, codes %v", err, codes)
	}
	r.m.Runtime = failingStop{r.rt}
	if err := r.m.Stop(ctx); err == nil || len(codes) != 1 {
		t.Fatalf("stop: %v, codes %v", err, codes)
	}
	r.m.Runtime = r.rt

	r.rt.ExecFunc, r.m.Version = nil, "fake"
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second) // behind Flow's back: the next start delivers again and fails
	r.rt.ExecFunc, r.m.Version = failing, "other"
	if _, err := r.m.Ensure(ctx); err == nil || len(codes) != 2 {
		t.Errorf("failure after warm: %v, codes %v", err, codes)
	}
}

// A repository's setup turning failed tells SetupFailed once with the project and the repository; failing again
// does not.
func TestSetupFailed_toldOnEnteringFailed(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.SetRepoErr("dev/alpha", errors.New("repository not found"))
	var mu sync.Mutex
	var told []string
	r.m.SetupFailed = func(projectID string, repo projects.Repo) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, projectID+" "+repo.FullName+" "+repo.SetupStatus)
	}
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if err := r.m.ProjectReady(ctx, api, pidTwo); err == nil {
		t.Fatal("blocked project: no error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != pidTwo+" dev/alpha "+projects.SetupFailed {
		t.Errorf("told %v", told)
	}
}

// stopsAfterOneLook answers the first State as running and stops the instance right after: the instance stops
// between Warm's look and the reconnect.
type stopsAfterOneLook struct {
	*sandboxfake.Runtime
	looks int
}

func (s *stopsAfterOneLook) State(ctx context.Context, name string) (sandbox.State, error) {
	st, err := s.Runtime.State(ctx, name)
	if s.looks++; s.looks == 1 {
		_ = s.Stop(ctx, name, time.Second)
	}
	return st, err
}

// A sandbox recorded warm whose instance is found not running stopped on its own: told once, by the look of Warm
// and by the reconnect alike. The owner's stop, and Warm on a sandbox recorded stopped, are not.
func TestStoppedUnexpectedly(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	stops := 0
	r.m.StoppedUnexpectedly = func() { stops++ }
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second) // behind Flow's back
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) || stops != 1 {
		t.Fatalf("Warm: %v, told %d", err, stops)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) || stops != 1 {
		t.Errorf("Warm of a sandbox recorded stopped: %v, told %d", err, stops)
	}

	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	r.m.Runtime = &stopsAfterOneLook{Runtime: r.rt}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) || stops != 2 {
		t.Fatalf("reconnect: %v, told %d", err, stops)
	}
	r.m.Runtime = r.rt

	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) || stops != 2 {
		t.Errorf("owner's stop: %v, told %d", err, stops)
	}
}
