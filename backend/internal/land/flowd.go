package land

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

const (
	// noteTimeout bounds one exchange with flowd. Longer than flowd gives the session's host for a note (5 s): its
	// answer says whether the host took it, and which call this is comes only behind such a note.
	noteTimeout = 10 * time.Second
	// endBound is how long a landing goes on telling its end: a flowd that restarts (an update of Flow) is back within
	// seconds. Not much longer: a provider ends a foreground call after minutes, and the merge would be lost with it.
	endBound = 30 * time.Second
	// endPause is the wait between two tries.
	endPause = 500 * time.Millisecond
	// maxAnswer bounds one answer line of flowd's.
	maxAnswer = 4 << 10
)

// call is the agent's shell call this landing runs in, as flowd knows it. Everything it does is best effort: without
// flowd (restarting) or a call it knows (a terminal's) the landing goes on, unseen and not held for load.
type call struct {
	socket string
	id     flowdproto.LandCall // asked for once, at the start: a flowd that restarts forgets it
	since  time.Time
}

func newCall(pr int, repo string) *call { return newCallAt(layout.FlowdSocket, pr, repo) }

func newCallAt(socket string, pr int, repo string) *call {
	c := &call{socket: socket}
	c.id = c.ask(flowdproto.LandNote{PR: pr, Repo: repo})
	return c
}

func (c *call) queued(place int) {
	if c.since.IsZero() {
		c.since = time.Now()
	}
	c.tell(flowdproto.LandNote{Position: place})
}

func (c *call) started() { c.tell(flowdproto.LandNote{WaitedMs: time.Since(c.since).Milliseconds()}) }

// failed tells that nothing was merged: in the background, behind a pipe, nothing else would.
func (c *call) failed(ctx context.Context) { c.tellEnd(ctx, flowdproto.LandNote{Failed: true}) }

// merged tells that the pull request was merged: in the background only this word makes it a merge.
func (c *call) merged(ctx context.Context) { c.tellEnd(ctx, flowdproto.LandNote{Merged: true}) }

// tellEnd tells the landing's end until the session's host has it: no try begins after endBound, none but the first
// once ctx ended.
func (c *call) tellEnd(ctx context.Context, n flowdproto.LandNote) {
	if c.id.ToolID == "" {
		return
	}
	deadline := time.Now().Add(endBound)
	for !c.tell(n) {
		if sleep(ctx, endPause) != nil || !time.Now().Before(deadline) {
			return
		}
	}
}

// tell reports whether the session's host took the note. An older flowd says so whether it did or not.
func (c *call) tell(n flowdproto.LandNote) bool {
	if c.id.ToolID == "" {
		return false
	}
	n.Session, n.ToolID = c.id.Session, c.id.ToolID
	return c.ask(n).ToolID != ""
}

func (c *call) ask(n flowdproto.LandNote) flowdproto.LandCall {
	n.Op = flowdproto.SocketOpLand
	var a flowdproto.LandCall
	conn, err := net.DialTimeout("unix", c.socket, noteTimeout)
	if err != nil {
		return a
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(noteTimeout))
	if json.NewEncoder(conn).Encode(n) == nil {
		_ = json.NewDecoder(io.LimitReader(conn, maxAnswer)).Decode(&a)
	}
	return a
}

// admit asks the load admission for the push, as the agent's own git push is asked for: the landing itself counts as
// light, since it may wait long for its turn. Any answer lets it run, a canceled one too: an interrupt ends a command
// in the foreground itself, and one in the background is not meant.
func (c *call) admit(ctx context.Context, repo string) (release func()) {
	nothing := func() {}
	if c.id.ToolID == "" {
		return nothing
	}
	conn, err := net.DialTimeout("unix", c.socket, noteTimeout)
	if err != nil {
		return nothing
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	release = func() {
		stop()
		_ = conn.Close()
	}
	if json.NewEncoder(conn).Encode(flowdproto.AdmitRequest{Op: flowdproto.SocketOpAdmit, Session: c.id.Session,
		ToolID: c.id.ToolID, Command: "git push", Repo: repo}) == nil {
		_, _ = bufio.NewReader(io.LimitReader(conn, maxAnswer)).ReadString('\n')
	}
	return release
}
