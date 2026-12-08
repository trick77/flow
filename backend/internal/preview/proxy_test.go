package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxes"
)

// get sends a request to a preview host through the handler; signed adds the host's cookie.
func (r *rig) get(host, path string, signed bool, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "https://"+host+path, nil)
	if signed {
		ck := r.s.cookies.Issue(hostname(host))
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	return w
}

func TestProxy_signIn(t *testing.T) {
	r := newRig(t)
	if w := r.get(hostA, "/", false, nil); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "Open the preview from Flow") {
		t.Errorf("without a cookie: %d %s", w.Code, w.Body)
	}
	tok, _ := r.s.tickets.Issue(hostA, "")
	w := r.get(hostA, ticketPath+"?t="+tok, false, nil)
	res := w.Result()
	if w.Code != http.StatusSeeOther || res.Header.Get("Location") != "/" ||
		res.Header.Get("Referrer-Policy") != "strict-origin" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("redeem: %d %v", w.Code, res.Header)
	}
	cks := res.Cookies()
	if len(cks) != 1 || cks[0].Name != CookieName || cks[0].Domain != "" || !cks[0].Secure || !cks[0].HttpOnly ||
		cks[0].SameSite != http.SameSiteNoneMode || !cks[0].Partitioned {
		t.Fatalf("cookie set: %+v", cks)
	}
	if sc := res.Header.Get("Set-Cookie"); !strings.Contains(sc, "SameSite=None") || !strings.Contains(sc, "Partitioned") {
		t.Errorf("Set-Cookie %q", sc)
	}
	req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "preview of port 3000" {
		t.Errorf("with the cookie: %d %s", w.Code, w.Body)
	}
	// The cookie of one port's host is no good on another port's.
	req = httptest.NewRequest("GET", "https://preview-0123456789ab-4000.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("cookie on another port: %d", w.Code)
	}
	if w := r.get(hostA, ticketPath+"?t="+tok, false, nil); w.Code != http.StatusForbidden {
		t.Errorf("replayed ticket: %d", w.Code)
	}
	tok, _ = r.s.tickets.Issue(hostB, "")
	if w := r.get(hostA, ticketPath+"?t="+tok, false, nil); w.Code != http.StatusForbidden {
		t.Errorf("ticket of another host: %d", w.Code)
	}
}

// The app sees the browser's cookies as sent, but never Flow's preview cookie or Authorization; of its Set-Cookie
// values, Domain ones and ones naming Flow's cookie are dropped, host-only ones pass.
func TestProxy_strips(t *testing.T) {
	r := newRig(t)
	var seen http.Header
	var setCookies []string
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = req.Header.Clone()
		for _, v := range setCookies {
			w.Header().Add("Set-Cookie", v)
		}
		_, _ = w.Write([]byte("ok"))
	}))
	send := func(host string) *httptest.ResponseRecorder {
		t.Helper()
		ck := r.s.cookies.Issue(host)
		req := httptest.NewRequest("GET", "https://"+host+"/app", nil)
		req.Header.Set("Authorization", "Bearer flow-token")
		req.Header.Add("Cookie", "app=1; "+CookieName+"="+ck.Value+"; authelia_session=sso; sid=abc")
		req.Header.Add("Cookie", "theme=dark; "+DevCookieName+"=x; Authelia_Session=other; wide=1")
		w := httptest.NewRecorder()
		r.s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("proxied: %d %s", w.Code, w.Body)
		}
		return w
	}

	setCookies = []string{
		"app=1; Path=/; HttpOnly",
		"wide=1; Domain=example.com; Path=/",
		"dotted=1; Path=/; domain=.example.com",
		"theme=dark",
		CookieName + "=forged; Path=/; Secure",
		DevCookieName + "=forged",
		"authelia_session=planted; Path=/",
	}
	w := send(hostA)
	if seen.Get("Authorization") != "" {
		t.Errorf("Authorization reached the app: %q", seen.Get("Authorization"))
	}
	// The drop list (default authelia_session) matches exactly: another case is another cookie.
	if c := seen.Values("Cookie"); len(c) != 1 || c[0] != "app=1; sid=abc; theme=dark; Authelia_Session=other; wide=1" {
		t.Errorf("app saw cookies %q", c)
	}
	if got := w.Result().Header.Values("Set-Cookie"); strings.Join(got, "|") != "app=1; Path=/; HttpOnly|theme=dark" {
		t.Errorf("Set-Cookie passed: %q", got)
	}

	// A request with only Flow's cookie reaches the app with none.
	req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: r.s.cookies.Issue(hostA).Value})
	r.s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if c := seen.Values("Cookie"); len(c) != 0 {
		t.Errorf("only Flow's cookie: app saw %q", c)
	}
}

// A custom drop list replaces the default; an empty one drops Flow's cookie only.
func TestProxy_dropList(t *testing.T) {
	for _, tc := range []struct {
		drop []string
		want string
	}{
		{[]string{"_oauth2_proxy", "KEYCLOAK_IDENTITY"}, "authelia_session=sso; app=1"},
		{nil, "authelia_session=sso; _oauth2_proxy=p; KEYCLOAK_IDENTITY=k; app=1"},
	} {
		r := newRig(t)
		r.s.dropCookies = map[string]bool{}
		for _, n := range tc.drop {
			r.s.dropCookies[n] = true
		}
		var seen string
		r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			seen = req.Header.Get("Cookie")
			w.Header().Add("Set-Cookie", "KEYCLOAK_IDENTITY=x")
			w.Header().Add("Set-Cookie", "app=2")
		}))
		ck := r.s.cookies.Issue(hostA)
		req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
		req.Header.Set("Cookie", "authelia_session=sso; _oauth2_proxy=p; "+CookieName+"="+ck.Value+
			"; KEYCLOAK_IDENTITY=k; app=1")
		w := httptest.NewRecorder()
		r.s.Handler().ServeHTTP(w, req)
		if seen != tc.want {
			t.Errorf("drop %q: app saw %q, want %q", tc.drop, seen, tc.want)
		}
		wantSet := "KEYCLOAK_IDENTITY=x|app=2"
		if len(tc.drop) > 0 {
			wantSet = "app=2"
		}
		if got := strings.Join(w.Result().Header.Values("Set-Cookie"), "|"); got != wantSet {
			t.Errorf("drop %q: Set-Cookie %q, want %q", tc.drop, got, wantSet)
		}
	}
}

func TestProxy_crossSession(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"no origin", nil, http.StatusOK},
		{"Flow's origin", map[string]string{"Origin": "https://flow.example.com"}, http.StatusOK},
		{"same session, other port", map[string]string{"Origin": "https://preview-0123456789ab-4000.example.com"}, http.StatusOK},
		{"other session's origin", map[string]string{"Origin": "https://" + hostB}, http.StatusForbidden},
		{"other session's referer", map[string]string{"Referer": "https://" + hostB + "/x",
			"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"referer without fetch metadata", map[string]string{"Referer": "https://" + hostB + "/x"}, http.StatusForbidden},
		{"referer vouched same-origin", map[string]string{"Referer": "https://" + hostB + "/x",
			"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"Flow's referer", map[string]string{"Referer": "https://flow.example.com/s/1",
			"Sec-Fetch-Site": "same-site"}, http.StatusOK},
		// A no-cors GET from another session's page with referrerPolicy no-referrer: neither header, same site.
		{"no-cors GET, no origin, same-site", map[string]string{"Sec-Fetch-Site": "same-site",
			"Sec-Fetch-Mode": "no-cors"}, http.StatusForbidden},
		{"no-cors GET, no origin, cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"other site's origin", map[string]string{"Origin": "https://evil.example.net", "Sec-Fetch-Site": "cross-site"},
			http.StatusForbidden},
		{"other site's referer", map[string]string{"Referer": "https://evil.example.net/", "Sec-Fetch-Site": "cross-site"},
			http.StatusForbidden},
		{"sibling host's origin", map[string]string{"Origin": "https://wiki.example.com", "Sec-Fetch-Site": "same-site"},
			http.StatusForbidden},
		{"origin of another session, referer of Flow", map[string]string{"Origin": "https://" + hostB,
			"Referer": flowOrigin + "/", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"same session's origin, same-site", map[string]string{"Origin": "https://preview-0123456789ab-4000.example.com",
			"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors"}, http.StatusOK},
		{"same session's referer, same-site", map[string]string{"Referer": "https://preview-0123456789ab-4000.example.com/",
			"Sec-Fetch-Site": "same-site"}, http.StatusOK},
		{"Flow's origin, cross-site", map[string]string{"Origin": flowOrigin, "Sec-Fetch-Site": "cross-site"},
			http.StatusOK},
		{"own page, same-origin", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"typed in, none", map[string]string{"Sec-Fetch-Site": "none"}, http.StatusOK},
	} {
		if w := r.get(hostA, "/", true, tc.hdr); w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

// The preview domain may be Flow's own host: that host itself stays Flow's, and the site rule still tells Flow's
// origin from another session's preview.
func TestProxy_domainIsFlowsHost(t *testing.T) {
	r := newRig(t)
	const own = "flow.example.com"
	s, err := New(Options{Domain: own, Scheme: "https", FlowOrigins: []string{"https://" + own},
		Secret: strings.Repeat("s", 32), Sessions: r.store, Sandbox: r.sb, Activity: r.touches,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	hostA := Host{Short: ShortID(idA), Port: 3000}.Name(own)
	hostB := Host{Short: ShortID(idB), Port: 3000}.Name(own)
	if s.IsPreviewHost(own) || !s.IsPreviewHost(hostA) {
		t.Errorf("IsPreviewHost: %s %v, %s %v", own, s.IsPreviewHost(own), hostA, s.IsPreviewHost(hostA))
	}
	if w := r.get(hostA, "/", true, map[string]string{"Origin": "https://" + own,
		"Sec-Fetch-Site": "same-site"}); w.Code != http.StatusOK {
		t.Errorf("from Flow: %d %s", w.Code, w.Body)
	}
	if w := r.get(hostA, "/", true, map[string]string{"Origin": "https://" + hostB,
		"Sec-Fetch-Site": "same-site"}); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "Only Flow and this session") {
		t.Errorf("from another session's preview: %d %s", w.Code, w.Body)
	}
}

// Flow's panel frame and the new tab Flow points at the ticket both navigate with Flow's origin as Referer: the
// ticket and the redirect after it (whose Referer stays Flow's, the ticket's Referrer-Policy is strict-origin) pass.
func TestProxy_navigationsFromFlow(t *testing.T) {
	r := newRig(t)
	for name, hdr := range map[string]map[string]string{
		"iframe": {"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe",
			"Referer": flowOrigin + "/"},
		"new tab": {"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document",
			"Referer": flowOrigin + "/"},
		"dev iframe, cross-site": {"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate",
			"Sec-Fetch-Dest": "iframe", "Referer": flowOrigin + "/s/0190a1b2"},
	} {
		tok, _ := r.s.tickets.Issue(hostA, "")
		w := r.get(hostA, ticketPath+"?t="+tok, false, hdr)
		cks := w.Result().Cookies()
		if w.Code != http.StatusSeeOther || len(cks) != 1 {
			t.Errorf("%s: ticket %d", name, w.Code)
			continue
		}
		req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
		req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: redirect target %d", name, rec.Code)
		}
	}
	// The same navigation from another session's page is refused, ticket and all.
	tok, _ := r.s.tickets.Issue(hostA, "")
	if w := r.get(hostA, ticketPath+"?t="+tok, false, map[string]string{"Sec-Fetch-Site": "same-site",
		"Sec-Fetch-Mode": "navigate", "Referer": "https://" + hostB + "/"}); w.Code != http.StatusForbidden {
		t.Errorf("ticket from another session's page: %d", w.Code)
	}
}

// Nothing reaches the session lookup before the cookie is checked; with it, lookups are reused for lookupTTL.
func TestProxy_lookupAfterCookie(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	for _, w := range []*httptest.ResponseRecorder{
		r.get(hostA, "/", false, nil),
		r.get(hostA, "/app.js", false, nil),
		r.get(hostA, ticketPath+"?t=nope", false, nil),
	} {
		if w.Code != http.StatusForbidden {
			t.Errorf("unauthenticated: %d", w.Code)
		}
	}
	if *r.store.calls != 0 {
		t.Errorf("%d session lookups without a cookie", *r.store.calls)
	}
	for range 5 {
		r.get(hostA, "/", true, nil)
	}
	if *r.store.calls != 1 {
		t.Errorf("%d lookups for five requests", *r.store.calls)
	}
	now = now.Add(lookupTTL)
	r.get(hostA, "/", true, nil)
	if *r.store.calls != 2 {
		t.Errorf("%d lookups after the TTL", *r.store.calls)
	}
}

func TestProxy_states(t *testing.T) {
	r := newRig(t)
	if w := r.get("preview-cccccccccccc-3000.example.com", "/", true, nil); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("archived session: %d %v", w.Code, w.Header())
	}
	if w := r.get("preview-dddddddddddd-3000.example.com", "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown session: %d", w.Code)
	}
	if w := r.get("flow.example.com", "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("not a preview host: %d", w.Code)
	}
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("not warm: %d", w.Code)
	}
	if n := r.touches.count(idA); n != 0 {
		t.Errorf("refused requests touched the session %d times", n)
	}
}

// A preview host whose port another session's listener holds answers a page instead of the app; a shared port and
// one nobody listens on pass to flowd.
func TestProxy_otherSession(t *testing.T) {
	r := newRig(t)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 3000, Session: idB}, {Port: 5432}})
	w := r.get(hostA, "/", true, nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(w.Body.String(), "belongs to another session") {
		t.Errorf("another session's port: %d %s", w.Code, w.Body)
	}
	if n := r.touches.count(idA); n != 0 {
		t.Errorf("refused request touched the session %d times", n)
	}
	if w := r.get(hostB, "/", true, nil); w.Code != http.StatusOK || w.Body.String() != "preview of port 3000" {
		t.Errorf("own port: %d %s", w.Code, w.Body)
	}
	for _, host := range []string{"preview-0123456789ab-5432.example.com", "preview-0123456789ab-9000.example.com"} {
		if w := r.get(host, "/", true, nil); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", host, w.Code, w.Body)
		}
	}
}

// A stray is served under any session's host, and a request to one opens it in that session alone, no ticket needed;
// a refused request and one racing the archive open nothing.
func TestProxy_stray(t *testing.T) {
	r := newRig(t)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 3000, Stray: true}, {Port: 4000, Session: idB}})
	flagged := func(id string) bool {
		t.Helper()
		w := r.call(r.s.API().ListPreviews, "GET", id, "", "")
		var got apitypes.PreviewList
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		i := slices.IndexFunc(got.Items, func(p apitypes.Preview) bool { return p.Port == 3000 })
		if i < 0 {
			t.Fatalf("session %s does not list the stray: %+v", id, got.Items)
		}
		return got.Items[i].Stray
	}
	if w := r.get("preview-0123456789ab-4000.example.com", "/", true, nil); w.Code != http.StatusForbidden {
		t.Errorf("another session's port: %d %s", w.Code, w.Body)
	}
	if w := r.get(hostA, "/", false, nil); w.Code != http.StatusForbidden {
		t.Errorf("signed out: %d", w.Code)
	}
	if !flagged(idA) || !flagged(idB) {
		t.Error("the stray counts as opened before any request was served")
	}
	for range 2 {
		if w := r.get(hostA, "/", true, nil); w.Code != http.StatusOK || w.Body.String() != "preview of port 3000" {
			t.Errorf("A's host: %d %s", w.Code, w.Body)
		}
	}
	if flagged(idA) || !flagged(idB) {
		t.Errorf("after A's request: flagged in A %v, in B %v", flagged(idA), flagged(idB))
	}
	if w := r.get(hostB, "/", true, nil); w.Code != http.StatusOK {
		t.Errorf("B's host: %d %s", w.Code, w.Body)
	}
	if flagged(idB) {
		t.Error("B's request did not open the stray")
	}

	r = newRig(t)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 3000, Stray: true}})
	r.sb.onWarm = func() { r.s.Forget(idA) }
	r.get(hostA, "/", true, nil)
	r.s.mu.Lock()
	n := len(r.s.strays)
	r.s.mu.Unlock()
	if n != 0 {
		t.Error("a request racing the archive opened the stray")
	}
}

// flowd's own refusal of a port nothing listens on becomes a page; an app's own 404 passes as it is, and the marker
// header never reaches the browser.
func TestProxy_nothingListening(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(headerPortRefused, "1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found","detail":"port 3000 is not reachable"}`)
	}))
	w := r.get(hostA, "/", true, nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(w.Body.String(), "Nothing listens on this port yet") || strings.Contains(w.Body.String(), "not_found") ||
		w.Header().Get(headerPortRefused) != "" {
		t.Errorf("flowd's refusal: %d %v %s", w.Code, w.Header(), w.Body)
	}

	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found"}`)
	}))
	w = r.get(hostA, "/missing", true, nil)
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") != "application/json" ||
		w.Body.String() != `{"code":"not_found"}` {
		t.Errorf("app's 404: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestProxy_touch(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	for range 3 {
		r.get(hostA, "/", true, nil)
	}
	if n := r.touches.count(idA); n != 1 {
		t.Errorf("touched %d times in a minute", n)
	}
	now = now.Add(touchEvery)
	r.get(hostA, "/", true, nil)
	if n := r.touches.count(idA); n != 2 {
		t.Errorf("touched %d times after a minute", n)
	}
}

// Preview hosts never reach the API: httpapi dispatches them to the preview handler first. Flow's own host still
// refuses a request from a preview page (preview_origin).
func TestProxy_hostBeforeAPI(t *testing.T) {
	r := newRig(t)
	h := httpapi.New(httpapi.Options{Version: "v", Static: http.NotFoundHandler(), IsPreviewHost: r.s.IsPreviewHost,
		Preview: r.s.Handler(), Areas: httpapi.Areas{Previews: r.s.API()}})
	req := httptest.NewRequest("GET", "https://"+hostA+"/api/version", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Open the preview from Flow") {
		t.Errorf("api on a preview host: %d %s", w.Code, w.Body)
	}
	req = httptest.NewRequest("GET", "https://flow.example.com/api/version", nil)
	req.Header.Set("Origin", "https://"+hostA)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var e apitypes.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != http.StatusForbidden || e.Code != apitypes.ErrorCodePreviewOrigin {
		t.Errorf("api from a preview page: %d %s", w.Code, w.Body)
	}
}

// The reverse proxy in front of flowd hijacks before it writes the backend's 101, from the header it copies after
// hijacking: that head is filtered on the connection.
func TestProxy_upgradeHeadAfterHijack(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x-test\r\n" +
			"Set-Cookie: wide=1; Path=/; Domain=example.com\r\nSet-Cookie: own=1; Path=/\r\n\r\nhello")
		_ = brw.Flush()
		b := make([]byte, 4)
		if _, err := io.ReadFull(conn, b); err == nil {
			_, _ = conn.Write(b)
		}
	}))
	srv := httptest.NewServer(r.s.Handler())
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(waittest.HangGuard))
	ck := r.s.cookies.Issue(hostA)
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+hostA+"\r\nConnection: Upgrade\r\nUpgrade: x-test\r\n"+
		"Cookie: "+ck.Name+"="+ck.Value+"\r\n\r\n")
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols ||
		strings.Join(res.Header.Values("Set-Cookie"), "|") != "own=1; Path=/" {
		t.Errorf("101: %d %v", res.StatusCode, res.Header)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "hello" {
		t.Fatalf("after the head: %q, %v", b, err)
	}
	_, _ = io.WriteString(conn, "ping")
	b = make([]byte, 4)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "ping" {
		t.Errorf("echo: %q, %v", b, err)
	}
}

// A head that outgrows maxHead is never written: the write fails, and every later one, so the proxy aborts.
func TestHeadFilter_tooLong(t *testing.T) {
	r := newRig(t)
	for name, head := range map[string]string{
		"no end": "HTTP/1.1 101 Switching Protocols\r\nSet-Cookie: wide=1; Domain=example.com\r\nX: " +
			strings.Repeat("a", maxHead) + "\r\n",
		"end past the limit": "HTTP/1.1 101 Switching Protocols\r\nX: " + strings.Repeat("a", maxHead) +
			"\r\nSet-Cookie: wide=1; Domain=example.com\r\n\r\n",
	} {
		var out bytes.Buffer
		bw := bufio.NewWriter(&out)
		hf := &headFilter{w: bw, keep: r.s.keepSetCookie}
		var err error
		for chunk := range slices.Chunk([]byte(head), 4096) {
			if _, err = hf.Write(chunk); err != nil {
				break
			}
		}
		_ = bw.Flush()
		if !errors.Is(err, errHeadTooLong) || out.Len() != 0 {
			t.Errorf("%s: err %v, %d bytes written", name, err, out.Len())
		}
		if _, err := hf.Write([]byte("\r\n\r\n")); !errors.Is(err, errHeadTooLong) {
			t.Errorf("%s: a later write: %v", name, err)
		}
	}
}

// Through the handler: the client gets no response at all, the connection closes.
func TestProxy_upgradeHeadTooLong(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nSet-Cookie: wide=1; Domain=example.com\r\nX: " +
			strings.Repeat("a", maxHead+10))
		_ = brw.Flush()
	}))
	srv := httptest.NewServer(r.s.Handler())
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(waittest.HangGuard))
	ck := r.s.cookies.Issue(hostA)
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+hostA+"\r\nConnection: Upgrade\r\nUpgrade: x-test\r\n"+
		"Cookie: "+ck.Name+"="+ck.Value+"\r\n\r\n")
	b, err := io.ReadAll(conn)
	if err != nil || len(b) != 0 {
		t.Errorf("client read %d bytes, %v", len(b), err)
	}
}

// Proxied requests reuse Warm's flowd for warmTTL; a Warm error is not kept, nor a flowd the proxy could not reach.
func TestProxy_warmCache(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	for range 20 {
		if w := r.get(hostA, "/", true, nil); w.Code != http.StatusOK {
			t.Fatalf("proxied: %d", w.Code)
		}
	}
	if n := r.sb.calls.Load(); n != 1 {
		t.Errorf("%d Warm calls for 20 requests", n)
	}
	now = now.Add(warmTTL)
	r.get(hostA, "/", true, nil)
	if n := r.sb.calls.Load(); n != 2 {
		t.Errorf("%d Warm calls after the TTL", n)
	}

	r.s.dropWarm(r.fake)
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	for range 3 {
		if w := r.get(hostA, "/", true, nil); w.Code != http.StatusServiceUnavailable {
			t.Errorf("not warm: %d", w.Code)
		}
	}
	if n := r.sb.calls.Load(); n != 5 {
		t.Errorf("%d Warm calls, want an error not cached", n)
	}

	// flowd unreachable through the proxy (its 502) drops the cached flowd.
	r.sb.api, r.sb.err = r.fake, nil
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "flowd unreachable", http.StatusBadGateway)
	}))
	r.get(hostA, "/", true, nil)
	r.get(hostA, "/", true, nil)
	if n := r.sb.calls.Load(); n != 7 {
		t.Errorf("%d Warm calls, want the unreachable flowd dropped", n)
	}
}

// Dev mode trusts every http loopback origin, whatever its port (Vite's dev server); nothing else is widened.
func TestProxy_trustLoopback(t *testing.T) {
	for _, trust := range []bool{false, true} {
		r := newRig(t)
		r.s.trustLoopback = trust
		for _, tc := range []struct {
			hdr  map[string]string
			want bool // admitted with trust
		}{
			{map[string]string{"Origin": "http://localhost:5173", "Sec-Fetch-Site": "cross-site"}, true},
			{map[string]string{"Referer": "http://127.0.0.1:5173/s/1", "Sec-Fetch-Site": "cross-site"}, true},
			{map[string]string{"Referer": "http://[::1]:8080/", "Sec-Fetch-Site": "same-site"}, true},
			{map[string]string{"Origin": "https://localhost:5173", "Sec-Fetch-Site": "cross-site"}, false},
			{map[string]string{"Origin": "http://evil.localhost:5173", "Sec-Fetch-Site": "cross-site"}, false},
			{map[string]string{"Origin": "http://127.0.0.2:5173", "Sec-Fetch-Site": "cross-site"}, false},
		} {
			want := http.StatusForbidden
			if trust && tc.want {
				want = http.StatusOK
			}
			if w := r.get(hostA, "/", true, tc.hdr); w.Code != want {
				t.Errorf("trust %v, %v: %d, want %d", trust, tc.hdr, w.Code, want)
			}
		}
	}
}

func TestFilterHead(t *testing.T) {
	r := newRig(t)
	head := "HTTP/1.1 101 Switching Protocols\r\nset-cookie: a=1; domain=.example.com\r\nSet-Cookie: b=2\r\n" +
		"Set-Cookie: c=3; Domain=\r\nSet-Cookie: authelia_session=x\r\nX: y\r\n"
	want := "HTTP/1.1 101 Switching Protocols\r\nSet-Cookie: b=2\r\nSet-Cookie: c=3; Domain=\r\nX: y\r\n"
	if got := string(filterHead([]byte(head), r.s.keepSetCookie)); got != want {
		t.Errorf("filterHead =\n%q\nwant\n%q", got, want)
	}
}

func TestProxy_webSocket(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Add("Set-Cookie", "wide=1; Domain=example.com")
		c, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		typ, b, err := c.Read(req.Context())
		if err != nil {
			return
		}
		_ = c.Write(req.Context(), typ, append([]byte("echo "), b...))
	}))
	srv := httptest.NewServer(r.s.Handler())
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
	ck := r.s.cookies.Issue(hostA)
	ctx, cancel := context.WithTimeout(t.Context(), waittest.HangGuard)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "ws://"+hostA+"/hmr", &websocket.DialOptions{HTTPClient: client,
		HTTPHeader: http.Header{"Cookie": {ck.Name + "=" + ck.Value}}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = c.CloseNow() }()
	if sc := res.Header.Values("Set-Cookie"); len(sc) != 0 {
		t.Errorf("101 carried %q", sc)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, b, err := c.Read(ctx); err != nil || string(b) != "echo hi" {
		t.Errorf("read %q, %v", b, err)
	}
	if n := r.touches.count(idA); n != 1 {
		t.Errorf("touched %d times", n)
	}
	// The upgrade is logged as the 101 it was once the socket ends, not as a 200.
	_ = c.Close(websocket.StatusNormalClosure, "")
	var got []previewRequest
	waittest.For(t, "the upgrade recorded", func() bool {
		_, got = r.s.requests(idA, 0, 0, false)
		return len(got) > 0
	})
	if len(got) != 1 || got[0].path != "/hmr" || got[0].status != http.StatusSwitchingProtocols {
		t.Errorf("recorded %+v", got)
	}
}

// filesHandler replaces a flowd's Files with h.
type filesHandler struct {
	flowdproto.API
	h http.Handler
}

func (f filesHandler) Files(string) http.Handler { return f.h }

// A port 0 host serves the files of the session's directory through flowd: signed GET and HEAD only, flowd's 404 and
// the root as a page, Flow's cookies and Authorization never forwarded, a directory's relative redirect as flowd sent
// it.
func TestProxy_files(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	const files = "preview-0123456789ab-0.example.com"
	r.fake.SetFiles(idA, map[string]string{"repo/index.html": "<h1>hi</h1>"})
	// Another session's listener on "port 0" does not matter: the files host is never checked against the scan.
	r.fake.SetPorts([]flowdproto.Listener{{Port: 0, Session: idB}})

	if w := r.get(files, "/repo/index.html", false, nil); w.Code != http.StatusForbidden {
		t.Errorf("unsigned: %d", w.Code)
	}
	w := r.get(files, "/repo/index.html", true, nil)
	if w.Code != http.StatusOK || w.Body.String() != "<h1>hi</h1>" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("signed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	for _, p := range []string{"/repo/.git/config", "/repo/missing.html", "/"} {
		w := r.get(files, p, true, nil)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "No such file") ||
			!strings.Contains(w.Body.String(), "not in the session's directory") ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %v %s", p, w.Code, w.Header(), w.Body)
		}
	}
	ck := r.s.cookies.Issue(files)
	for _, m := range []string{"HEAD", "POST", "PUT", "DELETE"} {
		req := httptest.NewRequest(m, "https://"+files+"/repo/index.html", nil)
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
		w := httptest.NewRecorder()
		r.s.Handler().ServeHTTP(w, req)
		want := http.StatusMethodNotAllowed
		if m == "HEAD" {
			want = http.StatusOK
		}
		if w.Code != want || (want == http.StatusMethodNotAllowed && w.Header().Get("Allow") != "GET, HEAD") {
			t.Errorf("%s: %d %v", m, w.Code, w.Header())
		}
	}
	if n := r.touches.count(idA); n != 1 {
		t.Errorf("touched %d times in a minute", n)
	}
	now = now.Add(touchEvery)
	r.get(files, "/repo/index.html", true, nil)
	if n := r.touches.count(idA); n != 2 {
		t.Errorf("touched %d times after a minute", n)
	}

	var seen http.Header
	r.sb.api = filesHandler{API: r.fake, h: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = req.Header.Clone()
		if req.URL.Path != "/repo/docs" || req.URL.RawQuery != "v=1" {
			t.Errorf("flowd got %s?%s", req.URL.Path, req.URL.RawQuery)
		}
		w.Header().Set("Location", "./docs/?v=1")
		w.WriteHeader(http.StatusFound)
	})}
	r.s.dropWarm(r.fake)
	w = r.get(files, "/repo/docs?v=1", false, map[string]string{"Authorization": "Bearer x",
		"Cookie": ck.Name + "=" + ck.Value + "; authelia_session=s; app=1"})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "./docs/?v=1" {
		t.Errorf("directory redirect: %d %v", w.Code, w.Header())
	}
	if seen.Get("Authorization") != "" || seen.Get("Cookie") != "app=1" {
		t.Errorf("flowd saw %v", seen)
	}
}

// An unclean files path reaches flowd cleaned (its mux would redirect to its own route's path); a redirect flowd
// answers to an absolute path or URL becomes the "No such file" page, a relative one passes.
func TestProxy_filesCleanPath(t *testing.T) {
	r := newRig(t)
	const files = "preview-0123456789ab-0.example.com"
	var got string
	loc := ""
	r.sb.api = filesHandler{API: r.fake, h: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got = req.URL.EscapedPath()
		if loc != "" {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})}
	for in, want := range map[string]string{
		"/repo//index.html":         "/repo/index.html",
		"/repo/js//app.js":          "/repo/js/app.js",
		"/repo/./index.html":        "/repo/index.html",
		"/repo/%2e/index.html":      "/repo/index.html",
		"/repo/a/%2E%2E/index.html": "/repo/index.html",
		"/repo/docs//":              "/repo/docs/",
		"/repo/a%20b.html":          "/repo/a%20b.html",
	} {
		got = ""
		if w := r.get(files, in, true, nil); w.Code != http.StatusOK || got != want {
			t.Errorf("%s: %d, flowd got %q, want %q", in, w.Code, got, want)
		}
	}
	for _, in := range []string{"//", "/repo/..", "/%2e%2e/"} {
		got = ""
		if w := r.get(files, in, true, nil); w.Code != http.StatusNotFound || got != "" {
			t.Errorf("%s: %d, flowd got %q", in, w.Code, got)
		}
	}
	for _, l := range []string{"/v1/sessions/" + idA + "/files/repo/index.html", "https://evil.example/",
		"//evil.example/", `\evil.example`, "http:x", "%zz"} {
		loc = l
		w := r.get(files, "/repo/x", true, nil)
		if w.Code != http.StatusNotFound || w.Header().Get("Location") != "" ||
			!strings.Contains(w.Body.String(), "No such file") {
			t.Errorf("Location %q: %d %v", l, w.Code, w.Header())
		}
	}
	if _, ok := cleanFilesPath("repo/index.html"); ok {
		t.Error("a path without a leading slash was cleaned")
	}
	loc = "./name/?a=1"
	if w := r.get(files, "/repo/name?a=1", true, nil); w.Code != http.StatusMovedPermanently ||
		w.Header().Get("Location") != "./name/?a=1" {
		t.Errorf("relative redirect: %d %v", w.Code, w.Header())
	}
}

// A ticket with a path lands there; the signed-out page links to Flow with the host's label and the path asked for,
// without looking the session up.
func TestProxy_ticketToAndSignedOut(t *testing.T) {
	r := newRig(t)
	const files = "preview-0123456789ab-0.example.com"
	tok, _ := r.s.tickets.Issue(files, "/repo/a%20b.html?x=1")
	w := r.get(files, ticketPath+"?t="+tok, false, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/repo/a%20b.html?x=1" {
		t.Errorf("redeem with a path: %d %v", w.Code, w.Header())
	}

	*r.store.calls = 0
	w = r.get(hostA, "/src/app.js?v=1&x=%3Cb%3E", false, nil)
	body := w.Body.String()
	want := `<a href="` + flowOrigin + `/?preview=preview-0123456789ab-3000&amp;to=%2Fsrc%2Fapp.js%3Fv%3D1%26x%3D%253Cb%253E">Open Flow</a>`
	if w.Code != http.StatusForbidden || !strings.Contains(body, want) ||
		!strings.Contains(body, "Previews open from their session in Flow.") {
		t.Errorf("signed out: %d %s", w.Code, body)
	}
	if *r.store.calls != 0 {
		t.Errorf("%d session lookups for the signed-out page", *r.store.calls)
	}

	// A path a ticket would refuse (over maxTo) is left out; the label stays.
	w = r.get(files, "/repo/index.html?q="+strings.Repeat("a", maxTo), false, nil)
	want = `<a href="` + flowOrigin + `/?preview=preview-0123456789ab-0">Open Flow</a>`
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
		t.Errorf("long path: %d %s", w.Code, w.Body)
	}

	// Without a Flow origin the page has no link.
	r.s.flowOrigins = nil
	if w := r.get(hostA, "/", false, nil); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "<a ") {
		t.Errorf("no origin: %d %s", w.Code, w.Body)
	}
}

// Every request after the session lookup lands in its log with the status it answered and its path without the
// query; earlier refusals do not.
func TestProxy_requestLog(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/bad":
			w.WriteHeader(http.StatusBadGateway)
		case "/gone":
			w.Header().Set(headerPortRefused, "1")
			w.WriteHeader(http.StatusNotFound)
		case "/empty":
		default:
			_, _ = io.WriteString(w, "ok")
		}
	}))
	r.fake.SetFiles(idA, map[string]string{"repo/a.txt": "a"})
	const files = "preview-0123456789ab-0.example.com"

	r.get(hostA, "/", false, nil)                       // signed out: not recorded
	r.get("nope.example.com", "/", true, nil)           // no preview host: not recorded
	r.get(hostA, "/app.js?token=secret&v=1", true, nil) // 200
	r.get(hostA, "/bad", true, nil)                     // the app's 502
	r.get(hostA, "/gone", true, nil)                    // flowd's refusal: the 404 page
	r.get(hostA, "/empty", true, nil)                   // wrote nothing: 200
	r.get(files, "/repo/a.txt", true, nil)              // files: 200
	r.get(files, "/repo/missing", true, nil)            // files: 404
	// An opaque segment (a token in the path) is masked.
	r.get(hostA, "/reset/eyJhbGciOiJIUzI1NiJ9abcdef0123456789/done", true, nil)
	r.sb.err, r.s.warmAPI = errors.New("stopped"), nil
	r.get(hostA, "/later", true, nil) // 503 page

	_, got := r.s.requests(idA, 0, 0, false)
	type row struct {
		path         string
		port, status int
	}
	want := []row{{"/app.js", 3000, 200}, {"/bad", 3000, 502}, {"/gone", 3000, 404}, {"/empty", 3000, 200},
		{"/repo/a.txt", 0, 200}, {"/repo/missing", 0, 404}, {"/reset/…/done", 3000, 200}, {"/later", 3000, 503}}
	if len(got) != len(want) {
		t.Fatalf("recorded %d: %+v", len(got), got)
	}
	for i, e := range got {
		if (row{e.path, e.port, e.status}) != want[i] || e.method != http.MethodGet || e.seq != int64(i+1) ||
			e.at.IsZero() || e.dur < 0 {
			t.Errorf("%d: %+v, want %+v", i, e, want[i])
		}
	}
	if _, es := r.s.requests(idB, 0, 0, false); len(es) != 0 {
		t.Errorf("session B got %d", len(es))
	}
}

// A request turned away before its session is known goes to the server log at info: host, status, a fixed reason,
// method and the path without its query.
func TestProxy_refusedLogged(t *testing.T) {
	r := newRig(t)
	var buf bytes.Buffer
	r.s.log = slog.New(slog.NewJSONHandler(&buf, nil))
	r.get(hostA, "/page?t=secret", false, nil)
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("log %q: %v", buf.String(), err)
	}
	want := map[string]any{"level": "INFO", "msg": "preview refused", "host": hostA, "status": float64(403),
		"reason": "signed out", "method": "GET", "path": "/page"}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %v, want %v", k, line[k], v)
		}
	}
	if strings.Contains(buf.String(), "secret") {
		t.Error("the query reached the log")
	}
}

// A cross-site refusal logs at warn (a page on another site reached for the owner's preview); a host that is no
// preview stays at info.
func TestProxy_refusedLevel(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name, host, reason, level string
		hdr                       map[string]string
	}{
		{"another site", hostA, "another site", "WARN",
			map[string]string{"Origin": "https://evil.example.net", "Sec-Fetch-Site": "cross-site"}},
		{"not a preview host", "wiki.example.com", "not a preview host", "INFO", nil},
	} {
		var buf bytes.Buffer
		r.s.log = slog.New(slog.NewJSONHandler(&buf, nil))
		r.get(tc.host, "/", true, tc.hdr)
		var line map[string]any
		if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
			t.Fatalf("%s: log %q: %v", tc.name, buf.String(), err)
		}
		if line["msg"] != "preview refused" || line["reason"] != tc.reason || line["level"] != tc.level {
			t.Errorf("%s: msg %v, reason %v, level %v; want preview refused, %s, %s", tc.name, line["msg"],
				line["reason"], line["level"], tc.reason, tc.level)
		}
	}
}
