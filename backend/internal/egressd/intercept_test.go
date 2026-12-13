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
)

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
// dst's port as its original destination, and dials it.
func interceptRig(t *testing.T, proxy, name string, dst netip.AddrPort) net.Conn {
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
	c, err := net.Dial("tcp4", l.Addr().String())
	if errors.Is(err, syscall.ECONNRESET) {
		return nil // reset before the dial returned
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	return c
}

var port443 = netip.MustParseAddrPort("0.0.0.0:443")

// A connection to a pool address is a CONNECT by name, spliced; the proxy's refusal resets the client; an address
// outside the pool never reaches the proxy.
func TestInterceptor(t *testing.T) {
	proxy, targets := fakeProxy(t, http.StatusOK)
	c := interceptRig(t, proxy, "example.org", port443)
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

	proxy, targets = fakeProxy(t, http.StatusForbidden)
	// No write: one the reset beat would take the reset as its error, leaving the read a clean EOF.
	c = interceptRig(t, proxy, "blocked.example", port443)
	waittest.Recv(t, "connect", targets)
	wantReset(t, c)

	wantReset(t, interceptRig(t, proxy, "", netip.MustParseAddrPort("127.0.0.1:7435")))
	select {
	case got := <-targets:
		t.Errorf("proxy asked for %q", got)
	default:
	}
}

func wantReset(t *testing.T, c net.Conn) {
	t.Helper()
	if c == nil {
		return
	}
	if _, err := io.ReadAll(c); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("read: %v, want a reset", err)
	}
}
