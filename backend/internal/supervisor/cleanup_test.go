package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"maps"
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
// keep theirs.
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
	if again, err := r.api.StartJob(ctx, spec); err != nil || !again.Done || again.Lines != st.Lines {
		t.Errorf("asked again: %+v, %v", again, err)
	}
}

// A read between a session's drop and the job that removes its log caches the reader once more: the janitor drops
// it, and keeps a session's whose log is there.
func TestJanitor_forgetsSessionsWhoseLogIsGone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Units: newUnits(), Run: &fakeRun{}, Log: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	for _, id := range []string{"s1", "s2"} {
		writeSpecFile(t, root, id)
		if err := s.dropSession(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Session(ctx, id); err != nil {
			t.Fatal(err)
		}
		s.warnRefusedLog(id, errEventLog)
	}
	if err := removeTreeNoFollow(root, layout.SessionLogDir("s1")); err != nil { // the job's part (runCleanup)
		t.Fatal(err)
	}
	if _, err := s.Janitor(ctx, flowdproto.JanitorOptions{SkipReleases: true, SkipDocker: true, SkipDisk: true}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.logs["s2"]; len(s.logs) != 1 || !ok {
		t.Errorf("cached readers %v, want s2's alone", slices.Collect(maps.Keys(s.logs)))
	}
	if _, ok := s.notices[noticeKey("s2", refusedLogKey)]; len(s.notices) != 1 || !ok {
		t.Errorf("notice times %v, want s2's alone", slices.Collect(maps.Keys(s.notices)))
	}
}

// A spec flowd would never make is refused, nothing started; the runner checks on its own too.
func TestProjectCleanup_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	spec := flowdproto.JobSpec{ID: layout.CleanupJobID(testPD, 1), Kind: flowdproto.JobProjectCleanup, ProjectDir: testPD,
		SessionIDs: []string{"../etc"}}
	if _, err := r.api.StartJob(ctx, spec); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("%+v: %v", spec, err)
	}
	if slices.ContainsFunc(r.units.started, func(u string) bool { return strings.HasPrefix(u, "flow-job-") }) {
		t.Errorf("units started: %v", r.units.started)
	}
	args := []string{"--kind", "project_cleanup", "--id", "j", "--project-dir", "..", "--root", r.root, "--log", "l",
		"--result", "r"}
	if err := RunJob(ctx, args, slog.New(slog.DiscardHandler)); err == nil {
		t.Errorf("RunJob %q ran", args)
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
// and another project stay.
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
	spec := repoCleanupSpec("trick77/toolkit", 1, "s1")
	if _, err := r.api.StartJob(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st := r.waitJob(spec.ID)
	if st.ExitCode != 0 || st.Kind != flowdproto.JobRepoCleanup {
		t.Fatalf("cleanup %+v, log %q", st, r.jobLog(spec.ID))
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
	if st, _ := r.units.State(ctx, layout.HostUnit("s2")); st != flowdproto.UnitActive {
		t.Errorf("the live session's host unit: %s", st)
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
		return strings.Contains(l, "kept: worktrees of it are still in use")
	}) {
		t.Errorf("cleanup %+v, log %q", st, lines)
	}
	if _, err := os.Stat(checkout + "/README"); err != nil {
		t.Errorf("checkout went: %v", err)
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

// stuckSetupUnits never stops a setup job's unit: its stop succeeds and the unit runs on.
type stuckSetupUnits struct{ *procUnits }

func (u stuckSetupUnits) Stop(ctx context.Context, unit string) error {
	if strings.HasPrefix(unit, "flow-job-"+layout.SetupJobPrefix) {
		return nil
	}
	return u.procUnits.Stop(ctx, unit)
}

// A project cleanup stops the setup jobs of its repositories before anything goes and drops what they kept; another
// project's stays. One that will not stop fails the start with nothing removed.
func TestProjectCleanup_setupJobs(t *testing.T) {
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
			setup := specOf(r.setupRepo("sleep 600\n"))
			if st, err := r.api.StartJob(ctx, setup); err != nil || !st.Running() {
				t.Fatalf("setup %+v, %v", st, err)
			}
			checkout := filepath.Join(r.root, layout.Checkout(testPD, "setup"))
			spec := cleanupSpec(1)
			_, err := r.api.StartJob(ctx, spec)
			st, _ := r.units.State(ctx, layout.JobUnit(setup.ID))
			if stuck {
				if err == nil || st != flowdproto.UnitActive {
					t.Errorf("start with a setup job that runs on: %v, setup unit %s", err, st)
				}
				if _, err := os.Stat(filepath.Join(checkout, layout.SetupScript)); err != nil {
					t.Errorf("checkout touched: %v", err)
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

	root := t.TempDir()
	own := layout.SetupJobID(testPD, "toolkit", "0123456789ab", 0)
	other := layout.SetupJobID("other-def456", "toolkit", "0123456789ab", 0)
	for _, p := range []string{layout.Checkout(testPD, "toolkit") + "/README", layout.JobLog(own), layout.JobResult(own),
		layout.JobLog(other), layout.JobResult(other)} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, full, "x")
	}
	id := layout.CleanupJobID(testPD, 1)
	if err := RunJob(t.Context(), []string{"--kind", "project_cleanup", "--id", id, "--project-dir", testPD, "--root", root,
		"--log", filepath.Join(root, layout.JobLog(id)), "--result", filepath.Join(root, layout.JobResult(id)),
		"--env-file", filepath.Join(root, "no-env"), "--timeout", "1m"}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{layout.JobLog(own): false, layout.JobResult(own): false,
		layout.JobLog(other): true, layout.JobResult(other): true} {
		if _, err := os.Lstat(filepath.Join(root, p)); (err == nil) != want {
			t.Errorf("%s there: %v, want %v", p, err == nil, want)
		}
	}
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
			setup := specOf(r.setupRepo("sleep 600\n"))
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
