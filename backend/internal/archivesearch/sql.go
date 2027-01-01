package archivesearch

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/store"
)

// dueText is a session's text still to embed.
type dueText struct{ sessionID, text, hash string }

// due lists the archived sessions of projectID ("" for all projects) whose current text has no row of the current
// model, latest archived first. A session counts once its final recap pass is closed: until then its recap may still
// change. A text the endpoint refused has its row and is not due.
func (s *Service) due(ctx context.Context, projectID string) ([]dueText, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id, s.title, s.recap, coalesce(e.model, ''), coalesce(e.text_hash, '')
		FROM sessions s LEFT JOIN session_embeddings e ON e.session_id = s.id
		WHERE s.archived_at IS NOT NULL AND s.recap_closed = 1 AND (? = '' OR s.project_id = ?)
		ORDER BY s.archived_at DESC, s.id`, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []dueText
	for rows.Next() {
		var id, title, recap, model, hash string
		if err := rows.Scan(&id, &title, &recap, &model, &hash); err != nil {
			return nil, err
		}
		text := textOf(title, recap)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if h := hashOf(text); model != s.Model || hash != h {
			out = append(out, dueText{sessionID: id, text: text, hash: h})
		}
	}
	return out, rows.Err()
}

// open counts the archived sessions of projectID ("" for all projects) that due leaves out because their final recap
// pass is open and that no vector of the current model makes a hit meanwhile.
func (s *Service) open(ctx context.Context, projectID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM sessions s
		WHERE s.archived_at IS NOT NULL AND s.recap_closed = 0 AND (? = '' OR s.project_id = ?)
			AND NOT EXISTS (SELECT 1 FROM session_embeddings e
				WHERE e.session_id = s.id AND e.model = ? AND e.vector IS NOT NULL)`,
		projectID, projectID, s.Model).Scan(&n)
	return n, err
}

// embedded reports whether any session has a vector of the current model: the endpoint has taken a text before.
func (s *Service) embedded(ctx context.Context) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM session_embeddings
		WHERE model = ? AND vector IS NOT NULL)`, s.Model).Scan(&ok)
	return ok, err
}

// upsert keeps e as its session's only row. A session deleted while its text was out gets none, without an error.
func (s *Service) upsert(ctx context.Context, e Embedding) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO session_embeddings (session_id, model, text_hash, vector, embedded_at)
		SELECT id, ?, ?, ?, ? FROM sessions WHERE id = ?
		ON CONFLICT (session_id) DO UPDATE SET model = excluded.model, text_hash = excluded.text_hash,
			vector = excluded.vector, embedded_at = excluded.embedded_at`,
		e.Model, e.TextHash, e.Vector, store.Format(e.EmbeddedAt), e.SessionID)
	return err
}

// hits scores the archived sessions of projectID ("" for all projects) against query, best first. Only vectors of the
// current model count: two models' vectors do not compare. Nor do two lengths of one model's.
func (s *Service) hits(ctx context.Context, projectID string, query []float32) ([]Hit, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id, s.title, s.project_id, p.name, s.branch, s.recap, s.archived_at,
			s.log_dropped, e.vector
		FROM session_embeddings e JOIN sessions s ON s.id = e.session_id JOIN projects p ON p.id = s.project_id
		WHERE e.model = ? AND e.vector IS NOT NULL AND s.archived_at IS NOT NULL AND (? = '' OR s.project_id = ?)
		ORDER BY s.archived_at DESC, s.id`, s.Model, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Hit
	for rows.Next() {
		var h Hit
		var archived string
		var vector sql.RawBytes
		if err := rows.Scan(&h.SessionID, &h.Title, &h.ProjectID, &h.Project, &h.Branch, &h.Recap, &archived,
			&h.InHistory, &vector); err != nil {
			return nil, err
		}
		score, ok := dot(query, vector)
		if !ok {
			continue
		}
		h.Score, h.ArchivedAt = score, store.Parse(archived)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Stable: of two equal scores the session archived last comes first.
	slices.SortStableFunc(out, func(a, b Hit) int { return cmp.Compare(b.Score, a.Score) })
	return out, nil
}
