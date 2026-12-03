package apitokens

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

const columns = `id, name, hash, prefix, created_at, expires_at, last_used_at`

func scan(sc interface{ Scan(...any) error }) (Token, error) {
	var t Token
	var created string
	var expires, used sql.NullString
	err := sc.Scan(&t.ID, &t.Name, &t.Hash, &t.Prefix, &created, &expires, &used)
	t.CreatedAt, t.ExpiresAt, t.LastUsedAt = store.Parse(created), store.ParseNull(expires), store.ParseNull(used)
	return t, err
}

// Insert implements Store.
func (s SQL) Insert(ctx context.Context, t Token) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO api_tokens (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Hash, t.Prefix, store.Format(t.CreatedAt), store.Null(t.ExpiresAt), store.Null(t.LastUsedAt))
	return err
}

// List implements Store, newest first.
func (s SQL) List(ctx context.Context) ([]Token, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM api_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Token
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ByHash implements Store.
func (s SQL) ByHash(ctx context.Context, hash string) (Token, error) {
	t, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM api_tokens WHERE hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	return t, err
}

// Touch implements Store.
func (s SQL) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, store.Format(at), id)
	return err
}

// Delete implements Store.
func (s SQL) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
