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
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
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

// A client that shuts its write side while the tunnel is opened (a request sent whole) is not gone: its early bytes
// reach the proxy, upstream is half-closed and the answer comes back.
func TestInterceptor_clientHalfClose(t *testing.T) {
	a, b := tcpPair(t)
	if _, err := io.WriteString(a, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := a.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	cancelled := false
	early := &earlyReader{c: b, done: make(chan struct{})}
	go early.run(func() { cancelled = true })
	waittest.Done(t, "early reader ended on EOF", early.done)
	if early.gone || cancelled || !early.eof || early.buf.String() != "hello" {
		t.Errorf("gone %v, cancelled %v, eof %v, read %q", early.gone, cancelled, early.eof, early.buf.String())
	}

	proxy, targets := fakeProxy(t, http.StatusOK)
	c := interceptRig(t, proxy, "example.org", port443)
	if _, err := io.WriteString(c, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	waittest.Recv(t, "connect", targets)
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hello" {
		t.Errorf("answer after the half-close %q %v", got, err)
	}
}

// tcpPair is a connected pair of TCP connections on loopback.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	a, err := net.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	_ = b.SetDeadline(time.Now().Add(30 * time.Second))
	return a, b
}

// scriptedListener fails each accept with the next error of fail, until it is closed.
type scriptedListener struct {
	fail   <-chan error
	closed chan struct{}
	once   sync.Once
}

func newScriptedListener(fail <-chan error) *scriptedListener {
	return &scriptedListener{fail: fail, closed: make(chan struct{})}
}

func (l *scriptedListener) Accept() (net.Conn, error) {
	select {
	case err := <-l.fail:
		return nil, err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *scriptedListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *scriptedListener) Addr() net.Addr { return &net.TCPAddr{} }

// Running out of file descriptors does not end the listener: the accept is tried again, waiting longer each time up
// to a second, and the wait ends with ctx. Any other error ends Serve with the listener closed.
func TestInterceptor_acceptErrors(t *testing.T) {
	emfile := &net.OpError{Op: "accept", Err: os.NewSyscallError("accept4", syscall.EMFILE)}
	synctest.Test(t, func(t *testing.T) {
		fail := make(chan error)
		l := newScriptedListener(fail)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- (&Interceptor{Log: slog.New(slog.DiscardHandler)}).Serve(ctx, l) }()
		start := time.Now()
		for range 12 {
			fail <- emfile
		}
		// 5 ms doubled eight times (1.275 s), then 1 s three times: the twelfth is taken after eleven waits.
		if got, want := time.Since(start), 4275*time.Millisecond; got != want {
			t.Errorf("twelve failed accepts took %v, want %v", got, want)
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve = %v after ctx ended", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fail := make(chan error, 1)
		fail <- syscall.EBADF
		l := newScriptedListener(fail)
		if err := (&Interceptor{Log: slog.New(slog.DiscardHandler)}).Serve(t.Context(), l); !errors.Is(err, syscall.EBADF) {
			t.Errorf("Serve = %v, want the accept error", err)
		}
		select {
		case <-l.closed:
		default:
			t.Error("listener left open")
		}
	})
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
