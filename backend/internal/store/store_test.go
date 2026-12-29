package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/schemadoc"
	"github.com/trick77/ship/kit/sqlitex"
)

func open(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "flow.db")
}

// TestSchemaDoc keeps docs/schema.md in step with the migrations and the model.go row types. A file database, not
// :memory:: the pool would hand each connection its own empty database.
func TestSchemaDoc(t *testing.T) {
	db, err := Open(t.Context(), open(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := schemadoc.Describe(t.Context(), db, schemadoc.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	es, err := schemadoc.Entities(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := schemadoc.Render(s, es)
	if err != nil {
		t.Fatal(err)
	}
	schemadoc.Golden(t, doc, filepath.Join("..", "..", "..", "docs", "schema.md"))
}

func TestOpen_migratesOnceAndSeedsTheProfile(t *testing.T) {
	path := open(t)
	// Neither open has anything to save: the first database is empty, the second is current.
	before := func(_ context.Context, _ *sql.DB, pending []string) error {
		return fmt.Errorf("called with %d pending", len(pending))
	}
	db, err := Open(t.Context(), path, before)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM owner_profile`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("owner_profile rows = %d, %v; want the one seeded row", n, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO owner_profile (id) VALUES (2)`); err == nil {
		t.Error("a second profile row was accepted")
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
		VALUES ('s', 'missing', 'n', 'claude', 'm', 'auto', 'b')`); err == nil {
		t.Error("a session of a missing project was accepted: foreign keys are off")
	}
	_ = db.Close()
	// A second open finds nothing pending.
	db, err = Open(t.Context(), path, before)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
}

// A migration of a newer binary stops an older one; an unknown name from before a renumbering does not.
func TestOpen_refusesANewerSchema(t *testing.T) {
	path := open(t)
	record := func(name string) {
		t.Helper()
		db, err := Open(t.Context(), path, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.ExecContext(t.Context(), `INSERT INTO schema_migrations (name) VALUES (?)`, name); err != nil {
			t.Fatal(err)
		}
	}
	record("0002_renumbered.sql")
	record("9999_future.sql") // opens with the renumbered one recorded
	db, err := Open(t.Context(), path, nil)
	if err == nil {
		_ = db.Close()
		t.Fatal("Open accepted a database with a newer schema")
	}
	if !strings.Contains(err.Error(), "9999_future.sql") {
		t.Errorf("error %q does not name the migration", err)
	}
}

func TestValues(t *testing.T) {
	a, b := NewID(), NewID()
	if len(a) != 36 || a == b || a[14] != '7' || !strings.ContainsAny(a[19:20], "89ab") {
		t.Errorf("ids %s %s", a, b)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 5e6, time.UTC)
	if s := Format(now); s != "2026-11-26T12:00:00.005Z" || !Parse(s).Equal(now) {
		t.Errorf("Format = %s", s)
	}
}

// migrateBefore applies the embedded migrations whose names sort before prefix to the database at path.
func migrateBefore(t *testing.T, path, prefix string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	names, err := fs.Glob(Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, name := range names {
		if name >= prefix {
			continue
		}
		data, err := fs.ReadFile(Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if _, err := kitmigrate.Up(t.Context(), db, before,
		kitmigrate.Options{Dialect: kitmigrate.SQLite, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
	return db
}

// Per-project sandbox rows mean the move never finished: Open refuses before any migration, and the row stays. Both
// shapes: legacy_sandboxes (0021..0026) and sandboxes with project_id (before 0021).
func TestOpen_refusesPerProjectSandboxRows(t *testing.T) {
	for _, c := range []struct{ name, before, insert, count string }{
		{"legacy_sandboxes", "0027",
			`INSERT INTO legacy_sandboxes (id, project_id, instance) VALUES ('s1', 'p1', 'flow-p1')`,
			`SELECT count(*) FROM legacy_sandboxes`},
		{"pre0021", "0021",
			`INSERT INTO sandboxes (id, project_id, instance) VALUES ('s1', 'p1', 'flow-p1')`,
			`SELECT count(*) FROM sandboxes WHERE project_id = 'p1'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := open(t)
			db := migrateBefore(t, path, c.before)
			for _, q := range []string{`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`, c.insert} {
				if _, err := db.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			_ = db.Close()

			got, err := Open(t.Context(), path, nil)
			if err == nil {
				_ = got.Close()
				t.Fatal("Open accepted a database with per-project sandboxes")
			}
			if !strings.Contains(err.Error(), "start release 0.1.28 once") {
				t.Errorf("error %q does not name the release to run", err)
			}
			db, err = sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			var n int
			if err := db.QueryRowContext(t.Context(), c.count).Scan(&n); err != nil || n != 1 {
				t.Fatalf("rows = %d, %v; want the row kept", n, err)
			}
		})
	}
}
