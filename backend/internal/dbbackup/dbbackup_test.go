package dbbackup

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"

	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db := storetest.Open(t)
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
	db, err := store.Open(t.Context(), path, nil)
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

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// The copy holds the data under the schema before the update; without a copy the migration does not start.
func TestBeforeMigration_copiesThePriorSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	files, err := migrate.Files(store.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	last := files[len(files)-1].Name
	prior := fstest.MapFS{}
	for _, f := range files[:len(files)-1] {
		data, err := fs.ReadFile(store.Migrations(), f.Name)
		if err != nil {
			t.Fatal(err)
		}
		prior[f.Name] = &fstest.MapFile{Data: data}
	}
	db := openRaw(t, path)
	if _, err := migrate.Up(t.Context(), db, prior,
		migrate.Options{Dialect: migrate.SQLite, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE marks (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	mark(t, db, 1)
	_ = db.Close()

	full := errors.New("disk full")
	if db, err := store.Open(t.Context(), path, func(context.Context, *sql.DB, []string) error { return full }); err == nil {
		_ = db.Close()
		t.Error("Open migrated without a copy")
	} else if !errors.Is(err, full) {
		t.Errorf("Open: %v, want the hook's error", err)
	}

	dir := Dir(path)
	db, err = store.Open(t.Context(), path, BeforeMigration(dir, 3))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	pre := filepath.Join(dir, "flow.pre-"+strings.TrimSuffix(last, ".sql")+".db")
	if n := marks(t, pre); n != 1 {
		t.Errorf("copy holds %d rows, want 1", n)
	}
	var n int
	if err := openRaw(t, pre).QueryRow(`SELECT count(*) FROM schema_migrations WHERE name = ?`, last).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the copy already has %s applied", last)
	}
}

func TestBeforeMigration_keepsTheNewest(t *testing.T) {
	db := openDB(t)
	for _, c := range []struct {
		name, pending string
		want          []string
	}{
		{"update", "0006_f.sql", []string{"flow.db", "flow.pre-0004_d.db", "flow.pre-0005_e.db", "flow.pre-0006_f.db"}},
		// An older database put back: its copy stays although newer ones fill the count.
		{"restored", "0001_a.sql", []string{"flow.db", "flow.pre-0001_a.db", "flow.pre-0004_d.db", "flow.pre-0005_e.db"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"flow.db", "flow.pre-0002_b.db", "flow.pre-0003_c.db", "flow.pre-0004_d.db",
				"flow.pre-0005_e.db"} {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := BeforeMigration(dir, 3)(t.Context(), db, []string{c.pending, "0007_g.sql"}); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.Name())
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("backup dir holds %v, want %v", got, c.want)
			}
		})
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
