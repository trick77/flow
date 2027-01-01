package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func logOf(t *testing.T, r *rig, id string) []event.Event {
	t.Helper()
	evs, err := eventlog.NewReader(filepath.Join(r.root, layout.EventLog(id))).Read(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// Stopping a session mid-turn sends the host its shutdown first: the log closes the open request and the turn as
// interrupted, instead of ending in an open turn that the next start would call lost.
func TestStopSession_midTurnClosesTheTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.Command(ctx, command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "go", Origin: event.MessageOriginUser})); err != nil {
		t.Fatal(err)
	}
	collect(t, r.api, 0, kindIs(event.KindPermissionRequested))
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	var resolved, ended bool
	for _, e := range logOf(t, r, "s1") {
		switch e.Kind {
		case event.KindPermissionResolved:
			resolved = strings.Contains(string(e.Data), `"expired"`)
		case event.KindTurnEnded:
			ended = strings.Contains(string(e.Data), `"interrupted"`)
		}
	}
	if !resolved || !ended {
		t.Errorf("log after a stop mid-turn: request expired %v, turn interrupted %v", resolved, ended)
	}
}

// killedAdd runs `git worktree add` and then fails, as a git killed midway leaves its directory behind.
type killedAdd struct{ on bool }

func (k *killedAdd) Run(ctx context.Context, c Cmd) ([]byte, error) {
	out, err := ExecRunner{}.Run(ctx, c)
	if k.on && len(c.Args) > 1 && c.Args[0] == "worktree" && c.Args[1] == "add" {
		return out, errors.New("signal: killed")
	}
	return out, err
}

// A worktree add that fails midway leaves no directory a later call would adopt as a finished worktree.
func TestAddWorktree_failedAddLeavesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	run := &killedAdd{on: true}
	s := New(Options{Root: r.root, Run: run, Units: r.units, CloneBase: "file://" + r.base,
		Log: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	w := flowdproto.WorktreeSpec{Repo: "trick77/toolkit", Branch: "flow/demo", BaseRef: "origin/master"}
	if _, err := s.addWorktree(ctx, testPD, "demo", w); err == nil {
		t.Fatal("the killed add succeeded")
	}
	dir := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("half-made worktree left: %v", err)
	}
	if list := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "worktree", "list"); strings.Contains(list, "demo") {
		t.Errorf("git still lists it: %s", list)
	}
	run.on = false
	if _, err := s.addWorktree(ctx, testPD, "demo", w); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

// A worktree add the sandbox's hard stop cut off is made again by the next start, never adopted half made and never
// in the way; a finished one is adopted with what it holds. The cut is made from git's own worktree.
func TestEnsureSession_remakesACutOffWorktree(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cut  func(t *testing.T, gitDir, wt string)
		want string // git status of the worktree after the start
	}{
		"while checking out": {cut: func(t *testing.T, gitDir, wt string) {
			remove(t, filepath.Join(gitDir, "index"), filepath.Join(wt, "README"))
			initializing(t, gitDir)
		}},
		"before HEAD": {cut: func(t *testing.T, gitDir, wt string) {
			remove(t, filepath.Join(gitDir, "index"), filepath.Join(wt, "README"), filepath.Join(gitDir, "HEAD"))
			initializing(t, gitDir)
		}},
		"before its directory": {cut: func(t *testing.T, gitDir, wt string) {
			remove(t, filepath.Join(gitDir, "index"), filepath.Join(gitDir, "HEAD"), wt)
			initializing(t, gitDir)
		}},
		"finished": {cut: func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, "new"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: "?? new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
			if err := os.MkdirAll(filepath.Dir(checkout), 0o755); err != nil {
				t.Fatal(err)
			}
			gitRun(t, "", "clone", "--quiet", "file://"+r.base+"trick77/toolkit.git", checkout)
			wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
			gitRun(t, checkout, "worktree", "add", "--quiet", "--no-track", "-b", "flow/demo", wt, "origin/master")
			tc.cut(t, gitOut(t, wt, "rev-parse", "--absolute-git-dir"), wt)
			if _, err := r.api.EnsureSession(context.Background(), sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
				t.Fatal(err)
			}
			if got := gitOut(t, wt, "status", "--porcelain"); got != tc.want {
				t.Errorf("status %q, want %q", got, tc.want)
			}
			if got := gitOut(t, wt, "branch", "--show-current"); got != "flow/demo" {
				t.Errorf("on branch %q", got)
			}
		})
	}
}

func remove(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
}

// initializing locks a worktree's registration as git worktree add does until it is done.
func initializing(t *testing.T, gitDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(gitDir, "locked"), []byte("initializing"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// movingBase moves the base ref to a new commit right after `git worktree add`, as another session's fetch does once
// the checkout's lock is free.
type movingBase struct {
	t        *testing.T
	checkout string
}

func (m *movingBase) Run(ctx context.Context, c Cmd) ([]byte, error) {
	out, err := ExecRunner{}.Run(ctx, c)
	if err == nil && len(c.Args) > 1 && c.Args[0] == "worktree" && c.Args[1] == "add" {
		next := gitOut(m.t, m.checkout, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", "origin/master^{tree}", "-p", "origin/master", "-m", "upstream")
		gitRun(m.t, m.checkout, "update-ref", "refs/remotes/origin/master", next)
	}
	return out, err
}

// The recorded base is the commit the branch was cut from, also when the ref moves right after the add and when an
// existing worktree is adopted later.
func TestAddWorktree_baseIsTheCutCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	s := New(Options{Root: r.root, Run: &movingBase{t: t, checkout: checkout}, Units: r.units,
		CloneBase: "file://" + r.base, Log: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	w := flowdproto.WorktreeSpec{Repo: "trick77/toolkit", Branch: "flow/demo", BaseRef: "origin/master"}
	st, err := s.addWorktree(ctx, testPD, "demo", w)
	if err != nil {
		t.Fatal(err)
	}
	cut := gitOut(t, filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit")), "rev-parse", "HEAD")
	if st.BaseSHA != cut {
		t.Errorf("base %s, the branch was cut from %s", st.BaseSHA, cut)
	}
	if st, err = s.addWorktree(ctx, testPD, "demo", w); err != nil || st.BaseSHA != cut {
		t.Errorf("adopted: base %s (%v), the branch was cut from %s", st.BaseSHA, err, cut)
	}
}

// A worktree the spec recorded while the host was down (a start that failed afterwards) is announced by the next
// start, not only by the call that made it.
func TestEnsureSession_announcesWorktreesTheLogLacks(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	// A start that made ship's worktree and wrote the spec, then failed before its host answered.
	s := New(Options{Root: r.root, Run: ExecRunner{}, CloneBase: "file://" + r.base, Log: slog.New(slog.DiscardHandler)})
	sp, err := s.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.addWorktree(ctx, testPD, "demo", flowdproto.WorktreeSpec{Repo: "trick77/ship", Branch: "flow/demo",
		BaseRef: "origin/master"})
	if err != nil {
		t.Fatal(err)
	}
	sp.Worktrees = append(sp.Worktrees, st)
	if err := s.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range logOf(t, r, "s1") {
		var w event.WorktreeAdded
		if e.Kind == event.KindWorktreeAdded && json.Unmarshal(e.Data, &w) == nil && w.Repo == "trick77/ship" {
			found = true
		}
	}
	if !found {
		t.Error("ship's worktree never reached the log")
	}
}
