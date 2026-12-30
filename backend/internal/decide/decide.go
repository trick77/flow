// Package decide asks a decision model, through llmwire, one yes/no question (a predicate, in its words) about a piece
// of text: the answer is the probability of a yes. Flow reads the final reply of a turn with it (internal/decisions).
// Every call is metered as a helper call.
package decide

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/redact"
)

// meterTimeout bounds the metering write after a call, as helper's does.
const meterTimeout = 5 * time.Second

// InputRunes caps the text one call sends: an agent's final reply, never a whole log.
const InputRunes = 6000

// Question is what one call asks, answered with yes or no.
type Question struct {
	Name         string
	Instructions string
}

// Answer is the model's answer to a Question: the Probability of a yes. Refused: the model declined, nothing else is
// set.
type Answer struct {
	Probability float64
	Refused     bool
}

// Meter records a call; *metering.Recorder is one.
type Meter interface {
	RecordHelperCall(ctx context.Context, c metering.HelperCall) error
}

// Decider is the part of *llmwire.Client a question needs; tests put a fake behind it.
type Decider interface {
	Decide(ctx context.Context, req llmwire.DecideRequest) (*llmwire.DecideResponse, []llmwire.Warning, error)
}

// Client asks one decision model.
type Client struct {
	Decider Decider
	// Provider and Model name what runs, for the metering rows.
	Provider, Model string
	// KeyEnv is the variable llmwire read the key from; empty for a provider that takes none. A name, never the key.
	KeyEnv string
	Meter  Meter
	Log    *slog.Logger
	// Now is the clock; time.Now by default.
	Now func() time.Time
}

// New builds the client for model, or nil without a model (no decision model: nothing is asked). Host and key are
// llmwire's, read through lookup as helper.New does: nil is the process environment.
func New(model string, lookup func(string) (string, bool), meter Meter, log *slog.Logger) (*Client, error) {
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
	return &Client{Decider: c, Provider: p.Provider, KeyEnv: p.APIKeyEnv(), Model: model, Meter: meter, Log: log}, nil
}

// Check refuses a model llmwire does not know and one that is no decision model. No network.
func Check(model string) error {
	r := llmwire.Default()
	if _, err := r.Lookup(model); err != nil {
		// Never the value (llmwire's error quotes it): a key pasted into the model's variable would be logged.
		return fmt.Errorf("unknown decision model; the models it takes: %s", strings.Join(r.DecisionModels(), ", "))
	}
	_, err := r.RequireDecision(model)
	return err
}

// Text is input as the model reads it: redacted and cut to InputRunes.
func Text(input string) string { return cut(redact.String(strings.TrimSpace(input))) }

// headRunes is how much of a text longer than InputRunes keeps its start; the rest of the budget goes to its end,
// where a report or a reply puts its conclusion ("2 tests still fail", "A or B?").
const headRunes = 2000

// cutMark joins a long text's head and tail.
const cutMark = "\n[…]\n"

// cut is s within InputRunes: whole when it fits, else its head and its tail around cutMark.
func cut(s string) string {
	if utf8.RuneCountInString(s) <= InputRunes {
		return s
	}
	r := []rune(s)
	tail := InputRunes - headRunes - utf8.RuneCountInString(cutMark)
	return string(r[:headRunes]) + cutMark + string(r[len(r)-tail:])
}

// Ask puts q about input to the model, metered as task for the session (sessionID "" for none). err: the call failed
// or llmwire found its answer unusable, whose tokens it does not report; a refusal is an Answer with Refused, no
// error.
func (c *Client) Ask(ctx context.Context, task, sessionID, projectID string, q Question, input string) (Answer, error) {
	start := c.now()
	resp, _, err := c.Decider.Decide(ctx, llmwire.DecideRequest{Model: c.Model, Input: Text(input),
		Questions: []llmwire.Question{llmwire.PredicateQuestion(q.Name, q.Instructions)}})
	row := metering.HelperCall{Task: task, ProjectID: projectID, Provider: c.Provider, Model: c.Model, StartedAt: start,
		DurationMs: c.now().Sub(start).Milliseconds(), Outcome: metering.HelperOK}
	if sessionID != "" {
		row.SessionID = &sessionID
	}
	var a Answer
	if err != nil {
		row.Outcome, row.ErrorClass = metering.HelperError, helper.ErrorClass(ctx, err)
	} else {
		// One answer per question, a predicate's with its probability unless refused: llmwire fails any other reply.
		if got := resp.Answers[0]; got.Refused {
			a.Refused, row.ErrorClass = true, "refusal"
		} else {
			a.Probability = *got.Probability
		}
		row.PromptTokens = resp.Usage.Input.Total
		row.InputTokens = llmwire.Tokens(resp.Usage.Input.NoCache)
		row.OutputTokens = llmwire.Tokens(resp.Usage.Output.Total)
		row.CacheReadTokens = resp.Usage.Input.CacheRead
		row.CacheWriteTokens = resp.Usage.Input.CacheWrite
		if resp.Usage.Cost.Provenance != llmwire.Unpriced {
			usd := float64(resp.Usage.Cost.NanoUSD) / 1e9
			row.CostUSD = &usd
		}
	}
	// A call the caller cancelled (a shutdown) is not metered; one past its deadline was sent and is, on a bound of
	// its own: a write that never returns would hold this worker for good.
	if !errors.Is(ctx.Err(), context.Canceled) && c.Meter != nil {
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meterTimeout)
		defer cancel()
		if merr := c.Meter.RecordHelperCall(mctx, row); merr != nil {
			c.logger().Warn("metering the decision call", "task", task, logging.Err(merr))
		}
	}
	return a, err
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) logger() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}
