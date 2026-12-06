package supervisor

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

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
