package sandboxes

import (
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

// startFetches is the number of checkouts one ProjectReady of a first start (resume false) or a resume asked for;
// it must answer nil.
func startFetches(t *testing.T, r *rig, api flowdproto.API, fetches func() int, projectID string, resume bool) int {
	t.Helper()
	n := fetches()
	if err := r.m.ProjectReady(t.Context(), api, projectID, resume); err != nil {
		t.Fatalf("ProjectReady: %v", err)
	}
	return fetches() - n
}

// Within the window after a clean fetch a resume asks flowd for no checkout; past it, it fetches again. A first
// start fetches inside the window too (flowd cuts its worktrees from a fresh fetch) and leaves a mark.
func TestProjectReady_freshWindow(t *testing.T) {
	r, api, fetches, advance := freshRig(t)
	if n := startFetches(t, r, api, fetches, pid, false); n != 1 {
		t.Fatalf("first start fetched %d checkouts, want 1", n)
	}
	if n := startFetches(t, r, api, fetches, pid, false); n != 1 {
		t.Fatalf("first start inside the window fetched %d, want 1", n)
	}
	advance(5*time.Minute - time.Second)
	if n := startFetches(t, r, api, fetches, pid, true); n != 0 {
		t.Fatalf("resume within the window fetched %d", n)
	}
	advance(time.Second)
	if n := startFetches(t, r, api, fetches, pid, true); n != 1 {
		t.Fatalf("resume past the window fetched %d, want 1", n)
	}
	r.m.HostFreshFor = 0
	if n := startFetches(t, r, api, fetches, pid, true); n != 1 {
		t.Fatalf("resume with no window fetched %d, want 1", n)
	}
}

// A repository failed within the window is still answered project_setup_failed.
func TestProjectReady_freshFailedStillBlocks(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	r.d.fake.SetupScripts = map[string]bool{"trick77/toolkit": true}
	r.d.fake.SetSetupBlob("trick77/toolkit", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	startFetches(t, r, api, fetches, pid, true)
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
}

// Forget and a bring-up drop every mark and tell FreshDropped; a cached Ensure keeps them.
func TestProjectReady_freshDropped(t *testing.T) {
	r, api, fetches, _ := freshRig(t)
	var dropped atomic.Int32
	r.m.FreshDropped = func() { dropped.Add(1) }
	ctx := t.Context()

	startFetches(t, r, api, fetches, pid, true)
	r.m.Forget()
	if n := startFetches(t, r, api, fetches, pid, true); n != 1 || dropped.Load() != 1 {
		t.Fatalf("start after Forget fetched %d, %d drops", n, dropped.Load())
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := startFetches(t, r, api, fetches, pid, true); n != 1 || dropped.Load() != 2 {
		t.Fatalf("start after a bring-up fetched %d, %d drops", n, dropped.Load())
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if n := startFetches(t, r, api, fetches, pid, true); n != 0 || dropped.Load() != 2 {
		t.Fatalf("start after a cached Ensure fetched %d, %d drops", n, dropped.Load())
	}
}
