package egress

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// fakeResolver answers from a map.
type fakeResolver map[string][]string

func (f fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	if network != "ip4" {
		return nil, errors.New("not ip4")
	}
	var out []netip.Addr
	for _, s := range f[host] {
		out = append(out, netip.MustParseAddr(s))
	}
	if out == nil {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return out, nil
}

// memRecorder collects entries.
type memRecorder struct {
	mu      sync.Mutex
	entries []Entry
}

func (m *memRecorder) Record(e Entry) {
	m.mu.Lock()
	m.entries = append(m.entries, e)
	m.mu.Unlock()
}

func (m *memRecorder) all() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Entry(nil), m.entries...)
}

type rig struct {
	proxy   *Proxy
	addr    string
	rec     *memRecorder
	mu      sync.Mutex
	dialed  []string
	upEcho  string // an echo server every dial reaches
	upHTTP  *httptest.Server
	dialHit chan struct{}
}

func (r *rig) dials() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dialed...)
}

// newRig serves a proxy on loopback, the sandbox being 127.0.0.1 unless sandbox says otherwise. Dials record the
// checked address and reach a local echo server instead (port 443) or a local HTTP server (port 80).
func newRig(t *testing.T, sandbox string) *rig {
	t.Helper()
	r := &rig{rec: &memRecorder{}, dialHit: make(chan struct{}, 16)}
	echo, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	r.upEcho = echo.Addr().String()
	r.upHTTP = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Host", req.Host)
		w.Header().Set("X-Proxy-Auth", req.Header.Get("Proxy-Authorization"))
		_, _ = io.WriteString(w, "hello "+req.URL.Path)
	}))
	t.Cleanup(r.upHTTP.Close)
	r.proxy = &Proxy{
		Sandbox: netip.MustParseAddr(sandbox),
		Targets: Targets{Resolver: fakeResolver{
			"example.com":    {"93.184.216.34"},
			"twice.example":  {"93.184.216.34", "93.184.216.35"},
			"rebind.example": {"172.30.0.1"},
			"mixed.example":  {"93.184.216.34", "10.0.0.5"},
			"meta.example":   {"169.254.169.254"},
			"cgnat.example":  {"100.64.1.1"},
			"loop.example":   {"127.0.0.1"},
			"multi.example":  {"224.0.0.1"},
			"zero.example":   {"0.0.0.1"},
			"res.example":    {"240.0.0.1"},
			"pool.example":   {"198.18.0.9"},
			"lan.example":    {"192.168.1.1"},
			"host.example":   {"8.8.8.8"},
		}, Deny: []netip.Prefix{netip.MustParsePrefix("172.30.0.0/16"), netip.MustParsePrefix("8.8.8.8/32")}},
		Recorder: r.rec,
		Project: func(_ context.Context, id string) (string, bool) {
			if id == "known" {
				return "proj-1", true
			}
			return "", false
		},
		Log: slog.New(slog.DiscardHandler),
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			r.mu.Lock()
			r.dialed = append(r.dialed, address)
			r.mu.Unlock()
			select {
			case r.dialHit <- struct{}{}:
			default:
			}
			_, port, _ := net.SplitHostPort(address)
			target := r.upEcho
			if port == "80" {
				target = strings.TrimPrefix(r.upHTTP.URL, "http://")
			}
			return (&net.Dialer{}).DialContext(ctx, network, target)
		},
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = r.proxy.Serve(ctx, l)
	}()
	t.Cleanup(func() {
		cancel()
		waittest.Done(t, "proxy stopped", served)
	})
	r.addr = l.Addr().String()
	return r
}

// connect sends a CONNECT for target and returns the connection and the status line's code.
func (r *rig) connect(t *testing.T, target, auth string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	c, err := net.Dial("tcp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if auth != "" {
		req += "Proxy-Authorization: Basic " + b64(auth) + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
	}
	return c, br, resp.StatusCode
}

func TestProxy_connectAllowedTunnelsToTheCheckedAddress(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	c, br, code := r.connect(t, "Example.COM.:443", "s-known:")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if _, err := io.WriteString(c, "ping"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	if got := r.dials(); len(got) != 1 || got[0] != "93.184.216.34:443" {
		t.Errorf("dialed %v, want the resolved address", got)
	}
	e := r.rec.all()
	if len(e) != 1 || e[0].Host != "example.com" || e[0].Port != 443 || e[0].Verdict != Unlisted ||
		e[0].ProjectID != "proj-1" {
		t.Errorf("recorded %+v", e)
	}
}

func TestProxy_clientBytesSentWithTheRequestReachUpstream(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	c, err := net.Dial("tcp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	// The hello right behind the request, before the 200 came back.
	if _, err := io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\nhello"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%v %v", resp, err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo %q, %v", buf, err)
	}
}

func TestProxy_refusesTargets(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	for _, target := range []string{
		"93.184.216.34:443",   // IP literal
		"198.18.0.9:443",      // the interception pool, a literal
		"rebind.example:443",  // a name resolving onto the sandbox subnet
		"mixed.example:443",   // one address inside spoils the name
		"meta.example:80",     // link-local, cloud metadata
		"cgnat.example:443",   // shared
		"loop.example:443",    // loopback
		"multi.example:443",   // multicast
		"zero.example:443",    // this network
		"res.example:443",     // reserved
		"pool.example:443",    // a name onto the pool
		"lan.example:443",     // private
		"host.example:443",    // BACKEND_EGRESS_DENY
		"nowhere.example:443", // does not resolve
	} {
		_, _, code := r.connect(t, target, "")
		if code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", target, code)
		}
	}
	if got := r.dials(); len(got) != 0 {
		t.Errorf("dialed %v for refused targets", got)
	}
	for _, e := range r.rec.all() {
		if e.Verdict != Deny || e.ProjectID != "" {
			t.Errorf("recorded %+v, want deny without origin", e)
		}
	}
	if n := len(r.rec.all()); n != 14 {
		t.Errorf("%d entries, want one per refusal", n)
	}
}

func TestProxy_badRequests(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	for _, target := range []string{"example.com:0", "example.com:99999", "exa mple.com:443", "example.com"} {
		c, err := net.Dial("tcp4", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
		if err == nil && resp.StatusCode == http.StatusOK {
			t.Errorf("%s: tunnel opened", target)
		}
		_ = c.Close()
	}
	if got := r.dials(); len(got) != 0 {
		t.Errorf("dialed %v", got)
	}
}

func TestProxy_unknownOrAbsentSessionIsUnknownOrigin(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	for _, auth := range []string{"", "s-stranger:", "s-known"} {
		_, _, code := r.connect(t, "example.com:443", auth)
		if code != http.StatusOK {
			t.Fatalf("%q: status %d, want 200 (never 407)", auth, code)
		}
	}
	e := r.rec.all()
	if len(e) != 3 || e[0].ProjectID != "" || e[1].ProjectID != "" || e[2].ProjectID != "proj-1" {
		t.Errorf("recorded %+v", e)
	}
}

func TestProxy_foreignSourceIsClosedUnanswered(t *testing.T) {
	r := newRig(t, "10.9.9.9")
	c, err := net.Dial("tcp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	_, _ = io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	b, err := io.ReadAll(c)
	if len(b) != 0 {
		t.Errorf("answered %q", b)
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		t.Fatal("not closed")
	}
	if len(r.rec.all()) != 0 || len(r.dials()) != 0 {
		t.Error("a foreign connection was decided")
	}
}

func TestProxy_plainHTTPForwardsWithoutTheProxyCredential(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	u, _ := url.Parse("http://" + r.addr)
	tr := &http.Transport{Proxy: http.ProxyURL(u)}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(waittest.Context(t), http.MethodGet, "http://example.com/path", nil)
	req.Header.Set("Proxy-Authorization", "Basic "+b64("s-known:"))
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello /path" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Host") != "example.com" || resp.Header.Get("X-Proxy-Auth") != "" {
		t.Errorf("upstream saw host %q, proxy auth %q", resp.Header.Get("X-Host"), resp.Header.Get("X-Proxy-Auth"))
	}
	if got := r.dials(); len(got) != 1 || got[0] != "93.184.216.34:80" {
		t.Errorf("dialed %v", got)
	}
	if e := r.rec.all(); len(e) != 1 || e[0].Port != 80 || e[0].ProjectID != "proj-1" {
		t.Errorf("recorded %+v", e)
	}
	// An IP literal is refused in plain http too.
	req2, _ := http.NewRequestWithContext(waittest.Context(t), http.MethodGet, "http://93.184.216.34/", nil)
	resp, err = (&http.Client{Transport: tr}).Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("literal: %d", resp.StatusCode)
	}
}

func TestProxy_clientGoneCancelsTheDial(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	cancelled := make(chan struct{})
	started := make(chan struct{})
	r.proxy.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	}
	c, err := net.Dial("tcp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	waittest.Done(t, "dial started", started)
	_ = c.Close()
	waittest.Done(t, "dial cancelled", cancelled)
}

func TestProxy_statusFollowsTheListener(t *testing.T) {
	p := &Proxy{Sandbox: netip.MustParseAddr("127.0.0.1"), Log: slog.New(slog.DiscardHandler)}
	if on, _ := p.Status(); on {
		t.Fatal("listening before Run")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx, "127.0.0.1:0")
	}()
	waittest.For(t, "listening", func() bool { on, _ := p.Status(); return on })
	cancel()
	waittest.Done(t, "run ended", done)
}

func TestProxy_probeIsAnsweredUnlogged(t *testing.T) {
	r := newRig(t, "127.0.0.1")
	u, _ := url.Parse("http://" + r.addr)
	tr := &http.Transport{Proxy: http.ProxyURL(u)}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(waittest.Context(t), http.MethodGet, "http://"+ProbeHost+"/", nil)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(r.rec.all()) != 0 || len(r.dials()) != 0 {
		t.Errorf("status %d, entries %v, dials %v", resp.StatusCode, r.rec.all(), r.dials())
	}
}
