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
