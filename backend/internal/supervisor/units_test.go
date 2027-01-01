package supervisor

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"
)

// A cancelled command whose child holds its output open (git-remote-https on a stalled connection) returns: the
// child ends with it.
func TestExecRunner_cancelEndsTheChildren(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The child lives as long as the file hold, which goes with the test's directory at the latest.
	const script = `touch hold; sh -c 'while [ -e hold ]; do sleep 0.1; done' & touch ready; wait`
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := ExecRunner{}.Run(ctx, Cmd{Name: "sh", Dir: dir, Args: []string{"-c", script}})
		done <- err
	}()
	waittest.For(t, "the child started", func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	})
	cancel()
	if err := waittest.Recv(t, "Run back after the cancel", done); err == nil {
		t.Error("a cancelled command succeeded")
	}
}

// A cancelled command gets to clean up: git removes its lock files on SIGTERM only.
func TestExecRunner_cancelLeavesNoLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock := filepath.Join(dir, "x.lock")
	const script = `trap 'rm -f x.lock; exit 1' TERM; touch x.lock; while [ -e x.lock ]; do sleep 0.1; done`
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := ExecRunner{}.Run(ctx, Cmd{Name: "sh", Dir: dir, Args: []string{"-c", script}})
		done <- err
	}()
	waittest.For(t, "the lock taken", func() bool {
		_, err := os.Stat(lock)
		return err == nil
	})
	cancel()
	if err := waittest.Recv(t, "Run back after the cancel", done); err == nil {
		t.Error("a cancelled command succeeded")
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("the cancelled command left its lock file")
	}
}

// An agent command the ExecRunner of a Supervisor runs reaches the rootless Docker daemon when the image runs one; a
// command run as root never gets its variables.
func TestExecRunner_rootlessDocker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	want := []string{"XDG_RUNTIME_DIR=/run/user/65532", "DOCKER_HOST=unix:///run/user/65532/docker.sock"}
	env := func(asAgent bool) []string {
		t.Helper()
		out, err := s.o.Run.Run(context.Background(), Cmd{Name: "env", Dir: root, AsAgent: asAgent})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	has := func(lines []string) bool {
		return slices.ContainsFunc(lines, func(l string) bool { return slices.Contains(want, l) })
	}
	if lines := env(true); has(lines) {
		t.Errorf("rootful, agent: Docker variables in %v", lines)
	}
	writeDockerUserUnit(t, root)
	lines := env(true)
	for _, kv := range want {
		if !slices.Contains(lines, kv) {
			t.Errorf("rootless, agent: no %s in %v", kv, lines)
		}
	}
	if lines := env(false); has(lines) {
		t.Errorf("rootless, root: Docker variables in %v", lines)
	}
}
