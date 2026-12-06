package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// leftoverUnit makes unit run in the fake units until it is stopped, as a host unit Flow no longer knows of.
func (r *rig) leftoverUnit(unit string) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.units.mu.Lock()
	r.units.running[unit], r.units.done[unit] = cancel, done
	r.units.mu.Unlock()
	go func() {
		<-ctx.Done()
		r.units.mu.Lock()
		delete(r.units.running, unit)
		r.units.mu.Unlock()
		close(done)
	}()
}

// file writes a file below the rig's root, its directories made.
func (r *rig) file(rel string) string {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func cleanupSpec(n int, sessions ...string) flowdproto.JobSpec {
	return flowdproto.JobSpec{ID: layout.CleanupJobID(testPD, n), Kind: flowdproto.JobProjectCleanup,
		ProjectDir: testPD, SessionIDs: sessions}
}

// A cleanup stops the sessions' leftover hosts and removes their logs, env files, the project's checkouts, session
// directories and claims; a link inside is removed as a link, never followed; another project and another session
// keep theirs. A second run (the next attempt) finds nothing and ends done as well.
func TestProjectCleanup_removesTheProjectsWork(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	gone := []string{
		r.file(layout.Checkout(testPD, "toolkit") + "/README"),
		r.file(layout.Worktree(testPD, "demo", "toolkit") + "/main.go"),
		r.file(layout.SessionClaim(testPD, "demo")),
		r.file(layout.EventLog("s1")),
		r.file(layout.SessionSpecFile("s2")),
		r.file(layout.SessionEnvFile("s1")),
	}
	kept := []string{
		r.file(layout.Checkout("other-def456", "toolkit") + "/README"),
		r.file(layout.SessionClaim("other-def456", "x")),
		r.file(layout.EventLog("s3")),
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, keep)
	if err := os.Symlink(outside, filepath.Join(r.root, layout.Checkout(testPD, "link"))); err != nil {
		t.Fatal(err)
	}
	r.leftoverUnit(layout.HostUnit("s1"))
	r.leftoverUnit(layout.HostUnit("s3"))

	spec := cleanupSpec(1, "s1", "s2")
	if _, err := r.api.StartJob(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st := r.waitJob(spec.ID)
	if st.ExitCode != 0 || st.Kind != flowdproto.JobProjectCleanup {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(spec.ID))
	}
	if lines := r.jobLog(spec.ID); lines[len(lines)-1] != "[flow] cleanup done" {
		t.Errorf("log %q", lines)
	}
	for _, p := range append(gone, filepath.Join(r.root, layout.ProjectWork(testPD)),
		filepath.Join(r.root, layout.SessionClaims(testPD)), filepath.Join(r.root, layout.SessionLogDir("s1"))) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	if st, _ := r.units.State(ctx, layout.HostUnit("s1")); st != flowdproto.UnitMissing {
		t.Errorf("the session's host unit runs: %s", st)
	}
	if st, _ := r.units.State(ctx, layout.HostUnit("s3")); st != flowdproto.UnitActive {
		t.Errorf("another session's host unit: %s", st)
	}

	// The same id again is reported, never run again; the next attempt runs and finds nothing left.
	if again, err := r.api.StartJob(ctx, spec); err != nil || !again.Done || again.Lines != st.Lines {
		t.Errorf("asked again: %+v, %v", again, err)
	}
	next := cleanupSpec(2, "s1", "s2")
	if _, err := r.api.StartJob(ctx, next); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(next.ID); st.ExitCode != 0 {
		t.Errorf("second run %+v, log %q", st, r.jobLog(next.ID))
	}
}

// A spec whose id, project dir or session ids flowd would never make is refused, nothing started.
func TestProjectCleanup_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	bad := []flowdproto.JobSpec{
		{ID: layout.CleanupJobID(testPD, 1), Kind: flowdproto.JobProjectCleanup, ProjectDir: "other-def456"},
		{ID: layout.CleanupJobID(testPD, 1), Kind: flowdproto.JobProjectCleanup},
		{ID: "cleanup-..-1", Kind: flowdproto.JobProjectCleanup, ProjectDir: ".."},
		{ID: "cleanup-a.b-1", Kind: flowdproto.JobProjectCleanup, ProjectDir: "a.b"},
		{ID: layout.CleanupJobID(testPD, 1), Kind: flowdproto.JobProjectCleanup, ProjectDir: testPD,
			SessionIDs: []string{"../etc"}},
		{ID: layout.CleanupJobID(testPD, 1), Kind: flowdproto.JobProjectCleanup, ProjectDir: testPD,
			SessionIDs: []string{""}},
		{ID: "setup-x", Kind: flowdproto.JobProjectCleanup, ProjectDir: testPD},
	}
	for _, spec := range bad {
		if _, err := r.api.StartJob(ctx, spec); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%+v: %v", spec, err)
		}
	}
	if slices.ContainsFunc(r.units.started, func(u string) bool { return strings.HasPrefix(u, "flow-job-") }) {
		t.Errorf("units started: %v", r.units.started)
	}
	// The runner checks on its own too: a unit is no proof its command line came from flowd.
	for _, args := range [][]string{
		{"--kind", "project_cleanup", "--id", "j", "--project-dir", "..", "--root", r.root, "--log", "l", "--result", "r"},
		{"--kind", "project_cleanup", "--id", "j", "--project-dir", testPD, "--sessions", "a,../b", "--root", r.root,
			"--log", "l", "--result", "r"},
		{"--kind", "project_cleanup", "--id", "j", "--project-dir", testPD, "--log", "l", "--result", "r"},
	} {
		if err := RunJob(ctx, args, slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("RunJob %q ran", args)
		}
	}
}

// testRecord is the removal the repository cleanup tests run (layout.CleanupRecord).
var testRecord = layout.CleanupRecord("removal-1")

func repoCleanupSpec(repo string, n int, sessions ...string) flowdproto.JobSpec {
	dir, _ := layout.RepoDir(repo)
	return flowdproto.JobSpec{ID: layout.RepoCleanupJobID(testPD, dir, testRecord, n), Kind: flowdproto.JobRepoCleanup,
		ProjectDir: testPD, Repo: repo, SessionIDs: sessions}
}

// A repository cleanup removes the one checkout and what the named archived session left, its worktree in another
// repository and its branch there included; the project's other checkout, a live session's worktree, claim and log,
// and another project stay. A later attempt finds the checkout gone and ends done as well.
func TestRepoCleanup_removesOnlyTheOneCheckout(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "live", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	at := func(rel string) string { return filepath.Join(r.root, rel) }
	gone := []string{
		at(layout.Checkout(testPD, "toolkit")),
		at(layout.Worktree(testPD, "demo", "toolkit")),
		at(layout.Worktree(testPD, "demo", "ship")),
		at(layout.SessionDir(testPD, "demo")),
		at(layout.SessionClaim(testPD, "demo")),
		at(layout.SessionLogDir("s1")),
	}
	kept := []string{
		at(layout.Checkout(testPD, "ship") + "/README"),
		at(layout.Worktree(testPD, "live", "ship") + "/README"),
		at(layout.SessionClaim(testPD, "live")),
		at(layout.EventLog("s2")),
		r.file(layout.Checkout("other-def456", "toolkit") + "/README"),
	}
	for _, p := range append(slices.Clone(gone), kept...) {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("before the cleanup: %v", err)
		}
	}

	spec := repoCleanupSpec("trick77/toolkit", 1, "s1")
	if _, err := r.api.StartJob(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st := r.waitJob(spec.ID)
	if st.ExitCode != 0 || st.Kind != flowdproto.JobRepoCleanup {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(spec.ID))
	}
	if lines := r.jobLog(spec.ID); lines[len(lines)-1] != "[flow] cleanup done" {
		t.Errorf("log %q", lines)
	}
	for _, p := range gone {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	if got := gitOut(t, at(layout.Checkout(testPD, "ship")), "branch", "--list", "flow/demo"); got != "" {
		t.Errorf("the archived session's branch in the other checkout stayed: %q", got)
	}
	if got := gitOut(t, at(layout.Checkout(testPD, "ship")), "branch", "--list", "flow/live"); got == "" {
		t.Error("the live session's branch went")
	}
	if st, _ := r.units.State(ctx, layout.HostUnit("s1")); st != flowdproto.UnitMissing {
		t.Errorf("the archived session's host unit: %s", st)
	}
	if st, _ := r.units.State(ctx, layout.HostUnit("s2")); st != flowdproto.UnitActive {
		t.Errorf("the live session's host unit: %s", st)
	}

	// The same id again is reported, never run again; the next attempt runs, finds no checkout, and is done.
	if again, err := r.api.StartJob(ctx, spec); err != nil || !again.Done || again.Lines != st.Lines {
		t.Errorf("asked again: %+v, %v", again, err)
	}
	next := repoCleanupSpec("trick77/toolkit", 2, "s1")
	if _, err := r.api.StartJob(ctx, next); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(next.ID); st.ExitCode != 0 {
		t.Errorf("second run %+v, log %q", st, r.jobLog(next.ID))
	}

	// The repository added again and removed again: another removal's job (its own record, attempt 1 once more) runs
	// and removes the new checkout, never answered with the first removal's result.
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit"}); err != nil {
		t.Fatal(err)
	}
	again := spec
	again.SessionIDs = nil
	again.ID = layout.RepoCleanupJobID(testPD, "toolkit", layout.CleanupRecord("removal-2"), 1)
	if _, err := r.api.StartJob(ctx, again); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(again.ID); st.ExitCode != 0 {
		t.Errorf("a later removal %+v, log %q", st, r.jobLog(again.ID))
	}
	if _, err := os.Lstat(at(layout.Checkout(testPD, "toolkit"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the checkout added again stayed: %v", err)
	}
}

// A checkout a live session still has a worktree of is kept, the job failed with a line that says why; once that
// session is archived, the next attempt removes it.
func TestRepoCleanup_refusedWhileAWorktreeIsRegistered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "live", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	spec := repoCleanupSpec("trick77/toolkit", 1)
	if _, err := r.api.StartJob(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st := r.waitJob(spec.ID)
	lines := r.jobLog(spec.ID)
	if st.ExitCode == 0 || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "kept: worktrees of it are still in use") &&
			strings.Contains(l, layout.Worktree(testPD, "live", "toolkit"))
	}) {
		t.Errorf("cleanup %+v, log %q", st, lines)
	}
	for _, p := range []string{checkout + "/README", filepath.Join(r.root, layout.Worktree(testPD, "live", "toolkit"), "README")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}

	if err := r.api.StopSession(ctx, "s2", true); err != nil {
		t.Fatal(err)
	}
	next := repoCleanupSpec("trick77/toolkit", 2)
	if _, err := r.api.StartJob(ctx, next); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(next.ID); st.ExitCode != 0 {
		t.Errorf("after the archive %+v, log %q", st, r.jobLog(next.ID))
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("checkout stayed: %v", err)
	}
}

// A spec whose id, repository, project dir, limits or session ids flowd would never make is refused, nothing started;
// the runner refuses such arguments on its own too.
func TestRepoCleanup_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ok := repoCleanupSpec("trick77/toolkit", 1)
	with := func(f func(*flowdproto.JobSpec)) flowdproto.JobSpec {
		s := ok
		f(&s)
		return s
	}
	bad := []flowdproto.JobSpec{
		with(func(s *flowdproto.JobSpec) { s.Repo = "trick77/ship" }),
		with(func(s *flowdproto.JobSpec) { s.Repo = "toolkit" }),
		with(func(s *flowdproto.JobSpec) { s.Repo = "" }),
		with(func(s *flowdproto.JobSpec) { s.Repo = "a.b/toolkit" }),
		with(func(s *flowdproto.JobSpec) { s.ProjectDir = "other-def456" }),
		with(func(s *flowdproto.JobSpec) {
			s.ProjectDir, s.ID = "..", layout.RepoCleanupJobID("..", "toolkit", testRecord, 1)
		}),
		with(func(s *flowdproto.JobSpec) {
			s.ProjectDir, s.ID = "a.b", layout.RepoCleanupJobID("a.b", "toolkit", testRecord, 1)
		}),
		with(func(s *flowdproto.JobSpec) { s.ID = layout.RepoCleanupJobID(testPD, "toolkit", "0123456789AB", 1) }),
		with(func(s *flowdproto.JobSpec) { s.ID = layout.CleanupJobID(testPD, 1) }),
		with(func(s *flowdproto.JobSpec) { s.ID = layout.SetupJobID(testPD, "toolkit", "0123456789ab", 1) }),
		with(func(s *flowdproto.JobSpec) { s.SessionIDs = []string{"../etc"} }),
		with(func(s *flowdproto.JobSpec) { s.SessionIDs = []string{""} }),
		with(func(s *flowdproto.JobSpec) { s.TimeoutSeconds = -1 }),
		with(func(s *flowdproto.JobSpec) { s.Limits.TasksMax = -1 }),
	}
	for _, spec := range bad {
		if _, err := r.api.StartJob(ctx, spec); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%+v: %v", spec, err)
		}
	}
	if slices.ContainsFunc(r.units.started, func(u string) bool { return strings.HasPrefix(u, "flow-job-") }) {
		t.Errorf("units started: %v", r.units.started)
	}
	for _, args := range [][]string{
		{"--kind", "repo_cleanup", "--id", "j", "--project-dir", "..", "--repo", "trick77/toolkit", "--root", r.root,
			"--log", "l", "--result", "r"},
		{"--kind", "repo_cleanup", "--id", "j", "--project-dir", testPD, "--repo", "trick77/..", "--root", r.root,
			"--log", "l", "--result", "r"},
		{"--kind", "repo_cleanup", "--id", "j", "--project-dir", testPD, "--repo", "trick77/toolkit", "--sessions",
			"a,../b", "--root", r.root, "--log", "l", "--result", "r"},
		{"--kind", "repo_cleanup", "--id", "j", "--project-dir", testPD, "--root", r.root, "--log", "l", "--result", "r"},
		{"--kind", "repo_cleanup", "--id", "j", "--project-dir", testPD, "--repo", "trick77/toolkit", "--log", "l",
			"--result", "r"},
	} {
		if err := RunJob(ctx, args, slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("RunJob %q ran", args)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))); err == nil {
		t.Error("a refused cleanup touched the work volume")
	}
}

// runRepoCleanup starts spec and waits for its end.
func (r *rig) runRepoCleanup(spec flowdproto.JobSpec) flowdproto.JobState {
	r.t.Helper()
	if _, err := r.api.StartJob(context.Background(), spec); err != nil {
		r.t.Fatal(err)
	}
	return r.waitJob(spec.ID)
}

// A named archived session whose name a live session took since (its directory claimed by that session, or with no
// claim its host working there) loses only what its id names: the live session's worktree, branch, claim, containers
// and host stay, the archived one's log goes.
func TestRepoCleanup_nameTakenByALiveSession(t *testing.T) {
	t.Parallel()
	for _, claimed := range []bool{true, false} {
		t.Run(map[bool]string{true: "claimed", false: "unclaimed"}[claimed], func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := context.Background()
			if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
				t.Fatal(err)
			}
			if err := r.api.StopSession(ctx, "s1", true); err != nil {
				t.Fatal(err)
			}
			if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "demo", "trick77/ship")); err != nil {
				t.Fatal(err)
			}
			claim := filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))
			if !claimed {
				if err := os.Remove(claim); err != nil {
					t.Fatal(err)
				}
			}
			live := layout.Worktree(testPD, "demo", "ship")
			d := newFakeDocker(t, composeContainer("compose", live), mountContainer("bind", "bind", live))
			r.flowdWith(ExecRunner{}, d.sock)
			if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
				t.Fatal(err)
			}

			st := r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 1, "s1"))
			if st.ExitCode != 0 {
				t.Fatalf("cleanup %+v, log %q", st, r.jobLog(st.ID))
			}
			if got := d.removed(); len(got) != 0 {
				t.Errorf("the live session's containers removed: %v", got)
			}
			if _, err := os.Stat(filepath.Join(r.root, live, "README")); err != nil {
				t.Errorf("the live session's worktree went: %v", err)
			}
			if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "ship")), "branch", "--list",
				"flow/demo"); got == "" {
				t.Error("the live session's branch went")
			}
			if b, err := os.ReadFile(claim); claimed && (err != nil || strings.TrimSpace(string(b)) != "s2") {
				t.Errorf("the live session's claim: %q, %v", b, err)
			}
			if st, _ := r.units.State(ctx, layout.HostUnit("s2")); st != flowdproto.UnitActive {
				t.Errorf("the live session's host unit: %s", st)
			}
			for _, p := range []string{layout.SessionLogDir("s1"), layout.Checkout(testPD, "toolkit")} {
				if _, err := os.Lstat(filepath.Join(r.root, p)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s stayed: %v", p, err)
				}
			}
		})
	}
}

// A setup worktree a setup job left, and a locked worktree whose directory is gone, keep nothing: the job removes the
// one, unlocks the other for the prune, and removes the checkout.
func TestRepoCleanup_dropsLeftoverWorktrees(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit"}); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	setup := filepath.Join(r.root, layout.SetupWorktree(testPD, "toolkit"))
	gitRun(t, checkout, "worktree", "add", "--quiet", "--detach", setup)
	locked := filepath.Join(t.TempDir(), "locked")
	gitRun(t, checkout, "worktree", "add", "--quiet", "--lock", "--detach", locked)
	if err := os.RemoveAll(locked); err != nil {
		t.Fatal(err)
	}
	st := r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 1))
	if st.ExitCode != 0 {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(st.ID))
	}
	for _, p := range []string{checkout, setup} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
}

// A checkout git cannot read is judged by the session directories: kept (exit 1) while one holds a worktree of the
// repository, removed once none does.
func TestRepoCleanup_brokenCheckout(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit"}); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	if err := os.Remove(filepath.Join(checkout, ".git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "other", "toolkit"))
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	st := r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 1))
	lines := r.jobLog(st.ID)
	if st.ExitCode != 1 || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "judged by the session directories")
	}) || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "still in use: "+layout.Worktree(testPD, "other", "toolkit"))
	}) {
		t.Errorf("with a session worktree: %+v, log %q", st, lines)
	}
	if _, err := os.Stat(filepath.Join(checkout, "README")); err != nil {
		t.Errorf("checkout went: %v", err)
	}

	if err := os.RemoveAll(filepath.Dir(wt)); err != nil {
		t.Fatal(err)
	}
	if st := r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 2)); st.ExitCode != 0 {
		t.Errorf("without a session worktree: %+v, log %q", st, r.jobLog(st.ID))
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("checkout stayed: %v", err)
	}
}

// The repository's kept setup results go with it: added again, the same setup job id runs the script on the new
// checkout instead of reporting the old result.
func TestRepoCleanup_setupRunsAgainAfterTheRepositoryIsAddedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	counter := filepath.Join(t.TempDir(), "count")
	setup := specOf(r.setupRepo("echo ran >> " + counter + "\n"))
	if _, err := r.api.StartJob(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(setup.ID); st.ExitCode != 0 || runs(t, counter) != 1 {
		t.Fatalf("setup %+v, runs %d", st, runs(t, counter))
	}
	if st := r.runRepoCleanup(repoCleanupSpec("trick77/setup", 1)); st.ExitCode != 0 {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(st.ID))
	}
	for _, p := range []string{layout.JobResult(setup.ID), layout.JobLog(setup.ID)} {
		if _, err := os.Lstat(filepath.Join(r.root, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/setup",
		DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.StartJob(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(setup.ID); st.ExitCode != 0 || runs(t, counter) != 2 {
		t.Errorf("setup after the repository came back %+v, runs %d", st, runs(t, counter))
	}
}

// stuckSetupUnits never stops a setup job's unit: its stop succeeds and the unit runs on.
type stuckSetupUnits struct{ *procUnits }

func (u stuckSetupUnits) Stop(ctx context.Context, unit string) error {
	if strings.HasPrefix(unit, "flow-job-"+layout.SetupJobPrefix) {
		return nil
	}
	return u.procUnits.Stop(ctx, unit)
}

// A setup job of the repository that still runs is stopped before anything goes; one that will not stop fails the
// cleanup's start with nothing removed.
func TestRepoCleanup_stopsARunningSetupJob(t *testing.T) {
	t.Parallel()
	for _, stuck := range []bool{false, true} {
		t.Run(map[bool]string{false: "stops", true: "stuck"}[stuck], func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := context.Background()
			if stuck {
				r.over = stuckSetupUnits{r.units}
				r.flowd()
				if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
					t.Fatal(err)
				}
			}
			setup := specOf(r.setupRepo("sleep 60\n"))
			if st, err := r.api.StartJob(ctx, setup); err != nil || !st.Running() {
				t.Fatalf("setup %+v, %v", st, err)
			}
			unit := layout.JobUnit(setup.ID)
			checkout := filepath.Join(r.root, layout.Checkout(testPD, "setup"))
			spec := repoCleanupSpec("trick77/setup", 1)
			_, err := r.api.StartJob(ctx, spec)
			st, _ := r.units.State(ctx, unit)
			if stuck {
				if err == nil || st != flowdproto.UnitActive {
					t.Errorf("start with a setup job that runs on: %v, setup unit %s", err, st)
				}
				if _, err := os.Stat(filepath.Join(checkout, layout.SetupScript)); err != nil {
					t.Errorf("checkout touched: %v", err)
				}
				if slices.Contains(r.units.started, layout.JobUnit(spec.ID)) {
					t.Error("the cleanup's unit started")
				}
				return
			}
			if err != nil || st != flowdproto.UnitMissing {
				t.Fatalf("start: %v, setup unit %s", err, st)
			}
			if done := r.waitJob(spec.ID); done.ExitCode != 0 {
				t.Errorf("cleanup %+v, log %q", done, r.jobLog(spec.ID))
			}
			if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("checkout stayed: %v", err)
			}
		})
	}
}

// A worktree no session owns keeps nothing: one the agent made in the project's work directory goes with the
// checkout, one outside it only loses its registration.
func TestRepoCleanup_foreignWorktrees(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit"}); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	scratch := filepath.Join(r.root, layout.ProjectWork(testPD), "scratch")
	outside := filepath.Join(t.TempDir(), "outside")
	gitRun(t, checkout, "worktree", "add", "--quiet", "--detach", scratch)
	gitRun(t, checkout, "worktree", "add", "--quiet", "--detach", outside)
	if st := r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 1)); st.ExitCode != 0 {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(st.ID))
	}
	for _, p := range []string{checkout, scratch} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "README")); err != nil {
		t.Errorf("a directory outside the project went: %v", err)
	}
}
