package sandboxes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	if tail, _ := r.m.SetupLogTail(ctx, 2); len(tail.Lines) != 2 || tail.Lines[0].N != 5 {
		t.Errorf("tail 2: %+v", tail.Lines)
	}
	for q, want := range map[string]int{"tail=3": http.StatusOK, "tail=0": http.StatusBadRequest} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/sandbox/setup-log?"+q, nil)
		(&API{Manager: r.m}).GetSetupLog(w, req)
		if w.Code != want {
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

// A warm sandbox compares too: a script that changes on the default branch runs at the next reconnect as a new job,
// also when it is put back to a content that ran before.
func TestSetup_warmReconnectRunsAChangedScript(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var want []string
	for n, c := range []string{"b", "c", "b"} {
		r.d.fake.SetSetupBlob("trick77/toolkit", strings.Repeat(c, 40))
		r.m.Forget()
		if _, err := r.m.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		want = append(want, layout.SetupJobID("demo-b3324e", "toolkit", strings.Repeat(c, 12), n))
	}
	var got []string
	for _, s := range r.d.fake.JobSpecs() {
		got = append(got, s.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("jobs %v, want %v", got, want)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupHash != strings.Repeat("b", 40) ||
		row.SetupStatus != projects.SetupDone {
		t.Errorf("row %+v", row)
	}
}

// A failing script marks its repository failed, keeps its log and blocks the project's sessions
// (project_setup_failed), never the sandbox; a plain start runs it not again; a retry runs it as a new attempt.
func TestSetup_failureThenStartRetry(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"npm ci", "npm ERR! missing"}, 1 }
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
	log, err := r.m.SetupLog(ctx, 0)
	if err != nil || len(log.Lines) != 3 || log.Lines[2].Text != "npm ERR! missing" {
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

// restarted is a flowd that just restarted: it starts no job before it holds the environment again.
type restarted struct {
	flowdproto.API
	refused, pushes int
}

func (f *restarted) PutEnv(ctx context.Context, e flowdproto.Env) error {
	f.pushes++
	return f.API.PutEnv(ctx, e)
}

func (f *restarted) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	if f.pushes == 0 {
		f.refused++
		return flowdproto.JobState{}, flowdproto.ErrUnavailable
	}
	return f.API.StartJob(ctx, j)
}

// Waiting for a job rides out flowd being away for a moment and gives a restarted one its environment again, without
// which it starts no job; a job that ended without a result is a failure. The poll is fast at first, slow past the
// fast window and while flowd is away.
func TestWaitJob_flowdAwayAndCutOff(t *testing.T) {
	for _, c := range []struct {
		err    error
		waited time.Duration
		want   time.Duration
	}{
		{nil, 0, setupPollFast},
		{nil, setupPollFastFor, setupPoll},
		{flowdproto.ErrUnavailable, 0, setupPoll},
	} {
		if got := jobPollWait(c.err, c.waited); got != c.want {
			t.Errorf("jobPollWait(%v, %v) = %v, want %v", c.err, c.waited, got, c.want)
		}
	}

	fastSetupPoll(t)
	r := envRig(t)
	if _, err := r.m.Ensure(t.Context()); err != nil { // only a running instance's flowd is waited for
		t.Fatal(err)
	}
	r.d.fake.HoldJobs = true
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	spec := flowdproto.JobSpec{ID: setupID("demo-b3324e", "trick77/toolkit", 0), Kind: flowdproto.JobSetup,
		Repo: "trick77/toolkit"}
	api := &flaky{API: r.d.fake}
	if _, err := r.d.fake.StartJob(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	api.left = 3
	r.d.fake.FinishJob(spec.ID)
	st, err := r.m.RunJob(t.Context(), api, spec)
	if err != nil || !st.Done || len(r.d.fake.JobSpecs()) != 1 {
		t.Errorf("wait: %+v, %v, %d starts", st, err, len(r.d.fake.JobSpecs()))
	}

	r.d.fake.HoldJobs = false
	next := spec
	next.ID = setupID("demo-b3324e", "trick77/toolkit", 1)
	back := &restarted{API: r.d.fake}
	st, err = r.m.RunJob(waittest.Context(t), back, next)
	if err != nil || !st.Done || back.refused != 1 || back.pushes != 1 {
		t.Errorf("job of a restarted flowd: %+v, %v, %d starts refused, %d environment pushes", st, err, back.refused,
			back.pushes)
	}

	cut := &cutOff{API: r.d.fake}
	if _, err := r.m.RunJob(t.Context(), cut, flowdproto.JobSpec{ID: "setup-x"}); !errors.Is(err, errJobCutOff) {
		t.Errorf("cut-off job: %v", err)
	}
}

// downJobs answers a job call ErrUnavailable once the instance does not run.
type downJobs struct {
	flowdproto.API
	rig *rig
}

func (d downJobs) StartJob(ctx context.Context, s flowdproto.JobSpec) (flowdproto.JobState, error) {
	if !d.rig.rt.Reachable(InstanceName) {
		return flowdproto.JobState{}, flowdproto.ErrUnavailable
	}
	return d.API.StartJob(ctx, s)
}

func (d downJobs) Job(ctx context.Context, id string) (flowdproto.JobState, error) {
	if !d.rig.rt.Reachable(InstanceName) {
		return flowdproto.JobState{}, flowdproto.ErrUnavailable
	}
	return d.API.Job(ctx, id)
}

// Dial makes downJobs the rig's dialer.
func (d downJobs) Dial(e flowdproto.Endpoint) flowdproto.API {
	return downJobs{API: d.rig.d.Dial(e), rig: d.rig}
}

// An instance that stops under a setup script ends the bring-up's wait, which holds the sandbox's lock, instead of
// keeping it up to the script's time limit; the script stays running in its row, for the next look.
func TestSetup_instanceStoppedEndsTheWait(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.m.Dialer = downJobs{rig: r}
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.HoldJobs = true
	done := make(chan error, 1)
	go func() {
		_, err := r.m.Ensure(t.Context())
		done <- err
	}()
	waittest.For(t, "script running", func() bool { return len(r.d.fake.JobSpecs()) == 1 })
	if err := r.rt.Stop(t.Context(), InstanceName, 0); err != nil {
		t.Fatal(err)
	}
	if err := waittest.Recv(t, "bring-up", done); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("bring-up: %v", err)
	}
	if row := repoRow(t, r, pid, "trick77/toolkit"); row.SetupStatus != projects.SetupRunning {
		t.Errorf("row %+v", row)
	}
}

// cutOff reports a job whose unit is gone without a result.
type cutOff struct{ flowdproto.API }

func (cutOff) StartJob(context.Context, flowdproto.JobSpec) (flowdproto.JobState, error) {
	return flowdproto.JobState{ID: "setup-x", Unit: flowdproto.UnitMissing}, nil
}

// A sandbox recorded warm whose instance is gone (deleted outside Flow) is made anew by the next start, and that new
// instance runs the setup scripts: their results lived in the one that is gone.
func TestSetup_runsOnARecreatedWarmInstance(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second)
	_ = r.rt.Delete(ctx, "flow-sandbox")
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if specs := r.d.fake.JobSpecs(); len(specs) != 1 || specs[0].ID != setupID("demo-b3324e", "trick77/toolkit", 0) {
		t.Errorf("jobs %+v", specs)
	}
}

// oneRepoProjects makes n projects with one repository and a held setup script each, and returns their job ids in
// project order.
func (r *rig) oneRepoProjects(t *testing.T, n int) []string {
	t.Helper()
	r.d.fake.SetupScripts = map[string]bool{}
	r.d.fake.HoldJobs = true
	r.m.SetupLimits = func() flowdproto.Limits { return flowdproto.Limits{MemoryMaxBytes: 30 << 30} }
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) { return []string{"ran " + j.Repo}, 0 }
	ids := make([]string, n)
	for i := range n {
		k := strconv.Itoa(i)
		repo, dir := "dev/p"+k, "p"+k+"-00000"+k
		if err := r.ps.Create(t.Context(), projects.Project{ID: "p" + k, Name: "p" + k, Dir: dir},
			[]projects.Repo{{ID: "pr" + k, FullName: repo, DefaultBranch: "main"}}); err != nil {
			t.Fatal(err)
		}
		r.d.fake.SetupScripts[repo] = true
		ids[i] = setupID(dir, repo, 0)
	}
	return ids
}

// A bring-up runs several projects' scripts at once, bounded: none is finished until setupParallel of them run. The
// setup log meanwhile ends with the first running one, so no number it gave out changes later.
func TestSetup_projectsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fastSetupPoll(t)
		r := newRig(t)
		// One connection, so none finds the database busy: SQLite then sleeps with the connection's mutex held, and a
		// goroutine waiting for a mutex stops the bubble's clock for good.
		r.db.SetMaxOpenConns(1)
		ids := r.oneRepoProjects(t, setupParallel+1)
		ctx := t.Context()
		done := make(chan error, 1)
		go func() { _, err := r.m.Ensure(ctx); done <- err }()
		started := func() int { return len(r.d.fake.JobSpecs()) }
		waittest.For(t, "scripts at once", func() bool { return started() >= setupParallel })
		synctest.Wait() // one more that may start has started
		if n := started(); n != setupParallel {
			t.Errorf("%d scripts at once, want %d", n, setupParallel)
		}
		log, err := r.m.SetupLog(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		headers := 0
		for _, l := range log.Lines {
			if l.Header {
				headers++
			}
		}
		if headers != 1 {
			t.Errorf("%d parts while the first script runs: %+v", headers, log.Lines)
		}
		for _, j := range r.d.fake.JobSpecs() {
			if j.Limits.MemoryMaxBytes != 5<<30 {
				t.Errorf("%s: %d bytes, want its share", j.Repo, j.Limits.MemoryMaxBytes)
			}
		}
		// One that ends out of order is read at once, under another run's name.
		r.d.fake.FinishJob(ids[1])
		ended, err := r.m.SetupLog(ctx, 0)
		if err != nil || ended.Run == log.Run || len(ended.Lines) < 3 ||
			!strings.Contains(ended.Lines[0].Text, "dev/p1") || !strings.Contains(ended.Lines[2].Text, "dev/p0") {
			t.Errorf("log after the second ended: %+v, %v", ended, err)
		}
		for _, id := range ids {
			finishWhenStarted(t, r, id)
		}
		if err := waittest.Recv(t, "bring-up", done); err != nil {
			t.Fatal(err)
		}
		if n := started(); n != len(ids) {
			t.Errorf("%d scripts ran, want %d", n, len(ids))
		}
		if log, err = r.m.SetupLog(ctx, 0); err != nil || len(log.Lines) != 2*len(ids) {
			t.Errorf("log at the end: %d lines, %v", len(log.Lines), err)
		}
	})
}

// failingGets is a projects store that fails its next Gets, as a locked database does.
type failingGets struct {
	projects.Store
	fails *atomic.Int32
}

func (s failingGets) Get(ctx context.Context, id string) (projects.Project, error) {
	if s.fails.Add(-1) >= 0 {
		return projects.Project{}, errors.New("database is locked")
	}
	return s.Store.Get(ctx, id)
}

// A project the bring-up of a new instance could not read still has the done rows of the instance before: its next
// session start runs the script there, once.
func TestSetup_unreadProjectIsSetUpBeforeItsSession(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	// The instance goes, and flowd's job results with it.
	r.m.Forget()
	if err := r.rt.Stop(ctx, InstanceName, 0); err != nil {
		t.Fatal(err)
	}
	if err := r.rt.Delete(ctx, InstanceName); err != nil {
		t.Fatal(err)
	}
	r.d.fake = flowdfake.New()
	r.d.fake.SetRelease(r.release(t))
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	fails := &atomic.Int32{}
	fails.Store(1)
	r.m.Projects = failingGets{Store: r.ps, fails: fails}
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r.d.fake.JobSpecs()); n != 0 || fails.Load() != 0 {
		t.Fatalf("the bring-up read the project: %d jobs, %d failures left", n, fails.Load())
	}
	for range 2 {
		if err := r.m.ProjectReady(ctx, api, pid, true); err != nil {
			t.Fatal(err)
		}
		if n := len(r.d.fake.JobSpecs()); n != 1 {
			t.Errorf("%d setup jobs on the new instance, want 1", n)
		}
	}
	if r.m.needsRecheck(pid) {
		t.Error("the settled project is still marked")
	}
}

// goneFor answers one repository's checkout with flowd unavailable, once gone closes.
type goneFor struct {
	flowdproto.API
	repo string
	gone <-chan struct{}
}

func (g goneFor) EnsureRepo(ctx context.Context, s flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	if s.Repo == g.repo {
		<-g.gone
		return flowdproto.RepoState{}, flowdproto.ErrUnavailable
	}
	return g.API.EnsureRepo(ctx, s)
}

// flowd gone for one project ends the waits of the others, whose scripts would hold the bring-up up to their time
// limit; a script cut short so stays running in its row.
func TestSetup_flowdGoneEndsTheOtherWaits(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ids := r.oneRepoProjects(t, 2)
	gone := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- r.m.bringInAll(t.Context(), goneFor{API: r.d.fake, repo: "dev/p1", gone: gone}, InstanceName, namesAll)
	}()
	waittest.For(t, "the other script", func() bool {
		return slices.ContainsFunc(r.d.fake.JobSpecs(), func(j flowdproto.JobSpec) bool { return j.ID == ids[0] })
	})
	close(gone)
	if err := waittest.Recv(t, "bring-in", done); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("bring-in: %v", err)
	}
	if row := repoRow(t, r, "p0", "dev/p0"); row.SetupStatus != projects.SetupRunning {
		t.Errorf("cut short: %+v", row)
	}
}

// A bring-in cut short leaves the row of a job it never saw running: a failed one must not be told again.
func TestSyncRepo_cutShortKeepsAFailedRow(t *testing.T) {
	r := newRig(t)
	r.oneRepoProjects(t, 1)
	blob := flowdfake.FakeBlob("dev/p0")
	if err := r.ps.SetRepoSetup(t.Context(), "pr0", blob, 0, projects.SetupFailed); err != nil {
		t.Fatal(err)
	}
	p, err := r.ps.Get(t.Context(), "p0")
	if err != nil {
		t.Fatal(err)
	}
	row := repoRow(t, r, "p0", "dev/p0")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.m.syncRepo(ctx, gone{r.d.fake}, p, &row, blob, true, nil); err == nil {
		t.Fatal("settled without flowd")
	}
	if got := repoRow(t, r, "p0", "dev/p0"); got.SetupStatus != projects.SetupFailed {
		t.Errorf("row %+v", got)
	}
}

// gone is flowd that starts no job.
type gone struct{ flowdproto.API }

func (gone) StartJob(context.Context, flowdproto.JobSpec) (flowdproto.JobState, error) {
	return flowdproto.JobState{}, flowdproto.ErrUnavailable
}

// One script's memory is shared out, never below setupShare; with none to share scripts run one at a time.
func TestBringUpLimits(t *testing.T) {
	for _, c := range []struct {
		memory int64
		atOnce int
		each   int64
	}{{0, 1, 0}, {3 << 30, 1, 3 << 30}, {9 << 30, 2, 9 << 29}, {60 << 30, 6, 10 << 30}} {
		m := &Manager{SetupLimits: func() flowdproto.Limits { return flowdproto.Limits{MemoryMaxBytes: c.memory} }}
		if n, l := m.bringUpLimits(); n != c.atOnce || l.MemoryMaxBytes != c.each {
			t.Errorf("%d bytes: %d at once with %d, want %d with %d", c.memory, n, l.MemoryMaxBytes, c.atOnce, c.each)
		}
	}
}

// A no-start reconnect with two scripts running stays bringing until the last one ended.
func TestWarm_bringingUntilTheLastScript(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ids := r.oneRepoProjects(t, 2)
	done := make(chan error, 1)
	go func() { done <- r.m.bringInAll(t.Context(), r.d.fake, InstanceName, namesNone) }()
	bringing := func() int {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		return r.m.bringing
	}
	waittest.For(t, "both scripts", func() bool { return bringing() == 2 })
	r.d.fake.FinishJob(ids[0])
	waittest.For(t, "the first one's end", func() bool { return bringing() < 2 })
	if !r.m.isBringing() {
		t.Error("not bringing while a script runs")
	}
	r.d.fake.FinishJob(ids[1])
	if err := waittest.Recv(t, "bring-in", done); err != nil {
		t.Fatal(err)
	}
	if r.m.isBringing() {
		t.Error("still bringing at the end")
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

// A failed fetch of a working checkout (GitHub away, an expired token) neither blocks the project nor touches its
// repository's row: the start goes on with the checkout as it was. Only a clone that fails blocks it.
func TestSyncProject_failedFetchKeepsTheCheckout(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := repoRow(t, r, pidTwo, "dev/alpha")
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

	// A repository not cloned yet: the same failure is the clone's, and blocks the project.
	if err := r.ps.AddRepo(ctx, projects.Repo{ID: "g1", ProjectID: pidTwo, FullName: "dev/gamma",
		DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetFetchErr("dev/gamma", errors.New("could not resolve host: github.com"))
	if err := r.m.ProjectReady(ctx, api, pidTwo, false); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("start after a failed clone: %v", err)
	}
}

// A no-start reconnect that waits for a setup script that really runs holds the lock for it: counted busy, and
// another Warm answers at once instead of waiting behind it.
func TestWarm_reconnectRunningScriptIsBusy(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true} // a script came with the fetch
	r.d.fake.HoldJobs = true
	r.m.Forget() // as after Flow's restart
	done := make(chan error, 1)
	go func() {
		_, err := r.m.Warm(ctx)
		done <- err
	}()
	waittest.For(t, "reconnect busy", r.m.Busy)
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrMayRun) {
		t.Errorf("Warm behind the reconnect's script: %v", err)
	}
	r.d.fake.FinishJob(setupID("demo-b3324e", "trick77/toolkit", 0))
	if err := waittest.Recv(t, "reconnect", done); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
}
