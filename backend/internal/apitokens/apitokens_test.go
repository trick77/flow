package apitokens

import (
	"bytes"
	"database/sql"
	"errors"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newService(t *testing.T) (*Service, *sql.DB, *clock) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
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
	if tok.Name != "laptop agent" || tok.Prefix != secret[:9] || tok.ExpiresAt != nil {
		t.Errorf("token %+v", tok)
	}
	var stored string
	if err := db.QueryRowContext(t.Context(), `SELECT hash FROM api_tokens WHERE id = ?`, tok.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != hash(secret) || strings.Contains(stored, secret[5:]) {
		t.Errorf("stored hash %q", stored)
	}
}

// An unknown, expired or revoked secret is refused.
func TestVerify(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	tok, secret, _ := s.Create(ctx, "ci", time.Hour)
	if got, err := s.Verify(ctx, secret); err != nil || got.ID != tok.ID {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, err := s.Verify(ctx, secret+"x"); !errors.Is(err, ErrUnknown) {
		t.Errorf("unknown: %v", err)
	}
	other, secret2, _ := s.Create(ctx, "forever", 0)
	c.advance(time.Hour)
	if _, err := s.Verify(ctx, secret); !errors.Is(err, ErrExpired) {
		t.Errorf("at expiry: %v", err)
	}
	if err := s.Delete(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, secret2); !errors.Is(err, ErrUnknown) {
		t.Errorf("revoked: %v", err)
	}
}

// The secret is shown once, at creation; the list never carries it or its hash.
func TestAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &API{Service: s}
	req := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"agent","expiresInDays":30}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.CreateAPIToken(w, req)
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
	list, _ := s.List(t.Context())
	req = httptest.NewRequest("DELETE", "/", nil)
	req.SetPathValue("tokenId", list[0].ID)
	w = httptest.NewRecorder()
	a.DeleteAPIToken(w, req)
	if w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
}
