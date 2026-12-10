package ideas

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

const columns = `id, project_id, text, created_at, done_at`

func scan(sc interface{ Scan(...any) error }) (Idea, error) {
	var i Idea
	var created string
	var done sql.NullString
	err := sc.Scan(&i.ID, &i.ProjectID, &i.Text, &created, &done)
	i.CreatedAt, i.DoneAt = store.Parse(created), store.ParseNull(done)
	return i, err
}

// HasProject implements Store.
func (s SQL) HasProject(ctx context.Context, projectID string) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE id = ?`, projectID).Scan(&n)
	return n > 0, err
}

// Insert implements Store. The project's existence is part of the statement: a project deleted since HasProject
// inserts nothing instead of failing on the foreign key.
func (s SQL) Insert(ctx context.Context, i Idea) error {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO project_ideas (`+columns+`)
		SELECT ?, id, ?, ?, ? FROM projects WHERE id = ?`,
		i.ID, i.Text, store.Format(i.CreatedAt), store.Null(i.DoneAt), i.ProjectID)
	if err != nil {
		return err
	}
	return affected(res)
}

// List implements Store, newest first.
func (s SQL) List(ctx context.Context, projectID string) ([]Idea, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM project_ideas WHERE project_id = ?
		ORDER BY created_at DESC, id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Idea
	for rows.Next() {
		i, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Update implements Store. One statement that writes only what was sent: two requests on one idea, one for its text
// and one for its state, cannot undo each other with a row read before the other's write.
func (s SQL) Update(ctx context.Context, id string, text *string, done *bool, at time.Time) (Idea, error) {
	var newText, state any
	if text != nil {
		newText = *text
	}
	if done != nil {
		state = *done
	}
	i, err := scan(s.DB.QueryRowContext(ctx, `UPDATE project_ideas SET
			text = COALESCE(?1, text),
			done_at = CASE WHEN ?2 IS NULL THEN done_at WHEN ?2 THEN COALESCE(done_at, ?3) END
		WHERE id = ?4 RETURNING `+columns, newText, state, store.Format(at), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Idea{}, ErrNotFound
	}
	return i, err
}

// Delete implements Store.
func (s SQL) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM project_ideas WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// affected is ErrNotFound for a statement that touched no row.
func affected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
