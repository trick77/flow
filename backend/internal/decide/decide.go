// Package decide asks OpenAI's Decisions API (POST /v1/decisions) one typed question about a piece of text: a choice
// among values or a predicate's probability. Flow uses it to read free text at the course's transitions
// (internal/decisions). Every call is metered as a helper call. Built in Flow first; it moves to llmwire once its shape
// is known and a second app wants it.
package decide

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/redact"
)

// Model is the Decisions API's only model.
const Model = "gpt-6-luna"

// Provider is llmwire's provider whose host serves the API.
const Provider = "openai"

// KeyEnv is the key's variable, llmwire's name for the provider's key (LLMWIRE_<PROVIDER>_API_KEY).
const KeyEnv = "LLMWIRE_OPENAI_API_KEY"

// inputUSDPerToken is the uncached input price, $0.10 per 1M tokens (developers.openai.com/api/docs/guides/decisions,
// read 2026-12-13); output is free. Cached input is priced at the same rate until its own price is read: the cost
// is then an upper bound, never under.
const inputUSDPerToken = 0.10 / 1e6

// InputRunes caps the text one call sends: a message, a report or an agent's final reply, never a whole log.
const InputRunes = 6000

// Option is one value of a choice.
type Option struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// Question is what one call asks. Choices set: a choice among them; none: a predicate.
type Question struct {
	Name         string
	Instructions string
	Choices      []Option
}

// Answer is the API's answer to a Question. For a choice: Choice, Probabilities per value and Confidence. For a
// predicate: Probability that it holds. Refused: the model declined, nothing else is set.
type Answer struct {
	Choice        string
	Probabilities map[string]float64
	Confidence    float64
	Probability   float64
	Refused       bool
}

// Meter records a call; *metering.Recorder is one.
type Meter interface {
	RecordHelperCall(ctx context.Context, c metering.HelperCall) error
}

// Caller posts a body to a route of the API host; *llmwire.Client is one.
type Caller interface {
	RawPost(ctx context.Context, route string, body []byte) (json.RawMessage, http.Header, error)
}

// Client asks the Decisions API.
type Client struct {
	Caller Caller
	Meter  Meter
	Log    *slog.Logger
	// Now is the clock; time.Now by default.
	Now func() time.Time
}

// New builds a Client on llmwire's host of Provider with key.
func New(key string, meter Meter, log *slog.Logger) (*Client, error) {
	pv, err := llmwire.Default().Provider(Provider)
	if err != nil {
		return nil, err
	}
	if pv.BaseURL == "" {
		return nil, fmt.Errorf("decide: llmwire ships no host for %s", Provider)
	}
	c := llmwire.New(llmwire.Config{BaseURL: pv.BaseURL, APIKey: key, Logger: log})
	return &Client{Caller: c, Meter: meter, Log: log}, nil
}

// ErrUnusable is an answer that carries no answer to the question asked.
var ErrUnusable = errors.New("decide: unusable answer")

type request struct {
	Model     string        `json:"model"`
	Input     string        `json:"input"`
	Questions []questionDTO `json:"questions"`
}

type questionDTO struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Instructions string   `json:"instructions"`
	Choices      []Option `json:"choices,omitempty"`
}

type response struct {
	Answers []struct {
		Name          string   `json:"name"`
		Type          string   `json:"type"`
		Choice        string   `json:"choice"`
		Probability   *float64 `json:"probability"`
		Confidence    float64  `json:"confidence"`
		Probabilities []struct {
			Value       string  `json:"value"`
			Probability float64 `json:"probability"`
		} `json:"probabilities"`
	} `json:"answers"`
	// As the API answered on 2026-12-14: input_tokens, and the cache counts in input_tokens_details.
	Usage struct {
		InputTokens       int64 `json:"input_tokens"`
		InputTokenDetails struct {
			CachedTokens     int64 `json:"cached_tokens"`
			CacheWriteTokens int64 `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

// Body is the request Ask sends for q about input: input redacted and cut to InputRunes.
func Body(q Question, input string) ([]byte, error) {
	d := questionDTO{Name: q.Name, Type: "predicate", Instructions: q.Instructions}
	if len(q.Choices) > 0 {
		d.Type, d.Choices = "choice", q.Choices
	}
	return json.Marshal(request{Model: Model, Input: Text(input), Questions: []questionDTO{d}})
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

// Ask puts q about input to the API, metered as task for the session (sessionID "" for none). err: the call
// failed or its answer is unusable (ErrUnusable); a refusal is an Answer with Refused, no error.
func (c *Client) Ask(ctx context.Context, task, sessionID, projectID string, q Question, input string) (Answer, error) {
	body, err := Body(q, input)
	if err != nil {
		return Answer{}, err
	}
	start := c.now()
	raw, _, err := c.Caller.RawPost(ctx, "/decisions", body)
	row := metering.HelperCall{Task: task, ProjectID: projectID, Provider: Provider, Model: Model, StartedAt: start,
		DurationMs: c.now().Sub(start).Milliseconds(), Outcome: metering.HelperOK}
	if sessionID != "" {
		row.SessionID = &sessionID
	}
	var a Answer
	if err == nil {
		var u usage
		a, u, err = parse(raw, q)
		row.InputTokens, row.PromptTokens, row.CacheReadTokens, row.CacheWriteTokens = u.uncached(), &u.total,
			&u.cached, &u.cacheWrite
		cost := float64(u.total) * inputUSDPerToken
		row.CostUSD = &cost
		if err != nil {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		} else if a.Refused {
			row.ErrorClass = "refusal"
		}
	} else {
		row.Outcome, row.ErrorClass = metering.HelperError, errorClass(ctx, err)
	}
	// A call the caller cancelled (a shutdown) is not metered; one past its deadline was sent and is.
	if !errors.Is(ctx.Err(), context.Canceled) && c.Meter != nil {
		mctx := context.WithoutCancel(ctx)
		if merr := c.Meter.RecordHelperCall(mctx, row); merr != nil {
			c.logger().Warn("decide: metering the call", "task", task, "err", merr)
		}
	}
	return a, err
}

type usage struct{ total, cached, cacheWrite int64 }

func (u usage) uncached() int64 { return max(u.total-u.cached-u.cacheWrite, 0) }

// parse reads the answer to q from raw. The usage is read even when the answer is unusable: the call was paid.
func parse(raw json.RawMessage, q Question) (Answer, usage, error) {
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		return Answer{}, usage{}, ErrUnusable
	}
	u := usage{total: r.Usage.InputTokens, cached: r.Usage.InputTokenDetails.CachedTokens,
		cacheWrite: r.Usage.InputTokenDetails.CacheWriteTokens}
	for _, x := range r.Answers {
		if x.Name != q.Name {
			continue
		}
		switch {
		case x.Type == "refusal":
			return Answer{Refused: true}, u, nil
		case len(q.Choices) > 0:
			if !hasValue(q.Choices, x.Choice) {
				return Answer{}, u, ErrUnusable
			}
			a := Answer{Choice: x.Choice, Confidence: x.Confidence, Probabilities: map[string]float64{}}
			for _, p := range x.Probabilities {
				a.Probabilities[p.Value] = p.Probability
			}
			return a, u, nil
		case x.Probability != nil && *x.Probability >= 0 && *x.Probability <= 1:
			return Answer{Probability: *x.Probability}, u, nil
		}
		return Answer{}, u, ErrUnusable
	}
	return Answer{}, u, ErrUnusable
}

func hasValue(opts []Option, v string) bool {
	for _, o := range opts {
		if o.Value == v {
			return true
		}
	}
	return false
}

// errorClass names a failed call for the ledger.
func errorClass(ctx context.Context, err error) string {
	var ae *llmwire.APIError
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return "canceled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &ae) && ae.StatusCode > 0:
		return fmt.Sprintf("http_%d", ae.StatusCode)
	}
	return "transport"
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
