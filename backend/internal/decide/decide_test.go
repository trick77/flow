package decide

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"

	"github.com/trick77/flow/internal/metering"
)

// fakeDecider answers every question with probability 0.5, or fails with err.
type fakeDecider struct{ err error }

func (f *fakeDecider) Decide(_ context.Context, req llmwire.DecideRequest) (*llmwire.DecideResponse, []llmwire.Warning,
	error) {
	if f.err != nil {
		return nil, nil, f.err
	}
	p := 0.5
	return &llmwire.DecideResponse{Model: req.Model, Answers: []llmwire.Answer{{Probability: &p}}}, nil, nil
}

type rows struct {
	mu   sync.Mutex
	list []metering.HelperCall
}

func (r *rows) RecordHelperCall(_ context.Context, c metering.HelperCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, c)
	return nil
}

var holds = Question{Name: "open", Instructions: "Does it?"}

func TestText(t *testing.T) {
	got := Text("  text with Bearer abcdefghijklmnopqrstuvwxyz0123456789  ")
	if strings.Contains(got, "abcdefghijklmnop") || !strings.HasPrefix(got, "text with") {
		t.Errorf("input not redacted and trimmed: %q", got)
	}
	// A long text keeps its start and its end, where a report puts its conclusion.
	got = Text("START" + strings.Repeat("ä", InputRunes) + "2 tests still fail")
	if len([]rune(got)) != InputRunes || !strings.HasPrefix(got, "START") ||
		!strings.HasSuffix(got, "2 tests still fail") || !strings.Contains(got, cutMark) {
		t.Errorf("long input: %d runes", len([]rune(got)))
	}
}

// Through llmwire's own client: what goes out, and the row with llmwire's tokens and price.
func TestAsk(t *testing.T) {
	srv := llmwiretest.NewServer(t)
	srv.SetAnswer("open", llmwiretest.Predicate(0.73))
	m := &rows{}
	c := &Client{Decider: srv.Client(), Provider: "llmwiretest", Model: llmwiretest.DecideModel, Meter: m}
	a, err := c.Ask(t.Context(), "open_decision", "s1", "p1", holds, " Bearer abcdefghijklmnopqrstuvwxyz0123456789 ")
	if err != nil || a.Probability != 0.73 || a.Refused {
		t.Fatalf("answer %+v, %v", a, err)
	}
	last := srv.Last()
	input, _ := last.Body["input"].(string)
	if !slices.Equal(last.Questions(), []string{"open"}) || input == "" || strings.Contains(input, "abcdefghijklmnop") {
		t.Errorf("request %+v", last.Body)
	}
	if len(m.list) != 1 {
		t.Fatalf("%d rows", len(m.list))
	}
	r := m.list[0]
	if r.Task != "open_decision" || *r.SessionID != "s1" || r.ProjectID != "p1" || r.Provider != "llmwiretest" ||
		r.Model != llmwiretest.DecideModel || r.Outcome != metering.HelperOK || r.PromptTokens == nil ||
		*r.PromptTokens != 10 || r.InputTokens != 10 || r.OutputTokens != 0 || r.CostUSD == nil || *r.CostUSD <= 0 {
		t.Errorf("row = %+v", r)
	}
}

func TestAskRefusal(t *testing.T) {
	srv := llmwiretest.NewServer(t)
	srv.SetAnswer("open", llmwiretest.Refuse())
	m := &rows{}
	a, err := (&Client{Decider: srv.Client(), Model: llmwiretest.DecideModel, Meter: m}).Ask(t.Context(), "t", "", "p",
		holds, "x")
	if err != nil || !a.Refused {
		t.Errorf("answer %+v, err %v", a, err)
	}
	if m.list[0].Outcome != metering.HelperOK || m.list[0].ErrorClass != "refusal" || m.list[0].SessionID != nil {
		t.Errorf("row = %+v", m.list[0])
	}
}

func TestAskFailure(t *testing.T) {
	m := &rows{}
	f := &fakeDecider{err: &llmwire.APIError{StatusCode: 503, Class: llmwire.ErrUpstream}}
	if _, err := (&Client{Decider: f, Meter: m}).Ask(context.Background(), "t", "", "p", holds, "x"); err == nil {
		t.Fatal("no error")
	}
	if r := m.list[0]; r.Outcome != metering.HelperError || r.ErrorClass != "upstream" || r.CostUSD != nil {
		t.Errorf("row = %+v", r)
	}
	// A call past its deadline was sent: metered as a timeout.
	dctx, dcancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer dcancel()
	m = &rows{}
	f = &fakeDecider{err: context.DeadlineExceeded}
	_, _ = (&Client{Decider: f, Meter: m}).Ask(dctx, "t", "", "p", holds, "x")
	if len(m.list) != 1 || m.list[0].ErrorClass != "timeout" {
		t.Errorf("timed out call: rows %+v", m.list)
	}
	// A call cut off by the caller's end is not metered: the shutdown, not the API.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m = &rows{}
	f = &fakeDecider{err: context.Canceled}
	_, _ = (&Client{Decider: f, Meter: m}).Ask(ctx, "t", "", "p", holds, "x")
	if len(m.list) != 0 {
		t.Errorf("cancelled call metered: %+v", m.list)
	}
}

// stuckMeter is a metering write that never returns before its context ends.
type stuckMeter struct{ err error }

func (m *stuckMeter) RecordHelperCall(ctx context.Context, _ metering.HelperCall) error {
	<-ctx.Done()
	m.err = ctx.Err()
	return m.err
}

// A metering write that hangs is given up after meterTimeout: the worker asking goes on.
func TestAskMeterBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &stuckMeter{}
		start := time.Now()
		if _, err := (&Client{Decider: &fakeDecider{}, Meter: m}).Ask(t.Context(), "t", "", "p", holds, "x"); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(m.err, context.DeadlineExceeded) || time.Since(start) != meterTimeout {
			t.Errorf("meter ended %v after %v", m.err, time.Since(start))
		}
	})
}

// The provider the rows name is the one that serves the model: the gateway's once llmwire routes it there.
func TestNew_provider(t *testing.T) {
	for name, tc := range map[string]struct {
		vars             map[string]string
		provider, keyEnv string
	}{
		"direct": {map[string]string{"LLMWIRE_OPENAI_API_KEY": "fixture-key"}, "openai", "LLMWIRE_OPENAI_API_KEY"},
		"gateway": {map[string]string{"LLMWIRE_LITELLM_MODELS": "gpt-6-luna", "LLMWIRE_LITELLM_API_KEY": "fixture-key",
			"LLMWIRE_LITELLM_BASE_URL": "https://gateway.example.com/v1"}, "litellm", "LLMWIRE_LITELLM_API_KEY"},
	} {
		c, err := New("gpt-6-luna", func(n string) (string, bool) { v, ok := tc.vars[n]; return v, ok }, nil, nil)
		if err != nil || c.Provider != tc.provider || c.KeyEnv != tc.keyEnv || c.Model != "gpt-6-luna" {
			t.Errorf("%s: client %+v, %v", name, c, err)
		}
	}
}
