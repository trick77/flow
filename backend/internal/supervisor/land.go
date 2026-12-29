package supervisor

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// landings are the admitted shell calls that run flowd land, so that the command, which knows only its pull request,
// can say where it stands on its own call's row. The queue itself is the commands' (internal/land): it outlives flowd.
type landings struct {
	mu    sync.Mutex
	calls []*landingCall
}

type landingCall struct {
	session, unit, tool, repo string
	pr                        int
	waits                     func()
}

// add keeps an admitted call that lands a pull request until the returned func runs; any other command is not kept.
// waits runs when its landing begins: what the call ran before (git push && flowd land 7) is over, and from here on it
// waits or asks for its own push.
func (l *landings) add(session, unit string, req flowdproto.AdmitRequest, waits func()) (done func()) {
	m, _ := course.Merging(req.Command, nil)
	if !m.Land || req.ToolID == "" {
		return func() {}
	}
	c := &landingCall{session, unit, req.ToolID, req.Repo, m.PR, waits}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.calls = slices.DeleteFunc(l.calls, func(x *landingCall) bool { return x == c })
	}
}

// begin is the call that lands pr of repo in unit, the one begun last. The OpenCode unit is every such session's, so
// several may land that number, each of its own repository. A call's repo is where it started, not where a cd in it
// leads: a lone candidate is the call whatever its repo, one of several only with the right one.
func (l *landings) begin(unit, repo string, pr int) flowdproto.LandCall {
	l.mu.Lock()
	var found []*landingCall
	for _, c := range l.calls {
		if c.unit == unit && c.pr == pr {
			found = append(found, c)
		}
	}
	if len(found) > 1 {
		found = slices.DeleteFunc(found, func(c *landingCall) bool { return c.repo != repo })
	}
	l.mu.Unlock()
	if len(found) == 0 {
		return flowdproto.LandCall{}
	}
	c := found[len(found)-1]
	c.waits()
	return flowdproto.LandCall{Session: c.session, ToolID: c.tool}
}

// serveLand answers a landing which call it is, and hands its place on to the session's host. A process in a
// session's own unit speaks for that session alone; one in the shared OpenCode unit for the session it names.
func (s *Supervisor) serveLand(ctx context.Context, conn net.Conn, line []byte) {
	var n flowdproto.LandNote
	if json.Unmarshal(line, &n) != nil {
		writeAdmitAnswer(conn, flowdproto.LandCall{})
		return
	}
	cgroup := s.peerCgroup(conn)
	session, unit := admitCaller(cgroup, n.Session)
	if n.ToolID == "" {
		if kind, _ := unitOfCgroup(cgroup); kind == unitOpenCode {
			unit = layout.OpenCodeUnit // it names no session yet: it asks for it
		}
		c := s.landings.begin(unit, n.Repo, n.PR)
		if c.ToolID != "" {
			// Only now is it sure that the landing can tell its merge: one that finds no call (flowd restarted since,
			// flowd land "$PR") never does. Before the answer: its own notes must not overtake this one.
			s.landUpdate(ctx, c.Session, event.GateUpdate{State: event.GateStateStarted, ToolID: c.ToolID, Landing: true,
				Confirms: true})
		}
		writeAdmitAnswer(conn, c)
		return
	}
	if session == "" || session != n.Session {
		writeAdmitAnswer(conn, flowdproto.LandCall{})
		return
	}
	u := event.GateUpdate{State: event.GateStateStarted, ToolID: n.ToolID, WaitedMs: n.WaitedMs, Landing: true,
		Failed: n.Failed, Merged: n.Merged}
	if n.Position > 0 {
		u = event.GateUpdate{State: event.GateStateQueued, ToolID: n.ToolID, Position: n.Position, Landing: true}
	}
	// Before the answer: the command's next note must not overtake this one, and it tells its end again until taken.
	if !s.landUpdate(ctx, session, u) {
		writeAdmitAnswer(conn, flowdproto.LandCall{})
		return
	}
	writeAdmitAnswer(conn, flowdproto.LandCall{Session: session, ToolID: n.ToolID})
}

// landUpdate hands a landing's update to the session's host; taken: the host said that it has it.
func (s *Supervisor) landUpdate(ctx context.Context, session string, u event.GateUpdate) (taken bool) {
	id := "land-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(gateNoteSeq.Add(1), 36)
	c, err := event.NewCommand(id, session, event.CmdGateUpdate, u)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, gateNoteTimeout)
	defer cancel()
	if _, err := s.Command(ctx, c); err != nil {
		s.o.Log.Debug("a landing's gate.update not delivered", "session", session, logging.Err(err))
		return false
	}
	return true
}
