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

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
)

func fastSetupPoll(t *testing.T) {
	t.Helper()
	old, oldFast := setupPoll, setupPollFast
	setupPoll, setupPollFast = 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { setupPoll, setupPollFast = old, oldFast })
}

// recordPolls replaces the poll wait with one that fires at once and records each interval asked for; after the
// n-th it calls done.
func recordPolls(t *testing.T, n int, done func()) *[]time.Duration {
	t.Helper()
	old := jobPollAfter
	t.Cleanup(func() { jobPollAfter = old })
	var waits []time.Duration
	jobPollAfter = func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		if len(waits) == n {
			done()
		}
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	return &waits
}

// setupID is the setup job of a repository's fake script (flowdfake.FakeBlob) at attempt n.
func setupID(projectDir, repo string, n int) string {
	dir, _ := layout.RepoDir(repo)
	return layout.SetupJobID(projectDir, dir, flowdfake.FakeBlob(repo)[:12], n)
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
	r.m.SetupLimits = func() flowdproto.Limits {
		return flowdproto.Limits{MemoryMaxBytes: 5 << 30, CPUQuotaPercent: 300, TasksMax: 4096}
	}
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
	if len(specs) != 2 || specs[0].ID != setupID("two-000002", "dev/alpha", 0) ||
		specs[1].ID != setupID("two-000002", "dev/beta", 0) || specs[0].DefaultBranch != "main" ||
		specs[0].ProjectDir != "two-000002" ||
		specs[0].Kind != flowdproto.JobSetup || specs[0].Repo != "dev/alpha" || specs[0].TimeoutSeconds != 420 ||
		specs[0].Limits != r.m.SetupLimits() {
		t.Fatalf("jobs %+v", specs)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("state %+v", d)
	}
	log, err := r.m.SetupLog(ctx, 0)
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
	want := []string{"== dev/alpha (two): .flow/setup.sh ==", "installing dev/alpha", "done",
		"== dev/beta (two): .flow/setup.sh ==", "installing dev/beta", "done"}
	if !slices.Equal(texts, want) || log.State != apitypes.SandboxStateWarm {
		t.Errorf("log %s %q", log.State, texts)
	}
	if page, _ := r.m.SetupLog(ctx, 4); len(page.Lines) != 2 || page.Lines[0].N != 5 {
		t.Errorf("after 4: %+v", page.Lines)
	}
	// The end first: the last lines, numbered as in the whole log; more than the log holds is all of it.
	if tail, _ := r.m.SetupLogTail(ctx, 2); len(tail.Lines) != 2 || tail.Lines[0].N != 5 ||
		tail.Lines[1].Text != "done" {
		t.Errorf("tail 2: %+v", tail.Lines)
	}
	if tail, _ := r.m.SetupLogTail(ctx, 50); len(tail.Lines) != 6 || tail.Lines[0].N != 1 {
		t.Errorf("tail 50: %+v", tail.Lines)
	}
	for q, want := range map[string]int{"tail=3": http.StatusOK, "tail=0": http.StatusBadRequest,
		"tail=2&after=1": http.StatusBadRequest} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/sandbox/setup-log?"+q, nil)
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

// repoRow is the project's repository row of a repository.
func repoRow(t *testing.T, r *rig, projectID, repo string) projects.Repo {
	t.Helper()
	repos, err := r.ps.Repos(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range repos {
		if x.FullName == repo {
			return x
		}
	}
	t.Fatalf("no repo %s in %s", repo, projectID)
	return projects.Repo{}
}

// A warm sandbox compares too: a script that appears or changes on the default branch runs at the next reconnect,
// a new hash a new job; an unchanged one runs nothing again.
func TestSetup_warmReconnectRunsAChangedScript(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 0 {
		t.Fatalf("jobs without a script: %+v", specs)
	}
	r.d.fake.SetSetupBlob("trick77/toolkit", strings.Repeat("a", 40))
	r.m.Forget()
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetSetupBlob("trick77/toolkit", strings.Repeat("b", 40))
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	specs := r.d.fake.JobSpecs()
	if len(specs) != 2 || specs[0].ID != layout.SetupJobID("demo-b3324e", "toolkit", "aaaaaaaaaaaa", 0) ||
		specs[1].ID != layout.SetupJobID("demo-b3324e", "toolkit", "bbbbbbbbbbbb", 0) {
		t.Errorf("jobs %+v", specs)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupHash != strings.Repeat("b", 40) ||
		row.SetupStatus != projects.SetupDone {
		t.Errorf("row %+v", row)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("state %+v", d)
	}
}

// A failing script marks its repository failed, keeps its log and blocks the project's sessions
// (project_setup_failed), never the sandbox; a plain start runs it not again; a retry runs it as a new attempt; a
// rebuild (a new instance) runs the current attempt again.
func TestSetup_failureThenStartRetryRebuild(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ci", "npm ERR! missing"}, 1 }
	var changed []string
	var cmu sync.Mutex
	r.m.ProjectChanged = func(id string) { cmu.Lock(); changed = append(changed, id); cmu.Unlock() }
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm || d.ErrorCode != "" {
		t.Errorf("state %+v", d)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupFailed || row.SetupAttempt != 0 {
		t.Errorf("row %+v", row)
	}
	cmu.Lock()
	if len(changed) < 2 || changed[0] != pid {
		t.Errorf("project changes %v", changed)
	}
	cmu.Unlock()
	log, err := r.m.SetupLog(ctx, 0)
	if err != nil || log.State != apitypes.SandboxStateWarm || len(log.Lines) != 3 ||
		log.Lines[2].Text != "npm ERR! missing" {
		t.Errorf("log %+v, %v", log, err)
	}
	if err := r.m.ProjectReady(ctx, api, pid, false); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("session start of the blocked project: %v", err)
	}
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Errorf("start after the failure: %v", err)
	}
	if n := len(r.d.fake.JobSpecs()); n != 1 {
		t.Errorf("the failed script ran %d times", n)
	}

	// Retry: a new attempt, a new job.
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"fixed"}, 0 }
	if err := r.m.RetrySetup(ctx, pid); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupDone || row.SetupAttempt != 1 {
		t.Errorf("row after the retry %+v", row)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 2 || specs[1].ID != setupID("demo-b3324e", "trick77/toolkit", 1) {
		t.Errorf("jobs after the retry %+v", specs)
	}
	if err := r.m.ProjectReady(ctx, api, pid, false); err != nil {
		t.Errorf("session start after the retry: %v", err)
	}
	if err := r.m.RetrySetup(ctx, pid); code(err) != apitypes.ErrorCodeConflict {
		t.Errorf("retry with nothing failed: %v", err)
	}

	r.d.fake.ForgetJobs()
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	waitIdle(t, r.m)
	if specs := r.d.fake.JobSpecs(); len(specs) != 3 || specs[2].ID != setupID("demo-b3324e", "trick77/toolkit", 1) {
		t.Errorf("after the rebuild jobs %+v", specs)
	}
}

// Every answer of the setup log names the runs it reads (run): the same over reads of either kind while nothing runs
// again, another once a retry runs a new attempt, whose lines are numbered as the old ones were.
func TestSetupLog_runChangesWhenASetupRunsAgain(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ci", "npm ERR! missing"}, 1 }
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := r.m.SetupLog(ctx, 0)
	if err != nil || first.Run == "" {
		t.Fatalf("log %+v, %v", first, err)
	}
	after, _ := r.m.SetupLog(ctx, 2)
	tail, _ := r.m.SetupLogTail(ctx, 1)
	again, _ := r.m.SetupLog(ctx, 0)
	if after.Run != first.Run || tail.Run != first.Run || again.Run != first.Run {
		t.Errorf("runs %q %q %q, want %q", after.Run, tail.Run, again.Run, first.Run)
	}

	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"fixed", "done"}, 0 }
	if err := r.m.RetrySetup(ctx, pid); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	retried, err := r.m.SetupLog(ctx, 0)
	if err != nil || retried.Run == first.Run || len(retried.Lines) != 3 || retried.Lines[2].Text != "done" {
		t.Errorf("after the retry %+v, %v (run before %q)", retried, err, first.Run)
	}
	// What a reader of the old run asks next: lines numbered as the old run's would have been.
	if next, _ := r.m.SetupLog(ctx, 2); next.Run != retried.Run || len(next.Lines) != 1 || next.Lines[0].N != 3 {
		t.Errorf("after 2 after the retry %+v", next)
	}
}

// A project whose script failed blocks its own sessions only: another project's session starts.
func TestProjectReady_failedProjectOnly(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) {
		if j.Repo == "dev/beta" {
			return []string{"boom"}, 1
		}
		return nil, 0
	}
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("blocked project: %v", err)
	}
	if err := r.m.ProjectReady(ctx, api, pid, false); err != nil {
		t.Errorf("other project: %v", err)
	}
	// A changed script after the session's fetch runs before the session starts.
	r.d.fake.SetSetupBlob("dev/beta", strings.Repeat("c", 40))
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return nil, 0 }
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); err != nil {
		t.Errorf("after the script changed: %v", err)
	}
}

// A repository whose checkout fails (gone, access revoked) blocks its project only; the bring-up greets the others
// and ends warm, and the repository's next working checkout runs its script.
func TestBringUp_brokenRepoBlocksItsProject(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.d.fake.SetRepoErr("dev/alpha", errors.New("repository not found"))
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("state %+v", d)
	}
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != projects.SetupFailed {
		t.Errorf("row %+v", row)
	}
	if log, err := r.m.SetupLog(ctx, 0); err != nil || len(log.Lines) == 0 ||
		!strings.Contains(log.Lines[0].Text, "repository not found") {
		t.Errorf("log %+v, %v", log, err)
	}
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("blocked project: %v", err)
	}
	if err := r.m.ProjectReady(ctx, api, pid, false); err != nil {
		t.Errorf("other project: %v", err)
	}
	r.d.fake.SetRepoErr("dev/alpha", nil)
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); err != nil {
		t.Errorf("after the checkout works again: %v", err)
	}
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != projects.SetupDone {
		t.Errorf("row after recovery %+v", row)
	}
}

// After a Flow restart a repository left running stays running (Reconcile does not touch it) and the next bring-up
// waits for the same job instead of running the script again.
func TestReconcile_runningRepoWaitsOnTheSameJob(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	id := setupID("demo-b3324e", "trick77/toolkit", 0)
	r.d.fake.HoldJobs = true
	if _, err := r.d.fake.StartJob(ctx, flowdproto.JobSpec{ID: id, Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}); err != nil {
		t.Fatal(err)
	}
	row := repoRow(t, r, pid, "trick77/toolkit")
	if err := r.ps.SetRepoSetup(ctx, row.ID, flowdfake.FakeBlob("trick77/toolkit"), 0, projects.SetupRunning); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupRunning {
		t.Errorf("after reconcile %+v", row)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		r.d.fake.FinishJob(id)
	}()
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 1 {
		t.Errorf("the script ran again: %+v", specs)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupDone {
		t.Errorf("after the wait %+v", row)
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
	waittest.For(t, "the job started", func() bool { return len(r.d.fake.JobSpecs()) > 0 })
	log, err := r.m.SetupLog(ctx, 0)
	if err != nil || log.State != apitypes.SandboxStateSetup || len(log.Lines) != 2 ||
		log.Lines[1].Text != "still going" {
		t.Errorf("log during setup %+v, %v", log, err)
	}
	r.d.fake.FinishJob(setupID("demo-b3324e", "trick77/toolkit", 0))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SetupLog(ctx, 0); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("log of a stopped sandbox: %v", err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/sandbox/setup-log?after=-1", nil)
	(&API{Manager: r.m}).GetSetupLog(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("after=-1: %d %s", w.Code, w.Body)
	}
}

// A sandbox in setup whose flowd does not answer has no lines and no run: a reader holding lines keeps them, it is
// no new run's empty log.
func TestSetupLog_flowdNotAnsweringDuringSetup(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.m.Store.Put(ctx, Sandbox{ID: "s1", Instance: InstanceName, State: StateSetup}); err != nil {
		t.Fatal(err)
	}
	for _, tail := range []int{0, 1000} {
		log, err := r.m.setupLog(ctx, 0, tail)
		if err != nil || log.State != apitypes.SandboxStateSetup || log.Lines == nil || len(log.Lines) != 0 ||
			log.Run != "" {
			t.Errorf("tail %d: %+v, %v", tail, log, err)
		}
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
		req := httptest.NewRequestWithContext(ctx, "GET", "/api/sandbox/setup-log", nil)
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
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	spec := flowdproto.JobSpec{ID: setupID("demo-b3324e", "trick77/toolkit", 0), Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}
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
	if _, err := r.m.waitJob(t.Context(), cut, flowdproto.JobSpec{ID: "setup-x"}); !errors.Is(err, errJobCutOff) {
		t.Errorf("cut-off job: %v", err)
	}
}

// A job that ends right after it started is seen at the fast interval, not after a full setupPoll.
func TestWaitJob_fastJobNoFullPoll(t *testing.T) {
	// A full setupPoll is far beyond the bound below.
	old, oldFast := setupPoll, setupPollFastFor
	setupPoll, setupPollFastFor = time.Minute, time.Minute // a job started late is still polled fast
	t.Cleanup(func() { setupPoll, setupPollFastFor = old, oldFast })
	r := newRig(t)
	r.d.fake.HoldJobs = true
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	spec := flowdproto.JobSpec{ID: setupID("demo-b3324e", "trick77/toolkit", 0), Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}
	type waited struct {
		st   flowdproto.JobState
		err  error
		took time.Duration
	}
	out := make(chan waited, 1)
	go func() {
		t0 := time.Now()
		st, err := r.m.waitJob(t.Context(), r.d.fake, spec)
		out <- waited{st, err, time.Since(t0)}
	}()
	finishWhenStarted(t, r, spec.ID)
	w := waittest.Recv(t, "waitJob returned", out)
	if w.err != nil || !w.st.Done || w.took >= 10*time.Second {
		t.Errorf("wait: %+v, %v, took %v", w.st, w.err, w.took)
	}
}

// flowd away is asked again every setupPoll, never at the fast interval; the running job after it is.
func TestWaitJob_unavailableWaitsSlowPoll(t *testing.T) {
	r := newRig(t)
	r.d.fake.HoldJobs = true
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	spec := flowdproto.JobSpec{ID: setupID("demo-b3324e", "trick77/toolkit", 0), Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}
	api := &flaky{API: r.d.fake, left: 3}
	waits := recordPolls(t, 5, func() { r.d.fake.FinishJob(spec.ID) })
	st, err := r.m.waitJob(t.Context(), api, spec)
	want := []time.Duration{setupPoll, setupPoll, setupPoll, setupPollFast, setupPollFast}
	if err != nil || !st.Done || !slices.Equal(*waits, want) {
		t.Errorf("wait: %+v, %v, waits %v, want %v", st, err, *waits, want)
	}
}

// Past the fast window a running job is asked about every setupPoll.
func TestWaitJob_slowPollAfterFastWindow(t *testing.T) {
	for _, c := range []struct {
		err    error
		waited time.Duration
		want   time.Duration
	}{
		{nil, 0, setupPollFast},
		{nil, setupPollFastFor - time.Millisecond, setupPollFast},
		{nil, setupPollFastFor, setupPoll},
		{nil, time.Hour, setupPoll},
		{flowdproto.ErrUnavailable, 0, setupPoll},
	} {
		if got := jobPollWait(c.err, c.waited); got != c.want {
			t.Errorf("jobPollWait(%v, %v) = %v, want %v", c.err, c.waited, got, c.want)
		}
	}

	old := setupPollFastFor
	setupPollFastFor = 0
	t.Cleanup(func() { setupPollFastFor = old })
	r := newRig(t)
	r.d.fake.HoldJobs = true
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	spec := flowdproto.JobSpec{ID: setupID("demo-b3324e", "trick77/toolkit", 0), Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}
	waits := recordPolls(t, 3, func() { r.d.fake.FinishJob(spec.ID) })
	st, err := r.m.waitJob(t.Context(), r.d.fake, spec)
	want := []time.Duration{setupPoll, setupPoll, setupPoll}
	if err != nil || !st.Done || !slices.Equal(*waits, want) {
		t.Errorf("wait: %+v, %v, waits %v, want %v", st, err, *waits, want)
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
		if specs := r.d.fake.JobSpecs(); len(specs) != 1 || specs[0].ID != setupID("demo-b3324e", "trick77/toolkit", 0) {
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
	want2 := []string{setupID("demo-b3324e", "trick77/toolkit", 0), setupID("two-000002", "dev/alpha", 0),
		setupID("two-000002", "dev/beta", 0)}
	slices.Sort(want2)
	if !slices.Equal(ids, want2) {
		t.Errorf("setup jobs %v", ids)
	}
	// The setup log holds every project's repositories, projects in list order, numbered across all of them.
	log, err := r.m.SetupLog(ctx, 0)
	var headers []string
	for i, l := range log.Lines {
		if l.N != i+1 {
			t.Errorf("line %d numbered %d", i+1, l.N)
		}
		if strings.HasPrefix(l.Text, "== ") {
			headers = append(headers, l.Text)
		}
	}
	// List order is (created_at, id): both projects may carry the same creation time, so the order comes from it.
	ps, lerr := r.ps.List(ctx)
	if lerr != nil {
		t.Fatal(lerr)
	}
	var wantHeaders []string
	for _, p := range ps {
		switch p.ID {
		case pid:
			wantHeaders = append(wantHeaders, "== trick77/toolkit (demo): .flow/setup.sh ==")
		case pidTwo:
			wantHeaders = append(wantHeaders, "== dev/alpha (two): .flow/setup.sh ==", "== dev/beta (two): .flow/setup.sh ==")
		}
	}
	if err != nil || len(wantHeaders) != 3 || !slices.Equal(headers, wantHeaders) {
		t.Errorf("log of every project %+v, %v, want headers %q", log, err, wantHeaders)
	}
	// A failing script of a project blocks that project only: the bring-up ends warm.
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
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Errorf("bring-up with a failing script: %v", err)
	}
	if row := repoRow(t, r, pidTwo, "dev/beta"); row.SetupStatus != projects.SetupFailed {
		t.Errorf("beta %+v", row)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupDone {
		t.Errorf("toolkit %+v", row)
	}
}

// waitIdle waits until no operation runs on the sandbox.
func waitIdle(t *testing.T, m *Manager) {
	t.Helper()
	waittest.For(t, "sandbox idle", func() bool { return !m.Busy() })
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
	if len(specs) != 2 || specs[0].ID != setupID("two-000002", "dev/alpha", 0) ||
		specs[1].ID != setupID("two-000002", "dev/beta", 0) {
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
	// The bring-up waits in its repositories until the state right after is read: against the fakes it can be warm
	// before the next line runs on a loaded machine.
	gate := repoGate{entered: make(chan struct{}), once: &sync.Once{}, release: make(chan struct{})}
	r.m.Dialer = gateDialer{d: r.d, gate: gate}
	r.m.SetupProject(pidTwo)
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateSetup || !d.Busy {
		t.Errorf("right after: %+v", d)
	}
	close(gate.release)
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

// A failed fetch of a working checkout (GitHub away, an expired token) neither blocks the project nor touches its
// repository's row: the start goes on with the checkout as it was. Only a clone that fails blocks it.
func TestSyncProject_failedFetchKeepsTheCheckout(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	ctx := t.Context()
	logged := jsonLog(r)
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := repoRow(t, r, pidTwo, "dev/alpha")
	if before.SetupStatus != projects.SetupDone {
		t.Fatalf("row %+v", before)
	}
	jobs := len(r.d.fake.JobSpecs())
	r.d.fake.SetFetchErr("dev/alpha", errors.New("could not resolve host: github.com"))
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); err != nil {
		t.Errorf("start after a failed fetch: %v", err)
	}
	if row := repoRow(t, r, pidTwo, "dev/alpha"); row.SetupStatus != before.SetupStatus ||
		row.SetupHash != before.SetupHash || row.SetupAttempt != before.SetupAttempt {
		t.Errorf("row %+v, before %+v", row, before)
	}
	if n := len(r.d.fake.JobSpecs()); n != jobs {
		t.Errorf("%d jobs, before %d", n, jobs)
	}
	if recs := logged.records(t, "fetch failed: the checkout goes on as it was"); len(recs) != 1 ||
		recs[0]["repo"] != "dev/alpha" {
		t.Errorf("records %+v", recs)
	}

	// A repository not cloned yet: the same failure is the clone's, and blocks the project.
	if err := r.ps.AddRepo(ctx, projects.Repo{ID: "g1", ProjectID: pidTwo, FullName: "dev/gamma",
		DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetFetchErr("dev/gamma", errors.New("could not resolve host: github.com"))
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("start after a failed clone: %v", err)
	}
	if row := repoRow(t, r, pidTwo, "dev/gamma"); row.SetupStatus != projects.SetupFailed {
		t.Errorf("row %+v", row)
	}
}

// A project's delete takes the project's lock: while a setup job of the project runs it answers sandbox_busy, and
// a setup that comes after the rows went (a SetupProject, a retry, a session's start) makes no checkout again.
func TestDelete_waitsForTheProjectsSetup(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	r.m.LockWait = 20 * time.Millisecond
	repos := recordRepos(r)
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.twoRepoProject(t)
	r.d.fake.HoldJobs = true
	r.m.SetupProject(pidTwo)
	waittest.For(t, "the job started", func() bool { return len(r.d.fake.JobSpecs()) > 0 })
	rows := func(ctx context.Context) error { return r.ps.Delete(ctx, pidTwo) }
	if err := r.m.Delete(ctx, pidTwo, rows); code(err) != apitypes.ErrorCodeSandboxBusy {
		t.Errorf("delete during the project's setup: %v", err)
	}
	if _, err := r.ps.Get(ctx, pidTwo); err != nil {
		t.Errorf("rows gone after a busy delete: %v", err)
	}
	r.d.fake.HoldJobs = false
	r.d.fake.FinishJob(setupID("two-000002", "dev/alpha", 0))
	waitIdle(t, r.m)
	p, err := r.ps.Get(ctx, pidTwo)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.m.Delete(ctx, pidTwo, rows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	n := len(repos())
	// A setup that read the project before the delete and took the lock after it.
	if err := r.m.bringIn(ctx, api, p); err != nil {
		t.Errorf("bringIn of a deleted project: %v", err)
	}
	r.m.SetupProject(pidTwo)
	waitIdle(t, r.m)
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("ProjectReady of a deleted project: %v", err)
	}
	if err := r.m.RetrySetup(ctx, pidTwo); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("RetrySetup of a deleted project: %v", err)
	}
	waitIdle(t, r.m)
	for _, s := range repos()[n:] {
		if s.ProjectDir == "two-000002" {
			t.Errorf("checkout after the delete: %+v", s)
		}
	}
}

// The setup log marks Flow's header lines; a script printing the same text is no header.
func TestSetupLog_headersMarked(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) {
		return []string{"== trick77/toolkit (demo): .flow/setup.sh ==", "ok"}, 0
	}
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	log, err := r.m.SetupLog(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var headers []bool
	for _, l := range log.Lines {
		headers = append(headers, l.Header)
	}
	if want := []bool{true, false, false}; !slices.Equal(headers, want) || log.Lines[0].Text != log.Lines[1].Text {
		t.Errorf("lines %+v", log.Lines)
	}
}
