package preview

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/trick77/flow/internal/apitypes"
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
	tok, _ := r.s.tickets.Issue(hostA)
	w := r.get(hostA, ticketPath+"?t="+tok, false, nil)
	res := w.Result()
	if w.Code != http.StatusSeeOther || res.Header.Get("Location") != "/" ||
		res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("redeem: %d %v", w.Code, res.Header)
	}
	cks := res.Cookies()
	if len(cks) != 1 || cks[0].Name != CookieName || cks[0].Domain != "" || !cks[0].Secure || !cks[0].HttpOnly {
		t.Fatalf("cookie set: %+v", cks)
	}
	req := httptest.NewRequest("GET", "https://"+hostA+"/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "preview of port 3000" {
		t.Errorf("with the cookie: %d %s", w.Code, w.Body)
	}
	// The cookie of one port's host is no good on another port's.
	req = httptest.NewRequest("GET", "https://flow-0123456789ab-4000.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cks[0].Name, Value: cks[0].Value})
	w = httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("cookie on another port: %d", w.Code)
	}
	if w := r.get(hostA, ticketPath+"?t="+tok, false, nil); w.Code != http.StatusForbidden {
		t.Errorf("replayed ticket: %d", w.Code)
	}
	tok, _ = r.s.tickets.Issue(hostB)
	if w := r.get(hostA, ticketPath+"?t="+tok, false, nil); w.Code != http.StatusForbidden {
		t.Errorf("ticket of another host: %d", w.Code)
	}
}

func TestProxy_strips(t *testing.T) {
	r := newRig(t)
	var seen http.Header
	r.fake.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = req.Header.Clone()
		hd := w.Header()
		hd.Add("Set-Cookie", "own=1; Path=/; HttpOnly")
		hd.Add("Set-Cookie", "wide=1; Domain=example.com; Path=/")
		hd.Add("Set-Cookie", "dotted=1; Path=/; domain=.example.com")
		hd.Add("Set-Cookie", "other=2")
		_, _ = w.Write([]byte("ok"))
	}))
	ck := r.s.cookies.Issue(hostA)
	req := httptest.NewRequest("GET", "https://"+hostA+"/app", nil)
	req.Header.Set("Authorization", "Bearer flow-token")
	req.Header.Add("Cookie", "app=1; "+CookieName+"="+ck.Value)
	req.Header.Add("Cookie", "theme=dark")
	w := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("proxied: %d %s", w.Code, w.Body)
	}
	if seen.Get("Authorization") != "" {
		t.Errorf("Authorization reached the app: %q", seen.Get("Authorization"))
	}
	if c := seen.Values("Cookie"); len(c) != 1 || c[0] != "app=1; theme=dark" {
		t.Errorf("app saw cookies %q", c)
	}
	if got := w.Result().Header.Values("Set-Cookie"); strings.Join(got, "|") != "own=1; Path=/; HttpOnly|other=2" {
		t.Errorf("Set-Cookie passed: %q", got)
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
		{"same session, other port", map[string]string{"Origin": "https://flow-0123456789ab-4000.example.com"}, http.StatusOK},
		{"other session's origin", map[string]string{"Origin": "https://" + hostB}, http.StatusForbidden},
		{"other session's referer", map[string]string{"Referer": "https://" + hostB + "/x",
			"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"referer without fetch metadata", map[string]string{"Referer": "https://" + hostB + "/x"}, http.StatusForbidden},
		{"referer vouched same-origin", map[string]string{"Referer": "https://" + hostB + "/x",
			"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"Flow's referer", map[string]string{"Referer": "https://flow.example.com/s/1",
			"Sec-Fetch-Site": "same-site"}, http.StatusOK},
	} {
		if w := r.get(hostA, "/", true, tc.hdr); w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestProxy_states(t *testing.T) {
	r := newRig(t)
	if w := r.get("flow-cccccccccccc-3000.example.com", "/", true, nil); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("archived session: %d %v", w.Code, w.Header())
	}
	if w := r.get("flow-dddddddddddd-3000.example.com", "/", true, nil); w.Code != http.StatusNotFound {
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
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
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

func TestFilterHead(t *testing.T) {
	head := "HTTP/1.1 101 Switching Protocols\r\nset-cookie: a=1; domain=.example.com\r\nSet-Cookie: b=2\r\n" +
		"Set-Cookie: c=3; Domain=\r\nX: y\r\n"
	want := "HTTP/1.1 101 Switching Protocols\r\nSet-Cookie: b=2\r\nSet-Cookie: c=3; Domain=\r\nX: y\r\n"
	if got := string(filterHead([]byte(head))); got != want {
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
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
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
}
