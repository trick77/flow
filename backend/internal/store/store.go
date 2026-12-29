// Package store opens Flow's SQLite database (pure-Go ncruces driver, kit's DSN) and applies the embedded
// migrations. The row types and the store interfaces live with the areas that own them (profile, credentials,
// projects, sandboxes, sessions, each in its model.go and store.go); docs/schema.md describes them all.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver" // registers "sqlite3", with the SQLite build it bundles
	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrations is the embedded migrations directory, files at its root as kit's runner reads them.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		panic(err) // embedded at build time; a programmer error
	}
	return sub
}

// Open opens the database at path, migrated to the current schema. A write transaction takes its lock at BEGIN
// (_txlock=immediate), never upgrading into SQLITE_BUSY halfway. before (nil for none) runs when a database already in
// use has migrations pending, before the first of them; its error leaves the schema as it was. A schema newer than the
// binary is refused.
func Open(ctx context.Context, path string,
	before func(ctx context.Context, db *sql.DB, pending []string) error) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	if err := checkLegacySandboxes(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := migrate(ctx, db, before); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return db, nil
}

// Interrupted reports whether err is a call given up because its context ended, no defect of the database. The driver
// interrupts a statement only when the call's context is done, and reports that under its own code instead of the
// context's error, also wrapped in the "invalid _pragma" error of a connection being opened. A
// context.DeadlineExceeded is not one, a call that ran out of time is worth an error; the driver's code does not tell
// a deadline that struck mid-statement from a cancel, so that one counts.
func Interrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, sqlite3.INTERRUPT)
}

func migrate(ctx context.Context, db *sql.DB,
	before func(ctx context.Context, db *sql.DB, pending []string) error) error {
	opts := kitmigrate.Options{Dialect: kitmigrate.SQLite}
	applied, err := appliedNames(ctx, db)
	if err != nil {
		return err
	}
	if err := checkNewer(applied); err != nil {
		return err
	}
	if before != nil && len(applied) > 0 {
		pending, err := kitmigrate.Pending(ctx, db, Migrations(), opts)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			if err := before(ctx, db, pending); err != nil {
				return fmt.Errorf("before %s: %w", pending[0], err)
			}
		}
	}
	_, err = kitmigrate.Up(ctx, db, Migrations(), opts)
	return err
}

// appliedNames lists the migrations the database records, none for a fresh one.
func appliedNames(ctx context.Context, db *sql.DB) ([]string, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, kitmigrate.SQLite.TableExists, kitmigrate.Table).Scan(&exists); err != nil {
		return nil, fmt.Errorf("look up %s: %w", kitmigrate.Table, err)
	}
	if !exists {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM `+kitmigrate.Table+` ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", kitmigrate.Table, err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// checkNewer refuses a database a newer binary migrated: kit's runner skips names it does not know, and this binary
// would run on a schema it was not written for. An unknown name below the newest embedded one passes: migrations were
// renumbered.
func checkNewer(applied []string) error {
	files, err := kitmigrate.Files(Migrations())
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(files))
	var newest int64
	for _, f := range files {
		known[f.Name] = true
		newest = max(newest, f.Version)
	}
	for _, name := range applied {
		if known[name] {
			continue
		}
		digits, _, _ := strings.Cut(name, "_")
		if v, err := strconv.ParseInt(digits, 10, 64); err == nil && v >= newest {
			return fmt.Errorf("the database has migration %s, which this version of Flow does not know: "+
				"start the newer version, or put back the copy made before its update", name)
		}
	}
	return nil
}

// checkLegacySandboxes refuses a database whose move to the one sandbox never finished: per-project rows, which
// migration 0027 would drop together with the instances, tokens and addresses only they record. They sit in
// legacy_sandboxes (0021 applied), or, before 0021, still in sandboxes, marked by its project_id column (0021 renames
// that table to legacy_sandboxes and 0027 drops it in the same run; the one-sandbox table has no project_id). A
// database without either (fresh, or already moved) passes.
func checkLegacySandboxes(ctx context.Context, db *sql.DB) error {
	moved, err := hasRows(ctx, db, "legacy_sandboxes",
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'legacy_sandboxes'`,
		`SELECT count(*) > 0 FROM legacy_sandboxes`)
	if err != nil {
		return err
	}
	unmoved, err := hasRows(ctx, db, "sandboxes",
		`SELECT count(*) FROM pragma_table_info('sandboxes') WHERE name = 'project_id'`,
		`SELECT count(*) > 0 FROM sandboxes`)
	if err != nil {
		return err
	}
	if moved || unmoved {
		return errors.New("this installation still has per-project sandboxes; " +
			"start release 0.1.28 once and let it finish the move, then update")
	}
	return nil
}

// hasRows reports whether table holds a row (query nonEmpty), when present (a count above 0) says the table is there
// in the shape asked for.
func hasRows(ctx context.Context, db *sql.DB, table, present, nonEmpty string) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, present).Scan(&n); err != nil {
		return false, fmt.Errorf("check %s: %w", table, err)
	}
	if n == 0 {
		return false, nil
	}
	var rows bool
	if err := db.QueryRowContext(ctx, nonEmpty).Scan(&rows); err != nil {
		return false, fmt.Errorf("check %s: %w", table, err)
	}
	return rows, nil
}
