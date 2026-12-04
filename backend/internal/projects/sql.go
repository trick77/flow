package projects

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

func notFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

func scanProject(sc interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var created, updated string
	err := sc.Scan(&p.ID, &p.Name, &p.Dir, &p.DefaultModel, &p.Color, &created, &updated)
	p.CreatedAt, p.UpdatedAt = store.Parse(created), store.Parse(updated)
	return p, err
}

// List implements Store, oldest first.
func (s SQL) List(ctx context.Context) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, dir, default_model, color, created_at, updated_at FROM projects
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Get implements Store.
func (s SQL) Get(ctx context.Context, id string) (Project, error) {
	p, err := scanProject(s.DB.QueryRowContext(ctx, `SELECT id, name, dir, default_model, color, created_at, updated_at
		FROM projects WHERE id = ?`, id))
	return p, notFound(err, "project "+id)
}

// FillDirs gives every project without a directory (made before projects had one) its layout.ProjectDir. Run once at
// Flow's start, before anything reaches a sandbox.
func (s SQL) FillDirs(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name FROM projects WHERE dir = ''`)
	if err != nil {
		return err
	}
	type row struct{ id, name string }
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name); err != nil {
			_ = rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, r := range todo {
		if _, err := s.DB.ExecContext(ctx, `UPDATE projects SET dir = ? WHERE id = ? AND dir = ''`,
			layout.ProjectDir(r.name, r.id), r.id); err != nil {
			return fmt.Errorf("project %s: %w", r.id, err)
		}
	}
	return nil
}

// Create implements Store: the project and its repositories in one transaction.
func (s SQL) Create(ctx context.Context, p Project, repos []Repo) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, dir) VALUES (?, ?, ?)`, p.ID, p.Name, p.Dir); err != nil {
		return err
	}
	for i, r := range repos {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_repos (id, project_id, full_name, default_branch, position)
			VALUES (?, ?, ?, ?, ?)`, r.ID, p.ID, r.FullName, r.DefaultBranch, i); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Update implements Store: the set fields in one statement.
func (s SQL) Update(ctx context.Context, id string, p Patch) error {
	var sets []string
	var args []any
	for _, f := range []struct {
		col string
		v   *string
	}{{"name", p.Name}, {"default_model", p.DefaultModel}, {"color", p.Color}} {
		if f.v != nil {
			sets, args = append(sets, f.col+" = ?"), append(args, *f.v)
		}
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, store.Format(nowFunc()), id)
	// Only constant column names are joined; every value is a parameter.
	return s.exec(ctx, "project "+id, `UPDATE projects SET `+strings.Join(sets, ", ")+`, updated_at = ? WHERE id = ?`, //nolint:gosec // see above
		args...)
}

// Delete implements Store: the project's archived sessions first, then the project with its repositories (and its
// legacy_sandboxes row, by cascade; the one sandbox is no project's and stays), in one transaction. Sessions go first, so a session worktree's ON DELETE RESTRICT on its repository never
// depends on the order in which the cascade visits the child tables. A session not archived left over (made after
// the caller counted) rolls everything back: it would otherwise vanish without its session.removed. The Cleanup
// commits with the rows, so the sandbox's work is never left without a record of it.
func (s SQL) Delete(ctx context.Context, id string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var dir string
	if err := tx.QueryRowContext(ctx, `SELECT dir FROM projects WHERE id = ?`, id).Scan(&dir); err != nil {
		return notFound(err, "project "+id)
	}
	ids, err := sessionIDs(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE project_id = ? AND archived_at IS NOT NULL`, id); err != nil {
		return err
	}
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE project_id = ?`, id).Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return fmt.Errorf("%w: project %s has %d", ErrHasSessions, id, open)
	}
	// A directory flowd would refuse names nothing it made: no record (a project made before projects had one).
	if layout.ValidProjectDir(dir) {
		b, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_cleanups (project_dir, session_ids) VALUES (?, ?)`,
			dir, string(b)); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	return tx.Commit()
}

// sessionIDs are all of a project's session ids, archived or not ([] for none).
func sessionIDs(ctx context.Context, tx *sql.Tx, projectID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM sessions WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Cleanups implements Store. A record whose session ids do not read as a JSON array fails the call: flowd would
// otherwise leave those sessions' work behind unnoticed.
func (s SQL) Cleanups(ctx context.Context) ([]Cleanup, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT project_dir, session_ids, attempt, created_at FROM project_cleanups
		ORDER BY created_at, project_dir`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Cleanup
	for rows.Next() {
		var c Cleanup
		var ids, created string
		if err := rows.Scan(&c.Dir, &ids, &c.Attempt, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &c.SessionIDs); err != nil {
			return nil, fmt.Errorf("cleanup %s: session ids: %w", c.Dir, err)
		}
		c.CreatedAt = store.Parse(created)
		out = append(out, c)
	}
	return out, rows.Err()
}

// CleanupAttempt implements Store.
func (s SQL) CleanupAttempt(ctx context.Context, dir string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `UPDATE project_cleanups SET attempt = attempt + 1 WHERE project_dir = ?
		RETURNING attempt`, dir).Scan(&n)
	return n, notFound(err, "cleanup "+dir)
}

// CleanupDone implements Store.
func (s SQL) CleanupDone(ctx context.Context, dir string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM project_cleanups WHERE project_dir = ?`, dir)
	return err
}

func (s SQL) exec(ctx context.Context, what, q string, args ...any) error {
	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return nil
}

const repoCols = `id, project_id, full_name, default_branch, position, setup_hash, setup_attempt, setup_status,
	created_at`

func scanRepo(sc interface{ Scan(...any) error }) (Repo, error) {
	var r Repo
	var created string
	err := sc.Scan(&r.ID, &r.ProjectID, &r.FullName, &r.DefaultBranch, &r.Position, &r.SetupHash, &r.SetupAttempt,
		&r.SetupStatus, &created)
	r.CreatedAt = store.Parse(created)
	return r, err
}

// Repos implements Store, in their order.
func (s SQL) Repos(ctx context.Context, projectID string) ([]Repo, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+repoCols+` FROM project_repos WHERE project_id = ? ORDER BY position, id`,
		projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Repo
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Repo implements Store.
func (s SQL) Repo(ctx context.Context, id string) (Repo, error) {
	r, err := scanRepo(s.DB.QueryRowContext(ctx, `SELECT `+repoCols+` FROM project_repos WHERE id = ?`, id))
	return r, notFound(err, "repo "+id)
}

// AddRepo implements Store, last in order.
func (s SQL) AddRepo(ctx context.Context, r Repo) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO project_repos (id, project_id, full_name, default_branch, position)
		VALUES (?, ?, ?, ?, (SELECT coalesce(max(position), -1) + 1 FROM project_repos WHERE project_id = ?))`,
		r.ID, r.ProjectID, r.FullName, r.DefaultBranch, r.ProjectID)
	return err
}

// SetRepoSetup implements Store.
func (s SQL) SetRepoSetup(ctx context.Context, id, hash string, attempt int, status string) error {
	return s.exec(ctx, "repo "+id, `UPDATE project_repos SET setup_hash = ?, setup_attempt = ?, setup_status = ?
		WHERE id = ?`, hash, attempt, status, id)
}

// RemoveRepo implements Store.
func (s SQL) RemoveRepo(ctx context.Context, id string) error {
	return s.exec(ctx, "repo "+id, `DELETE FROM project_repos WHERE id = ?`, id)
}
