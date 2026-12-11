package helper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// fakeChat answers every call with content (finish its finish reason, default stop) or err; block holds a call until
// its context ends. usage, when set, replaces the default usage (every lane reported); warnings come back with an
// answer.
type fakeChat struct {
	content  string
	finish   string
	err      error
	block    bool
	usage    *llmwire.Usage
	warnings []llmwire.Warning
	mu       sync.Mutex
	reqs     []llmwire.ChatRequest
}

func (f *fakeChat) Chat(ctx context.Context, req llmwire.ChatRequest) (*llmwire.ChatResponse, []llmwire.Warning, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	if f.err != nil {
		return nil, nil, f.err
	}
	in, noCache, read, write := int64(120), int64(100), int64(15), int64(5)
	out, reasoning := int64(1100), int64(300)
	finish := f.finish
	if finish == "" {
		finish = "stop"
	}
	usage := llmwire.Usage{
		Input:  llmwire.InputTokens{Total: &in, NoCache: &noCache, CacheRead: &read, CacheWrite: &write},
		Output: llmwire.OutputTokens{Total: &out, Reasoning: &reasoning}}
	if f.usage != nil {
		usage = *f.usage
	}
	return &llmwire.ChatResponse{Content: f.content, FinishReason: finish, Usage: usage}, f.warnings, nil
}

type fakeMeter struct {
	mu   sync.Mutex
	rows []metering.HelperCall
}

func (m *fakeMeter) RecordHelperCall(ctx context.Context, c metering.HelperCall) error {
	if ctx.Err() != nil {
		return ctx.Err() // a dead context would lose the row in the real store
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, c)
	return nil
}

func (m *fakeMeter) only(t *testing.T) metering.HelperCall {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.rows) != 1 {
		t.Fatalf("metering rows %+v, want one", m.rows)
	}
	return m.rows[0]
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func service(c Chatter, m *fakeMeter) *Service {
	return &Service{Client: c, Provider: "zai", Model: "glm-5.3-flash", Meter: m, Log: discard()}
}

func TestTitle_normalisedAndMetered(t *testing.T) {
	chat, m := &fakeChat{content: "\n  \"Flow-Projekt umbenennen.\"\nweil der Name"}, &fakeMeter{}
	title, ok := service(chat, m).Title(t.Context(), "s1", "p1", strings.Repeat("ä", 3000))
	if !ok || title != "Flow-Projekt umbenennen" {
		t.Fatalf("title %q, %v", title, ok)
	}
	row := m.only(t)
	if row.Task != TaskTitle || row.Provider != "zai" || row.Model != "glm-5.3-flash" || row.ProjectID != "p1" ||
		row.SessionID == nil || *row.SessionID != "s1" || row.Outcome != metering.HelperOK || row.InputTokens != 100 ||
		row.PromptTokens == nil || *row.PromptTokens != 120 ||
		row.OutputTokens != 1100 || row.CostUSD != nil || row.StartedAt.IsZero() ||
		row.CacheReadTokens == nil || *row.CacheReadTokens != 15 || row.CacheWriteTokens == nil ||
		*row.CacheWriteTokens != 5 || row.ReasoningTokens == nil || *row.ReasoningTokens != 300 {
		t.Errorf("row %+v", row)
	}
	// Only the message's first 2000 characters leave the server.
	req := chat.reqs[0]
	if req.Model != "glm-5.3-flash" || len(req.Messages) != 2 || req.Messages[1].Text != strings.Repeat("ä", 2000) ||
		req.MaxAnswerTokens == nil || *req.MaxAnswerTokens != titleAnswerTokens || req.MaxTokens != nil {
		t.Errorf("request %+v", req)
	}
}

func TestTitle_failures(t *testing.T) {
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
	}{
		"error":       {&fakeChat{err: errors.New("dial: refused")}, "error"},
		"rate limit":  {&fakeChat{err: &llmwire.APIError{StatusCode: 429, Class: llmwire.ErrRateLimited}}, "rate_limited"},
		"auth":        {&fakeChat{err: &llmwire.APIError{StatusCode: 401, Class: llmwire.ErrAuth}}, "auth"},
		"timeout":     {&fakeChat{block: true}, "timeout"},
		"empty":       {&fakeChat{content: "  \n\n"}, "unusable_answer"},
		"only quotes": {&fakeChat{content: `"..."`}, "unusable_answer"},
		"control":     {&fakeChat{content: "a\x01b"}, "unusable_answer"},
		// llmwire reports an answer cut by the output cap as "length", whichever protocol answered.
		"cut by the cap": {&fakeChat{content: "Projekt in Flow umbe", finish: "length"}, "unusable_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			s := service(tc.chat, m)
			s.Timeout = 20 * time.Millisecond
			if title, ok := s.Title(t.Context(), "s1", "p1", "rename the project"); ok {
				t.Fatalf("title %q", title)
			}
			row := m.only(t)
			if row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
			// An answer that came is paid for: its tokens stay on the row.
			if answered := tc.chat.err == nil && !tc.chat.block; answered != (row.OutputTokens == 1100) {
				t.Errorf("row %+v: tokens", row)
			}
		})
	}
}

// The caller's context ends mid-call (the server shuts down, its database closes next): no title and no row.
func TestTitle_shutdownWritesNoRow(t *testing.T) {
	m := &fakeMeter{}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	if title, ok := service(&fakeChat{block: true}, m).Title(ctx, "s1", "p1", "rename the project"); ok {
		t.Fatalf("title %q", title)
	}
	if len(m.rows) != 0 {
		t.Errorf("rows %+v", m.rows)
	}
}

func TestNormalizeTitle(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for in, want := range map[string]string{
		"Rename a project in Flow":            "Rename a project in Flow",
		"  «Projekt umbenennen»  ":            "Projekt umbenennen",
		"Title: Fix the sidebar width.":       "Fix the sidebar width",
		"**Titel:** Seitenleiste reparieren!": "Seitenleiste reparieren",
		"# Persist   the\twidth":              "Persist the width",
		"'Fix it?'":                           "Fix it",
		"first line\nsecond line":             "first line",
		"\n\nafter blank lines":               "after blank lines",
		"Ein Wort: zwei":                      "Ein Wort: zwei",
		long:                                  strings.TrimSpace(strings.Repeat("word ", 16)),
		strings.Repeat("é", 50):               strings.Repeat("é", 40),
		"`code_name`":                         "code_name",
		"Projekt in Flow umbenennen。":         "Projekt in Flow umbenennen",
		"Fix \"quoted\" word":                 "Fix \"quoted\" word",
		"…":                                   "",
		"":                                    "",
		"bad \x7f char":                       "",
		"bad \xff byte":                       "",
		"U+FFFD \xef\xbf\xbd rune":            "",
		strings.Repeat("x", 81):               strings.Repeat("x", 80),
		"a " + strings.Repeat("x", 90):        "a",
		"Session title: Umbenennen":           "Umbenennen",
		// Marks belong to the title unless they wrap all of it as a pair, or are a marker before a space.
		`Umbenennen in "Flow"`:       `Umbenennen in "Flow"`,
		`"Flow" in "Flux"`:           `"Flow" in "Flux"`,
		"__init__ aufräumen":         "__init__ aufräumen",
		"--force Flag entfernen":     "--force Flag entfernen",
		"_alt_ und _neu_":            "_alt_ und _neu_",
		"**a** und **b**":            "**a** und **b**",
		"#42 schliessen":             "#42 schliessen",
		`"Rename projects"`:          "Rename projects",
		"**Rename projects**":        "Rename projects",
		"_Rename projects_":          "Rename projects",
		"# Rename projects":          "Rename projects",
		"## Rename projects":         "Rename projects",
		"- Rename projects":          "Rename projects",
		"> Rename projects":          "Rename projects",
		"Title: Rename projects":     "Rename projects",
		"**Title**: Rename":          "Rename",
		"„Projekt umbenennen“":       "Projekt umbenennen",
		"»Projekt umbenennen«":       "Projekt umbenennen",
		`"**Rename projects.**"`:     "Rename projects",
		`"Rename projects".`:         "Rename projects",
		"**Title: Rename projects**": "Rename projects",
		`"Title: Rename projects"`:   "Rename projects",
		// A single quote between two letters is an apostrophe, not a mark inside the pair.
		"'Don't retry on 401'":  "Don't retry on 401",
		"’Fix user’s login’":    "Fix user’s login",
		"‘Fix user’s login’":    "Fix user’s login",
		"'Flow' und 'Flux'":     "'Flow' und 'Flux'",
		"'Fix' the users' list": "'Fix' the users' list",
		// Underscores around a bare identifier are its name.
		"__init__":          "__init__",
		"_private_":         "_private_",
		"**__init__**":      "__init__",
		"__Fix the login__": "Fix the login",
		// A code fence is no title: a fenced answer gives the line inside, marks alone are refused.
		"```\nFix login bug\n```":     "Fix login bug",
		"```text\nFix login bug\n```": "Fix login bug",
		"~~~\nFix login bug\n~~~":     "Fix login bug",
		"```":                         "",
		"```text":                     "",
		"---":                         "",
		"***":                         "",
		"~~~":                         "",
		"==":                          "",
		// Symbols are content: a title of emoji stays.
		"🚀🔥": "🚀🔥",
		// Characters that hide or reorder text: the answer is refused.
		"Rename " + string(rune(0x202e)) + "eman":         "",
		"a" + string(rune(0x2067)) + "b":                  "",
		"a" + string(rune(0x200f)) + "b":                  "",
		"a" + string(rune(0x200b)) + "b":                  "",
		string(rune(0xfeff)) + "Rename":                   "",
		"a" + string(rune(0x9b)) + "b":                    "",
		string(rune(0x200b)) + " " + string(rune(0x2060)): "",
		// The joiners are text: emoji sequences, Persian or Indic script.
		"Fix 👩" + string(rune(0x200d)) + "💻 onboarding": "Fix 👩" + string(rune(0x200d)) + "💻 onboarding",
		"می" + string(rune(0x200c)) + "خواهم":           "می" + string(rune(0x200c)) + "خواهم",
	} {
		got, ok := NormalizeTitle(in)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeTitle(%q) = %q, %v; want %q", in, got, ok, want)
		}
		if len(got) > apitypes.TitleMaxBytes {
			t.Errorf("NormalizeTitle(%q): %d bytes", in, len(got))
		}
	}
}

// What goes on the wire, through llmwire against a local fake: the least thinking the model allows and an output
// cap with room for it.
func TestTitle_request(t *testing.T) {
	srv := llmwiretest.NewServer(t)
	srv.SetReply("Rename the project")
	m := &fakeMeter{}
	s := &Service{Client: srv.Client(), Provider: "llmwiretest", Model: llmwiretest.ChatModel, Meter: m, Log: discard()}
	if title, ok := s.Title(t.Context(), "s1", "p1", "ich möchte ein projekt in flow renamen"); !ok ||
		title != "Rename the project" {
		t.Fatalf("title %q, %v", title, ok)
	}
	last := srv.Last()
	if n, ok := last.MaxTokens(); !ok || n != titleAnswerTokens+llmwiretest.MinimalOverhead ||
		last.Reasoning() != llmwiretest.MinimalSent {
		t.Errorf("cap %d %v, reasoning %q", n, ok, last.Reasoning())
	}
	if row := m.only(t); row.CostUSD == nil || *row.CostUSD <= 0 || row.InputTokens != 10 || row.OutputTokens != 5 {
		t.Errorf("row %+v", row)
	}
	if row := m.only(t); row.PromptTokens == nil || *row.PromptTokens != 10 {
		t.Errorf("prompt tokens %v", row.PromptTokens)
	}

	// glm-5.3-flash cannot switch thinking off: its lowest level, and 1024 tokens for it on top of the answer.
	glm := llmwire.New(llmwire.Config{BaseURL: srv.URL, Logger: discard()})
	s = &Service{Client: glm, Provider: "zai", Model: "glm-5.3-flash", Log: discard()}
	if _, ok := s.Title(t.Context(), "", "p1", "rename"); !ok {
		t.Fatal("no title")
	}
	if n, _ := srv.Last().MaxTokens(); n != titleAnswerTokens+1024 || srv.Last().Reasoning() != "low" {
		t.Errorf("glm cap %d, reasoning %q", n, srv.Last().Reasoning())
	}
}

// The helper logs only the usage shapes llmwire does not log itself: one total missing, cache lanes beyond the
// prompt. No usage at all and llmwire's warnings are llmwire's own lines.
func TestTitle_usageLogged(t *testing.T) {
	zero, five, ten, hundred, overflow := int64(0), int64(5), int64(10), int64(100), int64(150)
	warning := llmwire.Warning{Kind: llmwire.WarnCompatibility, Feature: "usage", Details: "cache lanes clamped"}
	plain := llmwire.Usage{Input: llmwire.InputTokens{Total: &ten, NoCache: &ten},
		Output: llmwire.OutputTokens{Total: &five}}
	for _, tc := range []struct {
		name     string
		usage    llmwire.Usage
		warnings []llmwire.Warning
		row      string // prompt input output cache_read cache_write reasoning
		logged   []string
	}{
		{name: "no usage", row: "nil 0 0 nil nil nil"},
		{name: "no breakdown", usage: plain, row: "10 10 5 nil nil nil"},
		{name: "llmwire warning", usage: plain, warnings: []llmwire.Warning{warning}, row: "10 10 5 nil nil nil"},
		{name: "prompt only", usage: llmwire.Usage{Input: llmwire.InputTokens{Total: &ten, NoCache: &ten}},
			row: "10 10 0 nil nil nil", logged: []string{`level=WARN msg="helper call usage incomplete" task=title ` +
				`prompt_reported=true completion_reported=false`}},
		{name: "cache overflow", usage: llmwire.Usage{
			Input:  llmwire.InputTokens{Total: &hundred, NoCache: &zero, CacheRead: &overflow},
			Output: llmwire.OutputTokens{Total: &five}}, row: "100 0 5 150 nil nil",
			logged: []string{`level=WARN msg="helper call cache lanes exceed the prompt total" task=title ` +
				`prompt=100 cache_read=150 cache_write=0`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			m := &fakeMeter{}
			s := service(&fakeChat{content: "Rename the project", usage: &tc.usage, warnings: tc.warnings}, m)
			s.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
				ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				}}))
			if _, ok := s.Title(t.Context(), "s1", "p1", "rename"); !ok {
				t.Fatal("no title")
			}
			row := m.only(t)
			lane := func(n *int64) string {
				if n == nil {
					return "nil"
				}
				return fmt.Sprint(*n)
			}
			if got := fmt.Sprintf("%s %d %d %s %s %s", lane(row.PromptTokens), row.InputTokens, row.OutputTokens,
				lane(row.CacheReadTokens), lane(row.CacheWriteTokens), lane(row.ReasoningTokens)); got != tc.row {
				t.Errorf("row %q, want %q", got, tc.row)
			}
			var logged []string
			for line := range strings.Lines(buf.String()) {
				logged = append(logged, strings.TrimSuffix(line, "\n"))
			}
			if !slices.Equal(logged, tc.logged) {
				t.Errorf("logged %q, want %q", logged, tc.logged)
			}
		})
	}
}

// The rows pass the recorder's checks and the table's: one ok, one failed without cost.
func TestTitle_meteredInTheLedger(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rec := &metering.Recorder{Store: metering.SQL{DB: db}}
	s := &Service{Client: &fakeChat{content: "Rename the project"}, Provider: "zai", Model: "glm-5.3-flash",
		Meter: rec, Log: discard()}
	if _, ok := s.Title(t.Context(), "s1", "p1", "rename"); !ok {
		t.Fatal("no title")
	}
	s.Client = &fakeChat{err: errors.New("refused")}
	if _, ok := s.Title(t.Context(), "", "p1", "rename"); ok {
		t.Fatal("title from a failed call")
	}
	rows, err := db.QueryContext(t.Context(), `SELECT task, session_id IS NULL, outcome, error_class, cost_usd IS NULL,
		COALESCE(prompt_tokens, -1), input_tokens, COALESCE(cache_read_tokens, -1), COALESCE(cache_write_tokens, -1),
		COALESCE(reasoning_tokens, -1) FROM metering_helper_calls ORDER BY outcome DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var task, outcome, class string
		var noSession, noCost bool
		var prompt, in, read, write, reasoning int64
		if err := rows.Scan(&task, &noSession, &outcome, &class, &noCost, &prompt, &in, &read, &write,
			&reasoning); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %v %s %s %v %d %d %d %d %d", task, noSession, outcome, class, noCost, prompt,
			in, read, write, reasoning))
	}
	want := []string{"title false ok  true 120 100 15 5 300", "title true error error true -1 0 -1 -1 -1"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// A schedule's name is a title of its prompt: Title's request and answer, metered as its own task with neither
// session nor project, in a row the ledger takes.
func TestScheduleName(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	chat := &fakeChat{content: "**Title:** \"Abhängigkeiten prüfen.\"\n"}
	s := &Service{Client: chat, Provider: "zai", Model: "glm-5.3-flash",
		Meter: &metering.Recorder{Store: metering.SQL{DB: db}}, Log: discard()}
	name, ok := s.ScheduleName(t.Context(), "sc1", "  "+strings.Repeat("ä", 3000))
	if !ok || name != "Abhängigkeiten prüfen" {
		t.Fatalf("name %q, %v", name, ok)
	}
	req := chat.reqs[0]
	if len(req.Messages) != 2 || req.Messages[0].Text != titlePrompt || req.Messages[1].Text != strings.Repeat("ä", 2000) ||
		req.MaxAnswerTokens == nil || *req.MaxAnswerTokens != titleAnswerTokens {
		t.Errorf("request %+v", req)
	}
	s.Client = &fakeChat{content: "---"}
	if name, ok := s.ScheduleName(t.Context(), "sc1", "check the deps"); ok {
		t.Errorf("name %q from an answer that is none", name)
	}
	rows, err := db.QueryContext(t.Context(), `SELECT task || ' ' || (session_id IS NULL) || ' ' || project_id || '|' ||
		outcome || ' ' || error_class FROM metering_helper_calls ORDER BY outcome DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if want := []string{"schedule_name 1 |ok ", "schedule_name 1 |error unusable_answer"}; !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// envMap is a lookup over vars only: no test reads the machine's LLMWIRE_* variables.
func envMap(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
}

// zaiKey is the provider key llmwire reads for glm-5.3-flash; a fixture, not a key.
var zaiKey = map[string]string{"LLMWIRE_ZAI_API_KEY": "fixture-key"}

func TestNew(t *testing.T) {
	if s, err := New("", envMap(nil), nil, nil); s != nil || err != nil {
		t.Errorf("no model: %v, %v", s, err)
	}
	if _, err := New("no-such-model", envMap(zaiKey), nil, discard()); err == nil ||
		strings.Contains(err.Error(), "no-such-model") {
		t.Errorf("unknown model: %v", err)
	}
	// llmwire's own refusal, naming its variable.
	var missing *llmwire.MissingEnvError
	if _, err := New("glm-5.3-flash", envMap(nil), nil, discard()); !errors.As(err, &missing) ||
		missing.Var != "LLMWIRE_ZAI_API_KEY" || !strings.Contains(err.Error(), "LLMWIRE_ZAI_API_KEY") {
		t.Errorf("no key: %v", err)
	}
	if _, err := New("glm-5.3-flash", envMap(map[string]string{"LLMWIRE_ZAI_API_KEY": " "}), nil, discard()); !errors.As(err,
		&missing) {
		t.Errorf("blank key: %v", err)
	}
	if _, err := New("claude-opus-5-5", envMap(map[string]string{"LLMWIRE_ANTHROPIC_API_KEY": "fixture-key"}), nil,
		discard()); err == nil {
		t.Error("a model on Anthropic accepted")
	}
	if _, err := Check("text-embedding-3-small"); err == nil || !strings.Contains(err.Error(), "not a chat model") {
		t.Errorf("an embeddings model: %v", err)
	}
	if p, err := Check("glm-5.3-flash"); err != nil || p.Provider != "zai" {
		t.Errorf("glm-5.3-flash: %+v, %v", p, err)
	}
	s, err := New("glm-5.3-flash", envMap(zaiKey), nil, discard())
	if err != nil || s.Provider != "zai" || s.Model != "glm-5.3-flash" || s.KeyEnv != "LLMWIRE_ZAI_API_KEY" {
		t.Errorf("service %+v, %v", s, err)
	}
}

// The host is llmwire's: a base URL for a provider that ships one is refused by llmwire, naming the variable. A
// LiteLLM gateway's base URL does reach llmwire: the title goes there, under the gateway's key, not Z.ai's.
func TestNew_baseURL(t *testing.T) {
	var stale *llmwire.StaleEnvError
	if _, err := New("glm-5.3-flash", envMap(map[string]string{"LLMWIRE_ZAI_API_KEY": "fixture-key",
		"LLMWIRE_ZAI_BASE_URL": "https://zai.example.com/v4"}), nil, discard()); !errors.As(err, &stale) ||
		stale.Var != "LLMWIRE_ZAI_BASE_URL" {
		t.Errorf("zai base URL: %v", err)
	}
	srv := llmwiretest.NewServer(t)
	srv.SetReply("Rename the project")
	s, err := New("glm-5.3-flash", envMap(map[string]string{"LLMWIRE_LITELLM_MODELS": "glm-5.3-flash",
		"LLMWIRE_LITELLM_BASE_URL": srv.URL, "LLMWIRE_LITELLM_API_KEY": "fixture-gateway-key"}), nil, discard())
	if err != nil || s.Provider != "litellm" || s.KeyEnv != "LLMWIRE_LITELLM_API_KEY" {
		t.Fatalf("gateway: %+v, %v", s, err)
	}
	s.Meter = &fakeMeter{}
	if title, ok := s.Title(t.Context(), "s1", "p1", "rename"); !ok || title != "Rename the project" {
		t.Errorf("gateway title %q, %v", title, ok)
	}
}

// An unknown model's value never reaches the error (it may be a key pasted into the wrong variable); the error lists
// the models the helper takes, and only those.
func TestCheck_unknownModelNotEchoed(t *testing.T) {
	const value = "pasted-key-sentinel"
	_, err := Check(value)
	if err == nil || strings.Contains(err.Error(), value) {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(err.Error(), "glm-5.3-flash") {
		t.Errorf("no model listed: %v", err)
	}
	for _, refused := range []string{"claude-opus-5-5", "text-embedding-3-small"} {
		if strings.Contains(err.Error(), refused) {
			t.Errorf("lists %s, which the helper refuses: %v", refused, err)
		}
	}
	models := Models()
	if len(models) == 0 || !slices.IsSorted(models) {
		t.Errorf("Models() = %q", models)
	}
	for _, id := range models {
		if _, err := Check(id); err != nil {
			t.Errorf("%s listed but refused: %v", id, err)
		}
	}
}
