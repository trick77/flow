package sandboxes

import (
	"context"
	"fmt"
	"slices"
	"strings"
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

func repoCleanupID(projectDir, repo string, n int) string {
	dir, _ := layout.RepoDir(repo)
	return layout.RepoCleanupJobID(projectDir, dir, n)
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
	if len(jobs) != 1 || jobs[0].ID != repoCleanupID("demo-b3324e", "trick77/ship", 1) ||
		jobs[0].ProjectDir != "demo-b3324e" || jobs[0].Repo != "trick77/ship" {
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
	want := []string{repoCleanupID("demo-b3324e", "trick77/ship", 3), repoCleanupID("demo-b3324e", "trick77/ship", 4)}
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
	if want := []string{repoCleanupID("gone-abc123", "a/b", 1), repoCleanupID("gone-abc123", "a/b", 2)}; !slices.Equal(ids, want) {
		t.Errorf("jobs %v, want %v", ids, want)
	}
	if list, err := r.ps.RepoCleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("records %+v, %v", list, err)
	}
}

// The job waits for the project's lock: a setup of the project must not clone into the directory it removes.
func TestRepoCleanup_waitsForTheProjectLock(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO repo_cleanups (id, project_dir, repo) VALUES ('c1', 'demo-b3324e', 'trick77/ship')`); err != nil {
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
	time.Sleep(30 * time.Millisecond)
	if jobs := r.repoCleanupJobs(); len(jobs) != 0 {
		t.Errorf("a job while the project's lock is held: %+v", jobs)
	}
	unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Cleanup did not end")
	}
	if jobs := r.repoCleanupJobs(); len(jobs) != 1 {
		t.Errorf("jobs %+v", jobs)
	}
}
