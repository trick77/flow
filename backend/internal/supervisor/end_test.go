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
