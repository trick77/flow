package dbbackup

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/store"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE marks (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func mark(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO marks (n) VALUES (?)`, n); err != nil {
		t.Fatal(err)
	}
}

// marks reads the copy as a restore would: a database of its own, its rows and its integrity.
func marks(t *testing.T, path string) int {
	t.Helper()
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var ok string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("integrity_check: %q, %v", ok, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM marks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Each copy holds every write before it, is the owner's alone, and replaces the one before without leaving the
// temporary file.
func TestCopy(t *testing.T) {
	db := openDB(t)
	dir := filepath.Join(t.TempDir(), "backup")
	mark(t, db, 1)
	if err := Copy(t.Context(), db, dir); err != nil {
		t.Fatal(err)
	}
	mark(t, db, 2)
	if err := Copy(t.Context(), db, dir); err != nil {
		t.Fatal(err)
	}
	// Read a copy of the copy: opening it in place would leave -wal and -shm files in the directory.
	restored := filepath.Join(t.TempDir(), "restored.db")
	copyFile(t, filepath.Join(dir, File), restored)
	if n := marks(t, restored); n != 2 {
		t.Errorf("copy holds %d rows, want 2", n)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != File {
		t.Errorf("backup dir holds %v, want only %s", entries, File)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, File): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Error(err)
		} else if fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
}

// A temporary file a failed copy or a crash left behind does not block the next copy.
func TestCopy_staleTemp(t *testing.T) {
	db := openDB(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, File+".tmp"), []byte("half a copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	mark(t, db, 1)
	if err := Copy(t.Context(), db, dir); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	copyFile(t, filepath.Join(dir, File), restored)
	if n := marks(t, restored); n != 1 {
		t.Errorf("copy holds %d rows, want 1", n)
	}
}

func TestDir(t *testing.T) {
	if got := Dir("/data/flow.db"); got != "/data/backup" {
		t.Errorf("Dir: %q, want /data/backup", got)
	}
}

// A copy that cannot be made fails and leaves the copy before it in place, never a temporary file.
func TestCopy_fails(t *testing.T) {
	db := openDB(t)
	mark(t, db, 1)
	closed := openDB(t)
	_ = closed.Close()
	for name, tc := range map[string]struct {
		db    *sql.DB
		setup func(t *testing.T, dir string) string // the directory Copy gets
	}{
		"dir under a file": {db, func(t *testing.T, dir string) string {
			writeFile(t, filepath.Join(dir, "file"))
			return filepath.Join(dir, "file", "backup")
		}},
		"temp that cannot go": {db, func(t *testing.T, dir string) string {
			writeFile(t, filepath.Join(dir, File+".tmp", "inside"))
			return dir
		}},
		"database closed": {closed, func(_ *testing.T, dir string) string { return dir }},
		"copy's place taken": {db, func(t *testing.T, dir string) string {
			writeFile(t, filepath.Join(dir, File, "inside"))
			return dir
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tc.setup(t, t.TempDir())
			if err := Copy(t.Context(), tc.db, dir); err == nil {
				t.Fatal("Copy succeeded")
			}
			if name == "temp that cannot go" || name == "dir under a file" {
				return
			}
			if _, err := os.Stat(filepath.Join(dir, File+".tmp")); !os.IsNotExist(err) {
				t.Errorf("temp file left: %v", err)
			}
		})
	}
}

// A failed copy is logged; Run goes on.
func TestRun_logsFailure(t *testing.T) {
	db := openDB(t)
	_ = db.Close()
	lines := make(lineWriter, 16)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, db, t.TempDir(), time.Hour, slog.New(slog.NewTextHandler(lines, nil)))
	}()
	// The first copy runs at once: its line, then stop.
	select {
	case line := <-lines:
		if !strings.Contains(line, "database copy for the backup failed") {
			t.Errorf("logged %q", line)
		}
	case <-done:
		t.Fatal("Run returned")
	case <-time.After(30 * time.Second):
		t.Fatal("no log line")
	}
	cancel()
	<-done
}

// lineWriter hands each log line to the test.
type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	select {
	case w <- string(p):
	default:
	}
	return len(p), nil
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Run copies at its start and again at every tick, until its context ends.
func TestRun(t *testing.T) {
	db := openDB(t)
	dir := t.TempDir()
	mark(t, db, 1)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			Run(ctx, db, dir, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		}()
		synctest.Wait()
		first := filepath.Join(t.TempDir(), "first.db")
		copyFile(t, filepath.Join(dir, File), first)
		mark(t, db, 2)
		time.Sleep(time.Hour)
		synctest.Wait()
		second := filepath.Join(t.TempDir(), "second.db")
		copyFile(t, filepath.Join(dir, File), second)
		cancel()
		<-done
		if n := marks(t, first); n != 1 {
			t.Errorf("copy at start holds %d rows, want 1", n)
		}
		if n := marks(t, second); n != 2 {
			t.Errorf("copy after a tick holds %d rows, want 2", n)
		}
	})
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
