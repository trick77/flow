package adapterkit

import (
	"errors"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/event"
)

// The bounds of a user command's process group (bash mode, shell.run).
const (
	// ShellProbe is how often the group of a command that exited while processes it started still ran (detached) is
	// checked for them.
	ShellProbe = 2 * time.Second
	// ShellGrace is how long a group that got SIGTERM has to end before SIGKILL.
	ShellGrace = 5 * time.Second
	// ShellGraceProbe is how often a wait for a group that got SIGTERM checks it for its end.
	ShellGraceProbe = 50 * time.Millisecond
)

// ShellGroup is the process group a user's command leads. It holds no goroutine and no timer: the adapter decides
// when to probe and when the grace is over. A group once seen alive (a probe or signal that succeeded) and then found
// gone is never signalled again, as its id may belong to another group by then. One not seen alive yet may not exist
// yet (its pid is known before the process leads its group): a gone answer then holds for that call only, and the next
// signal is sent. Not safe for concurrent use.
type ShellGroup struct {
	PGID int
	// EPERMAlive is what a probe or signal refused with EPERM (or failing any other way but ESRCH) says: the group
	// lives, or it is gone.
	EPERMAlive bool
	// Signal signals the group pgid leads; nil is SignalGroup.
	Signal func(pgid int, sig syscall.Signal) error
	// seen: the group was alive once; empty: it was, and is gone.
	seen, empty bool
}

// SignalGroup signals the process group pgid leads.
func SignalGroup(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) }

// Alive probes the group: whether any process of it still exists.
func (g *ShellGroup) Alive() bool { return g.signal(0) }

// Terminate sends SIGTERM; false when the group was already gone, so the stop ends nothing.
func (g *ShellGroup) Terminate() bool { return g.signal(syscall.SIGTERM) }

// Kill sends SIGKILL, for what is left once the grace is over; false when the group was already gone.
func (g *ShellGroup) Kill() bool { return g.signal(syscall.SIGKILL) }

// signal signals the group and reports whether it was there; nothing is sent once it was seen alive and then gone.
func (g *ShellGroup) signal(sig syscall.Signal) bool {
	if g.empty {
		return false
	}
	send := g.Signal
	if send == nil {
		send = SignalGroup
	}
	err := send(g.PGID, sig)
	alive := err == nil || g.EPERMAlive && !errors.Is(err, syscall.ESRCH)
	g.empty = g.seen && !alive
	g.seen = g.seen || alive
	return alive
}

// UserShellStarted is the start of a user command's row: a bash row under the adapter's tool name, marked as the
// user's, its command capped. cmd is the shell.run's id, empty for a command that has none.
func UserShellStarted(cmd, toolID, name, command string) event.EventDraft {
	command, _ = CutHeadTail(command, Cap)
	d := Draft(event.KindToolStarted, event.ToolStarted{ToolID: toolID, Name: name, Kind: event.ToolKindBash,
		Command: command, Origin: event.ToolOriginUser})
	d.Cmd = cmd
	return d
}

// UserShellFinished is the only end of a user command's row.
func UserShellFinished(cmd string, f event.ToolFinished) event.EventDraft {
	d := Draft(event.KindToolFinished, f)
	d.Cmd = cmd
	return d
}

// UserShellDetached is the first of two ends: the command exited as f says, processes it started still run in its
// group. UserShellGone is the second.
func UserShellDetached(cmd string, f event.ToolFinished) event.EventDraft {
	f.Detached = true
	return UserShellFinished(cmd, f)
}

// UserShellGone is a detached command's final end once its group is empty: f again, interrupted when a stop killed
// the group.
func UserShellGone(cmd string, f event.ToolFinished, killed bool) event.EventDraft {
	f.Detached = false
	if killed {
		f.Status = event.ToolStatusInterrupted
	}
	return UserShellFinished(cmd, f)
}
