package sandboxes

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
)

// A bring-up that fails tells Failed once; an outcome failed again on a failed sandbox does not.
func TestFailed_toldOnEnteringFailed(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	told := 0
	r.m.Failed = func() { told++ }
	r.rt.ExecFunc = func(string, sandbox.Command) (sandbox.Result, error) {
		return sandbox.Result{ExitCode: 1, Stderr: []byte("no systemd")}, nil
	}
	r.m.Version = "other"
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Fatal("Ensure: no error")
	}
	if told != 1 {
		t.Fatalf("told %d", told)
	}
	if _, err := r.m.Ensure(ctx); err == nil || told != 1 {
		t.Errorf("retry: %v, told %d", err, told)
	}
}

// A repository's setup turning failed tells SetupFailed once with the project and the repository.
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
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); err == nil {
		t.Fatal("blocked project: no error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != pidTwo+" dev/alpha "+projects.SetupFailed {
		t.Errorf("told %v", told)
	}
}

// A sandbox recorded warm whose instance is found not running stopped on its own: told once. The owner's stop is
// not.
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
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) || stops != 1 {
		t.Errorf("owner's stop: %v, told %d", err, stops)
	}
}
