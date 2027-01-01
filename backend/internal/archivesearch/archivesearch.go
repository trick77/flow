package archivesearch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/metering"
)

// The metering tasks: the worker's batches and the searches.
const (
	TaskEmbed = "embed"
	TaskQuery = "embed_query"
)

// meterTimeout bounds the metering write after a call, as helper's does.
const meterTimeout = 5 * time.Second

// Embedder is the part of *llmwire.Client used; tests put a fake or llmwiretest behind it.
type Embedder interface {
	Embed(ctx context.Context, req llmwire.EmbedRequest) (*llmwire.EmbedResponse, []llmwire.Warning, error)
}

// Meter records a call; *metering.Recorder is one.
type Meter interface {
	RecordHelperCall(ctx context.Context, c metering.HelperCall) error
}

// Service keeps the vectors (Run) and searches them (Search). A nil *Service is the search switched off.
type Service struct {
	DB       *sql.DB
	Embedder Embedder
	// Provider and Model name what runs, for the metering rows; Model is also what tells a vector of another model.
	Provider, Model string
	// KeyEnv is the variable llmwire read the key from; empty for a provider that takes none. A name, never the key.
	KeyEnv string
	Meter  Meter
	Log    *slog.Logger
	// Now is the clock; time.Now by default.
	Now func() time.Time

	once sync.Once
	kick chan struct{} // holds one kick; reached through kicks, which makes it
}

// New builds the service for model, or nil without a model (no search). An error when llmwire refuses the client, a
// missing key by its variable's name: the caller logs it and runs without the search. Host and key are llmwire's, read
// through lookup as helper.New does: nil is the process environment.
func New(model string, lookup func(string) (string, bool), db *sql.DB, meter Meter, log *slog.Logger) (*Service,
	error) {
	if model == "" {
		return nil, nil
	}
	if err := Check(model); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	c, err := llmwire.FromEnv(model, llmwire.Config{Logger: log, Lookup: lookup})
	if err != nil {
		return nil, err
	}
	// The built client's registry, not Default(): a gateway route changes the provider.
	p, err := c.Registry().Lookup(model)
	if err != nil {
		return nil, err
	}
	return &Service{DB: db, Embedder: c, Provider: p.Provider, KeyEnv: p.APIKeyEnv(), Model: model, Meter: meter,
		Log: log}, nil
}

// Check refuses a model llmwire does not know and one that is no embeddings model. No network, no key needed.
func Check(model string) error {
	r := llmwire.Default()
	if _, err := r.Lookup(model); err != nil {
		var known []string
		for _, id := range r.Models() {
			if _, err := r.LookupEmbedding(id); err == nil {
				known = append(known, id)
			}
		}
		// Never the value (llmwire's error quotes it): a key pasted into the model's variable would be logged.
		return fmt.Errorf("unknown embeddings model; the models it takes: %s", strings.Join(known, ", "))
	}
	_, err := r.LookupEmbedding(model)
	return err
}

// embed is one metered call, one vector per text in their order. projectID is "" for texts of several projects.
func (s *Service) embed(ctx context.Context, task, projectID string, texts []string) ([][]float32, error) {
	start := s.now()
	resp, _, err := s.Embedder.Embed(ctx, llmwire.EmbedRequest{Model: s.Model, Inputs: texts})
	row := metering.HelperCall{Task: task, ProjectID: projectID, Provider: s.Provider, Model: s.Model, StartedAt: start,
		DurationMs: s.now().Sub(start).Milliseconds(), Outcome: metering.HelperOK}
	var vectors [][]float32
	if err != nil {
		row.Outcome, row.ErrorClass = metering.HelperError, helper.ErrorClass(ctx, err)
	} else {
		vectors = resp.Vectors
		row.PromptTokens = resp.Usage.Input.Total
		row.InputTokens = llmwire.Tokens(resp.Usage.Input.NoCache)
		if resp.Usage.Cost.Provenance != llmwire.Unpriced {
			usd := float64(resp.Usage.Cost.NanoUSD) / 1e9
			row.CostUSD = &usd
		}
	}
	// As decide's: a call the caller cancelled is not metered; one past its deadline was sent and is, on a bound of its
	// own.
	if !errors.Is(ctx.Err(), context.Canceled) && s.Meter != nil {
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meterTimeout)
		defer cancel()
		if merr := s.Meter.RecordHelperCall(mctx, row); merr != nil {
			s.logger().Warn("metering the embeddings call", "task", task, logging.Err(merr))
		}
	}
	return vectors, err
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
