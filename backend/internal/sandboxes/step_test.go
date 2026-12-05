package sandboxes

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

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

// waitStep waits until the sandbox reports step and repo.
func waitStep(t *testing.T, m *Manager, step apitypes.SandboxStep, repo string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d, err := m.Lookup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if d.Step == step && d.StepRepo == repo {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("step %q %q, want %q %q", d.Step, d.StepRepo, step, repo)
		}
		time.Sleep(time.Millisecond)
	}
}

// finishWhenStarted waits until a held job started, then finishes it.
func finishWhenStarted(t *testing.T, r *rig, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.ContainsFunc(r.d.fake.JobSpecs(), func(j flowdproto.JobSpec) bool { return j.ID == id }) {
		if time.Now().After(deadline) {
			t.Fatalf("job %s never started", id)
		}
		time.Sleep(time.Millisecond)
	}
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
	steps := recordSteps(r)
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := steps()
	want := []stepState{{}, {step: apitypes.SandboxStepCreate}, {step: apitypes.SandboxStepStart},
		{step: apitypes.SandboxStepConnect}, {step: apitypes.SandboxStepFlowd}, {step: apitypes.SandboxStepEnv}}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("steps %+v", got)
	}
	if got[len(got)-1] != (stepState{}) {
		t.Errorf("last step %+v", got[len(got)-1])
	}
	var two []stepState
	for _, s := range got {
		if s.repo == "dev/alpha" || s.repo == "dev/beta" {
			two = append(two, s)
		}
	}
	wantTwo := []stepState{{apitypes.SandboxStepCheckout, "dev/alpha"}, {apitypes.SandboxStepCheckout, "dev/beta"},
		{apitypes.SandboxStepSetupScript, "dev/alpha"}, {apitypes.SandboxStepSetupScript, "dev/beta"}}
	if !slices.Equal(two, wantTwo) {
		t.Errorf("project steps %+v (all %+v)", two, got)
	}
	if !slices.Contains(got, stepState{apitypes.SandboxStepCheckout, "trick77/toolkit"}) {
		t.Errorf("no checkout of the other project: %+v", got)
	}
	noStep(t, r.m, "warm")
}

// gatedRepos holds EnsureRepo of one repository until released.
type gatedRepos struct {
	flowdproto.API
	repo    string
	entered chan struct{}
	release chan struct{}
}

func (g gatedRepos) EnsureRepo(ctx context.Context, s flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	if s.Repo == g.repo {
		g.entered <- struct{}{}
		<-g.release
	}
	return g.API.EnsureRepo(ctx, s)
}

// Mid-setup the API (also a list reload's Lookup) names the step with its repository: the checkout, then the script;
// none once the setup succeeded.
func TestStep_lookupMidSetup(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.twoRepoProject(t)
	g := gatedRepos{API: api, repo: "dev/alpha", entered: make(chan struct{}), release: make(chan struct{})}
	r.m.remember(cachedAPI{api: g, addr: r.m.Address})
	r.d.fake.HoldJobs = true
	r.m.SetupProject(pidTwo)
	<-g.entered
	waitStep(t, r.m, apitypes.SandboxStepCheckout, "dev/alpha")
	close(g.release)
	waitStep(t, r.m, apitypes.SandboxStepSetupScript, "dev/alpha")
	finishWhenStarted(t, r, setupID("two-000002", "dev/alpha", 0))
	waitStep(t, r.m, apitypes.SandboxStepSetupScript, "dev/beta")
	finishWhenStarted(t, r, setupID("two-000002", "dev/beta", 0))
	waitIdle(t, r.m)
	noStep(t, r.m, "after the setup")
	if row := repoRow(t, r, pidTwo, "dev/beta"); row.SetupStatus != projects.SetupDone {
		t.Errorf("beta %+v", row)
	}
}

// A failed checkout and a failed script end their step all the same.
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
	if !slices.Contains(steps(), stepState{apitypes.SandboxStepCheckout, "dev/beta"}) {
		t.Errorf("steps %+v", steps())
	}
	noStep(t, r.m, "after a failed checkout")

	r.d.fake.SetRepoErr("dev/alpha", nil)
	r.d.fake.SetRepoErr("dev/beta", nil)
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ERR!"}, 1 }
	if err := r.m.RetrySetup(ctx, pidTwo); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != projects.SetupFailed || row.SetupHash == "" {
		t.Fatalf("alpha %+v", row)
	}
	if !slices.Contains(steps(), stepState{apitypes.SandboxStepSetupScript, "dev/alpha"}) {
		t.Errorf("steps %+v", steps())
	}
	noStep(t, r.m, "after a failed script")
}

// A sync with nothing to do (a session's start on a set-up project) tells nothing.
func TestStep_noOpSyncTellsNothing(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	var mu sync.Mutex
	r.m.Changed = func() { mu.Lock(); n++; mu.Unlock() }
	if err := r.m.ProjectReady(ctx, api, pidTwo); err != nil {
		t.Fatal(err)
	}
	if err := r.m.ProjectReady(ctx, api, pid); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 0 {
		t.Errorf("%d change events for syncs with nothing to do", n)
	}
	noStep(t, r.m, "after")
}

// Two projects set up at once: the one that ends first leaves the other's step standing.
func TestStep_concurrentProjectsKeepEachOthersStep(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.twoRepoProject(t)
	r.d.fake.SetupScripts["trick77/toolkit"] = true
	r.d.fake.HoldJobs = true
	demo, err := r.ps.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	two, err := r.ps.Get(ctx, pidTwo)
	if err != nil {
		t.Fatal(err)
	}
	demoDone, twoDone := make(chan error, 1), make(chan error, 1)
	go func() { demoDone <- r.m.bringIn(ctx, api, demo, false) }()
	go func() { twoDone <- r.m.bringIn(ctx, api, two, false) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.d.fake.JobSpecs()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("jobs %+v", r.d.fake.JobSpecs())
		}
		time.Sleep(time.Millisecond)
	}
	if d := r.m.Describe(ctx); d.Step != apitypes.SandboxStepSetupScript ||
		d.StepRepo != "trick77/toolkit" && d.StepRepo != "dev/alpha" {
		t.Errorf("step during both %q %q", d.Step, d.StepRepo)
	}
	r.d.fake.FinishJob(setupID("demo-b3324e", "trick77/toolkit", 0))
	if err := <-demoDone; err != nil {
		t.Fatal(err)
	}
	if d := r.m.Describe(ctx); d.Step != apitypes.SandboxStepSetupScript || d.StepRepo != "dev/alpha" {
		t.Errorf("after the other project ended: step %q %q", d.Step, d.StepRepo)
	}
	finishWhenStarted(t, r, setupID("two-000002", "dev/alpha", 0))
	finishWhenStarted(t, r, setupID("two-000002", "dev/beta", 0))
	if err := <-twoDone; err != nil {
		t.Fatal(err)
	}
	noStep(t, r.m, "after both")
}
