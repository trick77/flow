package auth

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitokens"
	"github.com/trick77/flow/internal/httpapi"
)

const (
	validSecret   = "flow_validvalidvalidvalidvalidvalidvalidvalidvalidvalidva"
	expiredSecret = "flow_expiredexpiredexpiredexpiredexpiredexpiredexpiredex"
	unknownSecret = "flow_unknownunknownunknownunknownunknownunknownunknownun"
)

// fakeTokens knows validSecret and expiredSecret.
type fakeTokens struct{}

func (fakeTokens) Verify(_ context.Context, plaintext string) (apitokens.Token, error) {
	switch plaintext {
	case validSecret:
		return apitokens.Token{ID: "t1", Prefix: validSecret[:9]}, nil
	case expiredSecret:
		return apitokens.Token{}, apitokens.ErrExpired
	}
	return apitokens.Token{}, apitokens.ErrUnknown
}

// logsArea answers the token routes listLogs and readRawLog with 200.
type logsArea struct{ httpapi.NotImplemented }

// ListLogs says in X-Via-Token whether the request context is marked as a token request.
func (logsArea) ListLogs(w http.ResponseWriter, r *http.Request) {
	if httpapi.ViaToken(r.Context()) {
		w.Header().Set("X-Via-Token", "1")
	}
	w.WriteHeader(http.StatusOK)
}
func (logsArea) ReadRawLog(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

// projectsArea answers createProject (no token route) with 201, so a refusal is the Guard's.
type projectsArea struct{ httpapi.NotImplemented }

func (projectsArea) CreateProject(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
}

type bearerCase struct {
	name, method, path, auth, origin string
	want                             int
	reason                           string
}

// bearerCases hold for both modes: the token path never reaches the cookie or the origin rule.
var bearerCases = []bearerCase{
	{"token GET on a token route", "GET", "/api/logs", "Bearer " + validSecret, "", http.StatusOK, ""},
	{"token GET on another token route", "GET", "/api/logs/raw", "bearer " + validSecret, "", http.StatusOK, ""},
	{"token HEAD on a token route", "HEAD", "/api/logs", "Bearer " + validSecret, "", http.StatusOK, ""},
	{"token HEAD on a non-token route", "HEAD", "/api/events", "Bearer " + validSecret, "", http.StatusForbidden,
		"route not allowed"},
	{"token POST", "POST", "/api/projects", "Bearer " + validSecret, "", http.StatusForbidden, "method not allowed"},
	{"token GET on a non-token route", "GET", "/api/events", "Bearer " + validSecret, "", http.StatusForbidden,
		"route not allowed"},
	{"unknown token", "GET", "/api/logs", "Bearer " + unknownSecret, "", http.StatusUnauthorized, "unknown"},
	{"expired token", "GET", "/api/logs", "Bearer " + expiredSecret, "", http.StatusUnauthorized, "expired"},
	{"malformed header", "GET", "/api/logs", "Bearer " + validSecret + " x", "", http.StatusUnauthorized,
		"malformed header"},
	{"foreign Origin with a token", "GET", "/api/logs", "Bearer " + validSecret, "https://evil.example", http.StatusOK,
		""},
}

func checkBearer(t *testing.T, mode string, c bearerCase, w *httptest.ResponseRecorder, logged *bytes.Buffer) {
	t.Helper()
	if w.Code != c.want {
		t.Errorf("%s: %s: %d %s, want %d", mode, c.name, w.Code, w.Body, c.want)
	}
	out := logged.String()
	if c.reason == "" {
		if out != "" {
			t.Errorf("%s: %s: logged %s", mode, c.name, out)
		}
		return
	}
	hasReason := strings.Contains(out, `reason="`+c.reason+`"`) || strings.Contains(out, "reason="+c.reason+" ")
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, `msg="api token refused"`) || !hasReason ||
		!strings.Contains(out, "ip=") {
		t.Errorf("%s: %s: logged %s", mode, c.name, out)
	}
	if secret := strings.TrimSpace(strings.TrimPrefix(c.auth, "Basic ")); len(secret) > 20 &&
		strings.Contains(out, secret[9:]) {
		t.Errorf("%s: %s: the log holds more than the prefix: %s", mode, c.name, out)
	}
}

func TestOIDCBearer(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	cookie := h.signIn()
	h.oidc.Tokens = fakeTokens{}
	h.handler = httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: h.oidc,
		Areas: httpapi.Areas{Auth: h.oidc, Logs: logsArea{}, Projects: projectsArea{}, Timeline: timeline{}}})
	for _, c := range bearerCases {
		logged := captureLog(h)
		header := []string{"Authorization", c.auth}
		if c.origin != "" {
			header = append(header, "Origin", c.origin)
		}
		checkBearer(t, "oidc", c, h.do(c.method, c.path, nil, header...), logged)
	}
	// Without the header the cookie path is unchanged: no cookie is unauthenticated, the cookie admits, a foreign
	// Origin is refused even with it.
	if w := h.do("GET", "/api/logs", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("no header, no cookie: %d", w.Code)
	}
	if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}); w.Code != http.StatusOK || w.Header().Get("X-Via-Token") != "" {
		t.Errorf("cookie: %d, marked %q", w.Code, w.Header().Get("X-Via-Token"))
	}
	// A token request reaches the handler marked as one.
	if w := h.do("GET", "/api/logs", nil, "Authorization", "Bearer "+validSecret); w.Header().Get("X-Via-Token") != "1" {
		t.Errorf("token request not marked: %d", w.Code)
	}
	if w := h.do("POST", "/api/projects", []*http.Cookie{cookie}, "Origin", publicURL); w.Code != http.StatusCreated {
		t.Errorf("cookie write: %d", w.Code)
	}
	if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}, "Origin", "https://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("cookie, foreign Origin: %d", w.Code)
	}
	// An Authorization header without a Flow token (a proxy's Basic or id-token Bearer) leaves the cookie path as it
	// was: served with the cookie, unauthenticated without it, nothing logged.
	for _, auth := range []string{"Basic dXNlcjpwYXNz", "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig", "Bearer "} {
		logged := captureLog(h)
		if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}, "Authorization", auth); w.Code != http.StatusOK {
			t.Errorf("%q with a cookie: %d %s", auth, w.Code, w.Body)
		}
		if w := h.do("GET", "/api/logs", nil, "Authorization", auth); w.Code != http.StatusUnauthorized {
			t.Errorf("%q without a cookie: %d", auth, w.Code)
		}
		if logged.Len() != 0 {
			t.Errorf("%q: logged %s", auth, logged)
		}
	}
	// A Flow token is judged by the token alone, a valid cookie or not.
	if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}, "Authorization", "Bearer "+unknownSecret); w.Code != http.StatusUnauthorized {
		t.Errorf("unknown flow_ token with a cookie: %d", w.Code)
	}
	// The header decides: a token request with a valid cookie too is judged by the token alone.
	if w := h.do("POST", "/api/projects", []*http.Cookie{cookie}, "Authorization", "Bearer "+validSecret,
		"Origin", publicURL); w.Code != http.StatusForbidden {
		t.Errorf("token and cookie on a write: %d", w.Code)
	}
	// No token store: every bearer request is unauthenticated.
	h.oidc.Tokens = nil
	if w := h.do("GET", "/api/logs", nil, "Authorization", "Bearer "+validSecret); w.Code != http.StatusUnauthorized {
		t.Errorf("no token store: %d", w.Code)
	}
}

func TestDevBearer(t *testing.T) {
	var logged bytes.Buffer
	dev := Dev{Tokens: fakeTokens{}, Log: slog.New(slog.NewTextHandler(&logged, nil))}
	handler := func(d Dev) http.Handler {
		return httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: d,
			Areas: httpapi.Areas{Auth: d, Logs: logsArea{}, Projects: projectsArea{}, Timeline: timeline{}}})
	}
	do := func(h http.Handler, method, path, host string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	h := handler(dev)
	for _, c := range bearerCases {
		logged.Reset()
		header := []string{"Authorization", c.auth}
		if c.origin != "" {
			header = append(header, "Origin", c.origin)
		}
		checkBearer(t, "dev", c, do(h, c.method, c.path, "127.0.0.1:8080", header...), &logged)
	}
	// Without the header: as before.
	if w := do(h, "GET", "/api/logs", "127.0.0.1:8080"); w.Code != http.StatusOK {
		t.Errorf("no header: %d", w.Code)
	}
	if w := do(h, "POST", "/api/projects", "127.0.0.1:8080", "Origin", "http://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("no header, cross-origin write: %d", w.Code)
	}
	// A header without a Flow token takes the dev path as before.
	for _, auth := range []string{"Basic dXNlcjpwYXNz", "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig"} {
		logged.Reset()
		if w := do(h, "GET", "/api/logs", "127.0.0.1:8080", "Authorization", auth); w.Code != http.StatusOK || logged.Len() != 0 {
			t.Errorf("%q: %d, logged %s", auth, w.Code, &logged)
		}
	}
	// The loopback Host check holds for bearer requests too.
	if w := do(h, "GET", "/api/logs", "evil.example:8080", "Authorization", "Bearer "+validSecret); w.Code != http.StatusForbidden {
		t.Errorf("token on a rebound host: %d", w.Code)
	}
	// No token store: every bearer request is unauthenticated.
	if w := do(handler(Dev{}), "GET", "/api/logs", "127.0.0.1:8080", "Authorization", "Bearer "+validSecret); w.Code != http.StatusUnauthorized {
		t.Errorf("no token store: %d", w.Code)
	}
}
