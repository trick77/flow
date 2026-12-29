// Package storetest gives a test its own migrated database without running every migration again: under -race the
// whole set costs most of a second, and a test process opens hundreds of databases.
package storetest

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/store"
)

// migrated is a fresh database after store.Open, as the bytes of its file: migrated once per test process.
var (
	mu       sync.Mutex
	migrated []byte
)

// Open is store.Open on a fresh database of the test's own, closed with the test.
func Open(t testing.TB) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flow.db")
	must(t, os.WriteFile(path, template(t), 0o600))
	return open(t, path)
}

func template(t testing.TB) []byte {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if migrated != nil {
		return migrated
	}
	path := filepath.Join(t.TempDir(), "flow.db")
	db := open(t, path)
	// Folds the WAL into the file, or the copy would lack what still sits there.
	var busy, frames, done int
	must(t, db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done))
	if busy != 0 {
		t.Fatal("checkpoint: busy")
	}
	must(t, db.Close())
	b, err := os.ReadFile(path) //nolint:gosec // a path of its own
	must(t, err)
	migrated = b
	return b
}

func open(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), path, nil)
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
