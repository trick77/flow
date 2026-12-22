package decisions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/trick77/flow/internal/store"
)

// Store keeps the decisions.
type Store interface {
	// Ask records d as pending: added false when the event already asked it, or its project is gone.
	Ask(ctx context.Context, d Decision) (id int64, added bool, err error)
	// Answer records the answer of a pending decision.
	Answer(ctx context.Context, d Decision) error
	// Fail marks a pending decision failed with class.
	Fail(ctx context.Context, id int64, class string, at time.Time) error
	// List returns the newest decisions, at most limit.
	List(ctx context.Context, limit int) ([]Decision, error)
	// Forget blanks the input of decisions asked before before, returning how many.
	Forget(ctx context.Context, before time.Time) (int64, error)
	// Interrupt marks every pending decision failed, class interrupted: an earlier process asked it.
	Interrupt(ctx context.Context, at time.Time) (int64, error)
}

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

// Ask implements Store. The project's existence is part of the statement: a project deleted meanwhile adds nothing.
func (s SQL) Ask(ctx context.Context, d Decision) (int64, bool, error) {
	var id int64
	err := s.DB.QueryRowContext(ctx, `INSERT INTO course_decisions
			(project_id, session_id, seq, kind, state, input, asked_at)
		SELECT id, ?, ?, ?, 'pending', ?, ? FROM projects WHERE id = ?
		ON CONFLICT (session_id, seq) DO NOTHING RETURNING id`,
		d.SessionID, d.Seq, d.Kind, d.Input, store.Format(d.AskedAt), d.ProjectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// Answer implements Store.
func (s SQL) Answer(ctx context.Context, d Decision) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE course_decisions SET state = 'answered', probability = ?, refused = ?,
		answered_at = ? WHERE id = ? AND state = 'pending'`, d.Probability, d.Refused, store.Null(d.AnsweredAt), d.ID)
	return err
}

// Fail implements Store.
func (s SQL) Fail(ctx context.Context, id int64, class string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE course_decisions SET state = 'failed', error_class = ?, answered_at = ?
		WHERE id = ? AND state = 'pending'`, class, store.Format(at), id)
	return err
}

// Forget implements Store.
func (s SQL) Forget(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE course_decisions SET input = '' WHERE input != '' AND asked_at < ?`,
		store.Format(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Interrupt implements Store.
func (s SQL) Interrupt(ctx context.Context, at time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE course_decisions SET state = 'failed', error_class = 'interrupted',
		answered_at = ? WHERE state = 'pending'`, store.Format(at))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// List implements Store.
func (s SQL) List(ctx context.Context, limit int) ([]Decision, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, project_id, session_id, seq, kind, state, input, error_class,
			probability, refused, asked_at, answered_at
		FROM course_decisions ORDER BY asked_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Decision
	for rows.Next() {
		var d Decision
		var asked string
		var answered sql.NullString
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.SessionID, &d.Seq, &d.Kind, &d.State, &d.Input, &d.ErrorClass,
			&d.Probability, &d.Refused, &asked, &answered); err != nil {
			return nil, err
		}
		d.AskedAt, d.AnsweredAt = store.Parse(asked), store.ParseNull(answered)
		out = append(out, d)
	}
	return out, rows.Err()
}
