package turnfacts

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func push(t *testing.T, dir string) PushState {
	t.Helper()
	s, err := Push(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPush(t *testing.T) {
	dir := repo(t)
	remote := t.TempDir()
	git(t, remote, "init", "-q", "--bare", ".")
	git(t, dir, "remote", "add", "origin", remote)
	write(t, dir, "a", []byte("1"))
	commit(t, dir, "one")
	git(t, dir, "checkout", "-q", "-b", "feature")

	if s := push(t, dir); s.Head != head(t, dir) || s.Pushed != "" || s.Hook {
		t.Fatalf("before any push: %+v", s)
	}
	git(t, dir, "push", "-q", "origin", "feature")
	if s := push(t, dir); s.Pushed != s.Head {
		t.Fatalf("after the push: %+v", s)
	}
	write(t, dir, "a", []byte("2"))
	commit(t, dir, "two")
	if s := push(t, dir); s.Pushed == "" || s.Pushed == s.Head {
		t.Fatalf("a commit after the push: %+v", s)
	}

	// A hook counts where git runs it and only when executable.
	hooks := filepath.Join(dir, ".githooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "config", "core.hooksPath", ".githooks")
	if push(t, dir).Hook {
		t.Fatal("a hooks path without a hook counted")
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if push(t, dir).Hook {
		t.Fatal("a hook that is not executable counted")
	}
	if err := os.Chmod(filepath.Join(hooks, "pre-push"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !push(t, dir).Hook {
		t.Fatal("the installed hook did not count")
	}
}
