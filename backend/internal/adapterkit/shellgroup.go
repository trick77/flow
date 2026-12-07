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
// when to probe and when the grace is over. Once a probe found the group empty it is never signalled again, as its id
// may belong to another group by then. Not safe for concurrent use.
type ShellGroup struct {
	PGID int
	// EPERMAlive is what a probe refused with EPERM (or failing any other way but ESRCH) says: the group lives, or not.
	EPERMAlive bool
	// Signal signals the group pgid leads; nil is SignalGroup.
	Signal func(pgid int, sig syscall.Signal) error
	empty  bool
}

// SignalGroup signals the process group pgid leads.
func SignalGroup(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) }

// Alive probes the group: whether any process of it still exists.
func (g *ShellGroup) Alive() bool {
	err := g.signal(0)
	g.empty = err != nil && (errors.Is(err, syscall.ESRCH) || !g.EPERMAlive)
	return !g.empty
}

// Terminate sends SIGTERM; false when the group was already gone, so the stop ends nothing.
func (g *ShellGroup) Terminate() bool { return !errors.Is(g.signal(syscall.SIGTERM), syscall.ESRCH) }

// Kill sends SIGKILL, for what is left once the grace is over. The last signal: nothing follows that its error would
// change.
func (g *ShellGroup) Kill() { _ = g.signal(syscall.SIGKILL) }

// signal signals the group, unless a probe found it empty: then nothing is sent, and it is gone (ESRCH).
func (g *ShellGroup) signal(sig syscall.Signal) error {
	if g.empty {
		return syscall.ESRCH
	}
	if g.Signal != nil {
		return g.Signal(g.PGID, sig)
	}
	return SignalGroup(g.PGID, sig)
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
