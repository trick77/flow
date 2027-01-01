package supervisor

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// testPD is the project directory the tests' sessions and checkouts live in.
const testPD = "proj-abc123"

func sessionSpec(id, name string, repos ...string) flowdproto.SessionSpec {
	sp := flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: name, Provider: event.ProviderClaude, Model: "m", Mode: "auto",
		Replay: true}
	for _, r := range repos {
		sp.Worktrees = append(sp.Worktrees, flowdproto.WorktreeSpec{Repo: r, Branch: "flow/" + name, BaseRef: "origin/master"})
	}
	return sp
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// Finding 1: a creation that fails while its worktrees are being made can be undone by stop-with-remove, and the
// name is free again afterwards.
func TestFailedCreationCanBeUndone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "same", "trick77/toolkit", "trick77/missing")); err == nil {
		t.Fatal("creation with a missing repository succeeded")
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("undo of the failed creation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "same", "toolkit"))); err == nil {
		t.Error("the worktree made before the failure is still there")
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "same", "trick77/toolkit")); err != nil {
		t.Errorf("the name stays blocked: %v", err)
	}
}

// Finding 6: a new session never inherits a leftover branch: one without commits of its own is reset to the fresh
// base, one with commits of its own is refused and kept. Stop-with-remove deletes a session's branch, commits of its
// own or not.
func TestLeftoverBranches(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit", DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	old := gitOut(t, checkout, "rev-parse", "HEAD")
	gitRun(t, checkout, "branch", "flow/empty", old) // a leftover with nothing of its own
	// The remote moves on.
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, "", "clone", "--quiet", r.base+"trick77/toolkit.git", work)
	_ = os.WriteFile(filepath.Join(work, "new.txt"), []byte("new"), 0o644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "--quiet", "-m", "second")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
	fresh := gitOut(t, work, "rev-parse", "HEAD")

	st, err := r.api.EnsureSession(ctx, sessionSpec("s1", "empty", "trick77/toolkit"))
	if err != nil {
		t.Fatal(err)
	}
	if head := gitOut(t, filepath.Join(r.root, layout.Worktree(testPD, "empty", "toolkit")), "rev-parse", "HEAD"); head != fresh || st.Worktrees[0].BaseSHA != fresh {
		t.Errorf("new session on %s (base recorded %s), want the fresh base %s", head, st.Worktrees[0].BaseSHA, fresh)
	}

	// A leftover with a commit of its own is never taken over or reset.
	gitRun(t, checkout, "checkout", "--quiet", "-b", "flow/kept", old)
	_ = os.WriteFile(filepath.Join(checkout, "mine.txt"), []byte("unpushed"), 0o644)
	gitRun(t, checkout, "add", ".")
	gitRun(t, checkout, "commit", "--quiet", "-m", "unpushed")
	mine := gitOut(t, checkout, "rev-parse", "HEAD")
	gitRun(t, checkout, "checkout", "--quiet", "master")
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "kept", "trick77/toolkit")); err == nil {
		t.Error("a new session took over a branch with commits of its own")
	}
	if got := gitOut(t, checkout, "rev-parse", "flow/kept"); got != mine {
		t.Errorf("the branch with work moved: %s, want %s", got, mine)
	}
}

// Finding 10, through the real host: the command result says whether the message was queued.
func TestCommand_reportsQueued(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	msg := func(id string) event.Command {
		return command(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: id, Origin: event.MessageOriginUser})
	}
	if res, err := r.api.Command(ctx, msg("m1")); err != nil || res.Queued {
		t.Fatalf("first message: %+v, %v", res, err)
	}
	collect(t, r.api, 0, kindIs(event.KindPermissionRequested)) // the turn waits for the owner
	if res, err := r.api.Command(ctx, msg("m2")); err != nil || !res.Queued {
		t.Errorf("message behind the turn: %+v, %v", res, err)
	}
	if res, err := r.api.Command(ctx, msg("m2")); err != nil || !res.Queued || !res.Duplicate {
		t.Errorf("retry of the queued message: %+v, %v", res, err)
	}
}

// Finding 9: an id that is not a layout name never reaches the filesystem, on any route.
func TestInvalidSessionIDs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, path := range []string{"/v1/sessions/..%2fetc", "/v1/sessions/Bad.Name?remove=true"} {
		method := http.MethodGet
		if strings.Contains(path, "remove") {
			method = http.MethodDelete
		}
		req, _ := http.NewRequest(method, r.srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %s: %d, want 400", method, path, resp.StatusCode)
		}
	}
	if _, err := r.api.Session(context.Background(), "Bad.Name"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("an invalid id: %v, want ErrInvalid", err)
	}
}
