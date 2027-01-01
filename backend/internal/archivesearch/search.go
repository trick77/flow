package archivesearch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/redact"
)

// queryTimeout bounds the one call a search makes: someone waits for it.
const queryTimeout = 10 * time.Second

var (
	// ErrOff is Search on a nil *Service.
	ErrOff = errors.New("the search over archived sessions is off: no embeddings model is set up")
	// ErrEmptyQuery is a query of nothing but white space.
	ErrEmptyQuery = errors.New("the search query is empty")
)

// Hit is an archived session found.
type Hit struct {
	SessionID, Title, ProjectID string
	// Project is the project's name.
	Project, Branch string
	// Recap is the whole recap; the caller cuts it.
	Recap      string
	ArchivedAt time.Time
	// Score is the cosine similarity to the query.
	Score float32
	// InHistory: the session's log is dropped, its thread file is in the project's .history.
	InHistory bool
}

// Result is what a search found.
type Result struct {
	// Hits come best first.
	Hits []Hit
	// Pending counts the sessions in scope whose current text has no vector yet.
	Pending int
}

// Search embeds query and ranks the archived sessions of projectID ("" for all projects) by it, at most limit hits.
// There is no threshold: the weakest match is a hit too. nil *Service: ErrOff.
func (s *Service) Search(ctx context.Context, query, projectID string, limit int) (Result, error) {
	if s == nil {
		return Result{}, ErrOff
	}
	query = cut(strings.TrimSpace(redact.String(query)))
	if query == "" {
		return Result{}, ErrEmptyQuery
	}
	ectx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	vectors, err := s.embed(ectx, TaskQuery, projectID, []string{query})
	if err != nil {
		return Result{}, err
	}
	// Pending first: a session embedded in between is counted and found, never neither.
	pending, err := s.due(ctx, projectID)
	if err != nil {
		return Result{}, err
	}
	hits, err := s.hits(ctx, projectID, vectors[0])
	if err != nil {
		return Result{}, err
	}
	return Result{Hits: slices.Clone(hits[:min(len(hits), max(limit, 0))]), Pending: len(pending)}, nil
}
