package supervisor

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/secret"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/ssewire"
)

// The control stream: the flow tool server of a session asks on flowd.sock (flowdproto.SocketControl), flowd queues
// the request, sends it to every control stream Flow holds open and hands Flow's reply back on the caller's
// connection. In memory only: a flowd restart drops the open requests together with their callers' connections.

// controlHold bounds how long a caller waits for Flow's reply; controlWaitHold is child.wait's, which waits for a
// child session by design. Variables so tests can shorten them; New takes them over (controlQueue).
var (
	controlHold     = 120 * time.Second
	controlWaitHold = 630 * time.Second
)

// controlSlots bounds the control requests waiting on flowd.sock at once, apart from the accept loop's slots, so
// waiting requests never use up the credential helper's.
const controlSlots = 64

// controlWriteTimeout bounds writing the answer line to the caller.
const controlWriteTimeout = 5 * time.Second

type controlQueue struct {
	mu      sync.Mutex
	pending map[string]*pendingControl // by request id
	order   []string                   // ids, oldest first
	wake    chan struct{}              // closed and replaced on every enqueue
	// hold and waitHold are controlHold and controlWaitHold as they were at New.
	hold, waitHold time.Duration
}

type pendingControl struct {
	req  flowdproto.ControlRequest
	done chan flowdproto.ControlReply // buffered 1
}

func newControlQueue() *controlQueue {
	return &controlQueue{pending: map[string]*pendingControl{}, wake: make(chan struct{}), hold: controlHold,
		waitHold: controlWaitHold}
}

// add queues req and wakes every stream.
func (q *controlQueue) add(req flowdproto.ControlRequest) *pendingControl {
	p := &pendingControl{req: req, done: make(chan flowdproto.ControlReply, 1)}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending[req.ID] = p
	q.order = append(q.order, req.ID)
	close(q.wake)
	q.wake = make(chan struct{})
	return p
}

// remove takes id out of the queue (q.mu held); false when it was not pending.
func (q *controlQueue) remove(id string) (*pendingControl, bool) {
	p, ok := q.pending[id]
	if !ok {
		return nil, false
	}
	delete(q.pending, id)
	if i := slices.Index(q.order, id); i >= 0 {
		q.order = slices.Delete(q.order, i, i+1)
	}
	return p, true
}

// drop forgets an unanswered request, so no stream sends it again; false when it was not pending (answered already).
func (q *controlQueue) drop(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.remove(id)
	return ok
}

// reply hands r to the waiting caller; false when its id is not pending. The first reply wins.
func (q *controlQueue) reply(r flowdproto.ControlReply) bool {
	q.mu.Lock()
	p, ok := q.remove(r.ID)
	q.mu.Unlock()
	if ok {
		p.done <- r
	}
	return ok
}

// open is every pending request not in sent, oldest first, and the channel the next enqueue closes. Ids in sent that
// are no longer pending are forgotten, so a long stream's set does not grow without bound.
func (q *controlQueue) open(sent map[string]bool) ([]flowdproto.ControlRequest, <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id := range sent {
		if _, ok := q.pending[id]; !ok {
			delete(sent, id)
		}
	}
	var reqs []flowdproto.ControlRequest
	for _, id := range q.order {
		if !sent[id] {
			reqs = append(reqs, q.pending[id].req)
		}
	}
	return reqs, q.wake
}

// controlID is a request id: random, so it stays unique across flowd restarts (Flow keys on it).
func controlID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return "c" + hex.EncodeToString(b)
}

// controlRoute serves flowdproto.RouteControl: every unanswered request, then new ones as they come. A new stream
// gets every unanswered request again, whatever an earlier stream was sent.
func (s *Supervisor) controlRoute(w http.ResponseWriter, r *http.Request) {
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	t := time.NewTicker(Heartbeat)
	defer t.Stop()
	sent := map[string]bool{}
	for {
		reqs, wake := s.ctl.open(sent)
		for _, req := range reqs {
			b, err := json.Marshal(req)
			if err != nil {
				return
			}
			if sw.Send(ssewire.Frame{ID: req.ID, Event: "control", Data: string(b)}) != nil {
				return
			}
			sent[req.ID] = true
		}
		select {
		case <-wake:
		case <-t.C:
			if sw.Comment() != nil {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

// controlReplyRoute serves flowdproto.RouteControlReply: Flow's answer, passed to the caller untouched apart from
// the id, which the path names.
func (s *Supervisor) controlReplyRoute(w http.ResponseWriter, r *http.Request) {
	var cr flowdproto.ControlReply
	if !decode(w, r, &cr) {
		return
	}
	id := r.PathValue("id")
	if cr.ID != "" && cr.ID != id {
		reply(w, nil, invalid("request id in path and body differ"))
		return
	}
	cr.ID = id
	if !s.ctl.reply(cr) {
		reply(w, nil, fmt.Errorf("%w: control request %s", flowdproto.ErrNotPending, id))
		return
	}
	reply(w, struct{}{}, nil)
}

// serveControl answers a control request on flowd.sock: the caller proves its session with the session's MCP token
// (the env file is the record: it survives a flowd restart and goes with the session's host), the request waits for
// Flow's reply, and the reply is the answer line. A caller that leaves, a hold that runs out or flowd stopping drops
// the request, so no stream sends it again.
func (s *Supervisor) serveControl(ctx context.Context, conn net.Conn, req flowdproto.SocketControl) {
	if !layout.ValidName(req.Session) || req.Kind == "" {
		writeControlAnswer(conn, flowdproto.ControlReply{Error: flowdproto.CodeInvalid})
		return
	}
	if !s.controlTokenOK(req.Session, req.Token) {
		writeControlAnswer(conn, flowdproto.ControlReply{Error: flowdproto.CodeUnauthorized})
		return
	}
	_ = conn.SetDeadline(time.Time{})
	id := controlID()
	p := s.ctl.add(flowdproto.ControlRequest{ID: id, Session: req.Session, Kind: req.Kind, Data: req.Data,
		Created: time.Now().UTC()})
	gone := make(chan struct{})
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:]) // any return: the caller closed, failed or broke the protocol
		close(gone)
	}()
	hold := s.ctl.hold
	if req.Kind == flowdproto.ControlChildWait {
		hold = s.ctl.waitHold
	}
	t := time.NewTimer(hold)
	defer t.Stop()
	select {
	case a := <-p.done:
		writeControlAnswer(conn, a)
	case <-gone:
		s.ctl.drop(id)
	case <-ctx.Done():
		s.ctl.drop(id)
	case <-t.C:
		if s.ctl.drop(id) {
			writeControlAnswer(conn, flowdproto.ControlReply{ID: id, Error: flowdproto.CodeBusy})
			return
		}
		writeControlAnswer(conn, <-p.done) // the reply came in with the hold's end
	}
}

func writeControlAnswer(conn net.Conn, a flowdproto.ControlReply) {
	_ = conn.SetWriteDeadline(time.Now().Add(controlWriteTimeout))
	_ = json.NewEncoder(conn).Encode(a)
}

// controlTokenOK reports whether token is the MCP token in the session's env file (written by writeSessionEnv).
func (s *Supervisor) controlTokenOK(session, token string) bool {
	if token == "" {
		return false
	}
	f, err := os.Open(s.p(layout.SessionEnvFile(session))) //nolint:gosec // session passed layout.ValidName
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		v, ok := strings.CutPrefix(sc.Text(), claude.MCPTokenVar+"=")
		if !ok {
			continue
		}
		want := envUnquote(v)
		return want != "" && secret.Match(token, want)
	}
	return false
}

// envUnquote is the inverse of envQuote.
func envUnquote(v string) string {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return ""
	}
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`, "\\`", "`", `\$`, `$`).Replace(v[1 : len(v)-1])
}
