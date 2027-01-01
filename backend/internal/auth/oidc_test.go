package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	kitauth "github.com/trick77/ship/kit/auth"

	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/httpapi"
)

const (
	publicURL = "https://flow.example.com"
	secret    = "0123456789abcdef0123456789abcdef"
)

// timeline stands in for an area behind the Guard: it answers 200 with the identity the Guard put on the context.
type timeline struct{ httpapi.NotImplemented }

func (timeline) StreamAppEvents(w http.ResponseWriter, r *http.Request) {
	c, _ := kitauth.FromContext(r.Context())
	httpapi.WriteJSON(w, http.StatusOK, map[string]string{"sub": c.Subject})
}

type harness struct {
	t        *testing.T
	provider *fakeProvider
	oidc     *OIDC
	handler  http.Handler
}

// newHarness is Flow's real handler (httpapi.New: routes, Guard, preview rule) in oidc mode against a fake provider.
func newHarness(t *testing.T, subject, group string) *harness {
	t.Helper()
	p := newFakeProvider(t)
	o, err := NewOIDC(t.Context(), config.OIDC{PublicURL: publicURL, Issuer: p.srv.URL, ClientID: p.clientID,
		ClientSecret: p.clientSecret, Subject: subject, Group: group, SessionSecret: secret, SessionTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	h := httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: o,
		Areas:         httpapi.Areas{Auth: o, Timeline: timeline{}},
		IsPreviewHost: func(host string) bool { return strings.HasSuffix(host, ".flow.example.com") }})
	return &harness{t: t, provider: p, oidc: o, handler: h}
}

// do sends one request; header pairs are name, value.
func (h *harness) do(method, path string, cookies []*http.Cookie, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://flow.example.com"+path, nil)
	for _, c := range cookies {
		r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

// login starts a sign-in and plays the provider: the callback URL it sends the browser back to, and the transient
// cookies the browser holds for it.
func (h *harness) login() (callback string, transient []*http.Cookie) {
	h.t.Helper()
	w := h.do("GET", "/api/auth/login", nil)
	if w.Code != http.StatusFound {
		h.t.Fatalf("login %d %s", w.Code, w.Body)
	}
	code, state := h.provider.authorize(h.t, w.Header().Get("Location"))
	return CallbackPath + "?" + url.Values{"code": {code}, "state": {state}}.Encode(), w.Result().Cookies()
}

// signIn runs the whole flow and returns the session cookie.
func (h *harness) signIn() *http.Cookie {
	h.t.Helper()
	callback, transient := h.login()
	w := h.do("GET", callback, transient)
	c := cookie(w, SessionCookie)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" || c == nil || c.Value == "" {
		h.t.Fatalf("callback %d %s %v", w.Code, w.Body, w.Result().Cookies())
	}
	return c
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func session(t *testing.T, h *harness, cookies ...*http.Cookie) (signedIn bool, name string) {
	t.Helper()
	w := h.do("GET", "/api/auth/session", cookies)
	var s struct {
		SignedIn bool   `json:"signedIn"`
		Name     string `json:"name"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &s) != nil {
		t.Fatalf("session %d %s", w.Code, w.Body)
	}
	return s.SignedIn, s.Name
}

// Every refusal at the callback sends the browser back to the app with the same generic marker and no session.
func refused(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/?signin=failed" {
		t.Errorf("callback %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if c := cookie(w, SessionCookie); c != nil {
		t.Errorf("refused callback set a session %+v", c)
	}
}

func TestOIDCSignIn(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	if in, _ := session(t, h); in {
		t.Error("signed in before sign-in")
	}
	c := h.signIn()
	// __Host- (no other host under the parent domain can plant a shadowing cookie), host-only, Secure, HttpOnly, Lax.
	if !strings.HasPrefix(c.Name, "__Host-") || c.Domain != "" || !c.Secure || !c.HttpOnly ||
		c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("session cookie %+v", c)
	}
	if in, name := session(t, h, c); !in || name != "Owner Name" {
		t.Errorf("signed in: %v %q", in, name)
	}
	w := h.do("GET", "/api/events", []*http.Cookie{c})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sub":"owner-sub"`) {
		t.Errorf("guarded route %d %s", w.Code, w.Body)
	}
}

func TestOIDCCallbackWrongState(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	callback, transient := h.login()
	u, _ := url.Parse(callback)
	q := u.Query()
	q.Set("state", "forged")
	refused(t, h.do("GET", CallbackPath+"?"+q.Encode(), transient))
}

func TestOIDCAdmission(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	// Authenticated at the provider, in a group even, but not the configured subject.
	h.provider.signInAs(map[string]any{"sub": "someone-else", "name": "Someone", "groups": []string{"flow-owner"}})
	callback, transient := h.login()
	refused(t, h.do("GET", callback, transient))

	// Admission is checked per request: a session from before a settings change no longer passes.
	h.provider.signInAs(map[string]any{"sub": "owner-sub"})
	c := h.signIn()
	h.oidc.subject = "new-owner"
	if w := h.do("GET", "/api/events", []*http.Cookie{c}); w.Code != http.StatusUnauthorized {
		t.Errorf("stale admission %d", w.Code)
	}
}

func TestOIDCAdmittedByGroup(t *testing.T) {
	h := newHarness(t, "", "flow-owner")
	// Case differs from the setting (IdPs disagree).
	h.provider.signInAs(map[string]any{"sub": "any-sub", "name": "Member", "groups": []string{"Flow-Owner"}})
	c := h.signIn()
	if w := h.do("GET", "/api/events", []*http.Cookie{c}); w.Code != http.StatusOK {
		t.Errorf("group member refused %d %s", w.Code, w.Body)
	}
}

func TestOIDCCrossOrigin(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	c := []*http.Cookie{h.signIn()}
	for _, tc := range []struct {
		name, method, path string
		header             []string
		want               int
	}{
		{"same-origin write", "POST", "/api/projects", []string{"Origin", publicURL}, http.StatusNotImplemented},
		{"cross-site write", "POST", "/api/projects", []string{"Origin", "https://evil.example"}, http.StatusForbidden},
		// Without an Origin the Referer decides; without either nothing says where the write comes from.
		{"write without Origin or Referer", "POST", "/api/projects", nil, http.StatusForbidden},
		{"write with the own Referer", "POST", "/api/projects", []string{"Referer", publicURL + "/x"}, http.StatusNotImplemented},
		{"write with a foreign Referer", "POST", "/api/projects", []string{"Referer", "https://evil.example/x"}, http.StatusForbidden},
		{"cross-site read", "GET", "/api/events", []string{"Origin", "https://evil.example"}, http.StatusForbidden},
		// A preview page shares the site (SameSite does not stop it).
		{"preview origin", "GET", "/api/events", []string{"Origin", "https://s1-5173.flow.example.com"}, http.StatusForbidden},
	} {
		if w := h.do(tc.method, tc.path, c, tc.header...); w.Code != tc.want {
			t.Errorf("%s: %d, want %d (%s)", tc.name, w.Code, tc.want, w.Body)
		}
	}
}

func TestOIDCLogout(t *testing.T) {
	h := newHarness(t, "owner-sub", "")
	c := h.signIn()
	w := h.do("POST", "/api/auth/logout", []*http.Cookie{c}, "Origin", publicURL)
	cleared := cookie(w, SessionCookie)
	if w.Code != http.StatusNoContent || cleared == nil || cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Fatalf("logout %d %+v", w.Code, cleared)
	}
	// A cross-site page cannot sign the owner out: the route is public, so this is the handler's own check.
	if w := h.do("POST", "/api/auth/logout", []*http.Cookie{c}, "Origin", "https://evil.example"); w.Code != http.StatusForbidden ||
		cookie(w, SessionCookie) != nil {
		t.Errorf("cross-site logout %d", w.Code)
	}
}
