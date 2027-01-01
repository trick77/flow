package checks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

// Insert implements Store, in one transaction. The project's existence is part of the statement: a project deleted
// meanwhile inserts nothing instead of failing on the foreign key. Neither does a run the session has under another
// seq: the host logs a run again when its record outlived the first event (a failed removal, a host killed before it).
func (s SQL) Insert(ctx context.Context, r Run, failed []Failure, keep int) (added bool, err error) {
	steps, err := json.Marshal(r.Steps)
	if err != nil {
		return false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO check_runs
			(project_id, session_id, seq, repo, head, dirty, started_at, ended_at, result, steps)
		SELECT p.id, ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9 FROM projects p WHERE p.id = ?10 AND NOT EXISTS
			(SELECT 1 FROM check_runs c WHERE c.project_id = p.id AND c.session_id = ?1 AND c.repo = ?3 AND
			c.head = ?4 AND c.started_at = ?6)
		ON CONFLICT (session_id, seq) DO NOTHING RETURNING id`,
		r.SessionID, r.Seq, r.Repo, r.Head, r.Dirty, store.Format(r.StartedAt), store.Format(r.EndedAt),
		string(r.Result), string(steps), r.ProjectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, tx.Rollback() // there already, or no project: nothing to add
	}
	if err != nil {
		return false, err
	}
	for _, f := range failed {
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO check_failures (run_id, step, scope, name)
			VALUES (?, ?, ?, ?)`, id, f.Step, f.Scope, f.Name); err != nil {
			return false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM check_runs WHERE project_id = ?1 AND id NOT IN
		(SELECT id FROM check_runs WHERE project_id = ?1 ORDER BY started_at DESC, id DESC LIMIT ?2)`,
		r.ProjectID, keep); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Project implements Store.
func (s SQL) Project(ctx context.Context, projectID string) (name, dir string, ok bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT name, dir FROM projects WHERE id = ?`, projectID).Scan(&name, &dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return name, dir, err == nil && dir != "", err
}

// HasProject implements Store.
func (s SQL) HasProject(ctx context.Context, projectID string) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE id = ?`, projectID).Scan(&n)
	return n > 0, err
}

// Runs implements Store.
func (s SQL) Runs(ctx context.Context, projectID string) ([]Run, map[int64][]Failure, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, session_id, seq, repo, head, dirty, started_at, ended_at, result,
		steps FROM check_runs WHERE project_id = ? ORDER BY started_at, id`, projectID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	var runs []Run
	for rows.Next() {
		r := Run{ProjectID: projectID}
		var started, ended, result, steps string
		if err := rows.Scan(&r.ID, &r.SessionID, &r.Seq, &r.Repo, &r.Head, &r.Dirty, &started, &ended, &result,
			&steps); err != nil {
			return nil, nil, err
		}
		r.StartedAt, r.EndedAt, r.Result = store.Parse(started), store.Parse(ended), event.CheckResult(result)
		if err := json.Unmarshal([]byte(steps), &r.Steps); err != nil {
			return nil, nil, err
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	frows, err := s.DB.QueryContext(ctx, `SELECT f.run_id, f.step, f.scope, f.name FROM check_failures f
		JOIN check_runs r ON r.id = f.run_id WHERE r.project_id = ? ORDER BY f.run_id, f.rowid`, projectID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = frows.Close() }()
	failed := map[int64][]Failure{}
	for frows.Next() {
		var f Failure
		if err := frows.Scan(&f.RunID, &f.Step, &f.Scope, &f.Name); err != nil {
			return nil, nil, err
		}
		failed[f.RunID] = append(failed[f.RunID], f)
	}
	return runs, failed, frows.Err()
}
