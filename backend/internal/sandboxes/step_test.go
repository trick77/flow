package sandboxes

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
)

// recordSteps has every change event record the step reported then; the returned func reads them, runs of the same
// step folded into one.
func recordSteps(r *rig) func() []stepState {
	var mu sync.Mutex
	var seen []stepState
	r.m.Changed = func() {
		s := r.m.currentStep()
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 || seen[len(seen)-1] != s {
			seen = append(seen, s)
		}
	}
	return func() []stepState {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// finishWhenStarted waits until a held job started, then finishes it.
func finishWhenStarted(t *testing.T, r *rig, id string) {
	t.Helper()
	waittest.For(t, "job "+id+" started", func() bool {
		return slices.ContainsFunc(r.d.fake.JobSpecs(), func(j flowdproto.JobSpec) bool { return j.ID == id })
	})
	r.d.fake.FinishJob(id)
}

func noStep(t *testing.T, m *Manager, when string) {
	t.Helper()
	if d := m.Describe(t.Context()); d.Step != "" || d.StepRepo != "" {
		t.Errorf("%s: step %q %q", when, d.Step, d.StepRepo)
	}
}

// A first bring-up names its steps in order: the instance's, flowd's, then each project's checkouts and scripts with
// their repository; it ends warm with none.
func TestStep_bringUpInOrder(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.SetRelease("old") // a delivery
	r.d.fake.HoldJobs = true   // the scripts run until finished, as real ones do
	steps := recordSteps(r)
	done := make(chan error, 1)
	go func() { _, err := r.m.Ensure(t.Context()); done <- err }()
	finishWhenStarted(t, r, setupID("two-000002", "dev/alpha", 0))
	finishWhenStarted(t, r, setupID("two-000002", "dev/beta", 0))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := steps()
	want := []stepState{{}, {step: apitypes.SandboxStepCreate}, {step: apitypes.SandboxStepStart},
		{step: apitypes.SandboxStepConnect}, {step: apitypes.SandboxStepFlowd}, {step: apitypes.SandboxStepEnv}}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("steps %+v", got)
	}
	var two []stepState
	for _, s := range got {
		if s.repo == "dev/alpha" || s.repo == "dev/beta" {
			two = append(two, s)
		}
	}
	wantTwo := []stepState{{apitypes.SandboxStepCheckout, "dev/alpha", pidTwo},
		{apitypes.SandboxStepCheckout, "dev/beta", pidTwo}, {apitypes.SandboxStepSetupScript, "dev/alpha", pidTwo},
		{apitypes.SandboxStepSetupScript, "dev/beta", pidTwo}}
	if !slices.Equal(two, wantTwo) {
		t.Errorf("project steps %+v (all %+v)", two, got)
	}
	noStep(t, r.m, "warm")
}

// A failed checkout ends its step all the same.
func TestStep_clearedAfterFailures(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.twoRepoProject(t)
	steps := recordSteps(r)
	r.d.fake.SetRepoErr("dev/alpha", errors.New("clone refused"))
	r.d.fake.SetRepoErr("dev/beta", errors.New("clone refused"))
	r.m.SetupProject(pidTwo)
	waitIdle(t, r.m)
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != projects.SetupFailed {
		t.Fatalf("alpha %+v", row)
	}
	if !slices.Contains(steps(), stepState{apitypes.SandboxStepCheckout, "dev/beta", pidTwo}) {
		t.Errorf("steps %+v", steps())
	}
	noStep(t, r.m, "after a failed checkout")
}
