package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// Chatter is the part of *llmwire.Client a task needs; tests put a fake behind it.
type Chatter interface {
	Chat(ctx context.Context, req llmwire.ChatRequest) (*llmwire.ChatResponse, []llmwire.Warning, error)
}

// Meter records each call; *metering.Recorder is one.
type Meter interface {
	RecordHelperCall(ctx context.Context, c metering.HelperCall) error
}

// Service runs the helper-model tasks on one provider.
type Service struct {
	Client Chatter
	// Provider and Model name what runs, for the metering rows.
	Provider, Model string
	// KeyEnv is the variable llmwire read the key from (LLMWIRE_<PROVIDER>_API_KEY); empty for a provider that takes
	// none. A name, never the key.
	KeyEnv string
	Meter  Meter
	Log    *slog.Logger
	// Timeout bounds each call, the wait for its answer included (default CallTimeout).
	Timeout time.Duration
	Now     func() time.Time
}

// CallTimeout bounds one helper call: a title that comes later than this is not worth the wait, and the session
// keeps its derived one. One attempt, never a retry.
const CallTimeout = 20 * time.Second

// meterTimeout bounds the metering write after a call, on the caller's context, not the call's: a call that ran
// into its timeout leaves that one dead.
const meterTimeout = 5 * time.Second

// New builds the service for model, or nil without a model (no helper: every task is derived without one). Host and
// key are llmwire's, read by llmwire.FromEnv through lookup: the provider's LLMWIRE_<PROVIDER>_API_KEY, or a LiteLLM
// gateway's variables when LLMWIRE_LITELLM_MODELS routes the model. A nil lookup is the process environment (the
// server); tests pass a map. An unknown model is an error (Check's, never echoing the value), and so is every
// llmwire refusal (a missing key names its variable). log takes llmwire's own lines.
func New(model string, lookup func(string) (string, bool), meter Meter, log *slog.Logger) (*Service, error) {
	if model == "" {
		return nil, nil
	}
	if _, err := Check(model); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	// No llmwire timeouts: call bounds every call with its own context (Timeout), which ends it first.
	c, err := llmwire.FromEnv(model, llmwire.Config{Logger: log, Lookup: lookup})
	if err != nil {
		return nil, err
	}
	// The built client's registry, not Default(): a gateway route changes the provider.
	p, err := c.Registry().Lookup(model)
	if err != nil {
		return nil, err
	}
	return &Service{Client: c, Provider: p.Provider, KeyEnv: p.APIKeyEnv(), Model: model, Meter: meter, Log: log}, nil
}

// Check refuses a model llmwire does not know, one that is not a chat model (llmwire refuses every chat call to an
// embeddings model), and one on Anthropic: helper tasks never run there, the agents' account and its limits are the
// agents', and one whose profile names no provider (its key would have no name). The profile is the model's. No
// network.
func Check(model string) (*llmwire.Profile, error) {
	p, err := llmwire.Default().Lookup(model)
	if err != nil {
		// Never the value (llmwire's error quotes it): a key pasted into the model's variable would be logged.
		return nil, fmt.Errorf("unknown helper model; the models it takes: %s", strings.Join(Models(), ", "))
	}
	if err := refuse(model, p); err != nil {
		return nil, err
	}
	return p, nil
}

// refuse is Check's judgement of a known model; model is a registry id, so the message may name it.
func refuse(model string, p *llmwire.Profile) error {
	switch {
	case p.Endpoint != llmwire.EndpointChat:
		return fmt.Errorf("helper model %q is not a chat model (endpoint %s)", model, p.Endpoint)
	case p.Provider == "anthropic":
		return fmt.Errorf("helper model %q is on Anthropic; helper tasks run elsewhere", model)
	case p.Provider == "":
		return fmt.Errorf("helper model %q names no provider", model)
	}
	return nil
}

// Label is a helper model's human name from its llmwire profile ("GLM 5.3 Flash"); empty when llmwire knows the
// model by no other name than its id, or not at all (a model a past configuration ran).
func Label(model string) string {
	p, err := llmwire.Default().Lookup(model)
	if err != nil || p.DisplayName == model {
		return ""
	}
	return p.DisplayName
}

// Models lists the ids Check takes, sorted.
func Models() []string {
	r := llmwire.Default()
	var out []string
	for _, id := range r.ChatModels(llmwire.Needs{}) {
		if p, err := r.Lookup(id); err == nil && refuse(id, p) == nil {
			out = append(out, id)
		}
	}
	return out
}

// answer is what a call brought back: the content and llmwire's finish reason.
type answer struct {
	text, finish string
}

// finishLength is llmwire's finish reason for an answer cut by the output cap: Chat Completions' own, and llmwire's
// mapping of Messages' max_tokens and Responses' max_output_tokens (messagesFinish, responses.go's incomplete case).
const finishLength = "length"

// call sends one request: the answer, and its metering row, which the task records once it has judged the answer
// (record).
func (s *Service) call(ctx context.Context, task, sessionID, projectID string,
	req llmwire.ChatRequest) (answer, metering.HelperCall, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = CallTimeout
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req.Model = s.Model
	start := now()
	// llmwire logs each call itself through the logger New hands it, naming its warnings and a call with no usage at
	// all; the helper logs only what llmwire does not.
	resp, _, err := s.Client.Chat(cctx, req)
	row := metering.HelperCall{Task: task, ProjectID: projectID, Provider: s.Provider, Model: s.Model,
		StartedAt: start, DurationMs: now().Sub(start).Milliseconds(), Outcome: metering.HelperOK}
	if sessionID != "" {
		row.SessionID = &sessionID
	}
	var a answer
	if err != nil {
		row.Outcome, row.ErrorClass = metering.HelperError, ErrorClass(cctx, err)
	} else if resp != nil {
		a = answer{text: resp.Content, finish: resp.FinishReason}
		s.checkUsage(task, resp.Usage)
		// llmwire derives NoCache (Total minus the cache lanes on the OpenAI shape, input_tokens itself on
		// Messages), so no subtraction here.
		row.PromptTokens = resp.Usage.Input.Total
		row.InputTokens = deref(resp.Usage.Input.NoCache)
		row.OutputTokens = deref(resp.Usage.Output.Total)
		row.CacheReadTokens = resp.Usage.Input.CacheRead
		row.CacheWriteTokens = resp.Usage.Input.CacheWrite
		row.ReasoningTokens = resp.Usage.Output.Reasoning
		// The vendor's list rate as llmwire prices it, not an invoice; absent when llmwire has no rate.
		if resp.Usage.Cost.Provenance != llmwire.Unpriced {
			usd := float64(resp.Usage.Cost.NanoUSD) / 1e9
			row.CostUSD = &usd
		}
	}
	return a, row, err
}

// checkUsage logs the usage shapes llmwire does not: one of the two totals missing (both missing is llmwire's own
// line), and cache lanes larger than the prompt total, which llmwire clamps NoCache to 0 for and warns about only
// on its table-priced path.
func (s *Service) checkUsage(task string, u llmwire.Usage) {
	if prompt, completion := u.Input.Total != nil, u.Output.Total != nil; prompt != completion {
		s.logger().Warn("helper call usage incomplete", "task", task, "prompt_reported", prompt,
			"completion_reported", completion)
	}
	if u.Input.Total == nil {
		return
	}
	read, write := llmwire.Tokens(u.Input.CacheRead), llmwire.Tokens(u.Input.CacheWrite)
	if read+write > *u.Input.Total {
		s.logger().Warn("helper call cache lanes exceed the prompt total", "task", task, "prompt", *u.Input.Total,
			"cache_read", read, "cache_write", write)
	}
}

// record writes a call's row, bounded on its own: the call's bound may have ended it. Once the caller's ctx is done
// (the server shuts down and its database closes next) no row is written, and a write under way ends with it: such
// a call goes unmetered.
func (s *Service) record(ctx context.Context, row metering.HelperCall) {
	if s.Meter == nil {
		return
	}
	if ctx.Err() != nil {
		s.logger().Debug("helper call not metered: shutting down", "task", row.Task)
		return
	}
	mctx, cancel := context.WithTimeout(ctx, meterTimeout)
	defer cancel()
	if err := s.Meter.RecordHelperCall(mctx, row); err != nil {
		s.logger().Warn("metering a helper call", "task", row.Task, logging.Err(err))
	}
}

func (s *Service) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return s.Log
}

func deref(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// ErrorClass is a metering code for a failed call: the bound that ended it, or llmwire's class of the answer. Every
// writer of metering_helper_calls.error_class (decide too) names failures by it, one vocabulary in one column.
func ErrorClass(ctx context.Context, err error) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, llmwire.ErrNoResponseHeaders) || errors.Is(err, llmwire.ErrStreamIdle) ||
		errors.Is(err, llmwire.ErrCallCap):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, llmwire.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, llmwire.ErrAuth):
		return "auth"
	case errors.Is(err, llmwire.ErrBadRequest):
		return "bad_request"
	case errors.Is(err, llmwire.ErrUpstream):
		return "upstream"
	case errors.Is(err, llmwire.ErrMalformedResponse) || errors.Is(err, llmwire.ErrResponseShape):
		return "malformed_response"
	}
	return "error"
}
