package mcpservers

import (
	"cmp"
	"context"
	"database/sql"
	"errors"

	"github.com/ncruces/go-sqlite3"

	"github.com/trick77/flow/internal/store"
)

// Store keeps the MCP servers, their headers and where each is active.
type Store interface {
	// List is every server with its headers, by name.
	List(ctx context.Context) ([]Server, error)
	// Get is one server with its headers; false when there is none.
	Get(ctx context.Context, id string) (Server, bool, error)
	// Create adds a server and its headers at once; ErrNameTaken when its name is in use in any case.
	Create(ctx context.Context, s Server) error
	// Update sets a server's name, URL and update time and replaces its headers, at once; false when there is none,
	// ErrNameTaken when the new name is another's in any case.
	Update(ctx context.Context, s Server) (bool, error)
	// Delete removes a server, its headers and its activations; false when there was none.
	Delete(ctx context.Context, id string) (bool, error)
	// Activate makes a server active in a project; again is no change. ErrNotFound when either is not there.
	Activate(ctx context.Context, projectID, serverID string) error
	// Deactivate makes it inactive there; one that was not active is no change.
	Deactivate(ctx context.Context, projectID, serverID string) error
	// ActiveIDs is every project with at least one active server: project id → server ids, sorted.
	ActiveIDs(ctx context.Context) (map[string][]string, error)
	// ActiveForProject is the servers active in a project with their headers, by name.
	ActiveForProject(ctx context.Context, projectID string) ([]Server, error)
}

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

const columns = `id, name, url, created_at, updated_at`

func scan(sc interface{ Scan(...any) error }) (Server, error) {
	var s Server
	var created, updated string
	err := sc.Scan(&s.ID, &s.Name, &s.URL, &created, &updated)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, err
}

// servers reads the servers query selects (columns, prefixed by table where it joins) with their headers.
func (s SQL) servers(ctx context.Context, query string, args ...any) ([]Server, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []Server
	for rows.Next() {
		sv, err := scan(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, sv)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Headers, err = s.headers(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// headers is a server's headers in the order they were stored (rowid: Create and Update insert them in order).
func (s SQL) headers(ctx context.Context, serverID string) ([]Header, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT server_id, name, value, sensitive FROM mcp_server_headers
		WHERE server_id = ? ORDER BY rowid`, serverID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Header
	for rows.Next() {
		var h Header
		if err := rows.Scan(&h.ServerID, &h.Name, &h.Value, &h.Sensitive); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// List implements Store.
func (s SQL) List(ctx context.Context) ([]Server, error) {
	return s.servers(ctx, `SELECT `+columns+` FROM mcp_servers ORDER BY lower(name)`)
}

// Get implements Store.
func (s SQL) Get(ctx context.Context, id string) (Server, bool, error) {
	list, err := s.servers(ctx, `SELECT `+columns+` FROM mcp_servers WHERE id = ?`, id)
	if err != nil || len(list) == 0 {
		return Server{}, false, err
	}
	return list[0], true, nil
}

func insertHeaders(ctx context.Context, tx *sql.Tx, serverID string, hs []Header) error {
	for _, h := range hs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_server_headers (server_id, name, value, sensitive)
			VALUES (?, ?, ?, ?)`, serverID, h.Name, h.Value, h.Sensitive); err != nil {
			return err
		}
	}
	return nil
}

// Create implements Store.
func (s SQL) Create(ctx context.Context, sv Server) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The column's UNIQUE compares case-sensitively; sessions get the name lower-cased, so the insert itself skips a
	// name taken in any case (lower() folds ASCII, all a name may hold) and a save racing Service.nameFree is refused.
	res, err := tx.ExecContext(ctx, `INSERT INTO mcp_servers (`+columns+`) SELECT ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM mcp_servers WHERE lower(name) = lower(?))`,
		sv.ID, sv.Name, sv.URL, store.Format(sv.CreatedAt), store.Format(sv.UpdatedAt), sv.Name)
	if errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) {
		return ErrNameTaken
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, ErrNameTaken)
	}
	if err := insertHeaders(ctx, tx, sv.ID, sv.Headers); err != nil {
		return err
	}
	return tx.Commit()
}

// Update implements Store.
func (s SQL) Update(ctx context.Context, sv Server) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// As in Create: a name another server has in any case is taken; the server's own, in another case, is not.
	res, err := tx.ExecContext(ctx, `UPDATE mcp_servers SET name = ?, url = ?, updated_at = ? WHERE id = ?
		AND NOT EXISTS (SELECT 1 FROM mcp_servers WHERE lower(name) = lower(?) AND id <> ?)`,
		sv.Name, sv.URL, store.Format(sv.UpdatedAt), sv.ID, sv.Name, sv.ID)
	if errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) {
		return false, ErrNameTaken
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 { // no such server, or the name is taken: only the first finds no row by id
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers WHERE id = ?`, sv.ID).Scan(&found); err != nil {
			return false, err
		}
		if found > 0 {
			return false, ErrNameTaken
		}
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_server_headers WHERE server_id = ?`, sv.ID); err != nil {
		return false, err
	}
	if err := insertHeaders(ctx, tx, sv.ID, sv.Headers); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Delete implements Store.
func (s SQL) Delete(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM mcp_servers WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Activate implements Store. Both rows are looked for in the insert's transaction: a project or server deleted
// meanwhile answers ErrNotFound, not a foreign key error.
func (s SQL) Activate(ctx context.Context, projectID, serverID string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM projects WHERE id = ?)
		+ (SELECT count(*) FROM mcp_servers WHERE id = ?)`, projectID, serverID).Scan(&n); err != nil {
		return err
	}
	if n != 2 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_mcp_servers (project_id, server_id) VALUES (?, ?)
		ON CONFLICT DO NOTHING`, projectID, serverID); err != nil {
		return err
	}
	return tx.Commit()
}

// Deactivate implements Store.
func (s SQL) Deactivate(ctx context.Context, projectID, serverID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM project_mcp_servers WHERE project_id = ? AND server_id = ?`,
		projectID, serverID)
	return err
}

// ActiveIDs implements Store.
func (s SQL) ActiveIDs(ctx context.Context) (map[string][]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT project_id, server_id FROM project_mcp_servers
		ORDER BY project_id, server_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var p ProjectServer
		if err := rows.Scan(&p.ProjectID, &p.ServerID); err != nil {
			return nil, err
		}
		out[p.ProjectID] = append(out[p.ProjectID], p.ServerID)
	}
	return out, rows.Err()
}

// ActiveForProject implements Store.
func (s SQL) ActiveForProject(ctx context.Context, projectID string) ([]Server, error) {
	return s.servers(ctx, `SELECT m.id, m.name, m.url, m.created_at, m.updated_at FROM mcp_servers m
		JOIN project_mcp_servers p ON p.server_id = m.id WHERE p.project_id = ? ORDER BY lower(m.name)`, projectID)
}
