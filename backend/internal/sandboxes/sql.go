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

var (
	_ Store       = SQL{}
	_ LegacyStore = SQL{}
)

// LegacyList implements LegacyStore.
func (s SQL) LegacyList(ctx context.Context) ([]LegacySandbox, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table'
		AND name = 'legacy_sandboxes'`).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, project_id, instance, flowd_token, ipv4 FROM legacy_sandboxes
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LegacySandbox
	for rows.Next() {
		var l LegacySandbox
		var ipv4 sql.NullString
		if err := rows.Scan(&l.ID, &l.ProjectID, &l.Instance, &l.FlowdToken, &ipv4); err != nil {
			return nil, err
		}
		l.IPv4 = ipv4.String
		out = append(out, l)
	}
	return out, rows.Err()
}

// LegacyDelete implements LegacyStore.
func (s SQL) LegacyDelete(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM legacy_sandboxes WHERE id = ?`, id)
	return err
}

// LegacyDrop implements LegacyStore.
func (s SQL) LegacyDrop(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `DROP TABLE IF EXISTS legacy_sandboxes`)
	return err
}

// cols are every column; the sandbox's address is no column, it is Manager.Address.
const cols = `id, instance, state, error_code, flowd_version, harnesses, flowd_token, last_used_at, created_at,
	updated_at`

func scan(sc interface{ Scan(...any) error }) (Sandbox, error) {
	var s Sandbox
	var lastUsed sql.NullString
	var created, updated, harnesses string
	err := sc.Scan(&s.ID, &s.Instance, &s.State, &s.ErrorCode, &s.FlowdVersion, &harnesses, &s.FlowdToken,
		&lastUsed, &created, &updated)
	if err != nil {
		return s, err
	}
	// A malformed value reads as none reported, never as an error: one bad value must not stop every Get, the
	// reconcile at start included; the next Hello overwrites it.
	if harnesses != "" && json.Unmarshal([]byte(harnesses), &s.Harnesses) != nil {
		s.Harnesses = nil
	}
	s.LastUsedAt = store.ParseNull(lastUsed)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, nil
}

// Get implements Store. The table holds at most one row; the oldest wins should another ever slip in.
func (s SQL) Get(ctx context.Context) (Sandbox, error) {
	sb, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM sandboxes ORDER BY created_at, id LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return sb, ErrNotFound
	}
	return sb, err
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
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sandboxes (id, instance, state, error_code, flowd_version,
		harnesses, flowd_token, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET instance = excluded.instance, state = excluded.state,
		error_code = excluded.error_code, flowd_version = excluded.flowd_version, harnesses = excluded.harnesses,
		flowd_token = excluded.flowd_token, last_used_at = excluded.last_used_at, updated_at = ?`,
		sb.ID, sb.Instance, sb.State, sb.ErrorCode, sb.FlowdVersion, harnesses, sb.FlowdToken,
		store.Null(sb.LastUsedAt), store.Format(time.Now()))
	return err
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
