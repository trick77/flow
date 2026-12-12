package term

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadExitRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid.exit")
	if err := writeExit(valid, 3); err != nil {
		t.Fatal(err)
	}
	if e, ok := ReadExit(valid); !ok || e.Code != 3 {
		t.Fatalf("valid file: got %+v, %v", e, ok)
	}
	link := filepath.Join(dir, "link.exit")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadExit(link); ok {
		t.Error("a link to a valid exit file must count as none")
	}
}
