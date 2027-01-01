package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// chatSpec is a chat's spec: no project, no worktrees, the demo replay as its agent.
func chatSpec(id string) flowdproto.SessionSpec {
	return flowdproto.SessionSpec{ID: id, Name: id, Chat: true, Provider: event.ProviderClaude, Model: "m",
		Mode: event.PermissionModeAuto, Replay: true}
}

// A chat starts without a project: its directory is layout.ChatDir of its id and its working directory, and it
// claims nothing and gets no scratch directory.
func TestEnsureSession_chat(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	st, err := r.api.EnsureSession(ctx, chatSpec("c1"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Dir != layout.ChatDir("c1") || st.Unit != flowdproto.UnitActive {
		t.Fatalf("session %+v", st)
	}
	if fi, err := os.Stat(filepath.Join(r.root, layout.ChatDir("c1"))); err != nil || !fi.IsDir() {
		t.Errorf("chat directory: %v", err)
	}
	sp := sessionSpecOf(t, r, "c1")
	if sp.Dir != layout.ChatDir("c1") || sp.Cwd != layout.ChatDir("c1") {
		t.Errorf("spec dir %q, cwd %q, want the chat's own directory", sp.Dir, sp.Cwd)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionClaim("", "c1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a claim was made: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionScratch("", "c1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a scratch directory was made: %v", err)
	}
	// A second EnsureSession keeps the chat running, as a session's does.
	if again, err := r.api.EnsureSession(ctx, chatSpec("c1")); err != nil || len(r.units.started) != 1 ||
		again.Dir != st.Dir {
		t.Errorf("second EnsureSession: %+v, %v", again, err)
	}
}

// A chat is exactly the chat shape: a project, worktrees or a work-in are refused, and a session without a project
// stays refused.
func TestEnsureSession_chatShape(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	withProject := chatSpec("c1")
	withProject.ProjectDir = testPD
	withWorktrees := chatSpec("c2")
	withWorktrees.Worktrees = []flowdproto.WorktreeSpec{{Repo: "trick77/toolkit", Branch: "flow/c2",
		BaseRef: "origin/master"}}
	withWorkIn := chatSpec("c3")
	withWorkIn.WorkIn = "s1"
	noProject := chatSpec("c4")
	noProject.Chat = false
	for _, sp := range []flowdproto.SessionSpec{withProject, withWorktrees, withWorkIn, noProject} {
		if _, err := r.api.EnsureSession(ctx, sp); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("session %s: %v, want ErrInvalid", sp.ID, err)
		}
	}
}

// Stop with remove takes the chat's directory and the agent state with it. A chat claims nothing: a directory of
// its name in the claims tree (a project's) must not read as a claim and hold the removal back or leave the
// directory standing.
func TestStopSession_chatRemove(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, chatSpec("clash")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.root, layout.SessionClaims("clash")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "clash", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.ChatDir("clash"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("chat directory kept: %v", err)
	}
	// The log stays for DropSessionLog, as a session's does.
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("clash"))); err != nil {
		t.Errorf("log directory gone: %v", err)
	}
}

// Dropping a chat's log writes no .history file (a chat has no project: its empty one would name one in
// layout.Work itself) and still drops the log.
func TestDropSessionLog_chatWritesNoHistory(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, chatSpec("c1")); err != nil {
		t.Fatal(err)
	}
	historyLog(t, r, "c1",
		ev(t, event.KindMessageUser, event.UserMessage{Text: "Why does the cache miss?", Origin: event.MessageOriginUser}, ""),
		ev(t, event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "It keys on the branch."}, ""),
	)
	if err := r.api.StopSession(ctx, "c1", true); err != nil {
		t.Fatal(err)
	}
	if err := r.api.DropSessionLog(ctx, "c1", flowdproto.SessionHistory{Title: "Cache misses"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("c1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log directory kept: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.HistoryDir(""))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("history directory made: %v", err)
	}
}

// A stored chat spec that is not the chat shape is not one flowd wrote: a directory other than layout.ChatDir of
// its id, project or worktrees it must never name.
func TestReadSpec_chatShape(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, chatSpec("c1")); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: r.root, Units: r.units, Run: ExecRunner{}, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, Log: slog.New(slog.DiscardHandler)})
	if _, err := s.readSpec("c1"); err != nil {
		t.Fatalf("the spec flowd wrote: %v", err)
	}
	good := sessionSpecOf(t, r, "c1")
	for name, tamper := range map[string]func(*host.Spec){
		"another directory": func(sp *host.Spec) { sp.Dir = layout.Work + "/elsewhere" },
		"worktrees": func(sp *host.Spec) {
			sp.Worktrees = []flowdproto.WorktreeState{{Repo: "trick77/toolkit", Branch: "flow/c1",
				Path: layout.ChatDir("c1") + "/toolkit"}}
		},
		"a project":                     func(sp *host.Spec) { sp.Session.ProjectDir = testPD },
		"a working directory elsewhere": func(sp *host.Spec) { sp.Cwd = layout.Work },
	} {
		t.Run(name, func(t *testing.T) {
			sp := good
			tamper(&sp)
			b, err := json.Marshal(sp)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.root, layout.SessionSpecFile("c1")), b, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.readSpec("c1"); !errors.Is(err, errBadSpec) {
				t.Errorf("readSpec = %v, want errBadSpec", err)
			}
		})
	}
}

// A janitor run leaves a chat standing: the directory and the host, whether the chat runs or is stopped.
func TestJanitor_leavesChatsStanding(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	for _, id := range []string{"c-run", "c-stop"} {
		if _, err := r.api.EnsureSession(ctx, chatSpec(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.api.StopSession(ctx, "c-stop", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.Janitor(ctx, flowdproto.JanitorOptions{SkipDocker: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c-run", "c-stop"} {
		if fi, err := os.Stat(filepath.Join(r.root, layout.ChatDir(id))); err != nil || !fi.IsDir() {
			t.Errorf("chat %s: directory %v", id, err)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir(id))); err != nil {
			t.Errorf("chat %s: log %v", id, err)
		}
	}
	if st, err := r.api.Session(ctx, "c-run"); err != nil || st.Unit != flowdproto.UnitActive {
		t.Errorf("running chat after the janitor: %+v, %v", st, err)
	}
}

// liveSessionDirs lists a chat's directory beside the projects' session directories: nothing a chat holds is an
// orphan.
func TestLiveSessionDirs_chats(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{layout.ChatDir("c1"), layout.SessionDir(testPD, "demo")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Options{Root: root, Units: janitorUnits{}, Run: &janitorRunner{}, Log: slog.New(slog.DiscardHandler)})
	live, err := s.liveSessionDirs()
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, forms := range live {
		listed[forms[0]] = true
	}
	for _, want := range []string{layout.ChatDir("c1"), layout.SessionDir(testPD, "demo")} {
		if !listed[want] {
			t.Errorf("%s not listed in %v", want, listed)
		}
	}
}
