package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/terminals/term"
)

// echoShell is a shell that echoes its input; the line "exit N\r" ends it with N (one digit).
type echoShell struct {
	r    *io.PipeReader
	w    *io.PipeWriter
	exit chan int
	once sync.Once
}

func newEchoShell() *echoShell {
	r, w := io.Pipe()
	return &echoShell{r: r, w: w, exit: make(chan int, 1)}
}

func (e *echoShell) Read(p []byte) (int, error) { return e.r.Read(p) }
func (e *echoShell) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if s := string(p); strings.HasPrefix(s, "exit ") && len(s) >= 6 {
		e.end(int(s[5] - '0'))
	}
	return n, err
}
func (e *echoShell) Close() error          { return e.r.Close() }
func (e *echoShell) Resize(int, int) error { return nil }
func (e *echoShell) Pid() int              { return 7 }
func (e *echoShell) Hangup()               { e.end(129) }
func (e *echoShell) Kill()                 { e.end(137) }
func (e *echoShell) Wait() int             { return <-e.exit }
func (e *echoShell) end(code int)          { e.once.Do(func() { _ = e.w.Close(); e.exit <- code }) }

// termUnits runs `flowd term` units in this process; like systemd units they outlive the Supervisor.
type termUnits struct {
	mu      sync.Mutex
	running map[string]context.CancelFunc
	done    map[string]chan struct{}
	props   map[string][]string
	argv    map[string][]string
}

func newTermUnits() *termUnits {
	return &termUnits{running: map[string]context.CancelFunc{}, done: map[string]chan struct{}{},
		props: map[string][]string{}, argv: map[string][]string{}}
}

func (u *termUnits) StartRoot(context.Context, string, []string, []string) error {
	return errors.New("not a terminal")
}

func (u *termUnits) Start(_ context.Context, unit string, argv, props []string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if argv[1] != "term" {
		return errors.New("not a terminal")
	}
	if _, ok := u.running[unit]; ok {
		return errors.New("unit " + unit + " already loaded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	u.running[unit], u.done[unit], u.props[unit], u.argv[unit] = cancel, done, props, argv
	go func() {
		defer close(done)
		_ = term.Run(ctx, argv[2:], slog.New(slog.DiscardHandler))
		u.mu.Lock()
		delete(u.running, unit) // --collect
		u.mu.Unlock()
	}()
	return nil
}

// propsOf returns the systemd properties the unit was last started with.
func (u *termUnits) propsOf(unit string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.props[unit]
}

// argvOf returns the command line the unit was last started with.
func (u *termUnits) argvOf(unit string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.argv[unit]
}

func (u *termUnits) State(_ context.Context, unit string) (flowdproto.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := u.running[unit]; ok {
		return flowdproto.UnitActive, nil
	}
	return flowdproto.UnitMissing, nil
}

func (u *termUnits) List(_ context.Context, glob string) ([]string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for unit := range u.running {
		if strings.HasPrefix(unit, strings.TrimSuffix(glob, "*")) {
			out = append(out, unit)
		}
	}
	return out, nil
}

func (u *termUnits) Stop(_ context.Context, unit string) error {
	u.mu.Lock()
	cancel, ok := u.running[unit]
	done := u.done[unit]
	u.mu.Unlock()
	if ok {
		cancel()
		<-done
	}
	return nil
}

func (u *termUnits) stopAll() {
	u.mu.Lock()
	var units []string
	for unit := range u.running {
		units = append(units, unit)
	}
	u.mu.Unlock()
	for _, unit := range units {
		_ = u.Stop(context.Background(), unit)
	}
}

type termRig struct {
	t     *testing.T
	root  string
	units *termUnits
	sv    *Supervisor
	srv   *httptest.Server
	api   flowdproto.API
}

func newTermRig(t *testing.T) *termRig {
	t.Helper()
	old := term.StartShell
	term.StartShell = func(term.ShellSpec) (term.Shell, error) { return newEchoShell(), nil }
	t.Cleanup(func() { term.StartShell = old })
	root, err := os.MkdirTemp("", "tm") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for _, d := range []string{layout.SessionDir(testPD, "demo"), layout.Home} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &termRig{t: t, root: root, units: newTermUnits()}
	t.Cleanup(r.units.stopAll)
	r.flowd()
	// As Flow's bring-up does; a restart (flowd()) loses it.
	if err := r.api.PutEnv(context.Background(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	return r
}

// flowd starts (or restarts) flowd over the same root and units.
func (r *termRig) flowd() {
	if r.srv != nil {
		r.srv.CloseClientConnections()
		r.srv.Close()
	}
	r.sv = New(Options{Version: "test", Root: r.root, Units: r.units, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.DiscardHandler), HostWait: 5 * time.Second})
	r.sv.ReattachTerminals(context.Background())
	r.srv = httptest.NewServer(r.sv.Handler("tok"))
	r.t.Cleanup(r.srv.Close)
	r.api = flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(r.srv.URL, "http://"), Token: "tok"})
}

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

func readExit(t *testing.T, c io.Reader) int {
	t.Helper()
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		var exit *flowdproto.TerminalExit
		if errors.As(err, &exit) {
			return exit.Code
		}
		if err != nil {
			t.Fatalf("read before exit: %v", err)
		}
	}
}

func TestTerminalLifecycle(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: "Jan", ClaudeOAuthToken: "oauth-secret",
		AnthropicAPIKey: "key-secret"}); err != nil {
		t.Fatal(err)
	}
	spec := flowdproto.TerminalSpec{ID: "t1", Session: "s1", Dir: layout.SessionDir(testPD, "demo"), Cols: 80, Rows: 24,
		ClaudeAuth: event.ClaudeAuthSubscriptionToken}
	st, err := r.api.EnsureTerminal(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if st.ID != "t1" || st.Session != "s1" || st.Unit != flowdproto.UnitActive || st.Dir != spec.Dir || st.Exited {
		t.Fatalf("state = %+v", st)
	}
	unit := layout.TerminalUnit("t1")
	envFile := filepath.Join(r.root, layout.SessionEnvFile("t1"))
	props := strings.Join(r.units.propsOf(unit), "\n")
	for _, want := range []string{"MemoryMax=4294967296", "CPUQuota=200%", "TasksMax=2048", "EnvironmentFile=" + envFile} {
		if !strings.Contains(props, want) {
			t.Errorf("props lack %q:\n%s", want, props)
		}
	}
	argv := strings.Join(r.units.argvOf(unit), " ")
	for _, secret := range []string{"oauth-secret", "key-secret"} {
		if strings.Contains(props, secret) || strings.Contains(argv, secret) {
			t.Errorf("a credential on the command line:\n%s\n%s", props, argv)
		}
	}
	// The session's mode decides: its one credential, in the unit's EnvironmentFile (root 0600, tmpfs).
	ef, err := os.ReadFile(envFile)
	if err != nil || !strings.Contains(string(ef), `CLAUDE_CODE_OAUTH_TOKEN="oauth-secret"`) ||
		strings.Contains(string(ef), "key-secret") || strings.Contains(string(ef), "GIT_AUTHOR_") ||
		strings.Contains(string(ef), "GIT_COMMITTER_") {
		t.Errorf("env file = %q %v", ef, err)
	}
	if !strings.Contains(argv, "--dir "+filepath.Join(r.root, spec.Dir)) || !strings.Contains(argv, "--session s1") ||
		!strings.Contains(argv, "--cols 80 --rows 24") || !strings.Contains(argv, "--claude-auth subscription_token") {
		t.Errorf("argv = %s", argv)
	}
	// Idempotent while running: the same unit, not a second one.
	if again, err := r.api.EnsureTerminal(ctx, spec); err != nil || again.Unit != flowdproto.UnitActive {
		t.Fatalf("ensure again = %+v %v", again, err)
	}

	a, err := r.api.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write([]byte("echo marker-1\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "marker-1")

	// flowd restarts: the terminal runs on, is found again by unit and socket, and replays its ring.
	// (A hijacked connection outlives httptest's close; a real flowd's exit ends it. Flow detaches.)
	_ = a.Close()
	r.flowd()
	ts, err := r.sv.Terminals(ctx)
	if err != nil || len(ts) != 1 || ts[0].ID != "t1" || ts[0].Session != "s1" {
		t.Fatalf("terminals after restart = %+v %v", ts, err)
	}
	c, err := r.api.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{Cols: 90, Rows: 20})
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, c, "marker-1")
	waitSize(t, r, "t1", term.Size{Cols: 90, Rows: 20}) // the terminal applies an attach's size after the ring

	// The shell exits: the client reads the status; later ones get it from the file the terminal left.
	if _, err := c.Write([]byte("exit 3\r")); err != nil {
		t.Fatal(err)
	}
	if code := readExit(t, c); code != 3 {
		t.Fatalf("exit = %d", code)
	}
	waitUnit(t, r.units, unit, false)
	st, err = r.sv.Terminal(ctx, "t1")
	if err != nil || !st.Exited || st.ExitCode != 3 || st.Unit != flowdproto.UnitMissing {
		t.Fatalf("state after exit = %+v %v", st, err)
	}
	// Close forgets the status.
	if err := r.api.CloseTerminal(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sv.Terminal(ctx, "t1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("closed terminal = %v", err)
	}
	if _, err := r.api.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{}); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("attach closed = %v", err)
	}
}

func waitUnit(t *testing.T, u *termUnits, unit string, running bool) {
	t.Helper()
	waittest.For(t, fmt.Sprintf("unit %s running=%v", unit, running), func() bool {
		st, _ := u.State(context.Background(), unit)
		return (st == flowdproto.UnitActive) == running
	})
}

// waitSize waits until the terminal reports size.
func waitSize(t *testing.T, r *termRig, id string, size term.Size) {
	t.Helper()
	waittest.For(t, fmt.Sprintf("terminal %s size %+v", id, size), func() bool {
		info, err := term.Query(context.Background(), r.sv.termSocket(id))
		return err == nil && info.Size == size
	})
}

// A terminal outside a session directory, or a spec flowd would never make, is refused; without the token nothing is
// served, the WebSocket included.
func TestTerminalRefusals(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	dir := layout.SessionDir(testPD, "demo")
	for name, spec := range map[string]flowdproto.TerminalSpec{
		"id":       {ID: "../x", Session: "s2", Dir: dir, Cols: 80, Rows: 24},
		"dir":      {ID: "t2", Session: "s2", Dir: "/etc", Cols: 80, Rows: 24},
		"dir dots": {ID: "t2", Session: "s2", Dir: layout.SessionsRoot(testPD) + "/../..", Cols: 80, Rows: 24},
		"home":     {ID: "t2", Session: "s2", Dir: layout.Home, Cols: 80, Rows: 24},
	} {
		if _, err := r.api.EnsureTerminal(ctx, spec); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	resp, err := http.Get(r.srv.URL + "/v1/terminals/t2/attach")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("attach without token: %v %v", resp, err)
	}
}
