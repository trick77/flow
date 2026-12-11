package egressd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/flowdproto"
)

func TestDirectOutcome(t *testing.T) {
	deadline, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-deadline.Done()
	_, dialErr := (&net.Dialer{}).DialContext(deadline, "tcp4", "192.0.2.1:443")
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, flowdproto.DirectReached},
		{syscall.ECONNREFUSED, flowdproto.DirectRefused},
		{&net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}, flowdproto.DirectRefused},
		{syscall.ECONNRESET, flowdproto.DirectRefused},
		{context.DeadlineExceeded, flowdproto.DirectUnknown},
		{dialErr, flowdproto.DirectUnknown},
		{&net.OpError{Op: "dial", Err: timeoutErr{}}, flowdproto.DirectUnknown},
	} {
		if got := DirectOutcome(c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// fakeProxy answers each CONNECT with status (200: then echoes) and reports the target it was asked for.
func fakeProxy(t *testing.T, status int) (string, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	targets := make(chan string, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if req.Header.Get(egress.InterceptHeader) != "1" {
					targets <- "CONNECT without the interception mark"
					return
				}
				targets <- req.Method + " " + req.Host + " auth=" + req.Header.Get("Proxy-Authorization")
				if status != http.StatusOK {
					_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
					return
				}
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				_, _ = io.Copy(c, br)
			}()
		}
	}()
	return l.Addr().String(), targets
}

// interceptRig serves an Interceptor whose every connection claims name's fake address (or dst when name is "") on
// dst's port as its original destination.
func interceptRig(t *testing.T, proxy, name string, dst netip.AddrPort) string {
	t.Helper()
	p := OpenPool(filepath.Join(t.TempDir(), "pool.json"), nil)
	if name != "" {
		a, err := p.Addr(name)
		if err != nil {
			t.Fatal(err)
		}
		dst = netip.AddrPortFrom(a, dst.Port())
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	in := &Interceptor{Pool: p, Proxy: proxy, Log: slog.New(slog.DiscardHandler),
		OrigDst: func(net.Conn) (netip.AddrPort, error) { return dst, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = in.Serve(ctx, l)
	}()
	t.Cleanup(func() {
		cancel()
		waittest.Done(t, "interceptor stopped", done)
	})
	return l.Addr().String()
}

var port443 = netip.MustParseAddrPort("0.0.0.0:443")

func dialRig(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	return c
}

func TestInterceptor_connectsByNameAndSplices(t *testing.T) {
	proxy, targets := fakeProxy(t, http.StatusOK)
	addr := interceptRig(t, proxy, "example.org", port443)
	c := dialRig(t, addr)
	// The client speaks first, before the tunnel stands.
	if _, err := io.WriteString(c, "hello"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo %q %v", buf, err)
	}
	if got := waittest.Recv(t, "connect", targets); got != "CONNECT example.org:443 auth=" {
		t.Errorf("proxy asked for %q, want the name without userinfo", got)
	}
}

func TestInterceptor_resetsOnRefusal(t *testing.T) {
	proxy, targets := fakeProxy(t, http.StatusForbidden)
	addr := interceptRig(t, proxy, "blocked.example", port443)
	c := dialRig(t, addr)
	_, _ = io.WriteString(c, "hello")
	waittest.Recv(t, "connect", targets)
	wantReset(t, c)
}

func TestInterceptor_resetsAnAddressOfNoNameOrOutsideThePool(t *testing.T) {
	proxy, targets := fakeProxy(t, http.StatusOK)
	for _, dst := range []netip.AddrPort{netip.MustParseAddrPort("198.18.200.1:443"),
		netip.MustParseAddrPort("127.0.0.1:7435")} {
		c, err := net.Dial("tcp4", interceptRig(t, proxy, "", dst))
		if errors.Is(err, syscall.ECONNRESET) {
			continue // reset before the dial returned
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		wantReset(t, c)
		_ = c.Close()
	}
	select {
	case got := <-targets:
		t.Errorf("proxy asked for %q", got)
	default:
	}
}

func TestInterceptor_clientGoneCancelsTheConnect(t *testing.T) {
	// A proxy that takes the connection and never answers.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	c := dialRig(t, interceptRig(t, l.Addr().String(), "slow.example", port443))
	up := waittest.Recv(t, "proxy connection", accepted)
	defer func() { _ = up.Close() }()
	_ = c.Close()
	// The interceptor closes its side of the CONNECT: the proxy reads its request, then EOF.
	_ = up.SetDeadline(time.Now().Add(30 * time.Second))
	_, err = io.ReadAll(up)
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		t.Fatal("CONNECT not cancelled after the client left")
	}
}

func wantReset(t *testing.T, c net.Conn) {
	t.Helper()
	_, err := io.ReadAll(c)
	if !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("read: %v, want a reset", err)
	}
}
