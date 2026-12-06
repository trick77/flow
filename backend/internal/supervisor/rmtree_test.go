package supervisor

import (
	"os"
	"path/filepath"
	"testing"
)

func mustWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A link inside the tree is removed as itself: the tree goes, what the link points at stays.
func TestRemoveTreeNoFollow_linkInside(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := filepath.Join(root, "outside", "keep.txt")
	mustWrite(t, outside)
	mustWrite(t, filepath.Join(root, "tree", "sub", "a.txt"))
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(root, "tree", "sub", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "outside", "keep.txt"), filepath.Join(root, "tree", "file-link")); err != nil {
		t.Fatal(err)
	}
	if err := removeTreeNoFollow(root, "/tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tree")); !os.IsNotExist(err) {
		t.Errorf("the tree stays: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("the file a link pointed at is gone: %v", err)
	}
	// Missing is no error.
	if err := removeTreeNoFollow(root, "/tree"); err != nil {
		t.Errorf("second removal: %v", err)
	}
}

// A link among the ancestors refuses the removal: nothing behind it goes.
func TestRemoveTreeNoFollow_linkedAncestor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	victim := filepath.Join(root, "real", "victim", "keep.txt")
	mustWrite(t, victim)
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := removeTreeNoFollow(root, "/link/victim"); err == nil {
		t.Error("removal through a linked ancestor succeeded")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a file behind the linked ancestor is gone: %v", err)
	}
	if err := removeEmptyDirNoFollow(root, "/link/victim"); err == nil {
		t.Error("empty-directory removal through a linked ancestor succeeded")
	}
	if err := removeTreeNoFollow(root, "/"); err == nil {
		t.Error("removal of the root itself succeeded")
	}
}
