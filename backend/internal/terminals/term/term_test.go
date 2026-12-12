package term

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
)

// The ring keeps the newest bytes and starts its replay on a character, not inside one.
func TestRing(t *testing.T) {
	r := NewRing(8)
	r.Write([]byte("abcdefgh"))
	r.Write([]byte("ij"))
	if got := string(r.Bytes()); got != "cdefghij" {
		t.Fatalf("wrapped ring = %q", got)
	}
	r = NewRing(4)
	r.Write([]byte("aé")) // 3 bytes
	r.Write([]byte("bcd"))
	if got := string(r.Bytes()); got != "bcd" {
		t.Fatalf("ring after a cut inside é = %q", got)
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestFrames(t *testing.T) {
	var b bytes.Buffer
	if err := WriteJSON(&b, FrameExit, Exit{Code: 3}); err != nil {
		t.Fatal(err)
	}
	typ, p, err := ReadFrame(&b)
	if err != nil || typ != FrameExit || string(p) != `{"code":3}` {
		t.Fatalf("frame = %q %q %v", typ, p, err)
	}
	b.Write([]byte{FrameInput, 0xff, 0xff, 0xff, 0xff})
	if _, _, err := ReadFrame(&b); !errors.Is(err, ErrFrame) {
		t.Fatalf("oversize header = %v", err)
	}
}

// fakeShell echoes its input as output and exits with the code sent on exit.
type fakeShell struct {
	out   *io.PipeReader
	outW  *io.PipeWriter
	mu    sync.Mutex
	sizes []Size
	exit  chan int
	once  sync.Once
}

func newFakeShell() *fakeShell {
	r, w := io.Pipe()
	return &fakeShell{out: r, outW: w, exit: make(chan int, 1)}
}

func (f *fakeShell) Read(p []byte) (int, error)  { return f.out.Read(p) }
func (f *fakeShell) Write(p []byte) (int, error) { return f.outW.Write(p) }
func (f *fakeShell) Close() error                { return f.out.Close() }
func (f *fakeShell) Resize(cols, rows int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sizes = append(f.sizes, Size{Cols: cols, Rows: rows})
	return nil
}
func (f *fakeShell) Wait() int { return <-f.exit }
func (f *fakeShell) Pid() int  { return 42 }
func (f *fakeShell) Hangup()   { f.once.Do(func() { f.end(129) }) }
func (f *fakeShell) Kill()     { f.once.Do(func() { f.end(137) }) }

// end makes the shell exit: output ends, then the process.
func (f *fakeShell) end(code int) {
	_ = f.outW.Close()
	f.exit <- code
}

func (f *fakeShell) emit(t *testing.T, s string) {
	t.Helper()
	if _, err := f.outW.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeShell) lastSize() (Size, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sizes) == 0 {
		return Size{}, 0
	}
	return f.sizes[len(f.sizes)-1], len(f.sizes)
}

func serve(t *testing.T, sh Shell, ring int) (*Server, string) {
	t.Helper()
	sock := filepath.Join(shortTemp(t), "t.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(sh, Info{ID: "t1", Session: "s1", Dir: "/home/flow", Size: Size{Cols: 80, Rows: 24}}, ring)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = l.Close() })
	return srv, sock
}

// shortTemp is a temporary directory with a path short enough for a unix socket on macOS (104 bytes).
func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "term")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// readUntil reads from c until the output holds want.
func readUntil(t *testing.T, c io.Reader, want string) string {
	t.Helper()
	var got []byte
	buf := make([]byte, 4096)
	deadline := time.Now().Add(waittest.HangGuard)
	for !strings.Contains(string(got), want) {
		if time.Now().After(deadline) {
			t.Fatalf("output %q never held %q", got, want)
		}
		n, err := c.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			t.Fatalf("read after %q: %v", got, err)
		}
	}
	return string(got)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	waittest.For(t, "condition", ok)
}

func TestAttachReplaysTheRingThenLive(t *testing.T) {
	sh := newFakeShell()
	_, sock := serve(t, sh, RingSize)
	ctx := context.Background()
	sh.emit(t, "before\r\n")
	info, err := Query(ctx, sock)
	if err != nil || info.ID != "t1" || info.Session != "s1" || info.Pid != 42 || info.Protocol != Protocol {
		t.Fatalf("info = %+v, %v", info, err)
	}
	a, err := Attach(ctx, sock, &Size{Cols: 120, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	readUntil(t, a, "before")
	b, err := Attach(ctx, sock, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	readUntil(t, b, "before")
	// Input from one client reaches the shell; its echo reaches both.
	if _, err := a.Write([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "ls")
	readUntil(t, b, "ls")
	if err := b.Resize(100, 30); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { s, _ := sh.lastSize(); return s == Size{Cols: 100, Rows: 30} })
}

func TestExitReachesEveryClientAndLateOnes(t *testing.T) {
	sh := newFakeShell()
	srv, sock := serve(t, sh, RingSize)
	ctx := context.Background()
	a, err := Attach(ctx, sock, nil)
	if err != nil {
		t.Fatal(err)
	}
	sh.emit(t, "bye\r\n")
	readUntil(t, a, "bye")
	sh.end(3)
	buf := make([]byte, 64)
	var exit *flowdproto.TerminalExit
	for {
		_, err := a.Read(buf)
		if errors.As(err, &exit) {
			break
		}
		if err != nil {
			t.Fatalf("read = %v", err)
		}
	}
	if exit.Code != 3 {
		t.Fatalf("exit = %d", exit.Code)
	}
	<-srv.Done()
	// Attaching after the exit (before the unit is gone) gives the ring and the exit.
	b, err := Attach(ctx, sock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Info.Exited || b.Info.Code != 3 {
		t.Fatalf("late info = %+v", b.Info)
	}
	readUntil(t, b, "bye")
	srv.Flush(time.Second)
}

// The shell gets only the credential of the chosen auth, never the MCP token or the rest of the unit's env.
func TestShellEnv(t *testing.T) {
	unit := []string{"HOME=/home/flow", "TERM=dumb", "GIT_AUTHOR_NAME=Jan",
		"CLAUDE_CODE_OAUTH_TOKEN=tok", "ANTHROPIC_API_KEY=key", claude.MCPTokenVar + "=mcp", "AWS_SECRET_ACCESS_KEY=aws"}
	for auth, want := range map[event.ClaudeAuth]string{
		event.ClaudeAuthSubscriptionLogin: "",
		event.ClaudeAuthSubscriptionToken: "CLAUDE_CODE_OAUTH_TOKEN=tok",
		event.ClaudeAuthAPIKey:            "ANTHROPIC_API_KEY=key",
	} {
		env := strings.Join(ShellEnv(unit, auth), " ")
		for _, must := range []string{"HOME=/home/flow", "TERM=xterm-256color", "CLAUDE_CONFIG_DIR=/srv/flow-home/claude"} {
			if !strings.Contains(env, must) {
				t.Errorf("%s: env lacks %s: %s", auth, must, env)
			}
		}
		for _, never := range []string{"TERM=dumb", claude.MCPTokenVar, "AWS_SECRET", "GIT_AUTHOR_NAME"} {
			if strings.Contains(env, never) {
				t.Errorf("%s: env has %s: %s", auth, never, env)
			}
		}
		creds := strings.Count(env, "CLAUDE_CODE_OAUTH_TOKEN=") + strings.Count(env, "ANTHROPIC_API_KEY=")
		if want == "" && creds != 0 || want != "" && (creds != 1 || !strings.Contains(env, want)) {
			t.Errorf("%s: credentials in %s, want only %q", auth, env, want)
		}
	}
}

func TestRunWithAFakeShell(t *testing.T) {
	sh := newFakeShell()
	old := StartShell
	StartShell = func(s ShellSpec) (Shell, error) {
		if s.Argv0[0] != '-' || s.Dir != "/work" || s.Size != (Size{Cols: 100, Rows: 30}) {
			t.Errorf("spec = %+v", s)
		}
		return sh, nil
	}
	t.Cleanup(func() { StartShell = old })
	sock := filepath.Join(shortTemp(t), "t1.sock")
	exitFile := strings.TrimSuffix(sock, ".sock") + ".exit"
	_ = writeExit(exitFile, 99) // a stale one is removed at start
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"--id", "t1", "--dir", "/work", "--socket", sock, "--exit-file", exitFile,
			"--cols", "100", "--rows", "30"}, discard())
	}()
	waitFor(t, func() bool { _, err := Query(context.Background(), sock); return err == nil })
	if _, ok := ReadExit(exitFile); ok {
		t.Fatal("stale exit file kept")
	}
	cancel() // systemd's stop: the shell is hung up
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e, ok := ReadExit(exitFile); !ok || e.Code != 129 {
		t.Fatalf("exit = %+v %v", e, ok)
	}
}
