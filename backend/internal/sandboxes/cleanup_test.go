package sandboxes

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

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

// A repository removed while the sandbox is stopped can be added again at once: the bring-up runs the pending
// cleanup of its earlier removal first, then clones it.
func TestRepoCleanup_reAddWhileStoppedClonesAfterCleanup(t *testing.T) {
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
	if err := r.ps.AddRepo(ctx, projects.Repo{ID: "r3", ProjectID: pid, FullName: "trick77/ship",
		DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	before := len(od.entries())
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	got := od.entries()[before:]
	if i, j := slices.Index(got, "cleanup trick77/ship"), slices.Index(got, "clone trick77/ship"); i < 0 || j < i {
		t.Errorf("order %v", got)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
	if repo, err := r.ps.Repo(ctx, "r3"); err != nil || repo.SetupStatus == projects.SetupFailed {
		t.Errorf("repo %+v, %v", repo, err)
	}
}
