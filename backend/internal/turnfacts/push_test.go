package turnfacts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func push(t *testing.T, dir string) PushState {
	t.Helper()
	s, err := Push(context.Background(), dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A branch GitHub merged by rebase: main holds its commit under a new SHA, the fetch after it dropped the branch's
// remote-tracking ref. Nothing is left to merge, so the guard must not ask for a gate on it.
// Master changed a line next to the branch's hunk before the merge, so the rebased commit has another patch-id.
func TestPushRebaseMerged(t *testing.T) {
	lines := func(five, seven string) []byte {
		return []byte("1\n2\n3\n4\n" + five + "\n6\n" + seven + "\n8\n9\n10\n")
	}
	dir := repo(t)
	write(t, dir, "f", lines("5", "7"))
	commit(t, dir, "one")
	git(t, dir, "checkout", "-q", "-b", "feature")
	write(t, dir, "f", lines("five", "7"))
	commit(t, dir, "two")
	git(t, dir, "update-ref", "refs/remotes/origin/feature", "HEAD")
	if s := push(t, dir); s.Ahead != 1 || s.Pushed != s.Head {
		t.Fatalf("before the merge: %+v", s)
	}

	git(t, dir, "checkout", "-q", "main")
	write(t, dir, "f", lines("5", "seven"))
	commit(t, dir, "master moved")
	git(t, dir, "checkout", "-q", "feature")
	git(t, dir, "update-ref", "-d", "refs/remotes/origin/feature")
	if s := push(t, dir); s.Ahead != 1 {
		t.Fatalf("unpushed, not merged: %+v", s)
	}
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "cherry-pick", "feature")
	if n := strings.TrimSpace(git(t, dir, "rev-list", "--count", "--cherry-pick", "--right-only", "main...feature")); n != "1" {
		t.Fatalf("the merged commit kept its patch-id (%s left): the case is not tested", n)
	}
	git(t, dir, "checkout", "-q", "feature")
	git(t, dir, "update-ref", "-d", "refs/remotes/origin/feature")
	if s := push(t, dir); s.Ahead != 0 || s.Pushed != "" {
		t.Fatalf("after the rebase merge: %+v", s)
	}

	write(t, dir, "b", []byte("2"))
	commit(t, dir, "three")
	if s := push(t, dir); s.Ahead == 0 {
		t.Fatalf("a commit of its own after the merge: %+v", s)
	}
}

// The gate is read from HEAD's tree: an uncommitted deletion of ship.yaml leaves it in place.
func TestPushGated(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a", []byte("1"))
	commit(t, dir, "one")
	if push(t, dir).Gated {
		t.Fatal("gated without ship.yaml")
	}
	write(t, dir, "ship.yaml", []byte("gate: {}\n"))
	commit(t, dir, "two")
	if !push(t, dir).Gated {
		t.Fatal("ship.yaml in HEAD did not count")
	}
	if err := os.Remove(filepath.Join(dir, "ship.yaml")); err != nil {
		t.Fatal(err)
	}
	if !push(t, dir).Gated {
		t.Fatal("an uncommitted deletion counted")
	}
	commit(t, dir, "three")
	if push(t, dir).Gated {
		t.Fatal("the committed deletion did not count")
	}

	// A tree git cannot read says nothing about the gate.
	tree := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD^{tree}"))
	if err := os.Remove(filepath.Join(dir, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	if s, err := Push(context.Background(), dir, "main"); err == nil {
		t.Fatalf("an unreadable tree read as no gate: %+v", s)
	}
}

func TestPush(t *testing.T) {
	dir := repo(t)
	remote := t.TempDir()
	git(t, remote, "init", "-q", "--bare", ".")
	git(t, dir, "remote", "add", "origin", remote)
	write(t, dir, "a", []byte("1"))
	commit(t, dir, "one")
	git(t, dir, "checkout", "-q", "-b", "feature")

	if s := push(t, dir); s.Head != head(t, dir) || s.Branch != "feature" || s.Pushed != "" || s.Hook || s.Ahead != 0 {
		t.Fatalf("before any push: %+v", s)
	}
	git(t, dir, "push", "-q", "origin", "feature")
	if s := push(t, dir); s.Pushed != s.Head {
		t.Fatalf("after the push: %+v", s)
	}
	write(t, dir, "a", []byte("2"))
	commit(t, dir, "two")
	if s := push(t, dir); s.Pushed == "" || s.Pushed == s.Head || s.Ahead != 1 {
		t.Fatalf("a commit after the push: %+v", s)
	}
	// A base that does not resolve counts as work: the guard must not wave it through.
	if s, err := Push(context.Background(), dir, "origin/nope"); err != nil || s.Ahead != 1 {
		t.Fatalf("unknown base: %+v %v", s, err)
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
