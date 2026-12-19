package projects

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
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
	err := sc.Scan(&p.ID, &p.Name, &p.Dir, &p.DefaultModel, &p.Color, &p.Kind, &created, &updated)
	p.CreatedAt, p.UpdatedAt = store.Parse(created), store.Parse(updated)
	return p, err
}

// List implements Store, oldest first.
func (s SQL) List(ctx context.Context) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, dir, default_model, color, kind, created_at, updated_at
		FROM projects ORDER BY created_at, id`)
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
	p, err := scanProject(s.DB.QueryRowContext(ctx, `SELECT id, name, dir, default_model, color, kind, created_at,
		updated_at FROM projects WHERE id = ?`, id))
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

// Create implements Store: the project and its repositories in one transaction. An empty kind is stored as standard.
func (s SQL) Create(ctx context.Context, p Project, repos []Repo) error {
	if p.Kind == "" {
		p.Kind = string(apitypes.ProjectKindStandard)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, dir, kind) VALUES (?, ?, ?, ?)`,
		p.ID, p.Name, p.Dir, p.Kind); err != nil {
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
	}{{"name", p.Name}, {"default_model", p.DefaultModel}, {"color", p.Color}, {"kind", p.Kind}} {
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

// Delete implements Store: the project's archived sessions first, then the project with its repositories (the one
// sandbox is no project's and stays), in one transaction. Sessions go first, so a session worktree's ON DELETE
// RESTRICT on its repository never depends on the order in which the cascade visits the child tables. A session not
// archived left over (made after the caller counted) rolls everything back: it would otherwise vanish without its
// session.removed. The Cleanup commits with the rows, so the sandbox's work is never left without a record of it.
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
	return textColumn(ctx, tx, `SELECT id FROM sessions WHERE project_id = ? ORDER BY id`, projectID)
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

// ByRepoFullName implements Store.
func (s SQL) ByRepoFullName(ctx context.Context, fullName string) (Project, Repo, error) {
	var p Project
	var r Repo
	var pc, pu, rc string
	err := s.DB.QueryRowContext(ctx, `SELECT p.id, p.name, p.dir, p.default_model, p.color, p.kind, p.created_at,
		p.updated_at, r.id, r.project_id, r.full_name, r.default_branch, r.position, r.setup_hash, r.setup_attempt,
		r.setup_status, r.created_at
		FROM project_repos r JOIN projects p ON p.id = r.project_id
		WHERE r.full_name = ? COLLATE NOCASE AND p.kind <> 'scratch'
		ORDER BY p.created_at, p.id LIMIT 1`, fullName).Scan(&p.ID, &p.Name, &p.Dir, &p.DefaultModel, &p.Color,
		&p.Kind, &pc, &pu, &r.ID, &r.ProjectID, &r.FullName, &r.DefaultBranch, &r.Position, &r.SetupHash,
		&r.SetupAttempt, &r.SetupStatus, &rc)
	p.CreatedAt, p.UpdatedAt = store.Parse(pc), store.Parse(pu)
	r.CreatedAt = store.Parse(rc)
	return p, r, notFound(err, "repo "+fullName)
}

// AddRepo implements Store, last in order; a scratch project becomes standard in the same transaction.
func (s SQL) AddRepo(ctx context.Context, r Repo) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_repos (id, project_id, full_name, default_branch, position)
		VALUES (?, ?, ?, ?, (SELECT coalesce(max(position), -1) + 1 FROM project_repos WHERE project_id = ?))`,
		r.ID, r.ProjectID, r.FullName, r.DefaultBranch, r.ProjectID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE projects SET kind = 'standard', updated_at = ? WHERE id = ? AND kind = 'scratch'`,
		store.Format(nowFunc()), r.ProjectID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRepoSetup implements Store.
func (s SQL) SetRepoSetup(ctx context.Context, id, hash string, attempt int, status string) error {
	return s.exec(ctx, "repo "+id, `UPDATE project_repos SET setup_hash = ?, setup_attempt = ?, setup_status = ?
		WHERE id = ?`, hash, attempt, status, id)
}

// RemoveRepo implements Store: the archived sessions with a worktree of the repository first (their worktree rows
// cascade) with the archived sessions those started (their parent_id would go NULL: main sessions all
// at once) and the archived builds forked from them (works_in), then the repository, in one transaction. A worktree
// of an archived session a live one works in counts as in use. A worktree left over makes the repository's ON DELETE RESTRICT
// fail (a session made after the count: session creation does not wait for the caller): ErrRepoInUse, everything
// rolled back. The RepoCleanup commits with the rows, as a project's Cleanup does.
func (s SQL) RemoveRepo(ctx context.Context, projectID, repoID string) ([]string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var full, dir string
	if err := tx.QueryRowContext(ctx, `SELECT r.full_name, p.dir FROM project_repos r JOIN projects p ON p.id = r.project_id
		WHERE r.id = ? AND r.project_id = ?`, repoID, projectID).Scan(&full, &dir); err != nil {
		return nil, notFound(err, "repo "+repoID+" of project "+projectID)
	}
	// In use also by a live session working in an archived one's worktree (works_in: a build forked from its spec): its
	// rows would go with the archived one's.
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM session_worktrees w JOIN sessions s ON s.id = w.session_id
		WHERE w.repo_id = ? AND (s.archived_at IS NULL
			OR EXISTS (SELECT 1 FROM sessions f WHERE f.works_in = s.id AND f.archived_at IS NULL))`, repoID).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, fmt.Errorf("%w: repo %s has %d", ErrRepoInUse, repoID, n)
	}
	// With each one the sessions working in its directory: those it started, and a build forked from it, which would
	// otherwise be left working in no directory (works_in NULL).
	ids, err := textColumn(ctx, tx, `SELECT DISTINCT s.id FROM session_worktrees w JOIN sessions p ON p.id = w.session_id
		JOIN sessions s ON s.id = p.id OR s.parent_id = p.id OR s.works_in = p.id
		WHERE w.repo_id = ? AND p.archived_at IS NOT NULL AND s.archived_at IS NOT NULL ORDER BY s.id`, repoID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	// A directory flowd would refuse names nothing it made: no record (a project made before projects had one).
	if _, ok := layout.RepoDir(full); ok && layout.ValidProjectDir(dir) {
		b, err := json.Marshal(ids)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO repo_cleanups (id, project_dir, repo, session_ids)
			VALUES (?, ?, ?, ?)`, store.NewID(), dir, full, string(b)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_repos WHERE id = ?`, repoID); err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return nil, fmt.Errorf("%w: repo %s: %w", ErrRepoInUse, repoID, err)
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return nil, fmt.Errorf("%w: repo %s: %w", ErrRepoInUse, repoID, err)
		}
		return nil, err
	}
	return ids, nil
}

// textColumn is a query's one text column ([] for no rows).
func textColumn(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ArchivedSessions implements Store in one grouped query.
func (s SQL) ArchivedSessions(ctx context.Context, projectID string) (map[string]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT w.repo_id, count(DISTINCT s.id) FROM session_worktrees w
		JOIN sessions p ON p.id = w.session_id JOIN sessions s ON s.id = p.id OR s.parent_id = p.id OR s.works_in = p.id
		WHERE p.project_id = ? AND p.archived_at IS NOT NULL AND s.archived_at IS NOT NULL GROUP BY w.repo_id`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// RepoCleanups implements Store. A record whose session ids do not read as a JSON array fails the call, as in
// Cleanups.
func (s SQL) RepoCleanups(ctx context.Context) ([]RepoCleanup, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, project_dir, repo, session_ids, attempt, created_at FROM repo_cleanups
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RepoCleanup
	for rows.Next() {
		var c RepoCleanup
		var ids, created string
		if err := rows.Scan(&c.ID, &c.Dir, &c.Repo, &ids, &c.Attempt, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &c.SessionIDs); err != nil {
			return nil, fmt.Errorf("repo cleanup %s: session ids: %w", c.ID, err)
		}
		c.CreatedAt = store.Parse(created)
		out = append(out, c)
	}
	return out, rows.Err()
}

// RepoCleanupAttempt implements Store.
func (s SQL) RepoCleanupAttempt(ctx context.Context, id string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `UPDATE repo_cleanups SET attempt = attempt + 1 WHERE id = ? RETURNING attempt`,
		id).Scan(&n)
	return n, notFound(err, "repo cleanup "+id)
}

// RepoCleanupDone implements Store.
func (s SQL) RepoCleanupDone(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM repo_cleanups WHERE id = ?`, id)
	return err
}
