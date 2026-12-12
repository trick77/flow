package dbbackup

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

// marks reads a copy of the backup as a restore would (opening it in place would leave -wal and -shm files in the
// backup directory): a database of its own, its rows and its integrity.
func marks(t *testing.T, backup string) int {
	t.Helper()
	b, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "restored.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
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
	if n := marks(t, filepath.Join(dir, File)); n != 2 {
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
		first := marks(t, filepath.Join(dir, File))
		mark(t, db, 2)
		time.Sleep(time.Hour)
		synctest.Wait()
		second := marks(t, filepath.Join(dir, File))
		cancel()
		<-done
		if first != 1 || second != 2 {
			t.Errorf("copies hold %d and %d rows, want 1 and 2", first, second)
		}
	})
}
