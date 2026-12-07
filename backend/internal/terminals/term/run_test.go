package term

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

func TestReadExitRefusesNonRegularFiles(t *testing.T) {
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

	linked := filepath.Join(dir, "linked.exit")
	if err := writeExit(linked, 4); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(dir, "hard.exit")
	if err := os.Link(linked, hard); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadExit(hard); ok {
		t.Error("a hard link to a valid exit file must count as none")
	}
	if _, ok := ReadExit(linked); ok {
		t.Error("a hard-linked exit file must count as none")
	}

	if _, ok := ReadExit(filepath.Join(dir, "missing.exit")); ok {
		t.Error("a missing file must count as none")
	}

	if _, ok := ReadExit(dir); ok {
		t.Error("a directory must count as none")
	}

	big := filepath.Join(dir, "big.exit")
	if err := os.WriteFile(big, []byte(`{"code":1}`+strings.Repeat(" ", 8<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadExit(big); ok {
		t.Error("an oversize file must count as none")
	}

	fifo := filepath.Join(dir, "fifo.exit")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		_, ok := ReadExit(fifo)
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Error("a FIFO must count as none")
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("ReadExit blocked on a FIFO")
	}
}
