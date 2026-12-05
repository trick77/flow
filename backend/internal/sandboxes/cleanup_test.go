package sandboxes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	if jobs := r.cleanupJobs(); len(jobs) != 0 {
		t.Errorf("cleanup jobs %+v", jobs)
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
		case <-time.After(10 * time.Second):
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

// The attempt goes up only once the previous attempt's job ended: one still running (a pass cut off, Flow restarted)
// is waited for, never joined by a second job; one that ended well only drops the record.
func TestCleanup_waitsForTheRunningAttempt(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids, attempt)
		VALUES ('gone-abc123', '[]', 1)`); err != nil {
		t.Fatal(err)
	}
	prev := layout.CleanupJobID("gone-abc123", 1)
	r.d.fake.HoldJobs = true
	if _, err := r.d.fake.StartJob(ctx, flowdproto.JobSpec{ID: prev, Kind: flowdproto.JobProjectCleanup,
		ProjectDir: "gone-abc123"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		r.m.Cleanup(context.Background(), api)
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	if jobs := r.cleanupJobs(); len(jobs) != 1 {
		t.Errorf("a second job while the first runs: %+v", jobs)
	}
	r.d.fake.FinishJob(prev)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Cleanup did not end")
	}
	if jobs := r.cleanupJobs(); len(jobs) != 1 {
		t.Errorf("jobs %+v", jobs)
	}
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("after the running attempt ended well: %+v, %v", list, err)
	}

	// An attempt that ended well before the pass looked (its record not dropped yet) runs nothing again.
	if _, err := r.db.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids, attempt)
		VALUES ('gone-abc123', '[]', 1)`); err != nil {
		t.Fatal(err)
	}
	r.m.Cleanup(ctx, api)
	if jobs := r.cleanupJobs(); len(jobs) != 1 {
		t.Errorf("jobs after a done attempt %+v", jobs)
	}
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
}

// A janitor pass runs the pending cleanups too: a sandbox warm for weeks retries a failed one without a bring-up.
func TestCleanup_janitorPassRetries(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids, attempt)
		VALUES ('gone-abc123', '[]', 0)`); err != nil {
		t.Fatal(err)
	}
	r.m.JanitorPass(ctx)
	if jobs := r.cleanupJobs(); len(jobs) != 1 || jobs[0].ID != layout.CleanupJobID("gone-abc123", 1) {
		t.Errorf("jobs %+v", jobs)
	}
	if list, err := r.ps.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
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

// repoCleanupID is attempt n of the cleanup record recordID of repo in projectDir.
func repoCleanupID(projectDir, repo, recordID string, n int) string {
	dir, _ := layout.RepoDir(repo)
	return layout.RepoCleanupJobID(projectDir, dir, layout.CleanupRecord(recordID), n)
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

// A removal refused by a held project lock (a setup of the project runs) answers sandbox_busy and keeps the rows.
func TestRepoCleanup_busyProject(t *testing.T) {
	r := newRepoRig(t)
	ctx := t.Context()
	unlock, err := r.m.projectLock(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	err = r.m.RemoveRepo(ctx, pid, "r2", r.removeRepoRows)
	unlock()
	if !strings.Contains(fmt.Sprint(err), "sandbox_busy") {
		t.Errorf("RemoveRepo: %v", err)
	}
	if repos, err := r.ps.Repos(ctx, pid); err != nil || len(repos) != 2 {
		t.Errorf("repos %+v, %v", repos, err)
	}
}

// A removal in a stopped sandbox keeps the record and never starts the sandbox for it.
func TestRepoCleanup_stoppedSandboxWaits(t *testing.T) {
	r := newRepoRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	if err := r.m.RemoveRepo(ctx, pid, "r2", r.removeRepoRows); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
	if in, _ := r.rt.Instance(instance); in.Status != sandbox.StatusStopped || r.rt.Starts != starts {
		t.Errorf("instance %+v, starts %d → %d", in, starts, r.rt.Starts)
	}
	if jobs := r.repoCleanupJobs(); len(jobs) != 0 {
		t.Errorf("repo cleanup jobs %+v", jobs)
	}
}

// A pending record runs at every bring-up (Warmed), each time as a new attempt, with its sessions; a failed job keeps
// the record for the next one, a done one drops it.
func TestRepoCleanup_pendingRunsAtBringUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.db.ExecContext(ctx, `INSERT INTO repo_cleanups (id, project_dir, repo, session_ids, attempt)
		VALUES ('c1', 'demo-b3324e', 'trick77/ship', '["s1","s2"]', 2)`); err != nil {
		t.Fatal(err)
	}
	warmed := make(chan struct{}, 4)
	r.m.Warmed = func(api flowdproto.API) {
		r.m.Cleanup(context.Background(), api)
		warmed <- struct{}{}
	}
	code := 1
	r.d.fake.JobScript = func(j flowdproto.JobSpec) ([]string, int) {
		if j.Kind == flowdproto.JobRepoCleanup {
			return nil, code
		}
		return nil, 0
	}
	wait := func() {
		t.Helper()
		select {
		case <-warmed:
		case <-time.After(10 * time.Second):
			t.Fatal("Warmed not called")
		}
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	wait()
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 3 {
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
	for _, j := range r.repoCleanupJobs() {
		if strings.Join(j.SessionIDs, ",") != "s1,s2" || j.ProjectDir != "demo-b3324e" || j.Repo != "trick77/ship" {
			t.Errorf("job %+v", j)
		}
		ids = append(ids, j.ID)
	}
	want := []string{repoCleanupID("demo-b3324e", "trick77/ship", "c1", 3),
		repoCleanupID("demo-b3324e", "trick77/ship", "c1", 4)}
	if !slices.Equal(ids, want) {
		t.Errorf("jobs %v, want %v", ids, want)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("after a done job: %+v, %v", list, err)
	}
}

// A janitor pass retries a failed record as a new attempt; a record of a deleted project runs too, without a lock.
func TestRepoCleanup_janitorPassRetries(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO repo_cleanups (id, project_dir, repo) VALUES ('c1', 'gone-abc123', 'a/b')`); err != nil {
		t.Fatal(err)
	}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return nil, 1 }
	r.m.JanitorPass(ctx)
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 1 {
		t.Fatalf("after a failed job: %+v, %v", list, err)
	}
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) { return nil, 0 }
	r.m.JanitorPass(ctx)
	var ids []string
	for _, j := range r.repoCleanupJobs() {
		ids = append(ids, j.ID)
	}
	if want := []string{repoCleanupID("gone-abc123", "a/b", "c1", 1), repoCleanupID("gone-abc123", "a/b", "c1", 2)}; !slices.Equal(ids, want) {
		t.Errorf("jobs %v, want %v", ids, want)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
}

// The job runs only under the project's lock (a setup of the project must not clone into the directory it removes),
// and a held lock never stalls the pass: the record waits for the next one, the other records run now.
func TestRepoCleanup_busyProjectSkipped(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.LockWait = 20 * time.Millisecond
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO repo_cleanups (id, project_dir, repo) VALUES
		('c1', 'demo-b3324e', 'trick77/ship'), ('c2', 'gone-abc123', 'a/b')`); err != nil {
		t.Fatal(err)
	}
	unlock, err := r.m.projectLock(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		r.m.Cleanup(context.Background(), api)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pass waited for the project's lock")
	}
	jobs := r.repoCleanupJobs()
	if len(jobs) != 1 || !isRepoCleanup(jobs[0], "gone-abc123", "a/b") {
		t.Errorf("jobs while the project's lock is held: %+v", jobs)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 1 || list[0].ID != "c1" || list[0].Attempt != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
	unlock()
	r.m.Cleanup(ctx, api)
	if jobs := r.repoCleanupJobs(); len(jobs) != 2 || !isRepoCleanup(jobs[1], "demo-b3324e", "trick77/ship") {
		t.Errorf("jobs %+v", jobs)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
}

// Every removal has a job of its own: a second removal of the same repository never meets the first one's kept
// result (the record would go with the checkout still there).
func TestRepoCleanup_secondRemovalNewJob(t *testing.T) {
	r := newRepoRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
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
	if err := r.m.RemoveRepo(ctx, pid, "r3", func(ctx context.Context) error {
		_, err := r.ps.RemoveRepo(ctx, pid, "r3")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.m.cleaning.Wait()
	jobs := r.repoCleanupJobs()
	if len(jobs) != 2 || jobs[0].ID == jobs[1].ID || !isRepoCleanup(jobs[0], "demo-b3324e", "trick77/ship") ||
		!isRepoCleanup(jobs[1], "demo-b3324e", "trick77/ship") {
		t.Fatalf("jobs %+v", jobs)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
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
	if jobs := r.repoCleanupJobs(); len(jobs) != 0 {
		t.Fatalf("a job in a stopped sandbox: %+v", jobs)
	}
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
	repo, err := r.ps.Repo(ctx, "r3")
	if err != nil || repo.SetupStatus != projects.SetupFailed {
		t.Errorf("repo %+v, %v", repo, err)
	}
	if e := r.m.repoErr("r3"); !strings.Contains(e, "earlier removal") {
		t.Errorf("setup log text %q", e)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 1 || list[0].Attempt != 1 {
		t.Errorf("records %+v, %v", list, err)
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
	if e := r.m.repoErr("r3"); e != "" {
		t.Errorf("setup log text after the retry %q", e)
	}
}

// The bring-up for a re-added repository runs the pending cleanup of its earlier removal first, then clones it.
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

// A removal right after another waits for the first one's cleanup job, which holds the project's lock, instead of
// answering sandbox_busy; a real setup holding the lock still answers sandbox_busy after LockWait.
func TestRepoCleanup_removalWaitsForRunningCleanup(t *testing.T) {
	fastSetupPoll(t)
	r := newRepoRig(t)
	ctx := t.Context()
	r.m.LockWait = 20 * time.Millisecond
	if err := r.ps.AddRepo(ctx, projects.Repo{ID: "r3", ProjectID: pid, FullName: "trick77/third",
		DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.HoldJobs = true
	if err := r.m.RemoveRepo(ctx, pid, "r2", r.removeRepoRows); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.repoCleanupJobs()) == 0 || !r.m.cleanupHolds(pid) {
		if time.Now().After(deadline) {
			t.Fatal("the first cleanup job never started")
		}
		time.Sleep(time.Millisecond)
	}
	first := r.repoCleanupJobs()[0].ID
	done := make(chan error, 1)
	go func() {
		done <- r.m.RemoveRepo(ctx, pid, "r3", func(ctx context.Context) error {
			_, err := r.ps.RemoveRepo(ctx, pid, "r3")
			return err
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("the second removal answered while the first cleanup runs: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	r.d.fake.FinishJob(first)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second removal: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second removal never ended")
	}
	var third string
	for deadline := time.Now().Add(5 * time.Second); third == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the second cleanup job never started")
		}
		for _, j := range r.repoCleanupJobs() {
			if j.Repo == "trick77/third" {
				third = j.ID
			}
		}
	}
	r.d.fake.FinishJob(third)
	r.m.cleaning.Wait()
	if repos, err := r.ps.Repos(ctx, pid); err != nil || len(repos) != 1 {
		t.Errorf("repos %+v, %v", repos, err)
	}

	// A setup holding the lock is no cleanup: sandbox_busy after LockWait.
	unlock, err := r.m.projectLock(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := r.m.Delete(ctx, pid, nil); !strings.Contains(fmt.Sprint(err), "sandbox_busy") {
		t.Errorf("delete during a setup: %v", err)
	}
}
