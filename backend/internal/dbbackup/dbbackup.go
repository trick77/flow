// Package dbbackup keeps a consistent copy of Flow's database for the host's file backup (docs/deploy.md, "Backup").
// The live file is no such copy: in WAL mode its recent writes sit in the -wal file, and a backup reading the two
// at different moments restores a database that may not open. VACUUM INTO writes one transaction's snapshot instead.
package dbbackup

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// File is the copy's name in its directory.
const File = "flow.db"

// Dir is the copy's directory for the database at dbPath: backup/ beside it.
func Dir(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), "backup") }

// Copy writes a consistent copy of db to dir/File, replacing the one before only once the new one is complete: a
// backup that reads the directory meanwhile gets the old copy or the new, never half of one. The copy holds the
// sealed credentials as the database does: dir and file are the owner's alone.
func Copy(ctx context.Context, db *sql.DB, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("backup dir: %w", err)
	}
	tmp := filepath.Join(dir, File+".tmp")
	// VACUUM INTO refuses an existing file; one is left when a copy failed or the server died during one.
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", tmp, err)
	}
	// Gone after the rename; left by a failure on the way, it goes here.
	defer func() { _ = os.Remove(tmp) }()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("vacuum into %s: %w", tmp, err)
	}
	// VACUUM INTO neither restricts nor syncs the file it writes.
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := flush(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, File)); err != nil {
		return err
	}
	if err := flush(dir); err != nil {
		return fmt.Errorf("copy in place, but not flushed: %w", err)
	}
	return nil
}

// flush syncs a file or a directory (a rename in it) to the disk.
func flush(path string) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

// Run copies at once, then every interval until ctx ends. A failed copy is logged and tried again at the next tick;
// the copy before it stays in place.
func Run(ctx context.Context, db *sql.DB, dir string, every time.Duration, log *slog.Logger) {
	copyOnce := func() {
		if err := Copy(ctx, db, dir); err != nil {
			if ctx.Err() == nil {
				log.Error("database copy for the backup failed", "dir", dir, logging.Err(err))
			}
			return
		}
		log.Debug("database copied for the backup", "dir", dir)
	}
	copyOnce()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			copyOnce()
		}
	}
}
