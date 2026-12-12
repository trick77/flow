package wsterm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

// pipeTerm echoes input; end makes Read return err after the pending output.
type pipeTerm struct {
	mu     sync.Mutex
	cond   *sync.Cond
	out    []byte
	err    error
	sizes  []flowdproto.TerminalSize
	closed bool
}

func newPipeTerm() *pipeTerm {
	p := &pipeTerm{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *pipeTerm) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.out) == 0 && p.err == nil && !p.closed {
		p.cond.Wait()
	}
	if len(p.out) > 0 {
		n := copy(b, p.out)
		p.out = p.out[n:]
		return n, nil
	}
	if p.err != nil {
		return 0, p.err
	}
	return 0, io.EOF
}

func (p *pipeTerm) Write(b []byte) (int, error) {
	p.mu.Lock()
	p.out = append(p.out, b...)
	p.mu.Unlock()
	p.cond.Broadcast()
	return len(b), nil
}

func (p *pipeTerm) Resize(cols, rows int) error {
	p.mu.Lock()
	p.sizes = append(p.sizes, flowdproto.TerminalSize{Cols: cols, Rows: rows})
	p.mu.Unlock()
	return nil
}

func (p *pipeTerm) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cond.Broadcast()
	return nil
}

func (p *pipeTerm) end(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
	p.cond.Broadcast()
}

func dial(t *testing.T, tc flowdproto.TerminalConn) *Conn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		Serve(r.Context(), c, tc)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return Wrap(c)
}

func TestBridge(t *testing.T) {
	pt := newPipeTerm()
	c := dial(t, pt)
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if n, err := io.ReadAtLeast(c, buf, 5); err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("echo = %q, %v", buf[:n], err)
	}
	size := flowdproto.TerminalSize{Cols: 120, Rows: 40}
	if err := c.Resize(size.Cols, size.Rows); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the resize on the far side", func() bool {
		pt.mu.Lock()
		defer pt.mu.Unlock()
		return slices.Contains(pt.sizes, size)
	})
	pt.end(&flowdproto.TerminalExit{Code: 5})
	var exit *flowdproto.TerminalExit
	if _, err := c.Read(buf); !errors.As(err, &exit) || exit.Code != 5 {
		t.Fatalf("exit = %v", err)
	}
	_ = c.Close()
}
