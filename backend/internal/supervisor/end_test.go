package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Ending a session ends what runs in its directory and keeps its files; the archive then removes them.
func TestEndSession_keepsTheFiles(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := layout.Worktree(testPD, "demo", "toolkit")
	if err := os.WriteFile(filepath.Join(r.root, wt, "notes.txt"), []byte("unsaved"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := newFakeDocker(t, composeContainer("own", wt), composeContainer("other", layout.SessionDir(testPD, "demox")))
	r.flowdWith(ExecRunner{}, d.sock)
	if err := r.api.EndSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if st, err := r.api.Session(ctx, "s1"); err != nil || st.Unit == flowdproto.UnitActive {
		t.Errorf("state %+v, %v", st, err)
	}
	if got := d.removed(); !slices.Equal(got, []string{"own"}) {
		t.Errorf("containers removed %v, want [own]", got)
	}
	for _, p := range []string{filepath.Join(wt, "notes.txt"), layout.SessionClaim(testPD, "demo"),
		layout.SessionSpecFile("s1")} {
		if _, err := os.Stat(filepath.Join(r.root, p)); err != nil {
			t.Errorf("gone at the end: %v", err)
		}
	}
	if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "--list", "flow/demo"); got == "" {
		t.Error("the branch is gone")
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive after the end: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, wt)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree after the archive: %v", err)
	}
	if err := r.api.EndSession(ctx, "nope"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("end of an unknown session: %v", err)
	}
}

// A spec the agent overwrote keeps no session from being ended, checked, archived and its log dropped: each treats it
// as no spec, and Flow gets not_found, never the spec's own error.
func TestArchive_corruptSpec(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(r.root, layout.SessionSpecFile("s1"))
	if err := os.Remove(spec); err != nil {
		t.Fatal(err)
	}
	writeFile(t, spec, "{")
	if err := r.api.EndSession(ctx, "s1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("end = %v, want ErrNotFound", err)
	}
	if st, _ := r.units.State(ctx, layout.HostUnit("s1")); st != flowdproto.UnitMissing {
		t.Errorf("host unit after the end: %s", st)
	}
	if l := archiveCheck(t, r, "s1"); !l.Empty() {
		t.Errorf("archive check: %+v, want nothing the archive would drop", l)
	}
	if err := r.api.StopSession(ctx, "s1", true); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("archive = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"), "README")); err != nil {
		t.Errorf("worktree no spec names: %v", err)
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Errorf("log drop: %v", err)
	}
}

// An empty claim, as a crash can leave one, names nobody: its session starts and takes it, and one left empty keeps
// nothing from the archive.
func TestClaim_emptyIsUnowned(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	claim := filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))
	if err := os.MkdirAll(filepath.Dir(claim), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, claim, "")
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(claim); err != nil || string(b) != "s1\n" {
		t.Errorf("claim %q, %v", b, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(claim)); err != nil || len(entries) != 1 {
		t.Errorf("beside the claim: %v, %v", entries, err)
	}
	writeFile(t, claim, "")
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	writeFile(t, filepath.Join(wt, "notes.txt"), "unsaved")
	if l := archiveCheck(t, r, "s1"); l.Empty() {
		t.Error("the archive check lost the worktree's changes to an empty claim")
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{wt, claim} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed after the archive: %v", p, err)
		}
	}
}

// What runs in a directory that is not the ended session's stays: the one it worked in (WorkIn), and its own name's
// directory once another session claims it.
func TestEndSession_leavesOthersAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	worker := sessionSpec("w1", "work")
	worker.Worktrees, worker.WorkIn, worker.ParentID = nil, "s1", "s1"
	if _, err := r.api.EnsureSession(ctx, worker); err != nil {
		t.Fatal(err)
	}
	d := newFakeDocker(t, composeContainer("lead", layout.Worktree(testPD, "demo", "toolkit")))
	r.flowdWith(ExecRunner{}, d.sock)
	if err := r.api.EndSession(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, layout.SessionClaim(testPD, "demo")), []byte("s2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.api.EndSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got := d.removed(); len(got) != 0 {
		t.Errorf("containers removed %v", got)
	}
}

// The processes looked for are those of the session's own directory; one that does not end is ErrCleanupIncomplete.
func TestEndSession_processes(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	writeDemoSpec(t, r.sv)
	startTerminals(t, r, map[string]string{"s-s1-1": "s1", "s-s2-1": "s2"})
	killErr := errors.New("kill failed")
	var looked []string
	r.sv.killProcs = func(_ context.Context, dirs []string) error {
		looked = append(looked, dirs[0])
		return killErr
	}
	if err := r.sv.EndSession(ctx, "s1"); !errors.Is(err, flowdproto.ErrCleanupIncomplete) || !errors.Is(err, killErr) {
		t.Errorf("end with a failing kill: %v", err)
	}
	if !slices.Equal(looked, []string{layout.SessionDir(testPD, "demo")}) {
		t.Errorf("looked below %v", looked)
	}
	for id, want := range map[string]bool{"s-s1-1": false, "s-s2-1": true} {
		if st, _ := r.units.State(ctx, layout.TerminalUnit(id)); (st == flowdproto.UnitActive) != want {
			t.Errorf("terminal %s: %s", id, st)
		}
	}
}

// A terminal that does not close fails the end, but every later step runs all the same: the host stops and the
// directory's processes are looked for. The answer is a plain error, never ErrCleanupIncomplete (Flow takes that as
// ended).
func TestEndSession_terminalFailsStepsRun(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	writeDemoSpec(t, r.sv)
	startTerminals(t, r, map[string]string{"s-s1-1": "s1"})
	// The exit status cannot be removed: CloseTerminal fails after the unit stopped.
	exit := filepath.Join(r.root, layout.TerminalExitFile("s-s1-1"))
	if err := os.MkdirAll(exit, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(exit, "x"), "")
	looked := 0
	r.sv.killProcs = func(context.Context, []string) error { looked++; return nil }
	err := r.sv.EndSession(ctx, "s1")
	if err == nil || errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Errorf("end with a terminal left: %v, want a plain error", err)
	}
	if looked != 1 {
		t.Errorf("processes looked for %d times, want 1", looked)
	}
}
