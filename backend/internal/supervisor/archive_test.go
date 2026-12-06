package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// Stop-with-remove (archive) is the owner's drop: a worktree with untracked work and a branch with a commit of its own
// go, with the session directory and its claim.
func TestStopWithRemove_dropsADirtyWorktree(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	dirty := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	if err := os.WriteFile(filepath.Join(dirty, "committed.txt"), []byte("own commit"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dirty, "add", "committed.txt")
	gitRun(t, dirty, "commit", "-m", "own work")
	if err := os.WriteFile(filepath.Join(dirty, "notes.txt"), []byte("unsaved work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive with a dirty worktree: %v", err)
	}
	for _, repo := range []string{"toolkit", "ship"} {
		if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", repo))); err == nil {
			t.Errorf("worktree %s kept", repo)
		}
		if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, repo)), "branch", "--list", "flow/demo"); got != "" {
			t.Errorf("branch of %s kept: %q", repo, got)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionDir(testPD, "demo"))); err == nil {
		t.Error("the session directory was kept")
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))); err == nil {
		t.Error("the claim was kept")
	}
	// A second stop-with-remove finds nothing left and succeeds.
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("second archive: %v", err)
	}
}

// A session directory another session claims is never touched by an archive: not its worktree, branch or directory.
func TestStopWithRemove_claimOfAnotherSession(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, layout.SessionClaim(testPD, "demo")), []byte("s2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive of a directory another session claims: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err != nil {
		t.Errorf("the other session's worktree is gone: %v", err)
	}
	if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "--list", "flow/demo"); got == "" {
		t.Error("the other session's branch is gone")
	}
	if b, err := os.ReadFile(filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))); err != nil || string(b) != "s2\n" {
		t.Errorf("the other session's claim changed: %q %v", b, err)
	}
}

// A spec.json the agent edited to name another directory never aims stop-with-remove at it: that directory's files
// stay.
func TestStopWithRemove_specDirOutsideSessions(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(r.root, layout.Work, "victim", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(r.root, layout.SessionSpecFile("s1"))
	b, err := os.ReadFile(specPath) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	var sp host.Spec
	if err := json.Unmarshal(b, &sp); err != nil {
		t.Fatal(err)
	}
	sp.Dir = layout.Work + "/victim"
	if b, err = json.Marshal(sp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = r.api.StopSession(ctx, "s1", true) // refused or a no-op: either way nothing outside the session goes
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a file in the directory the spec names is gone: %v", err)
	}
}

// A spec.json the agent edited to name another session's branch never has archive delete it: the worktree goes, the
// foreign branch stays.
func TestStopWithRemove_foreignBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	gitRun(t, checkout, "branch", "flow/other", "origin/master")
	specPath := filepath.Join(r.root, layout.SessionSpecFile("s1"))
	b, err := os.ReadFile(specPath) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	var sp host.Spec
	if err := json.Unmarshal(b, &sp); err != nil {
		t.Fatal(err)
	}
	sp.Worktrees[0].Branch = "flow/other"
	if b, err = json.Marshal(sp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, checkout, "branch", "--list", "flow/other"); got == "" {
		t.Error("another session's branch was deleted")
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err == nil {
		t.Error("the worktree was kept")
	}
}

// Archive drops the session's Claude state (transcript, its directory, session-env) and the SDK recording; a
// projects directory left empty goes too. The log, the spec and another session's transcript stay.
func TestStopWithRemove_dropsClaudeState(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	const id, other = "3f2a6c1e", "9d1e4b7a" // short: the host socket's path under a temporary root has a length limit
	if _, err := r.api.EnsureSession(ctx, sessionSpec(id, "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	claude := filepath.Join(r.root, layout.ClaudeConfig)
	events := filepath.Join(r.root, layout.EventLog(id))
	transcript := filepath.Join(claude, "projects", "-cwd", id+".jsonl")
	sub := filepath.Join(claude, "projects", "-cwd", id, "a")
	env := filepath.Join(claude, "session-env", id)
	sdk := filepath.Join(filepath.Dir(events), layout.SDKRecording)
	alone := filepath.Join(claude, "projects", "-alone", id+".jsonl")
	otherTranscript := filepath.Join(claude, "projects", "-cwd", other+".jsonl")
	for _, p := range []string{transcript, sub, env, sdk, alone, otherTranscript} {
		write(p)
	}
	if _, err := os.Stat(events); err != nil {
		write(events)
	}
	if err := r.api.StopSession(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{transcript, filepath.Dir(sub), env, sdk, filepath.Dir(alone)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s kept", p)
		}
	}
	for _, p := range []string{events, filepath.Join(r.root, layout.SessionSpecFile(id)), otherTranscript} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s gone: %v", p, err)
		}
	}
}

// Archiving works after the base ref is gone (fetch --prune after an upstream rename): the branch is deleted all the
// same.
func TestStopWithRemove_baseRefGone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	gitRun(t, checkout, "update-ref", "-d", "refs/remotes/origin/master")
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive without the base ref: %v", err)
	}
	if got := gitOut(t, checkout, "branch", "--list", "flow/demo"); got != "" {
		t.Errorf("branch without commits of its own kept: %q", got)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err == nil {
		t.Error("the clean worktree was kept")
	}
}

// A host that accepts on its socket but never answers costs Session no more than its caller's deadline, and is
// reported by its unit state and its log.
func TestSession_stalledHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	const id = "stall"
	unit := layout.HostUnit(id)
	done := make(chan struct{})
	go func() { <-ctx.Done(); close(done) }()
	r.units.mu.Lock()
	r.units.running[unit], r.units.done[unit] = cancel, done
	r.units.mu.Unlock()
	writeSpecFile(t, r.root, id)
	sock := filepath.Join(r.root, layout.HostSocket(id))
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		var held []net.Conn // accepted, never answered
		for {
			c, err := ln.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			held = append(held, c)
		}
	}()
	s := New(Options{Root: r.root, Units: r.units, Log: slog.New(slog.DiscardHandler)})
	t0 := time.Now()
	sctx, scancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer scancel()
	st, err := s.Session(sctx, id)
	if err != nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("session with a stalled host: %v after %s", err, time.Since(t0))
	}
	if st.ID != id || st.Unit != flowdproto.UnitActive || st.Status != event.SessionStatusIdle {
		t.Errorf("stalled host reported as %+v", st)
	}
}

// writeSpecFile writes a session's spec as EnsureSession does.
func writeSpecFile(t *testing.T, root, id string) {
	t.Helper()
	path := filepath.Join(root, layout.SessionSpecFile(id))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	if err := s.writeSpec(host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: id}, Dir: layout.SessionDir(testPD, id)}); err != nil {
		t.Fatal(err)
	}
}

// Session of a session without a running host reads its log on from where the last read ended, with one reader kept
// per session: a line before that point is never parsed again. Stop-with-remove drops the reader.
func TestSession_readsTheLogOnFromTheLastRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const id = "s1"
	writeSpecFile(t, root, id)
	s := New(Options{Root: root, Units: newUnits(), Log: slog.New(slog.DiscardHandler)})
	path := filepath.Join(root, layout.EventLog(id))
	w, _, err := eventlog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	appendStatus := func(st event.SessionStatus) {
		t.Helper()
		e, err := event.New(id, event.KindSessionStatus, time.Unix(0, 0), event.SessionStatusChanged{Status: st})
		if err == nil {
			_, err = w.Append(e)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 300 { // past the reader's index stride
		appendStatus(event.SessionStatusWorking)
	}
	appendStatus(event.SessionStatusDone)
	w.Sync()
	ctx := context.Background()
	st, err := s.Session(ctx, id)
	if err != nil || st.LastSeq != 301 || st.Status != event.SessionStatusDone {
		t.Fatalf("first read: %+v %v", st, err)
	}
	// Spoil an early line in place: a read from the log's start would fail on it.
	b, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	b[1] = '!'
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	appendStatus(event.SessionStatusIdle)
	w.Sync()
	if st, err := s.Session(ctx, id); err != nil || st.LastSeq != 302 || st.Status != event.SessionStatusIdle {
		t.Errorf("second read: %+v %v", st, err)
	}
	if err := s.StopSession(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, kept := s.logs[id]
	s.mu.Unlock()
	if kept {
		t.Error("the reader of a removed session stays")
	}
}

// failWorktreeRemove fails git worktree remove, as a root-owned file a container wrote into the worktree does.
type failWorktreeRemove struct{ ExecRunner }

func (f failWorktreeRemove) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if c.Name == "git" && len(c.Args) > 1 && c.Args[0] == "worktree" && c.Args[1] == "remove" {
		return nil, errors.New("failed to delete: Permission denied")
	}
	return f.ExecRunner.Run(ctx, c)
}

// A worktree git cannot remove is removed by flowd itself; git forgets it and the branch goes as before.
func TestStopWithRemove_worktreeGitCannotRemove(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	r.flowdWith(failWorktreeRemove{}, "")
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err == nil {
		t.Error("worktree kept")
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	if got := gitOut(t, checkout, "branch", "--list", "flow/demo"); got != "" {
		t.Errorf("branch kept: %q", got)
	}
	if got := gitOut(t, checkout, "worktree", "list"); strings.Contains(got, "demo") {
		t.Errorf("git still lists the worktree: %q", got)
	}
}
