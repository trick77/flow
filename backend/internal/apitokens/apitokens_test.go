package apitokens

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }

func lastUsed(t *testing.T, s *Service, id string) *time.Time {
	t.Helper()
	list, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range list {
		if tok.ID == id {
			return tok.LastUsedAt
		}
	}
	t.Fatalf("token %s gone", id)
	return nil
}

func newService(t *testing.T) (*Service, *sql.DB, *clock) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := newClock()
	var logged bytes.Buffer
	return &Service{Store: SQL{DB: db}, Now: c.now, Log: slog.New(slog.NewTextHandler(&logged, nil))}, db, c
}

// The secret's shape is what redact matches; only its hash is stored.
func TestCreate(t *testing.T) {
	s, db, _ := newService(t)
	tok, secret, err := s.Create(t.Context(), "  laptop agent ", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^flow_[a-z2-7]{52}$`).MatchString(secret) {
		t.Errorf("secret %q", secret)
	}
	if tok.Name != "laptop agent" || tok.Prefix != secret[:9] || tok.ExpiresAt != nil || tok.LastUsedAt != nil {
		t.Errorf("token %+v", tok)
	}
	var stored, prefix string
	if err := db.QueryRowContext(t.Context(), `SELECT hash, prefix FROM api_tokens WHERE id = ?`, tok.ID).
		Scan(&stored, &prefix); err != nil {
		t.Fatal(err)
	}
	if stored != hash(secret) || len(stored) != 64 || strings.Contains(stored, secret[5:]) || prefix != secret[:9] {
		t.Errorf("stored hash %q prefix %q", stored, prefix)
	}
	_, other, _ := s.Create(t.Context(), "other", 30*24*time.Hour)
	if other == secret {
		t.Error("two tokens share a secret")
	}
	for _, name := range []string{"", "   ", strings.Repeat("x", MaxName+1)} {
		var e *apitypes.Error
		if _, _, err := s.Create(t.Context(), name, 0); !errors.As(err, &e) || e.Field != "name" {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, _, err := s.Create(t.Context(), strings.Repeat("ä", MaxName), 0); err != nil {
		t.Errorf("64 characters: %v", err)
	}
}

func TestVerify(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	tok, secret, _ := s.Create(ctx, "ci", time.Hour)
	got, err := s.Verify(ctx, secret)
	if err != nil || got.ID != tok.ID {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, err := s.Verify(ctx, secret+"x"); !errors.Is(err, ErrUnknown) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := s.Verify(ctx, ""); !errors.Is(err, ErrUnknown) {
		t.Errorf("empty: %v", err)
	}
	c.advance(time.Hour)
	if _, err := s.Verify(ctx, secret); !errors.Is(err, ErrExpired) {
		t.Errorf("at expiry: %v", err)
	}
	never, secret2, _ := s.Create(ctx, "forever", 0)
	c.advance(1000 * 24 * time.Hour)
	if got, err := s.Verify(ctx, secret2); err != nil || got.ID != never.ID {
		t.Errorf("no expiry: %+v, %v", got, err)
	}
}

// last_used_at is written on first use and then at most once a minute.
func TestVerifyTouchThrottle(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	tok, secret, _ := s.Create(ctx, "poller", 0)
	first := c.t
	if _, err := s.Verify(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if u := lastUsed(t, s, tok.ID); u == nil || !u.Equal(first) {
		t.Fatalf("first use: %v", u)
	}
	c.advance(59 * time.Second)
	_, _ = s.Verify(ctx, secret)
	if u := lastUsed(t, s, tok.ID); u == nil || !u.Equal(first) {
		t.Errorf("within a minute: %v, want %v", u, first)
	}
	c.advance(time.Second)
	_, _ = s.Verify(ctx, secret)
	if u := lastUsed(t, s, tok.ID); u == nil || !u.Equal(c.t) {
		t.Errorf("after a minute: %v, want %v", u, c.t)
	}
}

func TestListAndDelete(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	a, _, _ := s.Create(ctx, "a", 0)
	c.advance(time.Second)
	b, secretB, _ := s.Create(ctx, "b", 0)
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != b.ID || list[1].ID != a.ID {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if err := s.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, secretB); !errors.Is(err, ErrUnknown) {
		t.Errorf("revoked: %v", err)
	}
	var e *apitypes.Error
	if err := s.Delete(ctx, b.ID); !errors.As(err, &e) || e.Code != apitypes.ErrorCodeNotFound {
		t.Errorf("delete again: %v", err)
	}
}

func TestAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &API{Service: s}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.CreateAPIToken(w, req)
		return w
	}
	if w := post(`{"name":"x","expiresInDays":7}`); w.Code != 400 || !strings.Contains(w.Body.String(), "expiresInDays") {
		t.Errorf("bad lifetime: %d %s", w.Code, w.Body)
	}
	if w := post(`{"name":" ","expiresInDays":0}`); w.Code != 400 {
		t.Errorf("empty name: %d %s", w.Code, w.Body)
	}
	w := post(`{"name":"agent","expiresInDays":30}`)
	if w.Code != 201 || !regexp.MustCompile(`"secret":"flow_[a-z2-7]{52}"`).MatchString(w.Body.String()) ||
		!strings.Contains(w.Body.String(), `"expiresAt"`) {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	a.ListAPITokens(w, httptest.NewRequest("GET", "/api/tokens", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "hash") ||
		!strings.Contains(w.Body.String(), `"name":"agent"`) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	list, _ := s.List(context.Background())
	del := func(id string) int {
		req := httptest.NewRequest("DELETE", "/", nil)
		req.SetPathValue("tokenId", id)
		w := httptest.NewRecorder()
		a.DeleteAPIToken(w, req)
		return w.Code
	}
	if c := del(list[0].ID); c != 204 {
		t.Errorf("delete: %d", c)
	}
	if c := del(list[0].ID); c != 404 {
		t.Errorf("delete again: %d", c)
	}
	w = httptest.NewRecorder()
	a.ListAPITokens(w, httptest.NewRequest("GET", "/api/tokens", nil))
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty list: %s", w.Body)
	}
}
