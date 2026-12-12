package auth

import (
	"context"
	"net/http"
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

// logsArea answers the token route listLogs with 200.
type logsArea struct{ httpapi.NotImplemented }

func (logsArea) ListLogs(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

// projectsArea answers createProject (no token route) with 201, so a refusal is the Guard's.
type projectsArea struct{ httpapi.NotImplemented }

func (projectsArea) CreateProject(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
}

// bearerCases hold for both modes: the token path never reaches the cookie or the origin rule.
var bearerCases = []struct {
	name, method, path, auth string
	want                     int
}{
	{"token GET on a token route", "GET", "/api/logs", "Bearer " + validSecret, http.StatusOK},
	{"token POST", "POST", "/api/projects", "Bearer " + validSecret, http.StatusForbidden},
	{"token GET on a non-token route", "GET", "/api/events", "Bearer " + validSecret, http.StatusForbidden},
	{"unknown token", "GET", "/api/logs", "Bearer " + unknownSecret, http.StatusUnauthorized},
	{"expired token", "GET", "/api/logs", "Bearer " + expiredSecret, http.StatusUnauthorized},
}

func bearerHandler(guard httpapi.Guard, auth httpapi.Auth) http.Handler {
	return httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: guard,
		Areas: httpapi.Areas{Auth: auth, Logs: logsArea{}, Projects: projectsArea{}, Timeline: timeline{}}})
}

func TestOIDCBearer(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	cookie := h.signIn()
	h.oidc.Tokens = fakeTokens{}
	h.handler = bearerHandler(h.oidc, h.oidc)
	for _, c := range bearerCases {
		if w := h.do(c.method, c.path, nil, "Authorization", c.auth); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
		}
	}
	// A proxy's Basic header is no Flow token: the cookie path decides as before.
	if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}, "Authorization", "Basic dXNlcjpwYXNz"); w.Code != http.StatusOK {
		t.Errorf("Basic with a cookie: %d", w.Code)
	}
	// The header decides: a token request with a valid cookie too is judged by the token alone.
	if w := h.do("POST", "/api/projects", []*http.Cookie{cookie}, "Authorization", "Bearer "+validSecret,
		"Origin", publicURL); w.Code != http.StatusForbidden {
		t.Errorf("token and cookie on a write: %d", w.Code)
	}
}
