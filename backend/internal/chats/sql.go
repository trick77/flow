package chats

import (
	"context"
	"database/sql"
	"errors"

	"github.com/trick77/flow/internal/store"
)

// SQL is the store of chats on Flow's database.
type SQL struct{ DB *sql.DB }

// ErrNotFound is the store's answer for a missing row.
var ErrNotFound = errors.New("chats: not found")

const columns = `id, title, created_at, updated_at, running, failed, followed_seq, answered_seq, seen_seq, removed_at`

func scan(sc interface{ Scan(...any) error }) (Chat, error) {
	var c Chat
	var created, updated string
	var removed sql.NullString
	err := sc.Scan(&c.ID, &c.Title, &created, &updated, &c.Running, &c.Failed,
		&c.FollowedSeq, &c.AnsweredSeq, &c.SeenSeq, &removed)
	c.CreatedAt, c.UpdatedAt = store.Parse(created), store.Parse(updated)
	c.RemovedAt = store.ParseNull(removed)
	return c, err
}

// Unread reports whether an answer arrived after the owner last saw the chat.
func (c Chat) Unread() bool { return c.AnsweredSeq > c.SeenSeq }

// Insert adds one chat.
func (s SQL) Insert(ctx context.Context, c Chat) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO chats (`+columns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Title, store.Format(c.CreatedAt), store.Format(c.UpdatedAt), c.Running, c.Failed,
		c.FollowedSeq, c.AnsweredSeq, c.SeenSeq, store.Null(c.RemovedAt))
	return err
}

// Get reads one chat; a removed one is not found.
func (s SQL) Get(ctx context.Context, id string) (Chat, error) {
	c, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM chats WHERE id = ? AND removed_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrNotFound
	}
	return c, err
}

// List reads the live chats, newest first (updated_at, ties by id), at most limit.
func (s SQL) List(ctx context.Context, limit int) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE removed_at IS NULL
		ORDER BY updated_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Running reads the live chats an answer is being produced for.
func (s SQL) Running(ctx context.Context) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE running = 1 AND removed_at IS NULL
		ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Removed reads the chats waiting for their sandbox cleanup, the longest removed first.
func (s SQL) Removed(ctx context.Context) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE removed_at IS NOT NULL
		ORDER BY removed_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Update writes the chat's mutable fields by id, ErrNotFound when there is none.
func (s SQL) Update(ctx context.Context, c Chat) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET title = ?, updated_at = ?, running = ?, failed = ?,
		followed_seq = ?, answered_seq = ?, seen_seq = ?, removed_at = ? WHERE id = ?`,
		c.Title, store.Format(c.UpdatedAt), c.Running, c.Failed,
		c.FollowedSeq, c.AnsweredSeq, c.SeenSeq, store.Null(c.RemovedAt), c.ID)
	if err != nil {
		return err
	}
	return affected(res)
}

// Delete removes one chat, ErrNotFound when there is none.
func (s SQL) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM chats WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return affected(res)
}

func scanAll(rows *sql.Rows) ([]Chat, error) {
	var out []Chat
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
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
