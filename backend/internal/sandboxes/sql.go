package sandboxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

// cols are every column; the sandbox's address is no column, it is Manager.Address.
const cols = `id, instance, state, error_code, flowd_version, harnesses, flowd_token, last_used_at, created_at,
	updated_at, auto_update_running, auto_update_run_from, auto_update_run_created, auto_update_at, auto_update_from`

func scan(sc interface{ Scan(...any) error }) (Sandbox, error) {
	var s Sandbox
	var lastUsed, autoAt sql.NullString
	var created, updated, harnesses, runFrom, autoFrom string
	err := sc.Scan(&s.ID, &s.Instance, &s.State, &s.ErrorCode, &s.FlowdVersion, &harnesses, &s.FlowdToken,
		&lastUsed, &created, &updated, &s.AutoUpdateRunning, &runFrom, &s.AutoUpdateRunCreated, &autoAt, &autoFrom)
	if err != nil {
		return s, err
	}
	// A malformed value reads as none reported, never as an error: one bad value must not stop every Get, the
	// reconcile at start included; the next Hello overwrites it.
	if harnesses != "" && json.Unmarshal([]byte(harnesses), &s.Harnesses) != nil {
		s.Harnesses = nil
	}
	if runFrom != "" && json.Unmarshal([]byte(runFrom), &s.AutoUpdateRunFrom) != nil {
		s.AutoUpdateRunFrom = nil
	}
	if autoFrom != "" && json.Unmarshal([]byte(autoFrom), &s.AutoUpdateFrom) != nil {
		s.AutoUpdateFrom = nil
	}
	s.LastUsedAt, s.AutoUpdateAt = store.ParseNull(lastUsed), store.ParseNull(autoAt)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, nil
}

// harnessesJSON is a harness map as stored: "" when empty.
func harnessesJSON(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// Get implements Store. The table holds at most one row; the oldest wins should another ever slip in.
func (s SQL) Get(ctx context.Context) (Sandbox, error) {
	sb, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM sandboxes ORDER BY created_at, id LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return sb, ErrNotFound
	}
	return sb, err
}

// Put implements Store: insert, or replace every column but the creation time and the auto-update run and notice
// ones (Store's doc).
func (s SQL) Put(ctx context.Context, sb Sandbox) error {
	harnesses, err := harnessesJSON(sb.Harnesses)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO sandboxes (id, instance, state, error_code, flowd_version,
		harnesses, flowd_token, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET instance = excluded.instance, state = excluded.state,
		error_code = excluded.error_code, flowd_version = excluded.flowd_version, harnesses = excluded.harnesses,
		flowd_token = excluded.flowd_token, last_used_at = excluded.last_used_at, updated_at = ?`,
		sb.ID, sb.Instance, sb.State, sb.ErrorCode, sb.FlowdVersion, harnesses, sb.FlowdToken,
		store.Null(sb.LastUsedAt), store.Format(time.Now()))
	return err
}

// SetAutoUpdateRun implements Store: a new run has no created instance yet.
func (s SQL) SetAutoUpdateRun(ctx context.Context, id string, from map[string]string) error {
	j, err := harnessesJSON(from)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE sandboxes SET auto_update_running = 1, auto_update_run_from = ?,
		auto_update_run_created = 0, updated_at = ? WHERE id = ?`, j, store.Format(time.Now()), id)
	return err
}

// SetAutoUpdateRunCreated implements Store.
func (s SQL) SetAutoUpdateRunCreated(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET auto_update_run_created = 1, updated_at = ?
		WHERE id = ? AND auto_update_running = 1`, store.Format(time.Now()), id)
	return err
}

// ClearAutoUpdateRun implements Store.
func (s SQL) ClearAutoUpdateRun(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET auto_update_running = 0, auto_update_run_from = '',
		auto_update_run_created = 0, updated_at = ? WHERE id = ?`, store.Format(time.Now()), id)
	return err
}

// FinishAutoUpdate implements Store: the notice, the kept from and the run's end in one statement (all expressions
// read the row before it), and no row without a run is touched.
func (s SQL) FinishAutoUpdate(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET auto_update_at = ?,
		auto_update_from = CASE WHEN auto_update_at IS NULL THEN auto_update_run_from ELSE auto_update_from END,
		auto_update_running = 0, auto_update_run_from = '', auto_update_run_created = 0, updated_at = ?
		WHERE id = ? AND auto_update_running = 1`, store.Format(at), store.Format(time.Now()), id)
	return err
}

// MarkAutoUpdateSeen implements Store: the notice goes only where it is the one at; the run columns are never
// touched.
func (s SQL) MarkAutoUpdateSeen(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET auto_update_at = NULL, auto_update_from = '',
		updated_at = ? WHERE id = ? AND auto_update_at = ?`, store.Format(time.Now()), id, store.Format(at))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetState implements Store.
func (s SQL) SetState(ctx context.Context, id, state, errorCode string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET state = ?, error_code = ?, updated_at = ? WHERE id = ?`,
		state, errorCode, store.Format(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: sandbox %s", ErrNotFound, id)
	}
	return nil
}
