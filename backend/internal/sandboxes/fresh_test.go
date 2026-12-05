package sandboxes

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
)

// freshClock replaces the fresh marks' clock with a settable one.
func freshClock(t *testing.T) func(time.Duration) {
	t.Helper()
	var mu sync.Mutex
	now := time.Unix(1700000000, 0)
	old := freshNow
	freshNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	t.Cleanup(func() { freshNow = old })
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

// freshRig is a warm rig whose ProjectReady keeps marks for 5 min; fetches counts the checkouts asked of flowd.
func freshRig(t *testing.T) (r *rig, api flowdproto.API, fetches func() int, advance func(time.Duration)) {
	t.Helper()
	fastSetupPoll(t)
	advance = freshClock(t)
	r = newRig(t)
	r.m.HostFreshFor = 5 * time.Minute
	repos := recordRepos(r)
	api, err := r.m.Ensure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r, api, func() int { return len(repos()) }, advance
}

// readyFetches is the number of checkouts one ProjectReady of a resume asked for; it must answer nil.
func readyFetches(t *testing.T, r *rig, api flowdproto.API, fetches func() int, projectID string) int {
	t.Helper()
	return startFetches(t, r, api, fetches, projectID, true)
}

// startFetches is readyFetches for a first start (resume false) or a resume.
func startFetches(t *testing.T, r *rig, api flowdproto.API, fetches func() int, projectID string, resume bool) int {
	t.Helper()
	n := fetches()
	if err := r.m.ProjectReady(t.Context(), api, projectID, resume); err != nil {
		t.Fatalf("ProjectReady: %v", err)
	}
	return fetches() - n
}

// A session's first start fetches inside the window too (flowd cuts its worktrees from a fresh fetch, its scripts must
// match) and leaves a mark a resume uses.
func TestProjectReady_freshFirstStartFetches(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	if n := startFetches(t, r, api, fetches, pid, false); n != 1 {
		t.Fatalf("first start fetched %d, want 1", n)
	}
	if n := startFetches(t, r, api, fetches, pid, false); n != 1 {
		t.Fatalf("first start inside the window fetched %d, want 1", n)
	}
	if n := startFetches(t, r, api, fetches, pid, true); n != 0 {
		t.Fatalf("resume inside the window of a first start fetched %d", n)
	}
	// A script changed within the window runs at a first start.
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.SetSetupBlob("trick77/toolkit", "dddddddddddddddddddddddddddddddddddddddd")
	before := len(r.d.fake.JobSpecs())
	startFetches(t, r, api, fetches, pid, false)
	if n := len(r.d.fake.JobSpecs()) - before; n != 1 {
		t.Errorf("first start after a script changed ran %d jobs, want 1", n)
	}
}

// Within the window after a clean fetch a session's start asks flowd for no checkout; past it, it fetches again.
func TestProjectReady_freshWindow(t *testing.T) {
	r, api, fetches, advance := freshRig(t)
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("first start fetched %d checkouts, want 1", n)
	}
	advance(5*time.Minute - time.Second)
	if n := readyFetches(t, r, api, fetches, pid); n != 0 {
		t.Fatalf("start within the window fetched %d", n)
	}
	advance(time.Second)
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("start past the window fetched %d, want 1", n)
	}
	// The window counts from the last clean fetch.
	advance(4 * time.Minute)
	if n := readyFetches(t, r, api, fetches, pid); n != 0 {
		t.Fatalf("start within the new window fetched %d", n)
	}
	// Off: every start fetches.
	r.m.HostFreshFor = 0
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("start with no window fetched %d, want 1", n)
	}
}

// A repository failed within the window is still answered project_setup_failed.
func TestProjectReady_freshFailedStillBlocks(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.SetSetupBlob("trick77/toolkit", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	readyFetches(t, r, api, fetches, pid)
	row := repoRow(t, r, pid, "trick77/toolkit")
	if row.SetupStatus != projects.SetupDone {
		t.Fatalf("row %+v", row)
	}
	if err := r.ps.SetRepoSetup(t.Context(), row.ID, row.SetupHash, row.SetupAttempt, projects.SetupFailed); err != nil {
		t.Fatal(err)
	}
	if err := r.m.ProjectReady(t.Context(), api, pid, true); code(err) != apitypes.ErrorCodeProjectSetupFailed {
		t.Errorf("start of a failed project within the window: %v", err)
	}
	// A retry's rows read none: its mark is gone, so the next start waits for the retried job.
	if err := r.ps.SetRepoSetup(t.Context(), row.ID, row.SetupHash, row.SetupAttempt, projects.SetupDone); err != nil {
		t.Fatal(err)
	}
	readyFetches(t, r, api, fetches, pid)
	if err := r.ps.SetRepoSetup(t.Context(), row.ID, row.SetupHash, row.SetupAttempt, projects.SetupFailed); err != nil {
		t.Fatal(err)
	}
	if err := r.m.RetrySetup(t.Context(), pid); err != nil {
		t.Fatal(err)
	}
	r.m.mu.Lock()
	_, marked := r.m.fresh[pid]
	r.m.mu.Unlock()
	if marked {
		t.Error("a retry kept the project's mark")
	}
	waitIdle(t, r.m)
}

// Another set of repositories fetches.
func TestProjectReady_freshRepoSetChanged(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	readyFetches(t, r, api, fetches, pid)
	if err := r.ps.AddRepo(t.Context(), projects.Repo{ID: "r2", ProjectID: pid, FullName: "trick77/other",
		DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 2 {
		t.Fatalf("start after a repository was added fetched %d, want 2", n)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 0 {
		t.Fatalf("start within the window of the new set fetched %d", n)
	}
	if _, err := r.ps.RemoveRepo(t.Context(), pid, "r2"); err != nil {
		t.Fatal(err)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("start after a repository was removed fetched %d, want 1", n)
	}
}

// A failed fetch leaves no mark: the next start fetches again.
func TestProjectReady_freshFetchErrorNoMark(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	r.d.fake.SetFetchErr("trick77/toolkit", errors.New("github away"))
	readyFetches(t, r, api, fetches, pid)
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("start after a failed fetch fetched %d, want 1", n)
	}
	r.d.fake.SetFetchErr("trick77/toolkit", nil)
	readyFetches(t, r, api, fetches, pid)
	if n := readyFetches(t, r, api, fetches, pid); n != 0 {
		t.Fatalf("start after a clean fetch fetched %d", n)
	}
}

// Forget, a bring-up and a rebuild drop every mark and tell FreshDropped; a project's delete frees its mark.
func TestProjectReady_freshDropped(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	var dropped atomic.Int32
	r.m.FreshDropped = func() { dropped.Add(1) }
	ctx := t.Context()

	readyFetches(t, r, api, fetches, pid)
	r.m.Forget()
	if n := readyFetches(t, r, api, fetches, pid); n != 1 || dropped.Load() != 1 {
		t.Fatalf("start after Forget fetched %d, %d drops", n, dropped.Load())
	}

	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 1 || dropped.Load() != 2 {
		t.Fatalf("start after a bring-up fetched %d, %d drops", n, dropped.Load())
	}

	// A cached connection's Ensure is no bring-up: the mark holds.
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 0 || dropped.Load() != 2 {
		t.Fatalf("start after a cached Ensure fetched %d, %d drops", n, dropped.Load())
	}

	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	waitIdle(t, r.m)
	if api, err = r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 1 || dropped.Load() < 3 {
		t.Fatalf("start after a rebuild fetched %d, %d drops", n, dropped.Load())
	}

	if err := r.m.Delete(ctx, pid, r.deleteRows); err != nil {
		t.Fatal(err)
	}
	r.m.mu.Lock()
	_, marked := r.m.fresh[pid]
	r.m.mu.Unlock()
	if marked {
		t.Error("a deleted project kept its mark")
	}
	if err := r.m.ProjectReady(ctx, api, pid, true); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("start of a deleted project: %v", err)
	}
}

// A sync begun before a drop leaves no mark: it may have run against the instance before.
func TestProjectReady_freshSyncAcrossADrop(t *testing.T) {
	r, _, _, _ := freshRig(t)
	repos, err := r.ps.Repos(t.Context(), pid)
	if err != nil {
		t.Fatal(err)
	}
	gen := r.m.freshGeneration()
	r.m.dropFresh()
	r.m.markFresh(pid, repos, gen, freshNow(), true)
	if r.m.isFresh(pid, repos) {
		t.Error("a sync begun before a drop left a mark")
	}
	r.m.markFresh(pid, repos, r.m.freshGeneration(), freshNow(), true)
	if !r.m.isFresh(pid, repos) {
		t.Error("a clean sync left no mark")
	}
}

// The window counts from the fetch's start: a sync whose script ran longer than the window leaves a mark already
// expired, so the next resume fetches.
func TestProjectReady_freshFromTheFetchStart(t *testing.T) {
	r, api, fetches, advance := freshRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.SetSetupBlob("trick77/toolkit", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
	r.d.fake.JobScript = func(flowdproto.JobSpec) ([]string, int) {
		advance(5*time.Minute + time.Second) // the script outlasts the window
		return nil, 0
	}
	if n := startFetches(t, r, api, fetches, pid, false); n != 1 {
		t.Fatalf("first start fetched %d, want 1", n)
	}
	if n := readyFetches(t, r, api, fetches, pid); n != 1 {
		t.Fatalf("resume after a script longer than the window fetched %d, want 1", n)
	}
	// That sync ran no script (the hash is done): its mark holds.
	if n := readyFetches(t, r, api, fetches, pid); n != 0 {
		t.Fatalf("resume within the window fetched %d", n)
	}
}
