package sandboxes

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/projects"
)

func fastSetupPoll(t *testing.T) {
	t.Helper()
	old := setupPoll
	setupPoll = time.Millisecond
	t.Cleanup(func() { setupPoll = old })
}

// pidTwo is a project with two repositories, both with a setup script.
const pidTwo = "01a21998-5a4f-7828-81be-000000000002"

func (r *rig) twoRepoProject(t *testing.T) {
	t.Helper()
	if err := r.ps.Create(t.Context(), projects.Project{ID: pidTwo, Name: "two", Dir: "two-000002"}, []projects.Repo{
		{ID: "a1", FullName: "dev/alpha", DefaultBranch: "main"},
		{ID: "b1", FullName: "dev/beta", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetupScripts = map[string]bool{"dev/alpha": true, "dev/beta": true}
	r.m.SetupLimits = flowdproto.Limits{MemoryMaxBytes: 5 << 30, CPUQuotaPercent: 300, TasksMax: 4096}
	r.m.SetupTimeout = 7 * time.Minute
}

// A sandbox's first bring-up runs each repository's setup script, in project order, with a session's limits and
// the time limit, before it turns warm; the log reads as one numbered run. A stop and start, and a reconnect, run
// nothing again.
func TestSetup_runsAtBuildInOrder(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) { return []string{"installing " + j.Repo, "done"}, 0 }
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	specs := r.d.fake.JobSpecs()
	if len(specs) != 2 || specs[0].ID != "setup-two-000002-alpha" || specs[1].ID != "setup-two-000002-beta" ||
		specs[0].ProjectDir != "two-000002" ||
		specs[0].Kind != flowdproto.JobSetup || specs[0].Repo != "dev/alpha" || specs[0].TimeoutSeconds != 420 ||
		specs[0].Limits != r.m.SetupLimits {
		t.Fatalf("jobs %+v", specs)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("state %+v", d)
	}
	log, err := r.m.SetupLog(ctx, pidTwo, 0)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for i, l := range log.Lines {
		if l.N != i+1 {
			t.Errorf("line %d numbered %d", i+1, l.N)
		}
		texts = append(texts, l.Text)
	}
	want := []string{"== dev/alpha: .flow/setup.sh ==", "installing dev/alpha", "done",
		"== dev/beta: .flow/setup.sh ==", "installing dev/beta", "done"}
	if !slices.Equal(texts, want) || log.State != apitypes.SandboxStateWarm {
		t.Errorf("log %s %q", log.State, texts)
	}
	if page, _ := r.m.SetupLog(ctx, pidTwo, 4); len(page.Lines) != 2 || page.Lines[0].N != 5 {
		t.Errorf("after 4: %+v", page.Lines)
	}
	// The end first: the last lines, numbered as in the whole log; more than the log holds is all of it.
	if tail, _ := r.m.SetupLogTail(ctx, pidTwo, 2); len(tail.Lines) != 2 || tail.Lines[0].N != 5 ||
		tail.Lines[1].Text != "done" {
		t.Errorf("tail 2: %+v", tail.Lines)
	}
	if tail, _ := r.m.SetupLogTail(ctx, pidTwo, 50); len(tail.Lines) != 6 || tail.Lines[0].N != 1 {
		t.Errorf("tail 50: %+v", tail.Lines)
	}
	for q, want := range map[string]int{"tail=3": http.StatusOK, "tail=0": http.StatusBadRequest,
		"tail=2&after=1": http.StatusBadRequest} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/projects/"+pidTwo+"/sandbox/setup-log?"+q, nil)
		req.SetPathValue("projectId", pidTwo)
		(&API{Manager: r.m}).GetSetupLog(w, req)
		if w.Code != want || want == http.StatusOK && !strings.Contains(w.Body.String(), `"n":4`) {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}

	// Ask again after a stop: flowd reports the jobs that ran, so nothing starts.
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { t.Error("a script ran again"); return nil, 0 }
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(r.d.fake.JobSpecs()); n != 2 {
		t.Errorf("%d jobs started in all", n)
	}
}

// A reconnect to a warm sandbox never asks for setup jobs (one made before setup scripts existed keeps running as
// it is until its next start).
func TestSetup_notOnAWarmReconnect(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.m.Forget()
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 0 {
		t.Errorf("jobs on a warm sandbox: %+v", specs)
	}
	if log, err := r.m.SetupLog(ctx, pid, 0); err != nil || len(log.Lines) != 0 {
		t.Errorf("log of a sandbox without scripts: %+v, %v", log, err)
	}
}

// A failing script fails the bring-up with sandbox_setup_failed and keeps its log; a plain start fails the same way
// without running it again; a rebuild (a new instance) runs it again.
func TestSetup_failureThenStartThenRebuild(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ci", "npm ERR! missing"}, 1 }
	ctx := t.Context()
	_, err := r.m.Ensure(ctx)
	if code(err) != apitypes.ErrorCodeSandboxSetupFailed || !strings.Contains(err.Error(), "exited with status 1") {
		t.Fatalf("Ensure: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateFailed ||
		d.ErrorCode != apitypes.ErrorCodeSandboxSetupFailed {
		t.Errorf("state %+v", d)
	}
	log, err := r.m.SetupLog(ctx, pid, 0)
	if err != nil || log.State != apitypes.SandboxStateFailed || len(log.Lines) != 3 ||
		log.Lines[2].Text != "npm ERR! missing" {
		t.Errorf("log %+v, %v", log, err)
	}
	if _, err := r.m.Ensure(ctx); code(err) != apitypes.ErrorCodeSandboxSetupFailed {
		t.Errorf("start after the failure: %v", err)
	}
	if n := len(r.d.fake.JobSpecs()); n != 1 {
		t.Errorf("the failed script ran %d times", n)
	}

	r.d.fake.ForgetJobs()
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"fixed"}, 0 }
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	if n := len(r.d.fake.JobSpecs()); n != 2 {
		t.Errorf("after the rebuild %d jobs started in all", n)
	}
}

// While a script runs the sandbox shows setup and its log is readable (the bring-up holds the project's lock); a
// stopped sandbox has no log to read.
func TestSetup_logDuringSetupAndStopped(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.HoldJobs = true
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"still going"}, 0 }
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { _, err := r.m.Ensure(context.Background()); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.d.fake.JobSpecs()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the job never started")
		}
		time.Sleep(time.Millisecond)
	}
	log, err := r.m.SetupLog(ctx, pid, 0)
	if err != nil || log.State != apitypes.SandboxStateSetup || len(log.Lines) != 2 ||
		log.Lines[1].Text != "still going" {
		t.Errorf("log during setup %+v, %v", log, err)
	}
	r.d.fake.FinishJob("setup-demo-b3324e-toolkit")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SetupLog(ctx, pid, 0); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("log of a stopped sandbox: %v", err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/projects/"+pid+"/sandbox/setup-log?after=-1", nil)
	req.SetPathValue("projectId", pid)
	(&API{Manager: r.m}).GetSetupLog(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("after=-1: %d %s", w.Code, w.Body)
	}
}

// A token reader gets the setup lines redacted; the owner's cookie request gets them as printed.
func TestGetSetupLog_redactedViaToken(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"token ghp_AbC123xyz set"}, 0 }
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	get := func(ctx context.Context) string {
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, "GET", "/api/projects/"+pidTwo+"/sandbox/setup-log", nil)
		req.SetPathValue("projectId", pidTwo)
		(&API{Manager: r.m}).GetSetupLog(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := get(httpapi.WithToken(t.Context())); strings.Contains(body, "ghp_") ||
		!strings.Contains(body, "token [redacted] set") {
		t.Errorf("via token: %s", body)
	}
	if body := get(t.Context()); !strings.Contains(body, "token ghp_AbC123xyz set") {
		t.Errorf("via cookie: %s", body)
	}
}

// flaky answers ErrUnavailable for its first calls, as a flowd restarting under a running job does.
type flaky struct {
	flowdproto.API
	left int
}

func (f *flaky) Job(ctx context.Context, id string) (flowdproto.JobState, error) {
	if f.left > 0 {
		f.left--
		return flowdproto.JobState{}, flowdproto.ErrUnavailable
	}
	return f.API.Job(ctx, id)
}

func (f *flaky) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	if f.left > 0 {
		f.left--
		return flowdproto.JobState{}, flowdproto.ErrUnavailable
	}
	return f.API.StartJob(ctx, j)
}

// Waiting for a job rides out flowd being away for a moment; a job that ended without a result is a failure.
func TestWaitJob_flowdAwayAndCutOff(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.HoldJobs = true
	spec := flowdproto.JobSpec{ID: "setup-demo-b3324e-toolkit", Kind: flowdproto.JobSetup, Repo: "trick77/toolkit"}
	api := &flaky{API: r.d.fake}
	if _, err := r.d.fake.StartJob(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	api.left = 3
	go func() {
		time.Sleep(20 * time.Millisecond)
		r.d.fake.FinishJob(spec.ID)
	}()
	st, err := r.m.waitJob(t.Context(), api, spec)
	if err != nil || !st.Done || len(r.d.fake.JobSpecs()) != 1 {
		t.Errorf("wait: %+v, %v, %d starts", st, err, len(r.d.fake.JobSpecs()))
	}

	cut := &cutOff{API: r.d.fake}
	if _, err := r.m.waitJob(t.Context(), cut, flowdproto.JobSpec{ID: "setup-x"}); !errors.Is(err, ErrSetupFailed) {
		t.Errorf("cut-off job: %v", err)
	}
}

// cutOff reports a job whose unit is gone without a result.
type cutOff struct{ flowdproto.API }

func (cutOff) StartJob(context.Context, flowdproto.JobSpec) (flowdproto.JobState, error) {
	return flowdproto.JobState{ID: "setup-x", Unit: flowdproto.UnitMissing}, nil
}

// A sandbox recorded warm whose instance is gone (deleted outside Flow) is made anew by the next start, connection
// cached or not, and that new instance runs the setup scripts: their results lived in the one that is gone.
func TestSetup_runsOnARecreatedWarmInstance(t *testing.T) {
	fastSetupPoll(t)
	for _, forget := range []bool{false, true} {
		r := newRig(t)
		ctx := t.Context()
		if _, err := r.m.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
		_ = r.rt.Stop(ctx, "flow-sandbox", time.Second)
		_ = r.rt.Delete(ctx, "flow-sandbox")
		if forget {
			r.m.Forget()
		}
		if _, err := r.m.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		if specs := r.d.fake.JobSpecs(); len(specs) != 1 || specs[0].ID != "setup-demo-b3324e-toolkit" {
			t.Errorf("forget %v: jobs %+v", forget, specs)
		}
	}
}

// Recreating a warm sandbox's gone instance records setup before the new instance is greeted: a bring-up cut off
// there (a Flow restart) is reconciled failed, and the next start runs the setup scripts again.
func TestSetup_recreateRecordsSetupBeforeGreet(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second)
	_ = r.rt.Delete(ctx, "flow-sandbox")
	// The row as a Flow restart would find it: the first one recorded in setup, before greet settles warm.
	var cut *Sandbox
	r.m.Changed = func() {
		if cut != nil {
			return
		}
		if sb, err := r.m.Store.Get(context.WithoutCancel(ctx)); err == nil && sb.State == StateSetup {
			cut = &sb
		}
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if cut == nil || cut.State != StateSetup {
		t.Fatalf("row before greet: %+v", cut)
	}
	r.m.Changed = nil
	if err := r.m.Store.SetState(ctx, cut.ID, cut.State, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateFailed {
		t.Fatalf("after reconcile: %s", d.State)
	}
	// Cut off before its setup ran: the new instance holds no job yet.
	r.d.fake.ForgetJobs()
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 2 {
		t.Errorf("setup after a cut-off recreate: jobs %+v", specs)
	}
}

// repoRecorder records every EnsureRepo a bring-up asks of flowd.
type repoRecorder struct {
	flowdproto.API
	mu    *sync.Mutex
	specs *[]flowdproto.RepoSpec
}

func (r repoRecorder) EnsureRepo(ctx context.Context, s flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	r.mu.Lock()
	*r.specs = append(*r.specs, s)
	r.mu.Unlock()
	return r.API.EnsureRepo(ctx, s)
}

type recordingDialer struct {
	d   flowdproto.Dialer
	rec repoRecorder
}

func (rd recordingDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	rec := rd.rec
	rec.API = rd.d.Dial(e)
	return rec
}

// recordRepos has the rig's flowd record the checkouts asked for; the returned func reads them.
func recordRepos(r *rig) func() []flowdproto.RepoSpec {
	var mu sync.Mutex
	var specs []flowdproto.RepoSpec
	r.m.Dialer = recordingDialer{d: r.d, rec: repoRecorder{mu: &mu, specs: &specs}}
	return func() []flowdproto.RepoSpec {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(specs)
	}
}

// One bring-up takes every project in: each project's checkouts in its own directory, each project's setup scripts
// in it.
func TestBringUp_everyProject(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.SetupScripts["trick77/toolkit"] = true
	repos := recordRepos(r)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for _, s := range repos() {
		dirs[s.Repo] = s.ProjectDir
	}
	want := map[string]string{"trick77/toolkit": "demo-b3324e", "dev/alpha": "two-000002", "dev/beta": "two-000002"}
	if !maps.Equal(dirs, want) {
		t.Errorf("checkouts %v, want %v", dirs, want)
	}
	var ids []string
	for _, s := range r.d.fake.JobSpecs() {
		ids = append(ids, s.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"setup-demo-b3324e-toolkit", "setup-two-000002-alpha", "setup-two-000002-beta"}) {
		t.Errorf("setup jobs %v", ids)
	}
	// Each project's setup log holds its own repositories only.
	if log, err := r.m.SetupLog(ctx, pid, 0); err != nil || len(log.Lines) == 0 ||
		log.Lines[0].Text != "== trick77/toolkit: .flow/setup.sh ==" {
		t.Errorf("log of the first project %+v, %v", log, err)
	}
	// A failing script of any project fails the bring-up.
	r.d.fake.ForgetJobs()
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) {
		if j.Repo == "dev/beta" {
			return []string{"boom"}, 1
		}
		return nil, 0
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Ensure(ctx); code(err) != apitypes.ErrorCodeSandboxSetupFailed {
		t.Errorf("bring-up with a failing script: %v", err)
	}
}

// waitIdle waits until no operation runs on the sandbox.
func waitIdle(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for m.Busy() {
		if time.Now().After(deadline) {
			t.Fatal("still busy")
		}
		time.Sleep(time.Millisecond)
	}
}

// A project made while the sandbox is warm gets its checkouts and its setup scripts without a restart.
func TestSetupProject_warm(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	repos := recordRepos(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	starts, endpoints := r.rt.Starts, len(r.d.endpoints)
	r.twoRepoProject(t)
	r.m.SetupProject(pidTwo)
	waitIdle(t, r.m)
	if r.rt.Starts != starts || len(r.d.endpoints) != endpoints {
		t.Errorf("starts %d → %d, dials %d → %d: the sandbox was brought up again", starts, r.rt.Starts, endpoints,
			len(r.d.endpoints))
	}
	got := map[string]string{}
	for _, s := range repos() {
		got[s.Repo] = s.ProjectDir
	}
	if got["dev/alpha"] != "two-000002" || got["dev/beta"] != "two-000002" {
		t.Errorf("checkouts %v", got)
	}
	specs := r.d.fake.JobSpecs()
	if len(specs) != 2 || specs[0].ID != "setup-two-000002-alpha" || specs[1].ID != "setup-two-000002-beta" {
		t.Errorf("setup jobs %+v", specs)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm || d.Busy {
		t.Errorf("after: %+v", d)
	}
}

// On a sandbox that is not up, SetupProject behaves as Setup: setup shows at once, the bring-up takes every project
// in, and the project's scripts run once.
func TestSetupProject_cold(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	r.twoRepoProject(t)
	r.m.SetupProject(pidTwo)
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateSetup || !d.Busy {
		t.Errorf("right after: %+v", d)
	}
	waitIdle(t, r.m)
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("after: %+v", d)
	}
	if in, ok := r.rt.Instance(InstanceName); !ok || in.Status != "running" {
		t.Errorf("instance %+v", in)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 2 {
		t.Errorf("setup jobs %+v", specs)
	}
}

// A failing script of a project made on a warm sandbox is logged and leaves the sandbox warm: the other projects
// keep working in it.
func TestSetupProject_failingScriptKeepsTheSandbox(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	logged := jsonLog(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.twoRepoProject(t)
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ERR!"}, 1 }
	r.m.SetupProject(pidTwo)
	waitIdle(t, r.m)
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm || d.ErrorCode != "" {
		t.Errorf("after a failed project setup: %+v", d)
	}
	if _, err := r.m.Warm(ctx); err != nil {
		t.Errorf("Warm: %v", err)
	}
	recs := logged.records(t, "project setup")
	if len(recs) != 1 || recs[0]["project"] != pidTwo || !strings.Contains(recs[0]["err"].(string), "exited with status 1") {
		t.Errorf("records %+v", recs)
	}
}
