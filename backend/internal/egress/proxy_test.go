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
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	proxy  *Proxy
	addr   string
	rec    *memRecorder
	mu     sync.Mutex
	dialed []string
}

func (r *rig) dials() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dialed...)
}

// newRig serves a proxy on loopback, the sandbox being 127.0.0.1 unless sandbox says otherwise, set changing the
// proxy before it serves. Dials record the checked address and reach a local echo server instead (port 443) or a
// local HTTP server (port 80).
func newRig(t *testing.T, sandbox string, set func(*Proxy)) *rig {
	t.Helper()
	r := &rig{rec: &memRecorder{}}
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
	upHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Proxy-Auth", req.Header.Get("Proxy-Authorization"))
		_, _ = io.WriteString(w, "hello "+req.URL.Path)
	}))
	t.Cleanup(upHTTP.Close)
	r.proxy = &Proxy{
		Sandbox: netip.MustParseAddr(sandbox),
		Targets: Targets{Resolver: fakeResolver{
			"example.com":    {"93.184.216.34"},
			"rebind.example": {"172.30.0.1"},
			"mixed.example":  {"93.184.216.34", "10.0.0.5"},
			"meta.example":   {"169.254.169.254"},
			"loop.example":   {"127.0.0.1"},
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
			_, port, _ := net.SplitHostPort(address)
			target := echo.Addr().String()
			if port == "80" {
				target = strings.TrimPrefix(upHTTP.URL, "http://")
			}
			return (&net.Dialer{}).DialContext(ctx, network, target)
		},
	}
	if set != nil {
		set(r.proxy)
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
	r := newRig(t, "127.0.0.1", nil)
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

// One target per refusal rule: nothing is dialed, each is logged as denied.
func TestProxy_refusesTargets(t *testing.T) {
	r := newRig(t, "127.0.0.1", nil)
	targets := []string{
		"93.184.216.34:443",   // IP literal
		"rebind.example:443",  // a name resolving onto the sandbox subnet
		"mixed.example:443",   // one address inside spoils the name
		"meta.example:80",     // link-local, cloud metadata
		"loop.example:443",    // loopback
		"host.example:443",    // Deny
		"nowhere.example:443", // does not resolve
	}
	for _, target := range targets {
		if _, _, code := r.connect(t, target, ""); code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", target, code)
		}
	}
	if got := r.dials(); len(got) != 0 {
		t.Errorf("dialed %v for refused targets", got)
	}
	e := r.rec.all()
	for _, x := range e {
		if x.Verdict != Deny {
			t.Errorf("recorded %+v, want deny", x)
		}
	}
	if len(e) != len(targets) {
		t.Errorf("%d entries, want one per refusal", len(e))
	}
}

// A name with an empty label is a bad request, even where a resolver knows it; one trailing dot is the rooted name.
func TestProxy_refusesEmptyLabels(t *testing.T) {
	r := newRig(t, "127.0.0.1", func(p *Proxy) {
		addr := []string{"93.184.216.34"}
		p.Targets.Resolver = fakeResolver{"evil.example": addr, "evil.example.": addr, "x.bad.example.": addr,
			".evil.example": addr, "evil..example": addr, "example.com": addr}
		p.Policy = func() Policy {
			return Policy{Mode: ModeOff, Rules: Rules{{Pattern: "evil.example"}, {Pattern: "*.bad.example"}}}
		}
	})
	for _, tc := range []struct {
		target string
		code   int
	}{
		{"evil.example.:443", http.StatusForbidden},
		{"evil.example..:443", http.StatusBadRequest},
		{"x.bad.example..:443", http.StatusBadRequest},
		{".evil.example:443", http.StatusBadRequest},
		{"evil..example:443", http.StatusBadRequest},
	} {
		if _, _, code := r.connect(t, tc.target, ""); code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.target, code, tc.code)
		}
	}
	if got := r.dials(); len(got) != 0 {
		t.Errorf("dialed %v for refused targets", got)
	}
	if _, _, code := r.connect(t, "example.com.:443", ""); code != http.StatusOK {
		t.Errorf("example.com.:443: status %d, want 200", code)
	}
}

func TestProxy_foreignSourceIsClosedUnanswered(t *testing.T) {
	r := newRig(t, "10.9.9.9", nil)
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

// Plain http is forwarded without the proxy credential; the lock check's probe is answered unlogged.
func TestProxy_plainHTTP(t *testing.T) {
	r := newRig(t, "127.0.0.1", nil)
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
		t.Errorf("probe: status %d, entries %v, dials %v", resp.StatusCode, r.rec.all(), r.dials())
	}

	req, _ = http.NewRequestWithContext(waittest.Context(t), http.MethodGet, "http://example.com/path", nil)
	req.Header.Set("Proxy-Authorization", "Basic "+b64("s-known:"))
	resp, err = (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello /path" || resp.Header.Get("X-Proxy-Auth") != "" {
		t.Fatalf("%d %q, upstream saw proxy auth %q", resp.StatusCode, body, resp.Header.Get("X-Proxy-Auth"))
	}
	if got := r.dials(); len(got) != 1 || got[0] != "93.184.216.34:80" {
		t.Errorf("dialed %v", got)
	}
}

type holdCall struct {
	o    Origin
	wait time.Duration
}

type fakeAsker struct{ calls chan holdCall }

func (f *fakeAsker) Hold(_ context.Context, _ string, _ int, o Origin, wait time.Duration) Verdict {
	f.calls <- holdCall{o, wait}
	return Allow
}

// A session's client waits the explicit path's hold; flowd's interceptor (marked, no userinfo) the shorter one.
func TestProxy_asksTheOwnerHoldingByPath(t *testing.T) {
	asker := &fakeAsker{calls: make(chan holdCall, 4)}
	r := newRig(t, "127.0.0.1", func(p *Proxy) {
		p.Policy = func() Policy { return Policy{Mode: ModeAsk} }
		p.Asker = asker
		p.Hold, p.HoldIntercepted = 7*time.Second, 3*time.Second
	})
	if _, _, code := r.connect(t, "example.com:443", "s-known:"); code != http.StatusOK {
		t.Fatalf("answered allow: %d", code)
	}
	if c := waittest.Recv(t, "hold", asker.calls); c.wait != 7*time.Second || c.o.ProjectID != "proj-1" {
		t.Errorf("hold %+v", c)
	}
	c, err := net.Dial("tcp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n"+InterceptHeader+
		": 1\r\n\r\n")
	if c := waittest.Recv(t, "hold", asker.calls); c.wait != 3*time.Second || c.o != (Origin{}) {
		t.Errorf("intercepted hold %+v", c)
	}
}

// A preview host is Flow's own: through without a question although it resolves to Flow's own address; Flow's
// public host and other names on that address stay refused, a preview host resolving inside too.
func TestProxy_previewHostIsAllowedWithoutAQuestion(t *testing.T) {
	asker := &fakeAsker{calls: make(chan holdCall, 4)}
	own := netip.MustParseAddr("93.184.216.99")
	r := newRig(t, "127.0.0.1", func(p *Proxy) {
		p.Policy = func() Policy {
			return Policy{Mode: ModeAsk, Rules: []Rule{{Pattern: "*.flow.example"}, {Pattern: "*.flow.example", Port: 22},
				{Pattern: "flow.example", Allow: true}}}
		}
		p.Asker = asker
		p.Targets.Resolver = fakeResolver{
			"preview-912f186a0200-0.flow.example": {"93.184.216.99"},
			"preview-aaaaaaaaaaaa-1.flow.example": {"10.0.0.5"},
			"flow.example":                        {"93.184.216.99"},
		}
		p.Targets.Own = func(a netip.Addr) bool { return a == own }
		p.Preview = func(h string) bool { return strings.HasPrefix(h, "preview-") && strings.HasSuffix(h, ".flow.example") }
	})
	if _, _, code := r.connect(t, "preview-912f186a0200-0.flow.example:443", "s-known:"); code != http.StatusOK {
		t.Fatalf("preview host: %d", code)
	}
	if got := r.dials(); len(got) != 1 || got[0] != "93.184.216.99:443" {
		t.Errorf("dialed %v", got)
	}
	if _, _, code := r.connect(t, "preview-aaaaaaaaaaaa-1.flow.example:443", "s-known:"); code != http.StatusForbidden {
		t.Errorf("preview host resolving inside: %d", code)
	}
	if _, _, code := r.connect(t, "flow.example:443", "s-known:"); code != http.StatusForbidden {
		t.Errorf("Flow's public host: %d", code)
	}
	if _, _, code := r.connect(t, "preview-912f186a0200-0.flow.example:22", "s-known:"); code != http.StatusForbidden {
		t.Errorf("preview host on another port: %d", code)
	}
	select {
	case c := <-asker.calls:
		t.Errorf("asked %+v", c)
	default:
	}
	e := r.rec.all()
	if len(e) != 4 || e[0].Verdict != Allow || e[1].Verdict != Deny || e[2].Verdict != Deny || e[3].Verdict != Deny {
		t.Errorf("recorded %+v", e)
	}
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

// brokenListener fails its first accept for good.
type brokenListener struct{ err error }

func (l brokenListener) Accept() (net.Conn, error) { return nil, l.err }
func (l brokenListener) Close() error              { return nil }
func (l brokenListener) Addr() net.Addr            { return &net.TCPAddr{} }

// A listener that broke leaves its reason in the status, and a listen failure from before it is logged again after it.
func TestProxy_statusKeepsWhyItStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs strings.Builder
		broke, noBridge := errors.New("accept: bad file descriptor"), errors.New("no such address")
		n := 0
		p := &Proxy{Sandbox: netip.MustParseAddr("127.0.0.1"), Log: slog.New(slog.NewTextHandler(&logs, nil)),
			listen: func(context.Context, string, string) (net.Listener, error) {
				if n++; n == 2 {
					return brokenListener{broke}, nil
				}
				return nil, noBridge
			}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.Run(ctx, "127.0.0.1:0")
		}()
		for i, want := range []error{noBridge, broke, noBridge, noBridge} {
			synctest.Wait() // Run waits for its next try
			if on, err := p.Status(); on || !errors.Is(err, want) {
				t.Errorf("after try %d: listening %v, %v; want %v", i+1, on, err, want)
			}
			time.Sleep(5 * time.Second)
		}
		cancel()
		<-done
		if got := strings.Count(logs.String(), "not listening, retrying"); got != 2 {
			t.Errorf("listen failure logged %d times, want once before and once after the good listen:\n%s", got, &logs)
		}
	})
}

// Changed is told at the first listen's outcome and whenever listening flips, never for a retry that fails again: the
// watch shows proxy_down at once.
func TestProxy_changedOnAFlip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broke, noBridge := errors.New("accept: bad file descriptor"), errors.New("no such address")
		n := 0
		var told atomic.Int32
		p := &Proxy{Sandbox: netip.MustParseAddr("127.0.0.1"), Log: slog.New(slog.DiscardHandler),
			Changed: func() { told.Add(1) },
			listen: func(context.Context, string, string) (net.Listener, error) {
				if n++; n == 3 {
					return brokenListener{broke}, nil
				}
				return nil, noBridge
			}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.Run(ctx, "127.0.0.1:0")
		}()
		// Tries: fail (first: told), fail (not), listen (told) and break (told), fail (not).
		for i, want := range []int32{1, 1, 3, 3} {
			synctest.Wait()
			if got := told.Load(); got != want {
				t.Errorf("after try %d: told %d, want %d", i+1, got, want)
			}
			time.Sleep(5 * time.Second)
		}
		cancel()
		<-done
	})
}

// The end of Run's context is Flow stopping, not an outage: Changed is told of the listen alone, so a deploy logs no
// error and alarms nobody.
func TestProxy_aStopIsNoOutage(t *testing.T) {
	var told atomic.Int32
	p := &Proxy{Sandbox: netip.MustParseAddr("127.0.0.1"), Log: slog.New(slog.DiscardHandler),
		Changed: func() { told.Add(1) }}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx, "127.0.0.1:0")
	}()
	waittest.For(t, "Changed told of the listen", func() bool { return told.Load() == 1 })
	cancel()
	waittest.Done(t, "run ended", done)
	if got := told.Load(); got != 1 {
		t.Errorf("told %d times, want once", got)
	}
}

// timedResolver answers from a map and notes when its last lookup began and ended.
type timedResolver struct {
	fakeResolver
	start, end time.Time
}

func (r *timedResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.start = time.Now()
	defer func() { r.end = time.Now() }()
	return r.fakeResolver.LookupNetIP(ctx, network, host)
}

// timedAsker allows and notes when it was asked.
type timedAsker struct{ at time.Time }

func (a *timedAsker) Hold(context.Context, string, int, Origin, time.Duration) Verdict {
	a.at = time.Now()
	return Allow
}

// A connection let through is recorded at its hand-over, after its lookup, decided before it; one held for a question
// starts before the question.
func TestProxy_recordTimes(t *testing.T) {
	res := &timedResolver{fakeResolver: fakeResolver{"example.com": {"93.184.216.34"}}}
	rec := &memRecorder{}
	asker := &timedAsker{}
	mode := ModeOff
	p := &Proxy{Targets: Targets{Resolver: res}, Recorder: rec, Asker: asker, Log: slog.New(slog.DiscardHandler),
		Policy: func() Policy { return Policy{Mode: mode} }}
	if _, err := p.check(t.Context(), "example.com", 443, Origin{}, false, false); err != nil {
		t.Fatal(err)
	}
	if e := rec.all(); len(e) != 1 || e[0].At.Before(res.end) || e[0].Decided.After(res.start) || !e[0].Since.IsZero() {
		t.Fatalf("unheld %+v, lookup %s to %s", e, res.start, res.end)
	}
	mode = ModeAsk
	if _, err := p.check(t.Context(), "example.com", 443, Origin{}, false, false); err != nil {
		t.Fatal(err)
	}
	e := rec.all()
	if len(e) != 2 {
		t.Fatalf("recorded %+v", e)
	}
	if e[1].At.Before(res.end) || e[1].Decided.After(res.start) || e[1].Decided.Before(asker.at) {
		t.Errorf("held %+v, lookup %s to %s, asked %s", e[1], res.start, res.end, asker.at)
	}
	if e[1].Since.IsZero() || e[1].Since.After(asker.at) {
		t.Errorf("held since %s, asked %s", e[1].Since, asker.at)
	}
}

// The recorder takes a row's first seen from Since and drops an entry decided by a forget's time though recorded after
// it.
func TestRecorder_sinceAndDecided(t *testing.T) {
	r := &Recorder{Store: SQL{DB: openDB(t)}, Log: slog.New(slog.DiscardHandler)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if err := r.Forget(t.Context(), func(h string, _ int) bool { return h == "gone.example" }, t0); err != nil {
		t.Fatal(err)
	}
	r.Record(Entry{Host: "gone.example", Port: 443, Verdict: Allow, Decided: t0.Add(-time.Second), At: t0.Add(time.Second)})
	r.Record(Entry{Host: "held.example", Port: 443, Verdict: Deny, Since: t0, At: t0.Add(25 * time.Second)})
	got := r.Pending()
	if len(got) != 1 || got[0].Host != "held.example" || !got[0].FirstSeen.Equal(t0) ||
		!got[0].LastSeen.Equal(t0.Add(25*time.Second)) || got[0].Day != "2026-12-11" {
		t.Errorf("pending %+v", got)
	}
}
