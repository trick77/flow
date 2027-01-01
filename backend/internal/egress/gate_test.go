package egress

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

// gateDir is a directory short enough for a unix socket's path.
func gateDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// deciderFunc is a Decider from a func.
type deciderFunc func(ctx context.Context, t Target) (Grant, error)

func (f deciderFunc) Answer(ctx context.Context, t Target) (Grant, error) { return f(ctx, t) }

// allowExample answers example.com's address.
func allowExample(context.Context, Target) (Grant, error) {
	return Grant{Addrs: []netip.Addr{netip.MustParseAddr("93.184.216.34")}}, nil
}

// flowSide runs Flow's end in dir until stop, which waits for its end, as a restart does.
func flowSide(t *testing.T, dir string, d Decider) (g *GateServer, stop func()) {
	t.Helper()
	g = &GateServer{Dir: dir, Decider: d, Log: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Run(ctx)
	}()
	stop = func() {
		cancel()
		waittest.Done(t, "Flow's end stopped", done)
	}
	t.Cleanup(stop)
	return g, stop
}

// gateRig is newRig with its proxy asking through dir's socket.
func gateRig(t *testing.T, dir string, wait time.Duration) *rig {
	t.Helper()
	return newRig(t, "127.0.0.1", func(p *Proxy) {
		p.Targets = Targets{}
		p.Decider = &GateClient{Dir: dir, Log: p.Log, Wait: wait, WaitIntercepted: wait}
	})
}

// lineWriter hands every line logged to a channel.
type lineWriter chan string

func (w lineWriter) Write(b []byte) (int, error) {
	w <- string(b)
	return len(b), nil
}

// The gate's process says started, once, when it listens, and ends with its context.
func TestRunGate_saysStartedOnce(t *testing.T) {
	lines := make(lineWriter, 100)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunGate(ctx, netip.MustParseAddrPort("127.0.0.1:0"), netip.MustParseAddr("127.0.0.1"), nil, gateDir(t),
			slog.New(slog.NewTextHandler(lines, nil)))
	}()
	started := 0
	count := func(line string) {
		if strings.Contains(line, "msg=started addr=127.0.0.1:0") {
			started++
		}
	}
	for { // the proxy's own line follows the listen that started stands for
		line := waittest.Recv(t, "the proxy listening", lines)
		count(line)
		if strings.Contains(line, "egress proxy listening") {
			break
		}
	}
	cancel()
	waittest.Done(t, "the gate ended", done)
	close(lines)
	for line := range lines {
		count(line)
	}
	if started != 1 {
		t.Errorf("started said %d times, want once", started)
	}
}

// The point of the gate: an open tunnel carries on while Flow is gone and after it came back, and a connection opened
// meanwhile waits for it.
func TestGate_connectionsOutliveFlow(t *testing.T) {
	dir := gateDir(t)
	_, stop := flowSide(t, dir, deciderFunc(allowExample))
	r := gateRig(t, dir, waittest.HangGuard)
	conn, br, code := r.connect(t, "example.com:443", "s-known:")
	if code != http.StatusOK {
		t.Fatalf("connect: %d", code)
	}
	echo := func(when, text string) {
		t.Helper()
		if _, err := io.WriteString(conn, text); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		got := make([]byte, len(text))
		if _, err := io.ReadFull(br, got); err != nil || string(got) != text {
			t.Fatalf("%s: %q, %v", when, got, err)
		}
	}
	echo("with Flow", "one")
	stop()
	echo("without Flow", "two")
	waiting := make(chan int, 1)
	go func() {
		_, _, code := r.connect(t, "example.com:443", "")
		waiting <- code
	}()
	asked := make(chan struct{}, 1)
	flowSide(t, dir, deciderFunc(func(ctx context.Context, tg Target) (Grant, error) {
		asked <- struct{}{}
		return allowExample(ctx, tg)
	}))
	waittest.Recv(t, "the next Flow asked", asked)
	if code := waittest.Recv(t, "the waiting connection", waiting); code != http.StatusOK {
		t.Errorf("connection opened without Flow: %d", code)
	}
	echo("with the next Flow", "three")
}

// A connection held for the owner's answer when Flow stops is asked again, not refused.
func TestGate_heldConnectionIsAskedAgain(t *testing.T) {
	dir := gateDir(t)
	held := make(chan struct{}, 1)
	_, stop := flowSide(t, dir, deciderFunc(func(ctx context.Context, _ Target) (Grant, error) {
		held <- struct{}{}
		<-ctx.Done()
		return Grant{}, ErrDenied // what a cut-off question answers
	}))
	r := gateRig(t, dir, waittest.HangGuard)
	code := make(chan int, 1)
	go func() {
		_, _, c := r.connect(t, "example.com:443", "s-known:")
		code <- c
	}()
	waittest.Recv(t, "held", held)
	stop()
	flowSide(t, dir, deciderFunc(allowExample))
	if c := waittest.Recv(t, "answered", code); c != http.StatusOK {
		t.Errorf("held connection: %d", c)
	}
}

// Without Flow nothing goes out: refused after the wait, never dialed.
func TestGate_refusesWithoutFlow(t *testing.T) {
	r := gateRig(t, gateDir(t), time.Millisecond)
	if _, _, code := r.connect(t, "example.com:443", ""); code != http.StatusServiceUnavailable {
		t.Errorf("without Flow: %d", code)
	}
	if d := r.dials(); len(d) != 0 {
		t.Errorf("dialed %v", d)
	}
}

// By default a connection waits 20 s for Flow. One flowd intercepted waits 8 s: its client gives up the handshake
// after 10 s, and is to be refused before.
func TestGateClient_defaultWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// No socket in the directory: every call fails at once.
		c := &GateClient{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
		for _, tc := range []struct {
			name      string
			target    Target
			min, less time.Duration
		}{
			{"sent here", Target{Host: "example.com", Port: 443, Session: "s"}, 20 * time.Second, 22 * time.Second},
			{"intercepted", Target{Host: "example.com", Port: 443, Intercepted: true}, 8 * time.Second, 10 * time.Second},
		} {
			start := time.Now()
			if _, err := c.Answer(t.Context(), tc.target); !errors.Is(err, ErrFlowAway) {
				t.Errorf("%s: %v, want %v", tc.name, err, ErrFlowAway)
			}
			if waited := time.Since(start); waited < tc.min || waited >= tc.less {
				t.Errorf("%s: refused after %s, want %s or more, under %s", tc.name, waited, tc.min, tc.less)
			}
		}
	})
}

// The gate passes on what the client sent and refuses as Flow refuses; an address the sandbox may not reach is not
// dialed even when Flow names it.
func TestGate_carriesTheAnswer(t *testing.T) {
	dir := gateDir(t)
	targets := make(chan Target, 8)
	flowSide(t, dir, deciderFunc(func(_ context.Context, tg Target) (Grant, error) {
		targets <- tg
		switch tg.Host {
		case "inside.example":
			return Grant{Addrs: []netip.Addr{netip.MustParseAddr("10.0.0.5")}, Own: true}, nil
		case "example.com":
			return allowExample(context.Background(), tg)
		}
		return Grant{}, ErrDenied
	}))
	r := gateRig(t, dir, waittest.HangGuard)
	for _, c := range []struct {
		target string
		want   int
	}{{"Example.com.:443", http.StatusOK}, {"other.example:22", http.StatusForbidden},
		{"inside.example:443", http.StatusBadGateway}} {
		if _, _, code := r.connect(t, c.target, "s-known:"); code != c.want {
			t.Errorf("%s: %d, want %d", c.target, code, c.want)
		}
	}
	if got := waittest.Recv(t, "target", targets); got != (Target{Host: "example.com", Port: 443, Session: "known"}) {
		t.Errorf("asked %+v", got)
	}
	if d := r.dials(); len(d) != 1 || d[0] != "93.184.216.34:443" {
		t.Errorf("dialed %v", d)
	}
}

// flowd's probe through a gate nobody decides for fails, so flowd leaves the sandbox as it was.
func TestGate_probeNeedsFlow(t *testing.T) {
	dir := gateDir(t)
	c := &GateClient{Dir: dir, Log: slog.New(slog.DiscardHandler), WaitIntercepted: time.Millisecond}
	r := newRig(t, "127.0.0.1", func(p *Proxy) { p.Decider, p.Ready = c, c.Ready })
	probe := func() int {
		t.Helper()
		u, err := url.Parse("http://" + r.addr)
		if err != nil {
			t.Fatal(err)
		}
		tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(waittest.Context(t), http.MethodGet, "http://"+ProbeHost+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := probe(); code != http.StatusServiceUnavailable {
		t.Errorf("without Flow: %d", code)
	}
	g, _ := flowSide(t, dir, deciderFunc(allowExample))
	waittest.For(t, "Flow listening", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return !g.since.IsZero() })
	if code := probe(); code != http.StatusNoContent {
		t.Errorf("with Flow: %d", code)
	}
}

// Every refusal keeps its meaning over the socket. Written out: one missing in gateCodes arrives as ErrDenied.
func TestGate_codes(t *testing.T) {
	for _, err := range []error{ErrIPLiteral, ErrRefusedIP, ErrNoAddress, ErrDenied, ErrBadRequest} {
		if got := gateErr(gateCode(err)); !errors.Is(got, err) {
			t.Errorf("%v came back as %v", err, got)
		}
	}
	if got := gateErr("from-a-later-flow"); !errors.Is(got, ErrDenied) {
		t.Errorf("unknown code: %v", got)
	}
}

// The gate's reports reach Flow's status, and again after a restart of Flow.
func TestGate_reports(t *testing.T) {
	dir := gateDir(t)
	c := &GateClient{Dir: dir, Log: slog.New(slog.DiscardHandler), beat: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var on atomic.Bool
	on.Store(true)
	go func() {
		defer close(done)
		c.Report(ctx, func() (bool, error) { return on.Load(), nil })
	}()
	g, stop := flowSide(t, dir, deciderFunc(allowExample))
	waittest.For(t, "reported", func() bool { on, _ := g.Status(); return on })
	stop()
	g, _ = flowSide(t, dir, deciderFunc(allowExample))
	waittest.For(t, "reported to the next Flow", func() bool { on, _ := g.Status(); return on })
	cancel()
	waittest.Done(t, "reports ended", done)
}

// No report yet is no outage for gateSilence, a gate that went silent is one after it; Changed hears of each once.
func TestGateServer_status(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		told := 0
		g := &GateServer{Log: slog.New(slog.DiscardHandler), Changed: func() { told++ }}
		check := func(when string, on, starting bool, wantTold int) {
			t.Helper()
			g.look()
			g.look()
			got, err := g.Status()
			if got != on || errors.Is(err, ErrStarting) != starting || !on && err == nil {
				t.Errorf("%s: %t, %v", when, got, err)
			}
			if told != wantTold {
				t.Errorf("%s: told %d times, want %d", when, told, wantTold)
			}
		}
		check("before the socket", false, true, 1)
		g.set(time.Now(), nil)
		check("no report yet", false, true, 1)
		time.Sleep(gateSilence)
		check("never reported", false, false, 2)
		g.heard(gateAlive{Listening: true})
		check("reported", true, false, 3)
		time.Sleep(gateSilence - time.Second)
		check("between two reports", true, false, 3)
		time.Sleep(time.Second)
		check("silent", false, false, 4)
		g.heard(gateAlive{Error: "address in use"})
		check("reports a failing listen", false, false, 5)
	})
}

// A socket an earlier Flow left does not stop the next one from listening, and a stopped Flow leaves its socket: it
// may be the next one's already.
func TestGateServer_staleSocket(t *testing.T) {
	dir := gateDir(t)
	for range 2 {
		g, stop := flowSide(t, dir, deciderFunc(allowExample))
		waittest.For(t, "listening", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return !g.since.IsZero() })
		stop()
		if _, err := os.Stat(filepath.Join(dir, GateSocket)); err != nil {
			t.Fatal(err)
		}
	}
}
