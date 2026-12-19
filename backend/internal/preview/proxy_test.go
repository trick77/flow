package preview

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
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
	if w := r.get(hostA, "/", false, nil); w.Code != http.StatusForbidden {
		t.Errorf("without a cookie: %d %s", w.Code, w.Body)
	}
	tok, _ := r.s.tickets.Issue(hostA, "")
	w := r.get(hostA, ticketPath+"?t="+tok, false, nil)
	res := w.Result()
	if w.Code != http.StatusSeeOther || res.Header.Get("Location") != "/" ||
		res.Header.Get("Referrer-Policy") != "strict-origin" {
		t.Fatalf("redeem: %d %v", w.Code, res.Header)
	}
	cks := res.Cookies()
	if len(cks) != 1 || cks[0].Name != CookieName {
		t.Fatalf("cookie set: %+v", cks)
	}
	req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "preview of port 3000" {
		t.Errorf("with the cookie: %d %s", w.Code, w.Body)
	}
	if n := r.touches.count(idA); n != 1 {
		t.Errorf("touched %d times", n)
	}
	// The cookie of one port's host is no good on another port's.
	req = httptest.NewRequest("GET", "https://preview-0123456789ab-4000.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("cookie on another port: %d", w.Code)
	}
}

// The app sees the browser's cookies as sent, but never Flow's preview cookie, the drop list's or Authorization; of
// its Set-Cookie values, Domain ones and ones naming Flow's cookie are dropped, host-only ones pass.
func TestProxy_strips(t *testing.T) {
	r := newRig(t)
	var seen http.Header
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = req.Header.Clone()
		for _, v := range []string{
			"app=1; Path=/; HttpOnly",
			"wide=1; Domain=example.com; Path=/",
			CookieName + "=forged; Path=/; Secure",
			"authelia_session=planted; Path=/",
		} {
			w.Header().Add("Set-Cookie", v)
		}
		_, _ = w.Write([]byte("ok"))
	}))
	ck := r.s.cookies.Issue(hostA)
	req := httptest.NewRequest("GET", "https://"+hostA+"/app", nil)
	req.Header.Set("Authorization", "Bearer flow-token")
	req.Header.Add("Cookie", "app=1; "+CookieName+"="+ck.Value+"; authelia_session=sso; sid=abc")
	w := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("proxied: %d %s", w.Code, w.Body)
	}
	if seen.Get("Authorization") != "" {
		t.Errorf("Authorization reached the app: %q", seen.Get("Authorization"))
	}
	if c := seen.Values("Cookie"); len(c) != 1 || c[0] != "app=1; sid=abc" {
		t.Errorf("app saw cookies %q", c)
	}
	if got := w.Result().Header.Values("Set-Cookie"); strings.Join(got, "|") != "app=1; Path=/; HttpOnly" {
		t.Errorf("Set-Cookie passed: %q", got)
	}
}

// Only Flow and the same session's pages reach a preview: another session's or another site's origin is refused.
func TestProxy_crossSession(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"no origin", nil, http.StatusOK},
		{"Flow's origin", map[string]string{"Origin": flowOrigin}, http.StatusOK},
		{"same session, other port", map[string]string{"Origin": "https://preview-0123456789ab-4000.example.com"}, http.StatusOK},
		{"other session's origin", map[string]string{"Origin": "https://" + hostB}, http.StatusForbidden},
		{"other session's referer", map[string]string{"Referer": "https://" + hostB + "/x",
			"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		// A no-cors GET from another session's page with referrerPolicy no-referrer: neither header, same site.
		{"no-cors GET, no origin, same-site", map[string]string{"Sec-Fetch-Site": "same-site",
			"Sec-Fetch-Mode": "no-cors"}, http.StatusForbidden},
		{"other site's origin", map[string]string{"Origin": "https://evil.example.net", "Sec-Fetch-Site": "cross-site"},
			http.StatusForbidden},
		// No fetch metadata (an older browser, a tool): another site is refused all the same, the page itself passes.
		{"other site's origin, no fetch metadata", map[string]string{"Origin": "https://evil.example.net"},
			http.StatusForbidden},
		{"other site's referer, no fetch metadata", map[string]string{"Referer": "https://evil.example.net/x"},
			http.StatusForbidden},
		{"own origin, no fetch metadata", map[string]string{"Origin": "https://" + hostA}, http.StatusOK},
		{"other site's referer, same-origin vouched", map[string]string{"Referer": "https://evil.example.net/x",
			"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
	} {
		if w := r.get(hostA, "/", true, tc.hdr); w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestProxy_archived(t *testing.T) {
	r := newRig(t)
	if w := r.get("preview-cccccccccccc-3000.example.com", "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("archived session: %d", w.Code)
	}
}

// A preview host whose port another session's listener holds answers a page instead of the app; a shared port
// passes to flowd.
func TestProxy_otherSession(t *testing.T) {
	r := newRig(t)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 3000, Session: idB}, {Port: 5432}})
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusForbidden {
		t.Errorf("another session's port: %d %s", w.Code, w.Body)
	}
	if n := r.touches.count(idA); n != 0 {
		t.Errorf("refused request touched the session %d times", n)
	}
	if w := r.get("preview-0123456789ab-5432.example.com", "/", true, nil); w.Code != http.StatusOK {
		t.Errorf("shared port: %d %s", w.Code, w.Body)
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
}

// A port 0 host serves the files of the session's directory through flowd: signed GET only, flowd's 404 as a page.
func TestProxy_files(t *testing.T) {
	r := newRig(t)
	const files = "preview-0123456789ab-0.example.com"
	r.fake.SetFiles(idA, map[string]string{"repo/index.html": "<h1>hi</h1>"})
	// Another session's listener on "port 0" does not matter: the files host is never checked against the scan.
	r.fake.SetPorts([]flowdproto.Listener{{Port: 0, Session: idB}})

	if w := r.get(files, "/repo/index.html", false, nil); w.Code != http.StatusForbidden {
		t.Errorf("unsigned: %d", w.Code)
	}
	w := r.get(files, "/repo/index.html", true, nil)
	if w.Code != http.StatusOK || w.Body.String() != "<h1>hi</h1>" {
		t.Errorf("signed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := r.get(files, "/repo/missing.html", true, nil); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), "No such file") {
		t.Errorf("missing: %d %s", w.Code, w.Body)
	}
	ck := r.s.cookies.Issue(files)
	req := httptest.NewRequest("POST", "https://"+files+"/repo/index.html", nil)
	req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
}

// filesHandler replaces a flowd's Files with h.
type filesHandler struct {
	flowdproto.API
	h http.Handler
}

func (f filesHandler) Files(string) http.Handler { return f.h }

// An unclean files path reaches flowd cleaned, one that climbs out never; a redirect flowd answers to an absolute URL
// becomes the "No such file" page.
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
	if w := r.get(files, "/repo/a/%2E%2E/index.html", true, nil); w.Code != http.StatusOK || got != "/repo/index.html" {
		t.Errorf("unclean: %d, flowd got %q", w.Code, got)
	}
	got = ""
	if w := r.get(files, "/%2e%2e/", true, nil); w.Code != http.StatusNotFound || got != "" {
		t.Errorf("climbing out: %d, flowd got %q", w.Code, got)
	}
	loc = "https://evil.example/"
	if w := r.get(files, "/repo/x", true, nil); w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
		t.Errorf("absolute redirect: %d %v", w.Code, w.Header())
	}
}

// Every request after the session lookup lands in its log with the status it answered and its path without the
// query; earlier refusals do not.
func TestProxy_requestLog(t *testing.T) {
	r := newRig(t)
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/bad" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	r.get(hostA, "/", false, nil)                       // signed out: not recorded
	r.get(hostA, "/app.js?token=secret&v=1", true, nil) // 200
	r.get(hostA, "/bad", true, nil)                     // the app's 502

	_, got := r.s.requests(idA, 0, 0, false)
	if len(got) != 2 || got[0].path != "/app.js" || got[0].status != 200 || got[1].path != "/bad" ||
		got[1].status != http.StatusBadGateway || got[0].at.IsZero() {
		t.Errorf("recorded %+v", got)
	}
}
