package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

// upstreamPort is the port of an httptest server on 127.0.0.1.
func upstreamPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	_, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

// proxyServer serves RoutePort over a cache whose scan lists ports; scans counts the scans.
func proxyServer(t *testing.T, scans *atomic.Int32, ports ...int) *httptest.Server {
	t.Helper()
	c := &portCache{now: time.Now, log: slog.New(slog.DiscardHandler),
		scan: func(context.Context) ([]flowdproto.Listener, error) {
			if scans != nil {
				scans.Add(1)
			}
			ls := []flowdproto.Listener{}
			for _, p := range ports {
				ls = append(ls, flowdproto.Listener{Port: p, Loopback: true})
			}
			return ls, nil
		}}
	srv := httptest.NewServer(http.HandlerFunc(c.proxy))
	t.Cleanup(srv.Close)
	return srv
}

func errCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	var b flowdproto.ErrorBody
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		t.Fatalf("error body: %v", err)
	}
	return b.Code
}

func TestPortProxyRequest(t *testing.T) {
	t.Parallel()
	type seen struct {
		method, uri, host, auth, proto, fwdHost, fwdProto, body string
	}
	got := make(chan seen, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.RequestURI, r.Host, r.Header.Get("Authorization"), r.Header.Get(flowdproto.HeaderProtocol),
			r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto"), string(b)}
		w.Header().Set("X-App", "yes")
		w.Header().Set(headerPortRefused, "1") // an app cannot pass for flowd's refusal
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, "app")
	}))
	defer up.Close()
	port := upstreamPort(t, up)
	var scans atomic.Int32
	srv := proxyServer(t, &scans, port)
	p := strconv.Itoa(port)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/ports/"+p+"/a/b%2Fc/?x=1&y=%20", strings.NewReader("hi"))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set(flowdproto.HeaderProtocol, "1")
	req.Header.Set("X-Forwarded-Host", "preview.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot || string(b) != "app" || resp.Header.Get("X-App") != "yes" ||
		resp.Header.Get(headerPortRefused) != "" {
		t.Errorf("answer %d %q %v", resp.StatusCode, b, resp.Header)
	}
	s := <-got
	want := seen{http.MethodPost, "/a/b%2Fc/?x=1&y=%20", "localhost:" + p, "", "", "preview.example", "https", "hi"}
	if s != want {
		t.Errorf("upstream saw %+v, want %+v", s, want)
	}

	// The root keeps its slash; no caller X-Forwarded-* → none set.
	resp, err = http.Get(srv.URL + "/v1/ports/" + p + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if s := <-got; s.uri != "/" || s.fwdHost != "" || s.fwdProto != "" || s.host != "localhost:"+p {
		t.Errorf("root: %+v", s)
	}
	// An app's path reaches it uncleaned: no redirect naming flowd's path.
	for _, path := range []string{"/api//items", "/a/./b", "/a/../b"} {
		resp, err = http.Get(srv.URL + "/v1/ports/" + p + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusTeapot {
			t.Errorf("%s: %d", path, resp.StatusCode)
			continue
		}
		if s := <-got; s.uri != path {
			t.Errorf("%s reached upstream as %q", path, s.uri)
		}
	}
	if n := scans.Load(); n != 1 {
		t.Errorf("%d scans for requests within the cache's second", n)
	}
}

func TestPortRoute(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"/v1/ports/5173/": "5173", "/v1/ports/5173//x": "5173",
		"/v1/ports//": "", "/v1/ports/abc/x": "abc"} {
		if seg, ok := portRoute(in); !ok || seg != want {
			t.Errorf("portRoute(%q) = %q, %v", in, seg, ok)
		}
	}
	for _, in := range []string{"/v1/ports", "/v1/ports/", "/v1/ports/5173", "/v1/hello", "/x/v1/ports/1/"} {
		if _, ok := portRoute(in); ok {
			t.Errorf("portRoute(%q) matched", in)
		}
	}
}

func TestPortProxyRefusals(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("an unlisted port was reached")
	}))
	defer up.Close()
	unlisted := upstreamPort(t, up)

	// A listed port whose server hangs up without answering. Held open: a closed port is free for any process to take.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dead.Close()
	go func() {
		for {
			conn, err := dead.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	_, dp, _ := net.SplitHostPort(dead.Addr().String())
	deadPort, _ := strconv.Atoi(dp)

	srv := proxyServer(t, nil, deadPort)
	for _, c := range []struct {
		path   string
		status int
		code   string
	}{
		{"/v1/ports/" + strconv.Itoa(unlisted) + "/", http.StatusNotFound, flowdproto.CodeNotFound},
		{"/v1/ports/" + dp + "/x", http.StatusBadGateway, flowdproto.CodeBusy},
		{"/v1/ports/0/", http.StatusBadRequest, flowdproto.CodeInvalid},
		{"/v1/ports/065535/", http.StatusBadRequest, flowdproto.CodeInvalid},
		{"/v1/ports/65536/", http.StatusBadRequest, flowdproto.CodeInvalid},
		{"/v1/ports/+80/", http.StatusBadRequest, flowdproto.CodeInvalid},
		{"/v1/ports/abc/", http.StatusBadRequest, flowdproto.CodeInvalid},
	} {
		resp, err := http.Get(srv.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		// Only the unlisted port's refusal is marked as flowd's own.
		if refused := resp.Header.Get(headerPortRefused) == "1"; refused != (c.status == http.StatusNotFound) {
			t.Errorf("%s: %s %q", c.path, headerPortRefused, resp.Header.Get(headerPortRefused))
		}
		if resp.StatusCode != c.status {
			t.Errorf("%s: %d, want %d", c.path, resp.StatusCode, c.status)
		} else if code := errCode(t, resp); code != c.code {
			t.Errorf("%s: code %q, want %q", c.path, code, c.code)
		}
		_ = resp.Body.Close()
	}
}

func TestCanonicalPort(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]int{"1": 1, "80": 80, "65535": 65535, "0": 0, "": 0, "08": 0, "-1": 0,
		"+1": 0, "65536": 0, "999999": 0, "1e3": 0, " 1": 0} {
		n, ok := canonicalPort(s)
		if ok != (want != 0) || ok && n != want {
			t.Errorf("canonicalPort(%q) = %d, %v", s, n, ok)
		}
	}
}

func TestPortProxyWebSocket(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hmr" || r.Header.Get("Authorization") != "" {
			http.Error(w, "unexpected "+r.URL.Path, http.StatusBadRequest)
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if c.Write(r.Context(), typ, append([]byte("echo "), b...)) != nil {
				return
			}
		}
	}))
	defer up.Close()
	port := upstreamPort(t, up)
	srv := proxyServer(t, nil, port)

	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/ports/" + strconv.Itoa(port) + "/hmr"
	c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer t"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	for _, msg := range []string{"one", "two"} {
		if err := c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		_, b, err := c.Read(ctx)
		if err != nil || string(b) != "echo "+msg {
			t.Fatalf("read %q, %v", b, err)
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func TestPortProxySSEFlushes(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer up.Close()
	defer close(release)
	port := upstreamPort(t, up)
	srv := proxyServer(t, nil, port)

	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/ports/"+strconv.Itoa(port)+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("first event before the stream ended: %q, %v", line, err)
	}
}

func TestPortProxyBehindToken(t *testing.T) {
	t.Parallel()
	s := New(Options{Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(s.Handler("tok"))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/v1/ports/5173/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without token: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/ports/0/", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("with token, bad port: %d", resp.StatusCode)
	}

	// Paths ServeMux would clean go to the proxy, never to a redirect; GET /v1/ports still lists.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/v1/ports/1/api//items", "/v1/ports/1/a/./b", "/v1/ports/1/a/../b"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
			t.Errorf("%s: %d, Location %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/v1/ports", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ls []flowdproto.Listener
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&ls) != nil || ls == nil {
		t.Errorf("GET /v1/ports: %d %v", resp.StatusCode, ls)
	}
	_ = resp.Body.Close()
}
