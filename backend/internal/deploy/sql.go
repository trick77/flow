package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ncruces/go-sqlite3"

	"github.com/trick77/flow/internal/store"
)

// Store keeps the registered deploy servers.
type Store interface {
	// List is every server, by name.
	List(ctx context.Context) ([]Server, error)
	// Get is one server; false when there is none.
	Get(ctx context.Context, id string) (Server, bool, error)
	// Create adds one; ErrNameTaken when its name is in use.
	Create(ctx context.Context, s Server) error
	// Delete removes one; false when there was none.
	Delete(ctx context.Context, id string) (bool, error)
}

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

const columns = `id, name, url, token, created_at, updated_at`

func scan(sc interface{ Scan(...any) error }) (Server, error) {
	var s Server
	var created, updated string
	err := sc.Scan(&s.ID, &s.Name, &s.URL, &s.Token, &created, &updated)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, err
}

// List implements Store.
func (s SQL) List(ctx context.Context) ([]Server, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM deploy_servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Server
	for rows.Next() {
		sv, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

// Get implements Store.
func (s SQL) Get(ctx context.Context, id string) (Server, bool, error) {
	sv, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM deploy_servers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, false, nil
	}
	return sv, err == nil, err
}

// Create implements Store.
func (s SQL) Create(ctx context.Context, sv Server) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO deploy_servers (`+columns+`) VALUES (?, ?, ?, ?, ?, ?)`,
		sv.ID, sv.Name, sv.URL, sv.Token, store.Format(sv.CreatedAt), store.Format(sv.UpdatedAt))
	if errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) {
		return ErrNameTaken
	}
	return err
}

// Delete implements Store.
func (s SQL) Delete(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM deploy_servers WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
