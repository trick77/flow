package auth

import (
	"context"
	"net/http"
	"strconv"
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

// viaToken is the header in which logsArea says whether the Guard marked the request as a token's.
const viaToken = "X-Via-Token"

// logsArea answers the token route listLogs with 200 and viaToken.
type logsArea struct{ httpapi.NotImplemented }

func (logsArea) ListLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(viaToken, strconv.FormatBool(httpapi.ViaToken(r.Context())))
	w.WriteHeader(http.StatusOK)
}

// projectsArea answers createProject (no token route) with 201, so a refusal is the Guard's.
type projectsArea struct{ httpapi.NotImplemented }

func (projectsArea) CreateProject(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
}

// bearerCases hold for both modes: the token path never reaches the cookie or the origin rule. via: the handler sees a
// token's request, which is what makes it mask secrets in raw text.
var bearerCases = []struct {
	name, method, path, auth string
	want                     int
	via                      bool
}{
	{"token GET on a token route", "GET", "/api/logs", "Bearer " + validSecret, http.StatusOK, true},
	{"token POST", "POST", "/api/projects", "Bearer " + validSecret, http.StatusForbidden, false},
	{"token GET on a non-token route", "GET", "/api/events", "Bearer " + validSecret, http.StatusForbidden, false},
	{"unknown token", "GET", "/api/logs", "Bearer " + unknownSecret, http.StatusUnauthorized, false},
	{"expired token", "GET", "/api/logs", "Bearer " + expiredSecret, http.StatusUnauthorized, false},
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
		w := h.do(c.method, c.path, nil, "Authorization", c.auth)
		if w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
		}
		if via := w.Header().Get(viaToken) == "true"; via != c.via {
			t.Errorf("%s: marked as a token's request %t, want %t", c.name, via, c.via)
		}
	}
	// A proxy's Basic header is no Flow token: the cookie path decides as before.
	if w := h.do("GET", "/api/logs", []*http.Cookie{cookie}, "Authorization", "Basic dXNlcjpwYXNz"); w.Code != http.StatusOK ||
		w.Header().Get(viaToken) != "false" {
		t.Errorf("Basic with a cookie: %d, marked as a token's request %q", w.Code, w.Header().Get(viaToken))
	}
	// The header decides: a token request with a valid cookie too is judged by the token alone.
	if w := h.do("POST", "/api/projects", []*http.Cookie{cookie}, "Authorization", "Bearer "+validSecret,
		"Origin", publicURL); w.Code != http.StatusForbidden {
		t.Errorf("token and cookie on a write: %d", w.Code)
	}
}
