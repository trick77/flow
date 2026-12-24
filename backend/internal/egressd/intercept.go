package egressd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/egress"
)

// maxEarly bounds what a client may send before the tunnel stands (a TLS hello is far smaller).
const maxEarly = 64 << 10

// Interceptor serves the connections the nftables rules redirect to it: their original destination, a fake address,
// names the host; it opens CONNECT name:port at Flow's proxy (no userinfo: the origin is unknown) and splices. A
// refusal, from the proxy or here, resets the client's connection (what a firewall's reject looks like to it).
type Interceptor struct {
	Pool *Pool
	// Proxy is Flow's proxy, host:port.
	Proxy string
	// OrigDst is a redirected connection's destination before the redirect (SO_ORIGINAL_DST on Linux).
	OrigDst func(net.Conn) (netip.AddrPort, error)
	// Dial reaches the proxy; nil: a net.Dialer with a 10 s timeout.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	Log  *slog.Logger
}

// maxAcceptWait bounds the wait between accepts that fail for want of a resource.
const maxAcceptWait = time.Second

// Serve accepts on l until ctx ends, l is closed or an accept fails for good; l is closed and the open tunnels have
// ended when it returns. An accept that fails for want of a resource (file descriptors, buffers) is tried again.
func (i *Interceptor) Serve(ctx context.Context, l net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	defer func() { _ = l.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	var wait time.Duration
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if !temporaryAccept(err) {
				return err
			}
			wait = min(max(2*wait, 5*time.Millisecond), maxAcceptWait)
			i.Log.Warn("egress interception did not accept a connection, trying again", logging.Err(err), "wait", wait)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
			continue
		}
		wait = 0
		wg.Go(func() { i.handle(ctx, c) })
	}
}

// temporaryAccept reports an accept error that says nothing about the listener: out of file descriptors or memory,
// or a connection that ended before it was accepted.
func temporaryAccept(err error) bool {
	for _, e := range []error{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED,
		syscall.EINTR} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

func (i *Interceptor) handle(ctx context.Context, c net.Conn) {
	dst, err := i.OrigDst(c)
	if err != nil || !PoolPrefix.Contains(dst.Addr()) {
		i.Log.Debug("egress interception got a connection that was not redirected", "from", c.RemoteAddr().String(), logging.Err(err))
		Reset(c)
		return
	}
	name, ok := i.Pool.Name(dst.Addr())
	if !ok {
		i.Log.Info("egress interception got a fake address of no name", "addr", dst.Addr())
		Reset(c)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The client talks first (a TLS hello) while the CONNECT runs: read it aside, and take an end of its side as the
	// client gone, which cancels the CONNECT.
	early := &earlyReader{c: c, done: make(chan struct{})}
	go early.run(cancel)
	target := net.JoinHostPort(name, strconv.Itoa(int(dst.Port())))
	up, rest, err := i.connect(ctx, target)
	if err != nil {
		_ = c.SetReadDeadline(time.Now())
		<-early.done
		if ctx.Err() == nil {
			i.Log.Info("egress interception refused", "target", target, logging.Err(err))
		}
		Reset(c)
		return
	}
	_ = c.SetReadDeadline(time.Now())
	<-early.done
	if early.gone {
		_ = up.Close()
		Reset(c)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if early.buf.Len() > 0 {
		if _, err := up.Write(early.buf.Bytes()); err != nil {
			_ = up.Close()
			Reset(c)
			return
		}
	}
	if len(rest) > 0 {
		if _, err := c.Write(rest); err != nil {
			_ = up.Close()
			_ = c.Close()
			return
		}
	}
	var in io.Reader = c
	if early.eof {
		in = bytes.NewReader(nil) // the client's side ended after its early bytes: upstream is half-closed at once
	}
	egress.Splice(ctx, c, in, up)
}

// connect opens the tunnel at Flow's proxy; rest is what the proxy sent after its answer.
func (i *Interceptor) connect(ctx context.Context, target string) (net.Conn, []byte, error) {
	dial := i.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	up, err := dial(ctx, "tcp4", i.Proxy)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = up.Close() })
	defer stop()
	if _, err := io.WriteString(up, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+egress.InterceptHeader+
		": 1\r\n\r\n"); err != nil {
		_ = up.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(up)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = up.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		_ = up.Close()
		return nil, nil, errors.New("proxy answered " + resp.Status)
	}
	if !stop() { // ctx ended as the answer came: up is closed
		return nil, nil, ctx.Err()
	}
	rest, _ := br.Peek(br.Buffered())
	return up, bytes.Clone(rest), nil
}

// earlyReader reads the client's first bytes while the tunnel is being opened, until a read deadline ends it. A
// clean end (the client shut its write side: a request sent whole) is no client gone: eof, the answer still goes
// back.
type earlyReader struct {
	c    net.Conn
	buf  bytes.Buffer
	gone bool
	eof  bool
	done chan struct{}
}

func (e *earlyReader) run(cancel context.CancelFunc) {
	defer close(e.done)
	b := make([]byte, 4096)
	for e.buf.Len() < maxEarly {
		n, err := e.c.Read(b)
		e.buf.Write(b[:n])
		if err != nil {
			if errors.Is(err, io.EOF) {
				e.eof = true
			} else if !errors.Is(err, os.ErrDeadlineExceeded) {
				e.gone = true
				cancel()
			}
			return
		}
	}
	// Over the bound: read no more; the rest waits in the socket for the tunnel.
}

// Reset closes c with a TCP reset (linger 0), so the client sees "connection reset", never a clean end.
func Reset(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
}
