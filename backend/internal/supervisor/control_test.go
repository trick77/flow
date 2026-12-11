package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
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
	path, err := s.writeSessionEnv(layout.SessionEnvFile(id), flowdproto.SessionSpec{ID: id,
		Provider: event.ProviderClaude}, id)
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
	select {
	case r := <-second:
		t.Errorf("answered request sent again: %+v", r)
	case <-time.After(100 * time.Millisecond):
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
		"wrong token":     {flowdproto.SocketControl{Token: strings.Repeat("0", 64), Session: "sa", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"empty token":     {flowdproto.SocketControl{Session: "sa", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"no env file":     {flowdproto.SocketControl{Token: tokA, Session: "sc", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"other session":   {flowdproto.SocketControl{Token: tokA, Session: "sb", Kind: flowdproto.ControlChildList}, flowdproto.CodeUnauthorized},
		"invalid session": {flowdproto.SocketControl{Token: tokA, Session: "../sa", Kind: flowdproto.ControlChildList}, flowdproto.CodeInvalid},
		"no kind":         {flowdproto.SocketControl{Token: tokA, Session: "sa"}, flowdproto.CodeInvalid},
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

func TestControlCallerGone(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	first, stop := controlStream(t, c)
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildList})
	r := nextControl(t, first)
	stop()
	_ = conn.Close()
	waitPending(t, s, 0)
	second, _ := controlStream(t, c)
	askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildSend})
	if got := nextControl(t, second); got.ID == r.ID || got.Kind != flowdproto.ControlChildSend {
		t.Errorf("new stream got %+v", got)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r.ID}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("late reply: %v", err)
	}
}

func TestControlHoldExpires(t *testing.T) {
	old := controlHold
	controlHold = 200 * time.Millisecond
	t.Cleanup(func() { controlHold = old })
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	stream, _ := controlStream(t, c)
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildList})
	r := nextControl(t, stream)
	if a := controlAnswer(t, conn); a.Error != flowdproto.CodeBusy || a.ID != r.ID {
		t.Errorf("answer %+v", a)
	}
	if n := pendingControls(s); n != 0 {
		t.Errorf("%d requests pending after the hold", n)
	}
	if err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: r.ID}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("reply after the hold: %v", err)
	}
}

// A caller that leaves drops its request: every open stream is told, and a stream opened later too.
func TestControlDroppedCallerGone(t *testing.T) {
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	first, firstDrops, _ := controlStreams(t, c)
	_, secondDrops, _ := controlStreams(t, c)
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildWait})
	r := nextControl(t, first)
	_ = conn.Close()
	if id := nextDrop(t, firstDrops); id != r.ID {
		t.Errorf("first stream: dropped %s, want %s", id, r.ID)
	}
	if id := nextDrop(t, secondDrops); id != r.ID {
		t.Errorf("second stream: dropped %s, want %s", id, r.ID)
	}
	_, lateDrops, _ := controlStreams(t, c)
	if id := nextDrop(t, lateDrops); id != r.ID {
		t.Errorf("later stream: dropped %s, want %s", id, r.ID)
	}
}

// A request dropped at the hold's end while no stream is open reaches the next stream; the drops kept are bounded.
func TestControlDroppedHoldOver(t *testing.T) {
	old := controlHold
	controlHold = 100 * time.Millisecond
	t.Cleanup(func() { controlHold = old })
	s, sock, c := controlSetup(t)
	tok := sessionToken(t, s, "sa")
	conn := askControl(t, sock, flowdproto.SocketControl{Token: tok, Session: "sa", Kind: flowdproto.ControlChildList})
	if a := controlAnswer(t, conn); a.Error != flowdproto.CodeBusy || a.ID == "" {
		t.Fatalf("answer %+v", a)
	}
	s.ctl.mu.Lock()
	id := s.ctl.drops[0].id
	s.ctl.mu.Unlock()
	reqs, drops, _ := controlStreams(t, c)
	if got := nextDrop(t, drops); got != id {
		t.Errorf("dropped %s, want %s", got, id)
	}
	select {
	case r := <-reqs:
		t.Errorf("dropped request sent: %+v", r)
	default:
	}
	q := newControlQueue()
	for range controlDropsKept + 10 {
		q.drop(q.add(flowdproto.ControlRequest{ID: controlID()}).req.ID)
	}
	if _, dropped, last, _ := q.open(map[string]bool{}, 0); len(dropped) != controlDropsKept ||
		last != controlDropsKept+10 {
		t.Errorf("%d drops kept, last %d", len(dropped), last)
	}
}

// child.create and child.end wait 300 s for Flow, child.wait 630 s, the rest 120 s.
func TestControlHolds(t *testing.T) {
	q := newControlQueue()
	for kind, want := range map[flowdproto.ControlKind]time.Duration{
		flowdproto.ControlChildCreate: 300 * time.Second, flowdproto.ControlChildWait: 630 * time.Second,
		flowdproto.ControlChildEnd:  300 * time.Second,
		flowdproto.ControlChildList: 120 * time.Second, flowdproto.ControlChildSend: 120 * time.Second,
	} {
		if got := q.holdFor(kind); got != want {
			t.Errorf("%s: hold %s, want %s", kind, got, want)
		}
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

func TestControlID(t *testing.T) {
	re := regexp.MustCompile(`^c[0-9a-f]{32}$`)
	a, b := controlID(), controlID()
	if a == b || !re.MatchString(a) || !re.MatchString(b) {
		t.Errorf("ids %q %q", a, b)
	}
}
