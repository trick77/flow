package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/gate"
	"github.com/trick77/flow/internal/layout"
)

// admitSlots bounds the admits held on flowd.sock at once, apart from the accept loop's and the control requests'
// slots. Parallel Bash calls of every session wait at once; a full pool admits the newcomer at once.
const admitSlots = 128

// admitCaller is the session and unit an admit counts for. A process in a session host's unit is that session
// (Claude: the sidecar's hook), whatever it claims; one in the shared opencode serve unit names its session in the
// request (OpenCode's id, ses_<flow id>), since every OpenCode session runs there. Anyone else (a terminal, a job, a
// process gone) gets "": it is admitted at once.
func admitCaller(cgroup, asked string) (session, unit string) {
	if id := sessionFromCgroup(cgroup); id != "" {
		return id, layout.HostUnit(id)
	}
	for line := range strings.Lines(cgroup) {
		if cgroupOpenCodeRE.MatchString(strings.TrimSpace(line)) {
			if id := strings.TrimPrefix(asked, "ses_"); layout.ValidName(id) {
				return id, layout.OpenCodeUnit
			}
			return "", ""
		}
	}
	return "", ""
}

// admitOrigin is the gate.Request Origin of an admit: the OpenCode session that made the call when the request names
// one (a subagent's own, ses_ trimmed as admit.cancel's session is); "" (the session itself) otherwise and for any
// caller outside the OpenCode unit.
func admitOrigin(unit, asked string) string {
	if unit != layout.OpenCodeUnit {
		return ""
	}
	return strings.TrimPrefix(asked, "ses_")
}

// peerCgroupOf is the /proc/<pid>/cgroup of the process at the other end of conn ("" off Linux or when it is gone).
func peerCgroupOf(conn net.Conn) string {
	pid := peerPID(conn)
	if pid <= 0 {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return string(b)
}

func writeAdmitAnswer(conn net.Conn, a any) {
	_ = conn.SetWriteDeadline(time.Now().Add(controlWriteTimeout))
	_ = json.NewEncoder(conn).Encode(a)
}

// serveAdmitOp takes an admit off the accept loop (release) into one of admitSlots; a full pool admits at once.
func (s *Supervisor) serveAdmitOp(ctx context.Context, conn net.Conn, line []byte, release func(),
	slots chan struct{}) {
	var req flowdproto.AdmitRequest
	if json.Unmarshal(line, &req) != nil {
		writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Admitted: true, Error: flowdproto.CodeInvalid})
		return
	}
	release()
	select {
	case slots <- struct{}{}:
	default:
		writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Admitted: true})
		return
	}
	defer func() { <-slots }()
	s.serveAdmit(ctx, conn, req)
}

// serveAdmit holds the caller until gate admits its command, answers, then holds the ticket until the caller closes
// the connection (its command ended). A caller that leaves while waiting is dropped without an answer; flowd stopping
// admits and closes, so no caller ever hangs on a gone flowd.
func (s *Supervisor) serveAdmit(ctx context.Context, conn net.Conn, req flowdproto.AdmitRequest) {
	_ = conn.SetDeadline(time.Time{})
	session, unit := admitCaller(s.peerCgroup(conn), req.Session)
	if session == "" {
		writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Admitted: true})
		return
	}
	gone := make(chan struct{})
	var finished bool // read only after gone: the caller said its command finished
	go func() {
		// Any return: the caller closed, failed or broke the protocol. Only a done line after the answer learns.
		line, err := bufio.NewReaderSize(conn, 64).ReadSlice('\n')
		var d flowdproto.AdmitDone
		finished = err == nil && json.Unmarshal(line, &d) == nil && d.Done
		close(gone)
	}()
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-gone:
			cancel()
		case <-wctx.Done():
		}
	}()
	notes := s.newGateNotes(ctx, session, req.ToolID)
	defer notes.close()
	t, err := s.gate.Admit(wctx, gate.Request{Session: session, ToolID: req.ToolID, Command: req.Command,
		Repo: req.Repo, Unit: unit, Usage: s.unitUsage(unit), Waiting: notes.queued,
		Origin: admitOrigin(unit, req.Origin)})
	if err != nil {
		switch {
		case errors.Is(err, gate.ErrCanceled):
			writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Error: flowdproto.CodeCanceled})
		case ctx.Err() != nil:
			writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Admitted: true})
		}
		// A caller that left while held (an interrupt, its abort) did not start: the host drops the call from its
		// held ones on its tool.finished or the turn's end.
		return
	}
	select {
	case <-gone: // left at the moment it was admitted: its command never ran
		t.Drop()
		return
	default:
	}
	// Before the answer: the command asks for its call as it starts, and its notes must not overtake this one.
	defer s.landings.add(session, unit, req, t.Drop)()
	tells := req.ToolID != "" && confirms(req.Command)
	if tells && notes.since.IsZero() {
		s.landUpdate(ctx, session, event.GateUpdate{State: event.GateStateStarted, ToolID: req.ToolID, Landing: true,
			Confirms: true})
	}
	writeAdmitAnswer(conn, flowdproto.AdmitAnswer{Admitted: true, WaitedMs: t.Waited.Milliseconds(),
		Heavy: t.Heavy()})
	notes.started(t.Waited, tells)
	select {
	case <-gone:
		if finished {
			t.Release()
		} else {
			t.Drop() // refused, swept or crashed: what ran says nothing of the command's weight
		}
	case <-ctx.Done():
		t.Drop()
	}
}

// gateNoteTimeout bounds one gate.update to a host: one that does not answer must not hold a call's later notes.
const gateNoteTimeout = 5 * time.Second

// gateNoteSeq makes the notes' command ids unique: the host takes a command id once.
var gateNoteSeq atomic.Uint64

// gateNotes tells a held call's session host where the call stands (gate.update, docs/events.md): its place in the
// queue while held, started once it leaves the queue to run. A goroutine of its own relays them in order, so the
// gate's loop never waits on a host; a place not sent yet is replaced by a newer one. Used from serveAdmit's goroutine
// only (Admit calls Waiting there). A call admitted without being held tells nothing here.
type gateNotes struct {
	c      chan event.GateUpdate
	toolID string
	since  time.Time // the first place told; zero: never held
	closed bool
}

func (s *Supervisor) newGateNotes(ctx context.Context, session, toolID string) *gateNotes {
	n := &gateNotes{c: make(chan event.GateUpdate, 1), toolID: toolID}
	go func() {
		for u := range n.c {
			id := "gate-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" +
				strconv.FormatUint(gateNoteSeq.Add(1), 36)
			if c, err := event.NewCommand(id, session, event.CmdGateUpdate, u); err == nil {
				s.gateNote(ctx, c)
			}
		}
	}()
	return n
}

// put hands u to the relay, replacing one it has not taken yet; one producer, so it never blocks.
func (n *gateNotes) put(u event.GateUpdate) {
	select {
	case <-n.c:
	default:
	}
	n.c <- u
}

// queued is gate.Request.Waiting.
func (n *gateNotes) queued(position int) {
	if n.closed {
		return
	}
	if n.since.IsZero() {
		n.since = time.Now()
	}
	n.put(event.GateUpdate{State: event.GateStateQueued, Position: position, ToolID: n.toolID})
}

// started tells the end of a wait (waited, else the time since the call was first held) and ends the notes. confirms:
// the call lands a pull request and will tell its merge.
func (n *gateNotes) started(waited time.Duration, confirms bool) {
	if !n.closed && !n.since.IsZero() {
		if waited <= 0 {
			waited = time.Since(n.since)
		}
		n.put(event.GateUpdate{State: event.GateStateStarted, ToolID: n.toolID, WaitedMs: waited.Milliseconds(),
			Confirms: confirms})
	}
	n.end()
}

// close ends the notes of a call that did not start (it left, was canceled, flowd stops): a place the relay has not
// taken yet is dropped, so no queued note reaches the host after the call ended. One the relay already took may
// still arrive; the host drops a queued note for a call it saw end.
func (n *gateNotes) close() {
	if n.closed {
		return
	}
	select {
	case <-n.c:
	default:
	}
	n.end()
}

func (n *gateNotes) end() {
	if !n.closed {
		n.closed = true
		close(n.c)
	}
}

// relayGateNote is gateNote: the command to the session's host, best effort (a host not running misses the note).
func (s *Supervisor) relayGateNote(ctx context.Context, c event.Command) {
	ctx, cancel := context.WithTimeout(ctx, gateNoteTimeout)
	defer cancel()
	if _, err := s.Command(ctx, c); err != nil {
		s.o.Log.Debug("gate.update not delivered", "session", c.Session, logging.Err(err))
	}
}

// serveAdmitCancel ends a session's waiting admits; only a process of that session's own host unit may (the host
// asks on an OpenCode interrupt).
func (s *Supervisor) serveAdmitCancel(conn net.Conn, line []byte) {
	var req flowdproto.AdmitCancel
	id := ""
	if json.Unmarshal(line, &req) == nil {
		id = strings.TrimPrefix(req.Session, "ses_")
	}
	if !layout.ValidName(id) {
		writeAdmitAnswer(conn, flowdproto.AdmitCanceled{Error: flowdproto.CodeInvalid})
		return
	}
	if sessionFromCgroup(s.peerCgroup(conn)) != id {
		writeAdmitAnswer(conn, flowdproto.AdmitCanceled{Error: flowdproto.CodeUnauthorized})
		return
	}
	writeAdmitAnswer(conn, flowdproto.AdmitCanceled{Canceled: s.gate.Cancel(id)})
}

// unitUsage reads the CPU time a system unit's cgroup has used (cpu.stat usage_usec, its children included). nil for
// the shared OpenCode unit: its CPU time is every OpenCode session's and opencode serve's own, not one command's, so
// its runs are not measured and teach the table (keyed by repo and command, Claude's runs too) nothing.
func (s *Supervisor) unitUsage(unit string) func() (time.Duration, error) {
	if unit == layout.OpenCodeUnit {
		return nil
	}
	p := s.p(path.Join(layout.CgroupRoot, "system.slice", unit, "cpu.stat"))
	return func() (time.Duration, error) {
		b, err := os.ReadFile(p) //nolint:gosec // a unit name flowd built from a checked id
		if err != nil {
			return 0, err
		}
		for line := range strings.Lines(string(b)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "usage_usec "); ok {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return 0, err
				}
				return time.Duration(n) * time.Microsecond, nil
			}
		}
		return 0, errors.New("cpu.stat has no usage_usec")
	}
}

// cgroupPressure reads the sandbox's load from its cgroup root (layout.CgroupRoot). A file that is not there reads
// as no load: a kernel without PSI (OrbStack's VM) or memory.max "max" (no limit).
type cgroupPressure struct{ root string }

func (c cgroupPressure) Pressure() (gate.Sample, error) {
	var s gate.Sample
	b, err := os.ReadFile(path.Join(c.root, "cpu.pressure"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		v, ok := strings.CutPrefix(f[1], "avg10=")
		if !ok {
			continue
		}
		x, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return s, err
		}
		switch f[0] {
		case "some":
			s.CPUSomeAvg10 = x
		case "full":
			s.CPUFullAvg10 = x
		}
	}
	// Memory only informs: a file that cannot be read leaves it 0 and keeps the CPU reading the decision rests on.
	if v, err := readCgroupInt(path.Join(c.root, "memory.current")); err == nil {
		s.MemCurrent = v
	}
	if v, err := readCgroupInt(path.Join(c.root, "memory.max")); err == nil {
		s.MemMax = v
	}
	return s, nil
}

// readCgroupInt reads a cgroup file holding one number; "max" and a missing file are 0.
func readCgroupInt(p string) (int64, error) {
	b, err := os.ReadFile(p) //nolint:gosec // a fixed cgroup file
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	v := strings.TrimSpace(string(b))
	if v == "max" {
		return 0, nil
	}
	return strconv.ParseInt(v, 10, 64)
}
