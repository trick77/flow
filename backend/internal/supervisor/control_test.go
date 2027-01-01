package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// controlSetup is a supervisor serving flowd.sock and its HTTP API, and a client of that API.
func controlSetup(t *testing.T) (*Supervisor, string, flowdproto.API) {
	t.Helper()
	s, sock, _ := credSupervisor(t)
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	c := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	return s, sock, c
}

// sessionToken writes session id's env file and reads its MCP token back from it.
func sessionToken(t *testing.T, s *Supervisor, id string) string {
	t.Helper()
	return specToken(t, s, flowdproto.SessionSpec{ID: id, Provider: event.ProviderClaude})
}

// specToken writes the env file of the session sp describes and reads its MCP token back from it; a chat comes with
// its own spec (chatSpec), the same token.
func specToken(t *testing.T, s *Supervisor, sp flowdproto.SessionSpec) string {
	t.Helper()
	path, err := s.writeSessionEnv(layout.SessionEnvFile(sp.ID), sp, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), claude.MCPTokenVar+"="); ok {
			return envUnquote(v)
		}
	}
	t.Fatal("no MCP token in the env file")
	return ""
}

// controlStream follows the control stream until the test ends or stop is called; it hands on the requests, not the
// drops.
func controlStream(t *testing.T, c flowdproto.API) (<-chan flowdproto.ControlRequest, context.CancelFunc) {
	t.Helper()
	reqs, _, stop := controlStreams(t, c)
	return reqs, stop
}

// controlStreams is controlStream with the ids of the drops on a channel of their own.
func controlStreams(t *testing.T, c flowdproto.API) (<-chan flowdproto.ControlRequest, <-chan string,
	context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch := make(chan flowdproto.ControlRequest, 128)
	drops := make(chan string, 512)
	go func() {
		for r, err := range c.Control(ctx) {
			if err != nil {
				return
			}
			if r.Dropped {
				drops <- r.ID
				continue
			}
			ch <- r
		}
	}()
	return ch, drops, cancel
}

func nextDrop(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(30 * time.Second):
		t.Fatal("no drop on the stream")
		return ""
	}
}

func nextControl(t *testing.T, ch <-chan flowdproto.ControlRequest) flowdproto.ControlRequest {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("no control request on the stream")
		return flowdproto.ControlRequest{}
	}
}

// askRaw sends one line on flowd.sock and leaves the connection open for the answer.
func askRaw(t *testing.T, sock string, line []byte) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	return conn
}

func askControl(t *testing.T, sock string, req flowdproto.SocketControl) net.Conn {
	t.Helper()
	req.Op = flowdproto.SocketOpControl
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return askRaw(t, sock, b)
}

// answerLine reads the one answer line.
func answerLine(t *testing.T, conn net.Conn) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("answer: %q, %v", line, err)
	}
	return line
}

func controlAnswer(t *testing.T, conn net.Conn) flowdproto.ControlReply {
	t.Helper()
	line := answerLine(t, conn)
	var a flowdproto.ControlReply
	if err := json.Unmarshal([]byte(line), &a); err != nil {
		t.Fatalf("answer %q: %v", line, err)
	}
	return a
}

// pendingControls is the number of requests waiting for Flow.
func pendingControls(s *Supervisor) int {
	s.ctl.mu.Lock()
	defer s.ctl.mu.Unlock()
	return len(s.ctl.pending)
}

func waitPending(t *testing.T, s *Supervisor, n int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for pendingControls(s) != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d requests pending, want %d", pendingControls(s), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestControlRoundTrip(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	stream, _ := controlStream(t, c)
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildList,
		Data: json.RawMessage(`{"a":1}`)})
	r := nextControl(t, stream)
	if r.Session != "sa" || r.Kind != flowdproto.ControlChildList || string(r.Data) != `{"a":1}` ||
		r.Created.IsZero() || r.Created.Location() != time.UTC {
		t.Errorf("request %+v", r)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r.ID, Data: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatal(err)
	}
	if a := controlAnswer(t, conn); a.ID != r.ID || a.Error != "" || string(a.Data) != `{"ok":true}` {
		t.Errorf("answer %+v", a)
	}
	// The first reply wins; one to an unknown id is refused alike.
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r.ID}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("second reply: %v", err)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: "cnope"}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("unknown id: %v", err)
	}
}

// A request leaves with the calling session's secrets and token shapes masked in its text, its references as sent.
// What the agent planted beside the secrets (a FIFO, a link) neither blocks the request nor is read.
func TestControlMasksSecrets(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	const own, other, linked = "dummy-value-4711-own", "dummy-value-4711-other", "dummy-value-4711-linked"
	token := "ghp_" + strings.Repeat("a1", 20)
	put := func(p, v string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(s.p(layout.SecretFile("sa", "db")), own+"\n")
	put(s.p(layout.SecretFile("sb", "db")), other)
	outside := filepath.Join(t.TempDir(), "outside")
	put(outside, linked)
	if err := os.Symlink(outside, s.p(layout.SecretFile("sa", "link"))); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(s.p(layout.SecretFile("sa", "fifo")), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, _ := controlStream(t, c)
	for _, tc := range []struct {
		kind     flowdproto.ControlKind
		in, want string
	}{
		{flowdproto.ControlChildCreate,
			`{"title":"use ` + own + `","prompt":"a ` + own + ` b ` + token + `","repos":["trick77/toolkit"],"mode":"plan"}`,
			`{"title":"use [redacted]","prompt":"a [redacted] b [redacted]","repos":["trick77/toolkit"],"mode":"plan"}`},
		{flowdproto.ControlChildSend,
			`{"session":"` + own + `","text":"` + own + ` ` + other + ` ` + linked + `"}`,
			`{"session":"` + own + `","text":"[redacted] ` + other + ` ` + linked + `"}`},
		{flowdproto.ControlChatTool,
			`{"tool":"propose_action","args":{"ids":["` + own + `"],"texts":["` + own + `"]}}`,
			`{"tool":"propose_action","args":{"ids":["` + own + `"],"texts":["[redacted]"]}}`},
	} {
		askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: tc.kind,
			Data: json.RawMessage(tc.in)})
		if r := nextControl(t, stream); r.Session != "sa" || r.Kind != tc.kind || string(r.Data) != tc.want {
			t.Errorf("%s: session %s, data\n got %s\nwant %s", r.Kind, r.Session, r.Data, tc.want)
		}
	}
}

func TestControlResentToNewStream(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	first, stop := controlStream(t, c)
	conn1 := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildList})
	r1 := nextControl(t, first)
	askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildStatus})
	r2 := nextControl(t, first)
	idRE := regexp.MustCompile(`^c[0-9a-f]{32}$`)
	if r1.ID == r2.ID || !idRE.MatchString(r1.ID) || !idRE.MatchString(r2.ID) {
		t.Fatalf("ids %q %q", r1.ID, r2.ID)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r1.ID}); err != nil {
		t.Fatal(err)
	}
	controlAnswer(t, conn1)
	stop()
	second, _ := controlStream(t, c)
	if r := nextControl(t, second); r.ID != r2.ID {
		t.Errorf("second stream got %s, want the unanswered %s", r.ID, r2.ID)
	}
}

func TestControlRefused(t *testing.T) {
	s, sock, c := controlSetup(t)
	tokA := sessionToken(t, s, "sa")
	sessionToken(t, s, "sb")
	stream, _ := controlStream(t, c)
	for name, tc := range map[string]struct {
		req  flowdproto.SocketControl
		code string
	}{
		"wrong token":   {flowdproto.SocketControl{Token: strings.Repeat("0", 64), Session: "sa", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"empty token":   {flowdproto.SocketControl{Session: "sa", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"other session": {flowdproto.SocketControl{Token: tokA, Session: "sb", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
	} {
		if a := controlAnswer(t, askControl(t, sock, tc.req)); a.Error != tc.code || a.ID != "" {
			t.Errorf("%s: %+v, want %s", name, a, tc.code)
		}
	}
	if n := pendingControls(s); n != 0 {
		t.Errorf("%d refused requests pending", n)
	}
	// The first request on the stream is the one after the refusals.
	askControl(t, sock, flowdproto.SocketControl{Token: tokA, Session: "sa", Kind: flowdproto.ControlChildSend})
	if r := nextControl(t, stream); r.Kind != flowdproto.ControlChildSend {
		t.Errorf("stream got %+v", r)
	}
}

// A chat's env file holds a token controlTokenOK finds like any session's.
func TestControlTokenOK_chat(t *testing.T) {
	s, _, _ := controlSetup(t)
	tok := specToken(t, s, chatSpec("sc"))
	if !s.controlTokenOK("sc", tok) {
		t.Error("the chat's own token refused")
	}
	if s.controlTokenOK("sc", strings.Repeat("0", 64)) {
		t.Error("a wrong token accepted")
	}
}

// A caller that leaves drops its request: every open stream is told, and a stream opened later too; a late reply is
// refused.
func TestControlDroppedCallerGone(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	first, firstDrops, _ := controlStreams(t, c)
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildWait})
	r := nextControl(t, first)
	_ = conn.Close()
	if id := nextDrop(t, firstDrops); id != r.ID {
		t.Errorf("first stream: dropped %s, want %s", id, r.ID)
	}
	_, lateDrops, _ := controlStreams(t, c)
	if id := nextDrop(t, lateDrops); id != r.ID {
		t.Errorf("later stream: dropped %s, want %s", id, r.ID)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r.ID}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("late reply: %v", err)
	}
}

func TestControlLineSize(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	stream, _ := controlStream(t, c)
	data, _ := json.Marshal(map[string]string{"x": strings.Repeat("a", 100<<10)})
	askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildCreate,
		Data: data})
	if r := nextControl(t, stream); len(r.Data) != len(data) {
		t.Errorf("data of %d bytes, want %d", len(r.Data), len(data))
	}
	big, _ := json.Marshal(flowdproto.SocketControl{Op: flowdproto.SocketOpControl, Token: tok, Session: "sa",
		Kind: flowdproto.ControlChildCreate, Data: json.RawMessage(`"` + strings.Repeat("a", socketMaxLine) + `"`)})
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// flowd stops reading at the cap, so the rest of the write may fail.
	go func() { _, _ = conn.Write(append(big, '\n')) }()
	if line := answerLine(t, conn); !strings.Contains(line, `"invalid"`) {
		t.Errorf("over the cap: %q", line)
	}
	if n := pendingControls(s); n != 1 {
		t.Errorf("%d requests pending, want only the first", n)
	}
}

func TestControlSlotsSpareCredentials(t *testing.T) {
	s, sock, _ := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	// One at a time: the accept loop drops a connection that finds every socket slot still reading its line.
	for i := range controlSlots {
		askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildWait})
		waitPending(t, s, i+1)
	}
	extra := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildWait})
	if a := controlAnswer(t, extra); a.Error != flowdproto.CodeBusy {
		t.Errorf("beyond the slots: %+v", a)
	}
	// The credential helper is still answered (before the first push: why there is no token).
	if _, errw := helper(t, sock, []string{"get"}, githubGet); !strings.Contains(errw, credentialsPending) {
		t.Errorf("credential request with the control slots full: %q", errw)
	}
}

// A deploy waits for the deploy agent's run as long as a create waits for its session; a wait is its own hold and a
// chat tool its own (Flow answers it within 15 s), the rest the short hold.
func TestControlHoldFor(t *testing.T) {
	q := newControlQueue()
	for kind, want := range map[flowdproto.ControlKind]time.Duration{
		flowdproto.ControlDeploy:      controlCreateHold,
		flowdproto.ControlChildCreate: controlCreateHold,
		flowdproto.ControlChildEnd:    controlCreateHold,
		flowdproto.ControlChildWait:   controlWaitHold,
		flowdproto.ControlChatTool:    controlChatHold,
		flowdproto.ControlChildList:   controlHold,
		flowdproto.ControlRunReport:   controlHold,
	} {
		if got := q.holdFor(kind); got != want {
			t.Errorf("%s: hold %v, want %v", kind, got, want)
		}
	}
}

// A quiet stream to Flow carries one keepalive per Heartbeat: without them Flow counts it as broken and redials.
func TestStreamKeepalive(t *testing.T) {
	t.Parallel()
	for name, route := range map[string]func(*Supervisor) http.HandlerFunc{
		"events":  func(s *Supervisor) http.HandlerFunc { return s.events },
		"control": func(s *Supervisor) http.HandlerFunc { return s.controlRoute },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeSpecFile(t, root, "s1")
			synctest.Test(t, func(t *testing.T) {
				s := New(Options{Root: root, Units: newUnits()})
				ctx, cancel := context.WithCancel(t.Context())
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
				req.SetPathValue("id", "s1")
				w := httptest.NewRecorder()
				done := make(chan struct{})
				go func() { defer close(done); route(s)(w, req) }()
				time.Sleep(Heartbeat + time.Millisecond)
				synctest.Wait()
				cancel()
				<-done
				if n := strings.Count(w.Body.String(), ": keepalive\n"); n != 1 {
					t.Errorf("%d keepalives after one Heartbeat, want 1:\n%s", n, w.Body)
				}
			})
		})
	}
}

// Only a session's own env file carries an MCP token: a terminal's (its id a valid session name too) or a job's never
// does, so neither passes controlTokenOK as a session.
func TestWriteSessionEnv_mcpTokenOnlyForSessions(t *testing.T) {
	t.Parallel()
	s, _, _ := controlSetup(t)
	sp := flowdproto.SessionSpec{Provider: event.ProviderClaude, ClaudeAuth: event.ClaudeAuthSubscriptionLogin}
	for rel, session := range map[string]string{layout.SessionEnvFile("s-s1-1"): "s1", layout.JobEnvFile("j1"): ""} {
		path, err := s.writeSessionEnv(rel, sp, session)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), claude.MCPTokenVar+"=") {
			t.Errorf("%s carries an MCP token", rel)
		}
	}
}
