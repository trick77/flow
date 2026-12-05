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
	if got[len(got)-1] != (stepState{}) {
		t.Errorf("last step %+v", got[len(got)-1])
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
	if !slices.Contains(got, stepState{apitypes.SandboxStepCheckout, "trick77/toolkit", pid}) {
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
	if d := r.m.Describe(ctx); d.StepProject != pidTwo {
		t.Errorf("checkout's project %q", d.StepProject)
	}
	close(g.release)
	waitStep(t, r.m, apitypes.SandboxStepSetupScript, "dev/alpha")
	if d := r.m.Describe(ctx); d.StepProject != pidTwo {
		t.Errorf("script's project %q", d.StepProject)
	}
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
	if !slices.Contains(steps(), stepState{apitypes.SandboxStepCheckout, "dev/beta", pidTwo}) {
		t.Errorf("steps %+v", steps())
	}
	noStep(t, r.m, "after a failed checkout")

	r.d.fake.SetRepoErr("dev/alpha", nil)
	r.d.fake.SetRepoErr("dev/beta", nil)
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ERR!"}, 1 }
	r.d.fake.HoldJobs = true // the scripts run until finished, as real ones do
	if err := r.m.RetrySetup(ctx, pidTwo); err != nil {
		t.Fatal(err)
	}
	finishWhenStarted(t, r, setupID("two-000002", "dev/alpha", 1))
	finishWhenStarted(t, r, setupID("two-000002", "dev/beta", 1))
	waitIdle(t, r.m)
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != projects.SetupFailed || row.SetupHash == "" {
		t.Fatalf("alpha %+v", row)
	}
	if !slices.Contains(steps(), stepState{apitypes.SandboxStepSetupScript, "dev/alpha", pidTwo}) {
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
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); err != nil {
		t.Fatal(err)
	}
	if err := r.m.ProjectReady(ctx, api, pid, false); err != nil {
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
	go func() { demoDone <- r.m.bringIn(ctx, api, demo) }()
	go func() { twoDone <- r.m.bringIn(ctx, api, two) }()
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

// silentFlowd is a flowd that answers no Hello, as one away after Flow's restart.
type silentFlowd struct{ flowdproto.API }

func (silentFlowd) Hello(context.Context) (flowdproto.Hello, error) {
	return flowdproto.Hello{}, flowdproto.ErrUnavailable
}

type silentDialer struct{ d flowdproto.Dialer }

func (d silentDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return silentFlowd{API: d.d.Dial(e)}
}

// countChanges counts the change events from now on; the returned func reads the count.
func countChanges(r *rig) func() int {
	var mu sync.Mutex
	n := 0
	r.m.Changed = func() { mu.Lock(); n++; mu.Unlock() }
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// A reconnect through Warm (every read after Flow's restart) is no operation: whether flowd answers or not, it
// names no step and tells nothing, so a warm, idle sandbox never flashes one.
func TestStep_warmReconnectNamesNone(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Wait = 20 * time.Millisecond
	changes := countChanges(r)
	r.m.Dialer = silentDialer{d: r.d}
	r.m.Forget() // as after Flow's restart
	if _, err := r.m.Warm(ctx); err == nil {
		t.Fatal("Warm with flowd away: no error")
	}
	if n := changes(); n != 0 {
		t.Errorf("%d change events for a failed reconnect", n)
	}
	noStep(t, r.m, "after a failed reconnect")

	// One that succeeds names none either; its only event is the warm row's own (greet's settled, its new
	// lastUsedAt), as before steps existed.
	r.m.Dialer = r.d
	r.m.Forget()
	steps := recordSteps(r)
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if got := steps(); !slices.Equal(got, []stepState{{}}) {
		t.Errorf("steps of a reconnect %+v", got)
	}
	noStep(t, r.m, "after a reconnect")
}

// A bring-up's recheck asks for every job again; one that only answers its kept result runs no script and names no
// setup_script.
func TestStep_recheckOfDoneJobsNamesNoScript(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	jobs := len(r.d.fake.JobSpecs())
	steps := recordSteps(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(r.d.fake.JobSpecs()); n != jobs {
		t.Errorf("%d jobs started, before %d", n, jobs)
	}
	got := steps()
	for _, s := range got {
		if s.step == apitypes.SandboxStepSetupScript {
			t.Errorf("a kept job named %+v (all %+v)", s, got)
		}
	}
	if !slices.Contains(got, stepState{apitypes.SandboxStepCheckout, "dev/alpha", pidTwo}) {
		t.Errorf("steps %+v", got)
	}
	noStep(t, r.m, "warm")
}

// A sync mid-checkout keeps its step when another operation settles the sandbox warm: only an outcome that ends the
// instance's work (stopped, failed) blanks every owner's step.
func TestStep_settleWarmKeepsProjectStep(t *testing.T) {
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
	r.m.SetupProject(pidTwo)
	<-g.entered
	waitStep(t, r.m, apitypes.SandboxStepCheckout, "dev/alpha")
	sb, err := r.m.Store.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.m.settle(ctx, &sb, StateWarm, "")
	if d := r.m.Describe(ctx); d.Step != apitypes.SandboxStepCheckout || d.StepRepo != "dev/alpha" ||
		d.StepProject != pidTwo {
		t.Errorf("after a warm settle: step %q %q %q", d.Step, d.StepRepo, d.StepProject)
	}
	r.m.settle(ctx, &sb, StateFailed, "sandbox_unavailable")
	noStep(t, r.m, "after a failed settle")
	close(g.release)
	waitIdle(t, r.m)
}
