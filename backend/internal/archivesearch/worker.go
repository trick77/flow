package archivesearch

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/store"
)

const (
	// runEvery is how often the worker looks for due texts without a kick: what an outage left due, and a recap or
	// title changed with no kick.
	runEvery = 10 * time.Minute
	// batchSize is how many texts one call sends; llmwire splits a longer list into requests of this size and keeps
	// nothing of them when one fails.
	batchSize = 64
)

// Run is the worker: one loop, until ctx ends. It embeds what is due at start, on every Kick and every 10 minutes.
// Only one Run per database: it alone embeds texts, so none is sent twice.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(runEvery)
	defer t.Stop()
	for {
		s.embedDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.kicks():
		case <-t.C:
		}
	}
}

// Kick asks for a run soon; never blocks; safe on a nil *Service. Kicks during a run collapse into one more run.
func (s *Service) Kick() {
	if s == nil {
		return
	}
	select {
	case s.kicks() <- struct{}{}:
	default:
	}
}

func (s *Service) kicks() chan struct{} {
	s.once.Do(func() { s.kick = make(chan struct{}, 1) })
	return s.kick
}

// embedDue embeds until nothing is due or something fails. A failure ends the run with one warning: what is left stays
// due for the next one.
func (s *Service) embedDue(ctx context.Context) {
	for {
		texts, err := s.due(ctx, "")
		for batch := range slices.Chunk(texts, batchSize) {
			if err = s.embedBatch(ctx, batch); err != nil {
				break
			}
		}
		if err != nil {
			if ctx.Err() == nil && !store.Interrupted(err) {
				s.logger().Warn("embedding archived sessions, the rest stays due", logging.Err(err))
			}
			return
		}
		if len(texts) == 0 {
			return
		}
	}
}

// embedBatch embeds the texts and keeps their vectors. A batch the endpoint refuses does not say which text it means:
// its texts go out one by one, and the one refused alone is kept without a vector.
func (s *Service) embedBatch(ctx context.Context, batch []dueText) error {
	inputs := make([]string, len(batch))
	for i, d := range batch {
		inputs[i] = d.text
	}
	vectors, err := s.embed(ctx, TaskEmbed, "", inputs)
	switch {
	case err == nil:
		for i, d := range batch {
			if err := s.put(ctx, d, blob(vectors[i])); err != nil {
				return err
			}
		}
		return nil
	case !refused(err):
		return err
	case len(batch) == 1:
		s.logger().Warn("embedding refused, the session is not searchable", "session", batch[0].sessionID,
			logging.Err(err))
		return s.put(ctx, batch[0], nil)
	}
	for i := range batch {
		if err := s.embedBatch(ctx, batch[i:i+1]); err != nil {
			return err
		}
	}
	return nil
}

// refused reports whether err is the endpoint's no to the texts themselves, which sending them again cannot change.
func refused(err error) bool {
	api, ok := errors.AsType[*llmwire.APIError](err)
	return ok && api.StatusCode == http.StatusBadRequest
}

// put keeps d's vector, nil for a refused text.
func (s *Service) put(ctx context.Context, d dueText, vector []byte) error {
	return s.upsert(ctx, Embedding{SessionID: d.sessionID, Model: s.Model, TextHash: d.hash, Vector: vector,
		EmbeddedAt: s.now()})
}
