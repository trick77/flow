package helper

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"

	"github.com/trick77/flow/internal/metering"
)

func TestParseSchedule_readAndMetered(t *testing.T) {
	chat, m := &fakeChat{content: "```json\n{\"template\": \"~  7~22 * * ~\", \"ok\": true}\n```"}, &fakeMeter{}
	template, ok, err := service(chat, m).ParseSchedule(t.Context(), "  once a week "+strings.Repeat("ä", 300))
	if err != nil || !ok || template != "~ 7~22 * * ~" {
		t.Fatalf("template %q, %v, %v", template, ok, err)
	}
	row := m.only(t)
	if row.Task != TaskSchedule || row.Provider != "zai" || row.Model != "glm-5.3-flash" || row.ProjectID != "" ||
		row.SessionID != nil || row.Outcome != metering.HelperOK || row.ErrorClass != "" || row.OutputTokens != 1100 ||
		row.StartedAt.IsZero() {
		t.Errorf("row %+v", row)
	}
	// Only the head of the text leaves the server, framed as a description.
	req := chat.reqs[0]
	want := "Description:\n\"\"\"\n" + firstRunes("once a week "+strings.Repeat("ä", 300), scheduleInputRunes) + "\n\"\"\"\n\nJSON:"
	if len(req.Messages) != 2 || req.Messages[0].Text != schedulePrompt || req.Messages[1].Text != want ||
		req.MaxAnswerTokens == nil || *req.MaxAnswerTokens != scheduleAnswerTokens || req.MaxTokens != nil {
		t.Errorf("request %+v", req)
	}
	if strings.Contains(strings.ToLower(schedulePrompt), "loom") {
		t.Error("the prompt names another product")
	}
}

func TestParseSchedule_answers(t *testing.T) {
	for name, tc := range map[string]struct {
		chat     *fakeChat
		template string
		ok       bool
		class    string // "": the row says ok
	}{
		"template":              {&fakeChat{content: `{"template":"0 18 * * 5","ok":true}`}, "0 18 * * 5", true, ""},
		"template without ok":   {&fakeChat{content: `{"template":"~ 6~10 * * 1-5"}`}, "~ 6~10 * * 1-5", true, ""},
		"prose around it":       {&fakeChat{content: `Here: {"template":"*/5 * * * *","ok":true}.`}, "*/5 * * * *", true, ""},
		"the model's no":        {&fakeChat{content: `{"ok":false}`}, "", false, ""},
		"no with a template":    {&fakeChat{content: `{"template":"0 9 * * *","ok":false}`}, "", false, ""},
		"no object":             {&fakeChat{content: "~ 7~22 * * ~"}, "", false, "unusable_answer"},
		"empty":                 {&fakeChat{content: "  \n"}, "", false, "unusable_answer"},
		"not a json object":     {&fakeChat{content: `{"template":}`}, "", false, "unusable_answer"},
		"ok without a template": {&fakeChat{content: `{"ok":true}`}, "", false, "unusable_answer"},
		"four fields":           {&fakeChat{content: `{"template":"0 9 * *","ok":true}`}, "", false, "unusable_answer"},
		"names":                 {&fakeChat{content: `{"template":"0 9 * * MON","ok":true}`}, "", false, "unusable_answer"},
		"stepped slot":          {&fakeChat{content: `{"template":"~/2 9 * * *","ok":true}`}, "", false, "unusable_answer"},
		// llmwire reports an answer cut by the output cap as "length", whichever protocol answered.
		"cut by the cap": {&fakeChat{content: `{"template":"0 9 * * *","ok":true}`, finish: "length"}, "", false, "unusable_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			template, ok, err := service(tc.chat, m).ParseSchedule(t.Context(), "every now and then")
			if err != nil || ok != tc.ok || template != tc.template {
				t.Fatalf("template %q, %v, %v; want %q, %v", template, ok, err, tc.template, tc.ok)
			}
			row := m.only(t)
			wantOutcome := metering.HelperOK
			if tc.class != "" {
				wantOutcome = metering.HelperError
			}
			if row.Outcome != wantOutcome || row.ErrorClass != tc.class || row.OutputTokens != 1100 {
				t.Errorf("row %+v, want %s %q", row, wantOutcome, tc.class)
			}
		})
	}
}

func TestParseSchedule_failures(t *testing.T) {
	refused := errors.New("dial: refused")
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
		is    error
	}{
		"error":      {&fakeChat{err: refused}, "error", refused},
		"rate limit": {&fakeChat{err: &llmwire.APIError{StatusCode: 429, Class: llmwire.ErrRateLimited}}, "rate_limited", llmwire.ErrRateLimited},
		"timeout":    {&fakeChat{block: true}, "timeout", context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			s := service(tc.chat, m)
			s.Timeout = 20 * time.Millisecond
			template, ok, err := s.ParseSchedule(t.Context(), "every day")
			if ok || template != "" || !errors.Is(err, tc.is) {
				t.Fatalf("template %q, %v, %v; want %v", template, ok, err, tc.is)
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
}

// The caller's context ends mid-call (the server shuts down, its database closes next): an error and no row.
func TestParseSchedule_shutdownWritesNoRow(t *testing.T) {
	m := &fakeMeter{}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, ok, err := service(&fakeChat{block: true}, m).ParseSchedule(ctx, "every day"); ok || err == nil {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	if len(m.rows) != 0 {
		t.Errorf("rows %+v", m.rows)
	}
}

// What goes on the wire, through llmwire against a local fake: the least thinking the model allows and an output
// cap with room for it.
func TestParseSchedule_request(t *testing.T) {
	srv := llmwiretest.NewServer(t)
	srv.SetReply(`{"template":"~ 7~22 * * *","ok":true}`)
	m := &fakeMeter{}
	s := &Service{Client: srv.Client(), Provider: "llmwiretest", Model: llmwiretest.ChatModel, Meter: m, Log: discard()}
	if template, ok, err := s.ParseSchedule(t.Context(), "einmal am Tag"); err != nil || !ok || template != "~ 7~22 * * *" {
		t.Fatalf("template %q, %v, %v", template, ok, err)
	}
	last := srv.Last()
	if n, ok := last.MaxTokens(); !ok || n != scheduleAnswerTokens+llmwiretest.MinimalOverhead ||
		last.Reasoning() != llmwiretest.MinimalSent {
		t.Errorf("cap %d %v, reasoning %q", n, ok, last.Reasoning())
	}
	if row := m.only(t); row.Task != TaskSchedule || row.CostUSD == nil || *row.CostUSD <= 0 {
		t.Errorf("row %+v", row)
	}
}
