package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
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
	// What the session id names goes all the same: its Claude state, never the other session's.
	claude := filepath.Join(r.root, layout.ClaudeConfig)
	own := filepath.Join(claude, "projects", "-cwd", "s1.jsonl")
	theirs := filepath.Join(claude, "projects", "-cwd", "s2.jsonl")
	ownEnv := filepath.Join(claude, "session-env", "s1")
	for _, p := range []string{own, theirs, ownEnv} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("archive of a directory another session claims: %v", err)
	}
	for _, p := range []string{own, ownEnv} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s kept: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionSpecFile("s1"))); err != nil {
		t.Errorf("the archived session's spec is gone: %v", err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("the other session's transcript is gone: %v", err)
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

// Archive drops the session's Claude state (transcript, its directory, session-env) and the SDK recording; a
// projects directory left empty goes too. The log and the spec stay until DropSessionLog removes the whole log
// directory. Another session's transcript stays throughout.
func TestStopWithRemove_dropsClaudeStateAndLog(t *testing.T) {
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
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s kept: %v", p, err)
		}
	}
	spec := filepath.Join(r.root, layout.SessionSpecFile(id))
	for _, p := range []string{events, spec, otherTranscript} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s gone: %v", p, err)
		}
	}
}

// failBranchDelete fails git branch -D while fail is set: a removal step that leaves a leftover for the retry.
type failBranchDelete struct {
	ExecRunner
	fail *atomic.Bool
}

func (f failBranchDelete) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if f.fail.Load() && c.Name == "git" && len(c.Args) > 1 && c.Args[0] == "branch" && c.Args[1] == "-D" {
		return nil, errors.New("branch -D refused")
	}
	return f.ExecRunner.Run(ctx, c)
}

// A removal step that fails keeps the claim and the log directory (the retry reads spec.json): DropSessionLog refuses
// until the retry removed the leftover, then removes the log directory.
func TestStopWithRemove_failedStepKeepsLogForRetry(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	fail := &atomic.Bool{}
	fail.Store(true)
	r.flowdWith(failBranchDelete{fail: fail}, "")
	if err := r.api.StopSession(ctx, "s1", true); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("archive = %v, want ErrCleanupIncomplete", err)
	}
	for _, p := range []string{layout.SessionSpecFile("s1"), layout.EventLog("s1")} {
		if _, err := os.Stat(filepath.Join(r.root, p)); err != nil {
			t.Errorf("%s gone after a failed step: %v", p, err)
		}
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("drop of the log with the claim held = %v, want ErrCleanupIncomplete", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionSpecFile("s1"))); err != nil {
		t.Errorf("spec gone after a refused drop: %v", err)
	}
	fail.Store(false)
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("retry: %v", err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	if got := gitOut(t, checkout, "branch", "--list", "flow/demo"); got != "" {
		t.Errorf("branch kept after the retry: %q", got)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.EventLog("s1"))); err != nil {
		t.Errorf("log gone after the retry: %v", err)
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Fatalf("drop of the log after the retry: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log directory kept after the drop: %v", err)
	}
}

// A main checkout removed from outside, whole or its .git alone, does not hold the archive up: the worktree and the
// claim go, and the log can be dropped.
func TestStopWithRemove_withoutTheMainCheckout(t *testing.T) {
	t.Parallel()
	for _, gone := range []string{"", "/.git"} {
		r := newRig(t)
		ctx := context.Background()
		if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
			t.Fatal(err)
		}
		checkout := layout.Checkout(testPD, "toolkit")
		if err := os.RemoveAll(filepath.Join(r.root, checkout+gone)); err != nil {
			t.Fatal(err)
		}
		if err := r.api.StopSession(ctx, "s1", true); err != nil {
			t.Errorf("archive without %s%s: %v", checkout, gone, err)
		}
		for _, p := range []string{layout.Worktree(testPD, "demo", "toolkit"), layout.SessionClaim(testPD, "demo")} {
			if there(r.root, p) {
				t.Errorf("archive without %s%s left %s", checkout, gone, p)
			}
		}
		if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
			t.Errorf("log drop without %s%s: %v", checkout, gone, err)
		}
	}
}

// Session passes on whether the running host takes messages of other sessions (a host from before says nothing) and
// the release its unit's ExecStart names, "" when that cannot be read.
func TestSession_peerMessagesAndRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, field string
		want      bool
		run       *janitorRunner
		release   string
	}{
		{"new", `,"peerMessages":true`, true, &janitorRunner{execStart: "{ path=" + layout.Release("r2") +
			"/flowd ; argv[]=" + layout.Release("r2") + "/flowd host --session new ; ignore_errors=no }\n"}, "r2"},
		{"old", "", false, &janitorRunner{execStart: "{ path=" + layout.Release("r1") + "/flowd ; argv[]=" +
			layout.Release("r1") + "/flowd host --session old ; ignore_errors=no }\n"}, "r1"},
	} {
		r := newRig(t)
		helloHost(t, r, c.id, c.field)
		o := Options{Root: r.root, Units: r.units, Log: slog.New(slog.DiscardHandler)}
		if c.run != nil {
			o.Run = c.run
		}
		st, err := New(o).Session(t.Context(), c.id)
		if err != nil || st.Unit != flowdproto.UnitActive || !st.Hello || st.LastSeq != 7 || st.PeerMessages != c.want ||
			st.Release != c.release {
			t.Errorf("%s: %+v %v", c.id, st, err)
		}
		if c.run != nil {
			if got := c.run.commands("systemctl"); !slices.Equal(got,
				[]string{"show -p ExecStart --value " + layout.HostUnit(c.id)}) {
				t.Errorf("%s: systemctl %v", c.id, got)
			}
		}
	}
}

// helloHost runs session id's host unit with a socket that answers every hello with field added to it.
func helloHost(t *testing.T, r *rig, id, field string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	unit, done := layout.HostUnit(id), make(chan struct{})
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
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var req json.RawMessage
			if json.NewDecoder(conn).Decode(&req) == nil {
				_, _ = conn.Write([]byte(`{"id":"h","hello":{"protocol":1,"lastSeq":7,"status":"idle","busy":false` +
					field + "}}\n"))
			}
			_ = conn.Close()
		}
	}()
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

// An archived session's log, spec and committed attachment stay readable (Session, Events, Attachment); its host
// running or the claim of its directory still held refuses DropSessionLog with ErrCleanupIncomplete, nothing removed.
// After the archive the drop removes the log directory and those calls answer ErrNotFound; an unknown id is
// ErrNotFound.
func TestDropSessionLog_afterArchive(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if _, err := r.api.PutAttachment(ctx, "s1", "a1", testPNG); err != nil {
		t.Fatal(err)
	}
	if err := sendWith(t, r, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	// The rig's host is running: refused.
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("drop with the host running = %v, want ErrCleanupIncomplete", err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	readable := func() (sessionErr, eventsErr, attErr error) {
		_, sessionErr = r.api.Session(ctx, "s1")
		for _, err := range r.api.Events(ctx, "s1", 0) {
			eventsErr = err
			break
		}
		_, attErr = r.api.Attachment(ctx, "s1", "a1")
		return
	}
	se, ee, ae := readable()
	if se != nil || ee != nil || ae != nil {
		t.Fatalf("after the archive: session %v, events %v, attachment %v", se, ee, ae)
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Fatalf("drop after the archive: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log directory kept: %v", err)
	}
	se, ee, ae = readable()
	for name, err := range map[string]error{"session": se, "events": ee, "attachment": ae} {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("%s after the drop = %v, want ErrNotFound", name, err)
		}
	}
}

// An archive of a session with no spec at all still drops what its id alone names: Claude Code's transcript and
// session-env go, the answer is ErrNotFound.
func TestStopWithRemove_noSpecDropsByID(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	const id = "3f2a6c1e"
	claude := filepath.Join(r.root, layout.ClaudeConfig)
	transcript := filepath.Join(claude, "projects", "-cwd", id+".jsonl")
	env := filepath.Join(claude, "session-env", id)
	for _, p := range []string{transcript, env} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, "x")
	}
	if err := r.api.StopSession(ctx, id, true); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("archive without a spec: %v, want ErrNotFound", err)
	}
	for _, p := range []string{transcript, env} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s kept: %v", p, err)
		}
	}
}
