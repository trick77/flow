package helper

import (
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

	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"

	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// fakeChat answers every call with content (finish its finish reason, default stop) or err.
type fakeChat struct {
	content string
	finish  string
	err     error
	mu      sync.Mutex
	reqs    []llmwire.ChatRequest
}

func (f *fakeChat) Chat(_ context.Context, req llmwire.ChatRequest) (*llmwire.ChatResponse, []llmwire.Warning, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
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
	return &llmwire.ChatResponse{Content: f.content, FinishReason: finish, Usage: usage}, nil, nil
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
	if row.Task != TaskTitle || row.Provider != "zai" || row.ProjectID != "p1" || row.SessionID == nil ||
		*row.SessionID != "s1" || row.Outcome != metering.HelperOK || row.InputTokens != 100 || row.OutputTokens != 1100 {
		t.Errorf("row %+v", row)
	}
	// Only the message's first 2000 characters leave the server.
	if req := chat.reqs[0]; len(req.Messages) != 2 || req.Messages[1].Text != strings.Repeat("ä", 2000) {
		t.Errorf("request %+v", req)
	}
}

func TestTitle_failures(t *testing.T) {
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
	}{
		"error": {&fakeChat{err: errors.New("dial: refused")}, "error"},
		"empty": {&fakeChat{content: "  \n\n"}, "unusable_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			if title, ok := service(tc.chat, m).Title(t.Context(), "s1", "p1", "rename the project"); ok {
				t.Fatalf("title %q", title)
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
}

func TestNormalizeTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Rename a project in Flow":            "Rename a project in Flow",
		"**Titel:** Seitenleiste reparieren!": "Seitenleiste reparieren",
		"# Persist   the\twidth":              "Persist the width",
		"first line\nsecond line":             "first line",
		strings.Repeat("x", 81):               strings.Repeat("x", 80),
		`Umbenennen in "Flow"`:                `Umbenennen in "Flow"`,
		"'Don't retry on 401'":                "Don't retry on 401",
		"__init__":                            "__init__",
		"```\nFix login bug\n```":             "Fix login bug",
		"---":                                 "",
		"bad \x7f char":                       "",
		// Characters that hide or reorder text: the answer is refused.
		"Rename " + string(rune(0x202e)) + "eman": "",
	} {
		if got, ok := NormalizeTitle(in); got != want || ok != (want != "") {
			t.Errorf("NormalizeTitle(%q) = %q, %v; want %q", in, got, ok, want)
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
	if row := m.only(t); row.CostUSD == nil || *row.CostUSD <= 0 {
		t.Errorf("row %+v", row)
	}
}

// The rows pass the recorder's checks and the table's: a title, a failed call, a schedule name.
func TestHelper_meteredInTheLedger(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Service{Client: &fakeChat{content: "Rename the project"}, Provider: "zai", Model: "glm-5.3-flash",
		Meter: &metering.Recorder{Store: metering.SQL{DB: db}}, Log: discard()}
	if _, ok := s.Title(t.Context(), "s1", "p1", "rename"); !ok {
		t.Fatal("no title")
	}
	if name, ok := s.ScheduleName(t.Context(), "sc1", "check the deps"); !ok || name != "Rename the project" {
		t.Fatalf("schedule name %q, %v", name, ok)
	}
	s.Client = &fakeChat{err: errors.New("refused")}
	if _, ok := s.Title(t.Context(), "", "p1", "rename"); ok {
		t.Fatal("title from a failed call")
	}
	rows, err := db.QueryContext(t.Context(), `SELECT task, session_id IS NULL, outcome, error_class, cost_usd IS NULL,
		COALESCE(cache_read_tokens, -1) FROM metering_helper_calls ORDER BY task, outcome DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var task, outcome, class string
		var noSession, noCost bool
		var read int64
		if err := rows.Scan(&task, &noSession, &outcome, &class, &noCost, &read); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %v %s %s %v %d", task, noSession, outcome, class, noCost, read))
	}
	want := []string{"schedule_name true ok  true 15", "title false ok  true 15", "title true error error true -1"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// envMap is a lookup over vars only: no test reads the machine's LLMWIRE_* variables.
func envMap(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
}

func TestNew(t *testing.T) {
	if s, err := New("", envMap(nil), nil, nil); s != nil || err != nil {
		t.Errorf("no model: %v, %v", s, err)
	}
	var missing *llmwire.MissingEnvError
	if _, err := New("glm-5.3-flash", envMap(nil), nil, discard()); !errors.As(err, &missing) {
		t.Errorf("no key: %v", err)
	}
	s, err := New("glm-5.3-flash", envMap(map[string]string{"LLMWIRE_ZAI_API_KEY": "fixture-key"}), nil, discard())
	if err != nil || s.Provider != "zai" || s.Model != "glm-5.3-flash" || s.KeyEnv != "LLMWIRE_ZAI_API_KEY" {
		t.Errorf("service %+v, %v", s, err)
	}
}

// An unknown model's value never reaches the error (it may be a key pasted into the wrong variable); the error lists
// the models the helper takes.
func TestCheck_unknownModelNotEchoed(t *testing.T) {
	const value = "pasted-key-sentinel"
	_, err := Check(value)
	if err == nil || strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), "glm-5.3-flash") {
		t.Fatalf("%v", err)
	}
}
