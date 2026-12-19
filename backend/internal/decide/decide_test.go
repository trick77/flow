package decide

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

type fakeCaller struct {
	route string
	body  []byte
	reply string
	err   error
}

func (f *fakeCaller) RawPost(_ context.Context, route string, body []byte) (json.RawMessage, http.Header, error) {
	f.route, f.body = route, body
	if f.err != nil {
		return nil, nil, f.err
	}
	return json.RawMessage(f.reply), nil, nil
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

var pick = Question{Name: "state", Instructions: "Which?", Choices: []Option{{Value: "a"}, {Value: "b"}}}
var holds = Question{Name: "open", Instructions: "Does it?"}

func TestBody(t *testing.T) {
	b, err := Body(pick, "  text with Bearer abcdefghijklmnopqrstuvwxyz0123456789  ")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model     string `json:"model"`
		Input     string `json:"input"`
		Questions []struct {
			Name, Type, Instructions string
			Choices                  []Option
		} `json:"questions"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != Model || len(got.Questions) != 1 || got.Questions[0].Type != "choice" ||
		got.Questions[0].Name != "state" || len(got.Questions[0].Choices) != 2 {
		t.Errorf("body = %s", b)
	}
	if strings.Contains(got.Input, "abcdefghijklmnop") || !strings.HasPrefix(got.Input, "text with") {
		t.Errorf("input not redacted and trimmed: %q", got.Input)
	}
	// A long text keeps its start and its end, where a report puts its conclusion.
	b, _ = Body(holds, "START"+strings.Repeat("ä", InputRunes)+"2 tests still fail")
	_ = json.Unmarshal(b, &got)
	if got.Questions[0].Type != "predicate" || len([]rune(got.Input)) != InputRunes ||
		!strings.HasPrefix(got.Input, "START") || !strings.HasSuffix(got.Input, "2 tests still fail") ||
		!strings.Contains(got.Input, cutMark) {
		t.Errorf("predicate body: type %q, %d runes", got.Questions[0].Type, len([]rune(got.Input)))
	}
}

func TestAskChoice(t *testing.T) {
	f := &fakeCaller{reply: `{"answers":[{"name":"state","type":"choice","choice":"b","confidence":0.9,
		"probabilities":[{"value":"a","probability":0.1},{"value":"b","probability":0.9}]}],
		"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":150,"cache_write_tokens":50},
		"output_tokens":0,"total_tokens":1000}}`}
	m := &rows{}
	c := &Client{Caller: f, Meter: m}
	a, err := c.Ask(context.Background(), "unit_report", "s1", "p1", pick, "x")
	if err != nil {
		t.Fatal(err)
	}
	if f.route != "/decisions" || a.Choice != "b" || a.Confidence != 0.9 || a.Probabilities["a"] != 0.1 {
		t.Errorf("route %q, answer %+v", f.route, a)
	}
	if len(m.list) != 1 {
		t.Fatalf("%d rows", len(m.list))
	}
	r := m.list[0]
	if r.Task != "unit_report" || *r.SessionID != "s1" || r.ProjectID != "p1" || r.Provider != Provider ||
		r.Model != Model || r.Outcome != metering.HelperOK || *r.PromptTokens != 1000 || r.InputTokens != 800 ||
		*r.CacheReadTokens != 150 || *r.CacheWriteTokens != 50 || r.OutputTokens != 0 {
		t.Errorf("row = %+v", r)
	}
	if r.CostUSD == nil || *r.CostUSD < 0.0000999 || *r.CostUSD > 0.0001001 {
		t.Errorf("cost = %v, want 0.0001", r.CostUSD)
	}
}

func TestAskPredicate(t *testing.T) {
	f := &fakeCaller{reply: `{"answers":[{"name":"open","type":"predicate","probability":0.73}],"usage":{"input_tokens":10}}`}
	a, err := (&Client{Caller: f}).Ask(context.Background(), "open_decision", "", "p", holds, "x")
	if err != nil || a.Probability != 0.73 {
		t.Errorf("answer %+v, err %v", a, err)
	}
}

func TestAskRefusal(t *testing.T) {
	f := &fakeCaller{reply: `{"answers":[{"name":"state","type":"refusal"}],"usage":{"input_tokens":10}}`}
	m := &rows{}
	a, err := (&Client{Caller: f, Meter: m}).Ask(context.Background(), "t", "", "p", pick, "x")
	if err != nil || !a.Refused {
		t.Errorf("answer %+v, err %v", a, err)
	}
	if m.list[0].Outcome != metering.HelperOK || m.list[0].ErrorClass != "refusal" || m.list[0].SessionID != nil {
		t.Errorf("row = %+v", m.list[0])
	}
}

func TestAskUnusable(t *testing.T) {
	for name, reply := range map[string]string{
		"no json":          `nope`,
		"other question":   `{"answers":[{"name":"x","type":"choice","choice":"a","confidence":1}]}`,
		"value not asked":  `{"answers":[{"name":"state","type":"choice","choice":"c","confidence":1}]}`,
		"no answers":       `{"answers":[]}`,
		"probability > 1":  `{"answers":[{"name":"open","type":"predicate","probability":1.5}]}`,
		"probability gone": `{"answers":[{"name":"open","type":"predicate"}]}`,
	} {
		q := pick
		if strings.Contains(name, "probability") {
			q = holds
		}
		m := &rows{}
		_, err := (&Client{Caller: &fakeCaller{reply: reply}, Meter: m}).Ask(context.Background(), "t", "", "p", q, "x")
		if !errors.Is(err, ErrUnusable) {
			t.Errorf("%s: err %v", name, err)
		}
		if len(m.list) != 1 || m.list[0].Outcome != metering.HelperError || m.list[0].ErrorClass != "unusable_answer" {
			t.Errorf("%s: rows %+v", name, m.list)
		}
	}
}

func TestAskFailure(t *testing.T) {
	m := &rows{}
	f := &fakeCaller{err: &llmwire.APIError{StatusCode: 503, Class: llmwire.ErrUpstream}}
	if _, err := (&Client{Caller: f, Meter: m}).Ask(context.Background(), "t", "", "p", pick, "x"); err == nil {
		t.Fatal("no error")
	}
	if r := m.list[0]; r.Outcome != metering.HelperError || r.ErrorClass != "upstream" || r.CostUSD != nil {
		t.Errorf("row = %+v", r)
	}
	// A call past its deadline was sent: metered as a timeout.
	dctx, dcancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer dcancel()
	m = &rows{}
	f = &fakeCaller{err: context.DeadlineExceeded}
	_, _ = (&Client{Caller: f, Meter: m}).Ask(dctx, "t", "", "p", pick, "x")
	if len(m.list) != 1 || m.list[0].ErrorClass != "timeout" {
		t.Errorf("timed out call: rows %+v", m.list)
	}
	// A call cut off by the caller's end is not metered: the shutdown, not the API.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m = &rows{}
	f = &fakeCaller{err: context.Canceled}
	_, _ = (&Client{Caller: f, Meter: m}).Ask(ctx, "t", "", "p", pick, "x")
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
		f := &fakeCaller{reply: `{"answers":[{"name":"open","type":"predicate","probability":0.5}]}`}
		start := time.Now()
		if _, err := (&Client{Caller: f, Meter: m}).Ask(t.Context(), "t", "", "p", holds, "x"); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(m.err, context.DeadlineExceeded) || time.Since(start) != meterTimeout {
			t.Errorf("meter ended %v after %v", m.err, time.Since(start))
		}
	})
}
