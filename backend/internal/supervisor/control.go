package supervisor

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/secret"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/ssewire"
)

// The control stream: the flow tool server of a session asks on flowd.sock (flowdproto.SocketControl), flowd queues
// the request, sends it to every control stream Flow holds open and hands Flow's reply back on the caller's
// connection; a request dropped unanswered is announced on the streams, so Flow stops deciding it. In memory only: a
// flowd restart drops the open requests together with their callers' connections.

// controlHold bounds how long a caller waits for Flow's reply; controlWaitHold is child.wait's, which waits for a
// child session by design; controlCreateHold is child.create's, which makes a session and its host before it answers,
// child.end's, which waits for a create under way, and deploy's, which waits for the deploy agent's run;
// controlChatHold is a chat tool's: Flow gives each chat tool 15 s, so its answer comes before this hold.
// Variables so tests can shorten them; New takes them over (controlQueue).
var (
	controlHold       = 120 * time.Second
	controlWaitHold   = 630 * time.Second
	controlCreateHold = 300 * time.Second
	controlChatHold   = 30 * time.Second
)

// controlSlots bounds the control requests waiting on flowd.sock at once, apart from the accept loop's slots, so
// waiting requests never use up the credential helper's.
const controlSlots = 64

// controlWriteTimeout bounds writing the answer line to the caller.
const controlWriteTimeout = 5 * time.Second

// controlDropsKept bounds the dropped request ids kept for the streams: a new stream gets them all again.
const controlDropsKept = 256

type controlQueue struct {
	mu      sync.Mutex
	pending map[string]*pendingControl // by request id
	order   []string                   // ids, oldest first
	wake    chan struct{}              // closed and replaced on every enqueue and drop
	// drops are the last controlDropsKept requests dropped unanswered, oldest first; dropSeq numbers them.
	drops   []droppedControl
	dropSeq uint64
	// hold, waitHold, createHold and chatHold are controlHold, controlWaitHold, controlCreateHold and
	// controlChatHold as they were at New.
	hold, waitHold, createHold, chatHold time.Duration
}

// droppedControl is a request dropped unanswered; seq counts from 1.
type droppedControl struct {
	seq uint64
	id  string
}

type pendingControl struct {
	req  flowdproto.ControlRequest
	done chan flowdproto.ControlReply // buffered 1
}

func newControlQueue() *controlQueue {
	return &controlQueue{pending: map[string]*pendingControl{}, wake: make(chan struct{}), hold: controlHold,
		waitHold: controlWaitHold, createHold: controlCreateHold, chatHold: controlChatHold}
}

// holdFor is how long a caller of kind waits for Flow's reply.
func (q *controlQueue) holdFor(kind flowdproto.ControlKind) time.Duration {
	switch kind {
	case flowdproto.ControlChildWait:
		return q.waitHold
	case flowdproto.ControlChildCreate, flowdproto.ControlChildEnd, flowdproto.ControlDeploy:
		return q.createHold
	case flowdproto.ControlChatTool:
		return q.chatHold
	}
	return q.hold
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

// drop forgets an unanswered request, so no stream sends it again, and tells every stream it was dropped; false when
// it was not pending (answered already).
func (q *controlQueue) drop(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.remove(id); !ok {
		return false
	}
	q.dropSeq++
	q.drops = append(q.drops, droppedControl{seq: q.dropSeq, id: id})
	if len(q.drops) > controlDropsKept {
		q.drops = slices.Delete(q.drops, 0, len(q.drops)-controlDropsKept)
	}
	close(q.wake)
	q.wake = make(chan struct{})
	return true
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

// open is every pending request not in sent, oldest first, the ids dropped after drop number after (oldest first),
// the number of the last drop kept, and the channel the next enqueue or drop closes. Ids in sent that are no longer
// pending are forgotten, so a long stream's set does not grow without bound.
func (q *controlQueue) open(sent map[string]bool, after uint64) ([]flowdproto.ControlRequest, []string, uint64,
	<-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var dropped []string
	for _, d := range q.drops {
		if d.seq > after {
			dropped = append(dropped, d.id)
		}
	}
	last := after
	if n := len(q.drops); n > 0 {
		last = max(last, q.drops[n-1].seq)
	}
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
	return reqs, dropped, last, q.wake
}

// controlID is a request id: random, so it stays unique across flowd restarts (Flow keys on it).
func controlID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return "c" + hex.EncodeToString(b)
}

// controlRoute serves flowdproto.RouteControl: every unanswered request, then new ones as they come, and a
// flowdproto.ControlEventDropped for every request dropped unanswered. A new stream gets every unanswered request
// again, whatever an earlier stream was sent, and the last controlDropsKept drops: one while no stream was open
// reaches Flow that way.
func (s *Supervisor) controlRoute(w http.ResponseWriter, r *http.Request) {
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	t := time.NewTicker(Heartbeat)
	defer t.Stop()
	sent := map[string]bool{}
	var dropsSent uint64
	for {
		reqs, dropped, last, wake := s.ctl.open(sent, dropsSent)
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
		for _, id := range dropped {
			b, err := json.Marshal(flowdproto.ControlDropped{ID: id})
			if err != nil {
				return
			}
			if sw.Send(ssewire.Frame{Event: flowdproto.ControlEventDropped, Data: string(b)}) != nil {
				return
			}
		}
		dropsSent = last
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
// (the env file is the record: it survives a flowd restart and goes with the session's host), the request, the
// session's secrets masked in it, waits for Flow's reply, and the reply is the answer line. A caller that leaves, a
// hold that runs out (holdFor) or flowd stopping drops the request, so no stream sends it again, and the streams tell
// Flow so (ControlEventDropped).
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
	data := s.sessionSecrets(req.Session).MaskFields(req.Data, controlRef)
	p := s.ctl.add(flowdproto.ControlRequest{ID: id, Session: req.Session, Kind: req.Kind, Data: data,
		Created: time.Now().UTC()})
	gone := make(chan struct{})
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:]) // any return: the caller closed, failed or broke the protocol
		close(gone)
	}()
	t := time.NewTimer(s.ctl.holdFor(req.Kind))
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

// controlRef reports whether a key of a control request's data holds a reference or a fixed word Flow looks up as
// it is; masking leaves its value alone. Everything else is text that ends up in Flow's database or another session.
func controlRef(key string) bool {
	switch key {
	case "id", "ids", "session", "sessions", "wait", "project", "repos", "server", "service", "tool", "kind", "mode",
		"role":
		return true
	}
	return false
}

// sessionSecrets is the set of the session's secrets (layout.SecretFile) as they are now, staged ones left out; the
// session's own host, which masks its events, cannot mask what goes to Flow past it. Read per request, so flowd keeps
// no secret in memory. What cannot be read is logged and the request goes on: masking guards against a mistake of the
// agent's. The directory is the agent's, its parent root's: every open goes through an os.Root on it, follows no link
// and does not block on a FIFO, and only a regular file is read.
func (s *Supervisor) sessionSecrets(session string) *redact.Values {
	v := &redact.Values{}
	warn := func(err error) {
		if !errors.Is(err, os.ErrNotExist) {
			s.o.Log.Warn("session secret not read for masking", "session", session, logging.Err(err))
		}
	}
	root, err := os.OpenRoot(s.p(path.Dir(layout.SecretFile(session, "x"))))
	if err != nil {
		warn(err)
		return v
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		warn(err)
	}
	for _, de := range entries {
		if !de.Type().IsRegular() {
			continue
		}
		b, err := readSecret(root, de.Name())
		if err != nil {
			warn(err)
			continue
		}
		v.Add(b)
	}
	return v
}

// readSecret reads the regular file name in root, at most flowdproto.MaxSecret of it.
func readSecret(root *os.Root, name string) ([]byte, error) {
	f, err := openLeafNoFollow(root, name, os.O_RDONLY|syscall.O_NONBLOCK)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, flowdproto.MaxSecret))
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
