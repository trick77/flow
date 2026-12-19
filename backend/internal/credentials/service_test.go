package credentials

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

func newService(t *testing.T) (*Service, *int, *bytes.Buffer) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sealer, _ := NewAESSealer(bytes.Repeat([]byte{3}, 32))
	changes := 0
	var logged bytes.Buffer
	s := &Service{Store: SQL{DB: db}, Sealer: sealer, Changed: func() { changes++ },
		Log: slog.New(slog.NewTextHandler(&logged, nil))}
	return s, &changes, &logged
}

func TestService(t *testing.T) {
	s, changes, logged := newService(t)
	ctx := t.Context()
	tok, err := s.Set(ctx, apitypes.ApiKeyCreate{Kind: apitypes.ApiKeyKindClaudeToken, Value: " fake-token-1\n", Label: "laptop"})
	if err != nil || tok.EnvName != "CLAUDE_CODE_OAUTH_TOKEN" || tok.Label != "laptop" || *changes != 1 {
		t.Fatalf("Set = %+v, %v (changes %d)", tok, err, *changes)
	}
	or, err := s.Set(ctx, apitypes.ApiKeyCreate{Kind: apitypes.ApiKeyKindOpencodeProvider, Provider: "open-router",
		Value: "fake-or"})
	if err != nil || or.EnvName != "OPEN_ROUTER_API_KEY" {
		t.Fatal(or, err)
	}
	// One per kind: a second token replaces the first.
	if _, err := s.Set(ctx, apitypes.ApiKeyCreate{Kind: apitypes.ApiKeyKindClaudeToken, Value: "fake-token-2"}); err != nil {
		t.Fatal(err)
	}
	keys, _ := s.Keys(ctx)
	if len(keys) != 2 {
		t.Errorf("keys %+v", keys)
	}
	e1, _ := s.Env(ctx)
	e2, _ := s.Env(ctx)
	if e2.ClaudeOAuthToken != "fake-token-2" || e2.ProviderKeys["OPEN_ROUTER_API_KEY"] != "fake-or" ||
		e2.Revision <= e1.Revision {
		t.Errorf("env %+v after revision %d", e2, e1.Revision)
	}
	// A row sealed under another key is skipped and logged by kind, never its value, and not listed as stored: no
	// sandbox gets it, so the UI and dev-flow.sh must not count it as configured.
	s.Sealer, _ = NewAESSealer(bytes.Repeat([]byte{4}, 32))
	if e, err := s.current(ctx); err != nil || e.ClaudeOAuthToken != "" {
		t.Errorf("unreadable rows: %+v %v", e, err)
	}
	if out := logged.String(); strings.Contains(out, "fake-") || !strings.Contains(out, "does not open") {
		t.Errorf("log %s", out)
	}
	if keys, err := s.Keys(ctx); err != nil || len(keys) != 0 {
		t.Errorf("unreadable rows listed: %+v %v", keys, err)
	}
}

// Env carries the MCP servers' headers; one that cannot be read leaves them out (nil: flowd keeps its own), never
// the rest of the set. A read with no server is an empty set, which goes out as {} and clears flowd's.
func TestService_mcpHeaders(t *testing.T) {
	s, _, logged := newService(t)
	ctx := t.Context()
	if _, err := s.Set(ctx, apitypes.ApiKeyCreate{Kind: apitypes.ApiKeyKindClaudeToken, Value: "fake-token"}); err != nil {
		t.Fatal(err)
	}
	headers := map[string]map[string]string{"github": {"Authorization": "Bearer fake-pat"}}
	var fail error
	s.MCPHeaders = func(context.Context) (map[string]map[string]string, error) {
		if fail != nil {
			return nil, fail
		}
		return headers, nil
	}
	e, err := s.Env(ctx)
	if err != nil || e.MCPHeaders["github"]["Authorization"] != "Bearer fake-pat" || e.ClaudeOAuthToken != "fake-token" {
		t.Fatalf("env %+v, %v", e, err)
	}
	fail = errors.New("db gone")
	e, err = s.Env(ctx)
	if err != nil || e.MCPHeaders != nil || e.ClaudeOAuthToken != "fake-token" {
		t.Errorf("env with unreadable headers %+v, %v", e, err)
	}
	if out := logged.String(); !strings.Contains(out, "db gone") || strings.Contains(out, "fake-pat") {
		t.Errorf("log %s", out)
	}
	if b, _ := json.Marshal(e); strings.Contains(string(b), "mcpHeaders") {
		t.Errorf("unread headers sent as %s", b)
	}
	fail, headers = nil, nil
	e, err = s.Env(ctx)
	if err != nil || e.MCPHeaders == nil || len(e.MCPHeaders) != 0 {
		t.Fatalf("env with no server %+v, %v", e.MCPHeaders, err)
	}
	if b, _ := json.Marshal(e); !strings.Contains(string(b), `"mcpHeaders":{}`) {
		t.Errorf("no server sent as %s, want mcpHeaders {}", b)
	}
}

// A refused key is invalid_request, never quotes the value, and announces no change. A provider may not take a
// variable Claude reads.
func TestService_refusals(t *testing.T) {
	s, changes, _ := newService(t)
	for name, in := range map[string]apitypes.ApiKeyCreate{
		"line break inside": {Kind: apitypes.ApiKeyKindAnthropic, Value: "fake\nsecret"},
		"claude's variable": {Kind: apitypes.ApiKeyKindOpencodeProvider, Provider: "anthropic", Value: "x"},
	} {
		_, err := s.Set(t.Context(), in)
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if *changes != 0 {
		t.Error("a refused key announced a change")
	}
}

func TestAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &API{Service: s}
	req := httptest.NewRequest("POST", "/api/connections/api-keys",
		strings.NewReader(`{"kind":"anthropic","value":"fake-secret","label":"work"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.CreateAPIKey(w, req)
	if w.Code != 201 || strings.Contains(w.Body.String(), "fake-secret") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	a.GetConnections(w, httptest.NewRequest("GET", "/api/connections", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "fake-secret") || !strings.Contains(w.Body.String(), `"work"`) {
		t.Errorf("connections: %d %s", w.Code, w.Body)
	}
	keys, _ := s.Keys(context.Background())
	req = httptest.NewRequest("DELETE", "/", nil)
	req.SetPathValue("keyId", keys[0].ID)
	w = httptest.NewRecorder()
	a.DeleteAPIKey(w, req)
	if w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
}
