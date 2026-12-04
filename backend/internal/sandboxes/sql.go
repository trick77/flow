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

// cols leaves out ipv4 (SQLAddresses owns it) and setup_hash (unused).
const cols = `id, project_id, instance, state, progress_code, error_code, arch, flowd_version, harnesses, flowd_token,
	last_used_at, started_at, created_at, updated_at`

func scan(sc interface{ Scan(...any) error }) (Sandbox, error) {
	var s Sandbox
	var lastUsed, started sql.NullString
	var created, updated, harnesses string
	err := sc.Scan(&s.ID, &s.ProjectID, &s.Instance, &s.State, &s.ProgressCode, &s.ErrorCode, &s.Arch, &s.FlowdVersion,
		&harnesses, &s.FlowdToken, &lastUsed, &started, &created, &updated)
	if err != nil {
		return s, err
	}
	// A malformed value reads as none reported, never as an error: one bad row must not stop every List, the
	// reconcile at start included; the next Hello overwrites it.
	if harnesses != "" && json.Unmarshal([]byte(harnesses), &s.Harnesses) != nil {
		s.Harnesses = nil
	}
	s.LastUsedAt, s.StartedAt = store.ParseNull(lastUsed), store.ParseNull(started)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, nil
}

// ByProject implements Store.
func (s SQL) ByProject(ctx context.Context, projectID string) (Sandbox, error) {
	sb, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM sandboxes WHERE project_id = ?`, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return sb, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
	}
	return sb, err
}

// List implements Store.
func (s SQL) List(ctx context.Context) ([]Sandbox, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sandboxes ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Sandbox
	for rows.Next() {
		sb, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sb)
	}
	return out, rows.Err()
}

// Put implements Store: insert, or replace every column but the creation time.
func (s SQL) Put(ctx context.Context, sb Sandbox) error {
	var harnesses string
	if len(sb.Harnesses) > 0 {
		b, err := json.Marshal(sb.Harnesses)
		if err != nil {
			return err
		}
		harnesses = string(b)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sandboxes (id, project_id, instance, state, progress_code, error_code,
		arch, flowd_version, harnesses, flowd_token, last_used_at, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET instance = excluded.instance, state = excluded.state,
		progress_code = excluded.progress_code, error_code = excluded.error_code, arch = excluded.arch,
		flowd_version = excluded.flowd_version, harnesses = excluded.harnesses, flowd_token = excluded.flowd_token,
		last_used_at = excluded.last_used_at, started_at = excluded.started_at, updated_at = ?`,
		sb.ID, sb.ProjectID, sb.Instance, sb.State, sb.ProgressCode, sb.ErrorCode, sb.Arch, sb.FlowdVersion, harnesses,
		sb.FlowdToken, store.Null(sb.LastUsedAt), store.Null(sb.StartedAt), store.Format(time.Now()))
	return err
}

// SetState implements Store.
func (s SQL) SetState(ctx context.Context, id, state, errorCode string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sandboxes SET state = ?, progress_code = '', error_code = ?, updated_at = ?
		WHERE id = ?`, state, errorCode, store.Format(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: sandbox %s", ErrNotFound, id)
	}
	return nil
}
