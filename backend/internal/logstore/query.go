package logstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/store"
)

// Query selects a page of stored records. Zero fields do not filter.
type Query struct {
	// Before and After bound the ids, exclusive.
	Before, After int64
	// Limit is the page size; at least 1.
	Limit int
	// MinLevel is a stored level name (INFO, WARN, ERROR): that one and above.
	MinLevel string
	// Area, Project, Sandbox and Session match exactly.
	Area, Project, Sandbox, Session string
	// Q is a substring of the message or an attr value, any case.
	Q string
}

// levelsFrom are the stored level names from min up; nil for an unknown min.
func levelsFrom(min string) []string {
	all := []string{"INFO", "WARN", "ERROR"}
	for i, l := range all {
		if l == min {
			return all[i:]
		}
	}
	return nil
}

// List returns the records q selects, at most q.Limit, and whether more exist beyond them. Without q.After the page
// is the newest records, newest first, and more means older ones exist. With q.After it is the oldest records past
// After, oldest first, and more means newer ones remain: a client catching up pages forward from the last id it got
// until more is false, and no record in a gap larger than Limit is skipped. Before Attach the page is empty.
func (s *Store) List(ctx context.Context, q Query) ([]Record, bool, error) {
	db := s.db.Load()
	if db == nil {
		return nil, false, nil
	}
	limit := max(q.Limit, 1)
	var where []string
	var args []any
	add := func(cond string, a ...any) {
		where = append(where, cond)
		args = append(args, a...)
	}
	if q.Before > 0 {
		add("id < ?", q.Before)
	}
	if q.After > 0 {
		add("id > ?", q.After)
	}
	if q.MinLevel != "" {
		ls := levelsFrom(q.MinLevel)
		if ls == nil {
			return nil, false, fmt.Errorf("logstore: unknown level %q", q.MinLevel)
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(ls)), ",")
		a := make([]any, len(ls))
		for i, l := range ls {
			a[i] = l
		}
		add("level IN ("+marks+")", a...)
	}
	for _, c := range []struct{ col, v string }{{"area", q.Area}, {"project", q.Project}, {"sandbox", q.Sandbox},
		{"session", q.Session}} {
		if c.v != "" {
			add(c.col+" = ?", c.v)
		}
	}
	if q.Q != "" {
		// The attr values as json_each decodes them: the stored JSON text escapes quotes and backslashes, which a
		// match on it would miss.
		add(`(instr(lower(msg), lower(?)) > 0 OR EXISTS (SELECT 1 FROM json_each(attrs)
			WHERE instr(lower(value), lower(?)) > 0))`, q.Q, q.Q)
	}
	query := `SELECT id, at, level, area, msg, attrs, project, sandbox, session FROM log_records`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ") //nolint:gosec // G202: fixed clauses, values are ? args
	}
	if q.After > 0 {
		query += " ORDER BY id ASC LIMIT ?"
	} else {
		query += " ORDER BY id DESC LIMIT ?"
	}
	args = append(args, limit+1)
	rs, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rs.Close() }()
	out := make([]Record, 0, min(limit+1, 64))
	for rs.Next() {
		var r Record
		var at, attrs string
		var project, sandbox, session sql.NullString
		if err := rs.Scan(&r.ID, &at, &r.Level, &r.Area, &r.Msg, &attrs, &project, &sandbox, &session); err != nil {
			return nil, false, err
		}
		r.At = store.Parse(at)
		r.Attrs = map[string]string{}
		if attrs != "" {
			if err := json.Unmarshal([]byte(attrs), &r.Attrs); err != nil {
				return nil, false, fmt.Errorf("logstore: record %d attrs: %w", r.ID, err)
			}
		}
		r.Project, r.Sandbox, r.Session = stringPtr(project), stringPtr(sandbox), stringPtr(session)
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

func stringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}
