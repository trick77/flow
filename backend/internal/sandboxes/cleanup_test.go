package sandboxes

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
)

// deleteRows is the project's delete as the projects area passes it.
func (r *rig) deleteRows(ctx context.Context) error { return r.ps.Delete(ctx, pid) }

// cleanupJobs are the cleanup jobs the fake flowd started, in order.
func (r *rig) cleanupJobs() []flowdproto.JobSpec {
	var out []flowdproto.JobSpec
	for _, j := range r.d.fake.JobSpecs() {
		if j.Kind == flowdproto.JobProjectCleanup {
			out = append(out, j)
		}
	}
	return out
}

// A delete in a warm sandbox runs the project's cleanup in the background, after the delete answered, and drops the
// record once the job is done.
func TestCleanup_afterDeleteInWarmSandbox(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Delete(ctx, pid, r.deleteRows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	jobs := r.cleanupJobs()
	if len(jobs) != 1 || jobs[0].ID != layout.CleanupJobID("demo-b3324e", 1) || jobs[0].ProjectDir != "demo-b3324e" {
		t.Fatalf("cleanup jobs %+v", jobs)
	}
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records after a done cleanup %+v, %v", list, err)
	}
}

// A delete in a stopped sandbox keeps the record and never starts the sandbox for it.
func TestCleanup_stoppedSandboxWaits(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	if err := r.m.Delete(ctx, pid, r.deleteRows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
	if in, _ := r.rt.Instance(instance); in.Status != sandbox.StatusStopped || r.rt.Starts != starts {
		t.Errorf("instance %+v, starts %d → %d", in, starts, r.rt.Starts)
	}
}

// A pending record runs at every bring-up (Warmed), each time as a new attempt, with its sessions; a failed job keeps
// the record for the next one, a done one drops it.
func TestCleanup_pendingRunsAtBringUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.db.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids, attempt)
		VALUES ('gone-abc123', '["s1","s2"]', 2)`); err != nil {
		t.Fatal(err)
	}
	warmed := make(chan struct{}, 4)
	r.m.Warmed = func(api flowdproto.API) {
		r.m.Cleanup(context.Background(), api)
		warmed <- struct{}{}
	}
	code := 1
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) { return []string{string(j.Kind)}, code }
	wait := func() {
		t.Helper()
		select {
		case <-warmed:
		case <-time.After(waittest.HangGuard):
			t.Fatal("Warmed not called")
		}
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	wait()
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 3 {
		t.Fatalf("after a failed job: %+v, %v", list, err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	code = 0
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	wait()
	var ids []string
	for _, j := range r.cleanupJobs() {
		if strings.Join(j.SessionIDs, ",") != "s1,s2" || j.ProjectDir != "gone-abc123" {
			t.Errorf("job %+v", j)
		}
		ids = append(ids, j.ID)
	}
	if want := []string{"cleanup-gone-abc123-3", "cleanup-gone-abc123-4"}; !slices.Equal(ids, want) {
		t.Errorf("jobs %v, want %v", ids, want)
	}
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("after a done job: %+v, %v", list, err)
	}
}

// askedJobs tells every job asked of flowd once flowd has answered.
type askedJobs struct {
	flowdproto.API
	asked chan string
}

func (a askedJobs) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	st, err := a.API.StartJob(ctx, j)
	a.asked <- j.ID
	return st, err
}

// The previous attempt's job still on the directory is waited for, never joined by a second one that deletes there
// too; one that ended well meanwhile only drops the record.
func TestCleanup_previousJobIsNotJoined(t *testing.T) {
	const prev = "cleanup-gone-abc123-2"
	for _, running := range []bool{true, false} {
		t.Run("running "+strconv.FormatBool(running), func(t *testing.T) {
			fastSetupPoll(t)
			r := newRig(t)
			ctx := waittest.Context(t)
			if _, err := r.db.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids, attempt)
				VALUES ('gone-abc123', '[]', 2)`); err != nil {
				t.Fatal(err)
			}
			r.d.fake.HoldJobs = running
			if _, err := r.d.fake.StartJob(ctx, flowdproto.JobSpec{ID: prev, Kind: flowdproto.JobProjectCleanup,
				ProjectDir: "gone-abc123"}); err != nil {
				t.Fatal(err)
			}
			api := askedJobs{API: r.d.fake, asked: make(chan string, 4)}
			done := make(chan struct{})
			go func() { defer close(done); r.m.Cleanup(ctx, api) }()
			if running {
				id := waittest.Recv(t, "the pass asking for a job", api.asked)
				if list, err := r.ps.Cleanups(ctx); id != prev || err != nil || len(list) != 1 || list[0].Attempt != 2 {
					t.Errorf("while the job runs: asked for %s, records %+v, %v", id, list, err)
				}
				r.d.fake.FinishJob(id)
			}
			waittest.Done(t, "the pass", done)
			if jobs := r.cleanupJobs(); len(jobs) != 1 {
				t.Errorf("cleanup jobs %+v, want only %s", jobs, prev)
			}
			if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
				t.Errorf("records after the job's end: %+v, %v", list, err)
			}
		})
	}
}

// repoCleanupJobs are the repository cleanup jobs the fake flowd started, in order.
func (r *rig) repoCleanupJobs() []flowdproto.JobSpec {
	var out []flowdproto.JobSpec
	for _, j := range r.d.fake.JobSpecs() {
		if j.Kind == flowdproto.JobRepoCleanup {
			out = append(out, j)
		}
	}
	return out
}

// newRepoRig is a rig whose project has a second repository, trick77/ship (r2), to remove.
func newRepoRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	if err := r.ps.AddRepo(t.Context(), projects.Repo{ID: "r2", ProjectID: pid, FullName: "trick77/ship",
		DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	return r
}

// removeRepoRows is r2's removal as the projects area passes it.
func (r *rig) removeRepoRows(ctx context.Context) error {
	_, err := r.ps.RemoveRepo(ctx, pid, "r2")
	return err
}

// isRepoCleanup reports whether job is the first attempt of a cleanup of repo in projectDir, of any record.
func isRepoCleanup(j flowdproto.JobSpec, projectDir, repo string) bool {
	dir, _ := layout.RepoDir(repo)
	key, _, n, ok := layout.ParseRepoCleanupJobID(j.ID)
	return ok && n == 1 && key == layout.SetupKey(projectDir, dir) && j.ProjectDir == projectDir && j.Repo == repo
}

// A removal in a warm sandbox runs the repository's cleanup in the background and drops the record once the job is
// done; the project keeps its other repository and gets no project cleanup.
func TestRepoCleanup_afterRemoveInWarmSandbox(t *testing.T) {
	r := newRepoRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.RemoveRepo(ctx, pid, "r2", r.removeRepoRows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	jobs := r.repoCleanupJobs()
	if len(jobs) != 1 || !isRepoCleanup(jobs[0], "demo-b3324e", "trick77/ship") {
		t.Fatalf("repo cleanup jobs %+v", jobs)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records after a done cleanup %+v, %v", list, err)
	}
	if jobs := r.cleanupJobs(); len(jobs) != 0 {
		t.Errorf("project cleanup jobs %+v", jobs)
	}
	if repos, err := r.ps.Repos(ctx, pid); err != nil || len(repos) != 1 {
		t.Errorf("repos %+v, %v", repos, err)
	}
}

// orderedAPI logs the checkouts and the repository cleanup jobs in the order the manager asks for them.
type orderedAPI struct {
	flowdproto.API
	mu  *sync.Mutex
	log *[]string
}

func (o orderedAPI) EnsureRepo(ctx context.Context, r flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	o.mu.Lock()
	*o.log = append(*o.log, "clone "+r.Repo)
	o.mu.Unlock()
	return o.API.EnsureRepo(ctx, r)
}

func (o orderedAPI) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	if j.Kind == flowdproto.JobRepoCleanup {
		o.mu.Lock()
		*o.log = append(*o.log, "cleanup "+j.Repo)
		o.mu.Unlock()
	}
	return o.API.StartJob(ctx, j)
}

type orderedDialer struct {
	inner flowdproto.Dialer
	mu    sync.Mutex
	log   []string
}

func (d *orderedDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return orderedAPI{API: d.inner.Dial(e), mu: &d.mu, log: &d.log}
}

func (d *orderedDialer) entries() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.log)
}

// A repository removed while the sandbox is stopped can be added again at once: the bring-up for its setup runs the
// pending cleanup first and clones after it. A cleanup that fails holds the repository back as failed, not cloned,
// with the reason in its setup log; a retry once the cleanup works clones it.
func TestRepoCleanup_reAddWhileStopped(t *testing.T) {
	fastSetupPoll(t)
	r := newRepoRig(t)
	ctx := t.Context()
	od := &orderedDialer{inner: r.d}
	r.m.Dialer = od
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.RemoveRepo(ctx, pid, "r2", r.removeRepoRows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	code := 1
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) {
		if j.Kind == flowdproto.JobRepoCleanup {
			return nil, code
		}
		return nil, 0
	}
	if err := r.ps.AddRepo(ctx, projects.Repo{ID: "r3", ProjectID: pid, FullName: "trick77/ship",
		DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	before := len(od.entries())
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	if got := od.entries()[before:]; slices.Contains(got, "clone trick77/ship") ||
		!slices.Contains(got, "cleanup trick77/ship") {
		t.Errorf("with a failing cleanup: %v", got)
	}
	if repo, err := r.ps.Repo(ctx, "r3"); err != nil || repo.SetupStatus != projects.SetupFailed {
		t.Errorf("repo %+v, %v", repo, err)
	}
	if e := r.m.repoErr("r3"); !strings.Contains(e, "earlier removal") {
		t.Errorf("setup log text %q", e)
	}
	code = 0
	before = len(od.entries())
	if err := r.m.RetrySetup(ctx, pid); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if repo, err := r.ps.Repo(ctx, "r3"); err != nil || repo.SetupStatus == projects.SetupFailed {
		t.Errorf("repo after the retry %+v, %v", repo, err)
	}
	got := od.entries()[before:]
	if i, j := slices.Index(got, "cleanup trick77/ship"), slices.Index(got, "clone trick77/ship"); i < 0 || j < i {
		t.Errorf("after the retry: %v", got)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records after the retry %+v, %v", list, err)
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
