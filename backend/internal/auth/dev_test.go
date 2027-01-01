package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Dev mode admits whoever reaches loopback, so it must keep browsers' other pages out: a non-loopback Host (DNS
// rebinding) and a cross-origin state change (a page posting to 127.0.0.1) are refused. Bearer requests take the
// token path, behind the same Host check.
func TestDevGuard(t *testing.T) {
	dev := Dev{Tokens: fakeTokens{}}
	h := bearerHandler(dev, dev)
	type devCase struct {
		name, method, path, host, origin, auth string
		want                                   int
		via                                    bool
	}
	cases := []devCase{
		{"loopback read", "GET", "/api/logs", "127.0.0.1:8080", "", "", http.StatusOK, false},
		{"localhost write, same origin", "POST", "/api/projects", "localhost:8080", "http://localhost:8080", "", http.StatusCreated, false},
		{"rebound host name", "GET", "/api/logs", "evil.example:8080", "", "", http.StatusForbidden, false},
		{"cross-origin write", "POST", "/api/projects", "127.0.0.1:8080", "http://evil.example", "", http.StatusForbidden, false},
		{"token on a rebound host", "GET", "/api/logs", "evil.example:8080", "", "Bearer " + validSecret, http.StatusForbidden, false},
	}
	for _, c := range bearerCases {
		cases = append(cases, devCase{c.name, c.method, c.path, "127.0.0.1:8080", "", c.auth, c.want, c.via})
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.auth != "" {
			r.Header.Set("Authorization", c.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
		}
		if via := w.Header().Get(viaToken) == "true"; via != c.via {
			t.Errorf("%s: marked as a token's request %t, want %t", c.name, via, c.via)
		}
	}
}
