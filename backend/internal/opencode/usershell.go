package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// shellCaller is what userShells calls of the server (Client).
type shellCaller interface {
	Shell(ctx context.Context, sessionID, id, command string) error
	KillShell(ctx context.Context, shellID string) error
}

// shellBounds are the Config's bounds of the same names: ShellTimeout, ShellStopWait, ShellKillGrace and ShellProbe.
type shellBounds struct {
	timeout, stopWait, killGrace, probe time.Duration
}

// userShells are the owner's bash-mode commands (shell.run), from their call to the end of what they left running.
// The run's loop owns it: only the calls and the grace timers run off the loop, and they come back through answers and
// grace, which the loop hands to shellAnswered and shellGraceOver, as it hands probeC's ticks to probeDetached.
type userShells struct {
	ctx    context.Context
	log    *slog.Logger
	client shellCaller
	// sid is the OpenCode session the commands run in.
	sid string
	// emit sends a row's draft to the host; false when the host stopped taking drafts.
	emit   func(event.EventDraft) bool
	bounds shellBounds
	// open are the commands whose row has not ended, by runId; rows are the rows the server's session.shell.* frames
	// show, by shell id, another client's commands included (no runId).
	open map[string]*userShell
	rows map[string]*userShell
	// answers brings each command's call back into the loop once the server answered it.
	answers chan shellAnswer
	// grace brings a command whose SIGTERM grace ran out back into the loop (killShell, shellGraceOver).
	grace chan *userShell
	// detached are the owner's commands that exited while processes they started still run in their process group,
	// by shell id, until a probe finds the group empty; probe ticks every ShellProbe while there is one (probeC is
	// nil otherwise).
	detached map[string]*userShell
	probe    *time.Ticker
	probeC   <-chan time.Time
	// closedRuns are the runIds of the last commands whose row ended before their start frame was seen, oldest first,
	// at most maxClosedRuns: a start frame that still comes for one is killed, not shown (closeShell).
	closedRuns []string
}

// maxClosedRuns bounds closedRuns: a start frame comes within the call that started it, so only the last few matter.
const maxClosedRuns = 32

// userShell is one command the owner ran in bash mode, from its shell.run to its row's end.
type userShell struct {
	// run is the shell.run's runId, cmd the command's id the host matches the row's drafts by; both empty for a
	// command another client ran.
	run, cmd, command string
	// shellID is the server's id once its start frame was seen; toolID is the row's id once its tool.started went out.
	shellID, toolID string
	// answered: the call returned. unseen: the stream broke while the command ran, so its frames may be lost. kill: a
	// stop came before the start frame, so the shell is killed once its id is known. closed: the row ended without
	// the end frame (a failed call, lost frames), and the command is forgotten (closeShell). returned: the call
	// returned without an error, so the command ended.
	answered, unseen, kill, closed, returned bool
	// group is the process group the command leads (the start frame names its pid); nil when unknown.
	group *adapterkit.ShellGroup
	// killRequested: a stop or the time limit asked for its kill, so its end is interrupted whatever it reports.
	// termSent: its process group got SIGTERM, and SIGKILL follows unless its end frame comes within ShellKillGrace.
	// graceOver: that SIGKILL's time came.
	killRequested, termSent, graceOver bool
	// ended is a detached command's first tool.finished, which its final one repeats.
	ended event.ToolFinished
}

// KillGroup signals the process group pgid leads. A var for tests, which must never signal a real process.
var KillGroup = adapterkit.SignalGroup

// shellEndWait is how long the end frame of a command that outlived a stream break may come after its call's answer: the
// two come over different connections, in either order.
const shellEndWait = 2 * time.Second

// shellAnswer is how a shell.run's call returned: err when it failed, timedOut when ShellTimeout ended it. waited is the
// command whose answer comes back once shellEndWait is over (awaitShellEnd), nil for the call's own.
type shellAnswer struct {
	run      string
	err      error
	timedOut bool
	waited   *userShell
}

// newUserShells returns the commands of the session sid, none yet; ctx is the run's, whose end ends the calls.
func newUserShells(ctx context.Context, log *slog.Logger, client shellCaller, sid string, bounds shellBounds,
	emit func(event.EventDraft) bool) userShells {
	return userShells{ctx: ctx, log: log, client: client, sid: sid, emit: emit, bounds: bounds,
		open: map[string]*userShell{}, rows: map[string]*userShell{}, detached: map[string]*userShell{},
		answers: make(chan shellAnswer, 16), grace: make(chan *userShell)}
}

// addShell takes a shell.run in, before its call (callShell); nil for a repeat of a command that runs.
func (u *userShells) addShell(runID, cmd, command string) *userShell {
	if sh := u.open[runID]; sh != nil && !sh.closed {
		return nil
	}
	// A run started again after its row ended: a start frame under its runId is this run's from here.
	u.closedRuns = slices.DeleteFunc(u.closedRuns, func(run string) bool { return run == runID })
	sh := &userShell{run: runID, cmd: cmd, command: command}
	u.open[runID] = sh
	return sh
}

// callShell runs a command through the server's shell call. The call lasts as long as the command, so it runs beside
// the loop, bounded by ShellTimeout; its answer comes back through answers.
func (u *userShells) callShell(sh *userShell) {
	ctx, cancel := context.WithTimeout(u.ctx, u.bounds.timeout)
	done, client, answers, sid, run, command := u.ctx.Done(), u.client, u.answers, u.sid, sh.run, sh.command
	go func() {
		defer cancel()
		err := client.Shell(ctx, sid, promptID(run), command)
		a := shellAnswer{run: run, err: err, timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}
		select {
		case answers <- a:
		case <-done: // the host stops: the loop reads no more
		}
	}()
}

// shellAnswered takes a shell.run's returned call. A command that outlived ShellTimeout is killed, and its end frame
// ends the row. A call that failed before the start frame was seen ends the row as an error; one whose frames a stream
// break may have taken (shellsUnseen) ends it once its end frame did not come within shellEndWait either. Otherwise the
// end frame is on its way.
func (u *userShells) shellAnswered(a shellAnswer) {
	sh := u.open[a.run]
	if sh == nil || sh.closed || (a.waited != nil && a.waited != sh) {
		return
	}
	sh.answered, sh.returned = true, a.err == nil
	switch {
	case a.timedOut && sh.shellID != "" && !sh.unseen:
		u.log.Warn("opencode shell command timed out", "cmd", sh.cmd, "shell", sh.shellID)
		u.killShell(u.ctx, sh)
	case a.timedOut && sh.shellID == "":
		u.closeShell(sh, fmt.Errorf("the command did not start within %s", u.bounds.timeout))
	case a.err != nil && sh.shellID == "":
		u.log.Error("opencode shell command failed", "cmd", sh.cmd, logging.Err(a.err))
		u.closeShell(sh, a.err)
	case sh.unseen && !a.timedOut && a.waited == nil:
		u.awaitShellEnd(sh, a)
	case sh.unseen:
		if a.timedOut {
			u.killShell(u.ctx, sh)
		}
		u.closeShell(sh, errors.New("the opencode event stream broke while the command ran: its output was not seen"))
	}
}

// awaitShellEnd brings a command's answer back into the loop once shellEndWait is over (shellAnswered).
func (u *userShells) awaitShellEnd(sh *userShell, a shellAnswer) {
	a.waited = sh
	done, answers := u.ctx.Done(), u.answers
	time.AfterFunc(shellEndWait, func() {
		select {
		case answers <- a:
		case <-done: // the host stops: the loop reads no more
		}
	})
}

// shellsUnseen marks the owner's commands that run as unseen when the stream breaks: the frames in the break are lost
// for good (no replay). One whose call returned already cannot end by a frame any more, so its row ends here.
func (u *userShells) shellsUnseen() {
	for _, run := range slices.Sorted(maps.Keys(u.open)) {
		sh := u.open[run]
		if sh.closed {
			continue
		}
		sh.unseen = true
		if sh.answered {
			u.closeShell(sh, errors.New("the opencode event stream broke while the command ran: its output was not seen"))
		}
	}
}

// closeShell ends a command's row without its end frame, as an error carrying why: its start too when that never went
// out (under "shell-<runId>"). The command is forgotten; only its runId stays among the last closed ones, so a start
// frame that still comes is killed instead of shown (userShellFrame). An end frame that still comes has no start this
// life saw, and is dropped like any such end. One still in its grace after SIGTERM is followed without a row until its
// end frame or the grace is over (shellGraceOver), so it does not escape its SIGKILL.
func (u *userShells) closeShell(sh *userShell, why error) {
	sh.closed = true
	if u.open[sh.run] == sh {
		delete(u.open, sh.run)
	}
	inGrace := sh.termSent && !sh.graceOver && !sh.returned
	if sh.shellID != "" && u.rows[sh.shellID] == sh && !inGrace {
		delete(u.rows, sh.shellID)
	}
	if sh.shellID == "" {
		u.closedRuns = append(u.closedRuns, sh.run)
		if len(u.closedRuns) > maxClosedRuns {
			u.closedRuns = slices.Delete(u.closedRuns, 0, len(u.closedRuns)-maxClosedRuns)
		}
	}
	if sh.toolID == "" {
		sh.toolID = "shell-" + sh.run
		if !u.emit(adapterkit.UserShellStarted(sh.cmd, sh.toolID, userShellName, sh.command)) {
			return
		}
	}
	u.emit(adapterkit.UserShellFinished(sh.cmd, event.ToolFinished{ToolID: sh.toolID,
		Status: event.ToolStatusError, Output: why.Error()}))
}

// userShellFrame maps a session.shell.started or session.shell.ended frame of this session to its row, outside any
// turn. The start frame is tied to its shell.run by its event id, which the server derives from the id the call
// passed (Shell); a start of another client's command has no runId and goes out without a command id. An end whose
// start was not seen (lost in a break) brings the row's start first when it is a waiting shell.run's command; any
// other end without its start is dropped (an earlier life's command). A stop that came before the start is applied
// once the shell's id is known.
func (u *userShells) userShellFrame(env Envelope) {
	s, o, ok := decodeUserShell(env.Data)
	if !ok {
		u.log.Debug("opencode shell frame without a shell", "type", env.Type, "frame", env.ID)
		return
	}
	sh := u.rows[s.ID]
	if env.Type == "session.shell.started" {
		if sh != nil {
			return // seen already
		}
		run := strings.TrimPrefix(env.ID, "evt_")
		group := u.shellGroup(s.ID, env.Data)
		if i := slices.Index(u.closedRuns, run); i >= 0 {
			// Its row ended already (the call failed or timed out first): the command is not left running unseen. It
			// is followed without a row until its end frame, so its process group is signalled only while it runs.
			u.closedRuns = slices.Delete(u.closedRuns, i, i+1)
			sh = &userShell{command: s.Command, shellID: s.ID, group: group, closed: true}
			u.rows[s.ID] = sh
			u.killShell(u.ctx, sh)
			return
		}
		sh = u.open[run]
		if sh == nil || sh.shellID != "" {
			sh = &userShell{command: s.Command}
		}
		sh.shellID, sh.group = s.ID, group
		u.rows[s.ID] = sh
		sh.toolID = s.ID
		u.emit(adapterkit.UserShellStarted(sh.cmd, s.ID, userShellName, s.Command))
		if sh.kill {
			u.killShell(u.ctx, sh)
		}
		return
	}
	if sh == nil {
		// The start went by unseen: the command of a shell.run that waits for its frames and runs the same command
		// (a stream break took its start frame).
		for _, run := range slices.Sorted(maps.Keys(u.open)) {
			if w := u.open[run]; w.shellID == "" && !w.closed && w.command == s.Command {
				sh = w
				break
			}
		}
		if sh == nil {
			// A command this life never saw start: an earlier life's, whose start that life may have written (the
			// host's resume closes such a row), or another client's. A row of its own would show it twice.
			u.log.Debug("opencode shell end without its start dropped", "shell", s.ID)
			return
		}
		sh.shellID = s.ID
	}
	delete(u.rows, s.ID)
	if u.open[sh.run] == sh { // a closed one's runId may have been started again
		delete(u.open, sh.run)
	}
	killLeftovers(sh)
	if sh.closed {
		return
	}
	if sh.toolID == "" {
		sh.toolID = s.ID
		if !u.emit(adapterkit.UserShellStarted(sh.cmd, s.ID, userShellName, s.Command)) {
			return
		}
	}
	if sh.killRequested {
		// The adapter's stop ended it, by the server's remove or its own signal: a command a SIGTERM ended reports
		// itself exited (143) or signalled. The code it reported stays in the result.
		s.Status = "killed"
	}
	tf := userShellResult(s, o)
	if sh.run != "" && sh.group != nil && !sh.killRequested && sh.group.Alive() {
		// It exited, but processes it started still run in its group (`server &`): the row says so, and the group
		// is watched until it is empty.
		u.detach(sh, tf)
		return
	}
	u.emit(adapterkit.UserShellFinished(sh.cmd, tf))
}

// detach shows a command of the owner's that exited while its process group still has processes as detached, and
// watches the group (probeDetached). Only the owner's: another client's leftovers are not this session's to stop.
func (u *userShells) detach(sh *userShell, tf event.ToolFinished) {
	sh.ended = tf
	u.detached[sh.shellID] = sh
	if u.probe == nil {
		u.probe = time.NewTicker(u.bounds.probe)
		u.probeC = u.probe.C
	}
	u.emit(adapterkit.UserShellDetached(sh.cmd, tf))
}

// probeDetached checks every detached command's process group, and ends the row of each whose group is empty.
func (u *userShells) probeDetached() {
	for _, id := range slices.Sorted(maps.Keys(u.detached)) {
		if sh := u.detached[id]; !sh.group.Alive() {
			u.finishDetached(sh)
		}
	}
}

// finishDetached forgets a detached command whose group is empty and writes its final tool.finished: the first one's
// status, output and result, interrupted when a stop killed the group. Its group is never signalled again: its id may
// be another process's from now on.
func (u *userShells) finishDetached(sh *userShell) {
	delete(u.detached, sh.shellID)
	if len(u.detached) == 0 {
		u.stopProbe()
	}
	u.emit(adapterkit.UserShellGone(sh.cmd, sh.ended, sh.killRequested))
}

// stopProbe stops the watch of the detached groups.
func (u *userShells) stopProbe() {
	if u.probe != nil {
		u.probe.Stop()
		u.probe, u.probeC = nil, nil
	}
}

// killDetached ends the processes a detached command left: SIGTERM to its group, SIGKILL when the group has not
// emptied within ShellKillGrace (shellGraceOver). No remove: the server's shell is gone already. The probe that finds
// the group empty ends its row, as interrupted.
func (u *userShells) killDetached(sh *userShell) {
	if sh.termSent {
		return
	}
	sh.killRequested, sh.termSent = true, true
	if !sh.group.Terminate() {
		// The group ended on its own since the last probe: the stop killed nothing, so the row keeps its status.
		sh.killRequested = false
		u.finishDetached(sh)
		return
	}
	u.startGrace(sh)
}

// startGrace brings a command that got SIGTERM back into the loop once ShellKillGrace is over (shellGraceOver).
func (u *userShells) startGrace(sh *userShell) {
	done, grace := u.ctx.Done(), u.grace
	time.AfterFunc(u.bounds.killGrace, func() {
		select {
		case grace <- sh:
		case <-done: // the host stops: stopShells sends what is left its SIGKILL
		}
	})
}

// killShells kills every command of the owner's that runs: by its shell id once its start frame was seen, else once
// it is (userShellFrame), and the processes every detached one left. With runID only that run's. Another client's
// commands are not this session's owner's to stop.
func (u *userShells) killShells(ctx context.Context, runID string) {
	for _, run := range slices.Sorted(maps.Keys(u.open)) {
		sh := u.open[run]
		if sh.closed || (runID != "" && run != runID) {
			continue
		}
		if sh.shellID == "" {
			sh.kill = true
			continue
		}
		u.killShell(ctx, sh)
	}
	for _, id := range slices.Sorted(maps.Keys(u.detached)) {
		if sh := u.detached[id]; sh != nil && (runID == "" || sh.run == runID) {
			u.killDetached(sh)
		}
	}
}

// stopShells kills the owner's commands that run when the host goes away: nobody would see their end. A command whose
// start frame was not seen yet has no id to kill it by: the stream, still open, is read for those start frames
// (frames, nil without a stream), and each is killed once its id comes. The same reading waits for the end frames of
// the commands whose process group got SIGTERM, and what has not ended when the wait is over gets SIGKILL here: no
// grace timer outlives Run. The whole wait is bounded by ShellStopWait, and by ShellKillGrace once a SIGTERM went out.
// The processes detached commands left get SIGTERM too, and SIGKILL at the same end unless a probe found their group
// empty first. No row is ended: nobody takes it any more.
func (u *userShells) stopShells(frames <-chan frameMsg) {
	defer u.stopProbe()
	if len(u.open) == 0 && len(u.detached) == 0 && !u.signalledShells() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), 5*time.Second)
	defer cancel()
	// The rows of detached commands are not ended here (the host is gone): a probe that finds a group empty only
	// forgets it. Signalled here first, so killShells (whose kill would end the row and start a grace timer) passes
	// them by.
	for _, id := range slices.Sorted(maps.Keys(u.detached)) {
		sh := u.detached[id]
		sh.killRequested, sh.termSent = true, true
		if !sh.group.Terminate() {
			delete(u.detached, id)
		}
	}
	u.killShells(ctx, "")
	defer u.killSignalled()
	deadline := time.NewTimer(min(u.bounds.stopWait, u.bounds.killGrace))
	defer deadline.Stop()
	probe := time.NewTicker(adapterkit.ShellGraceProbe)
	defer probe.Stop()
	for (frames != nil && (u.unstartedShells() || u.signalledShells())) || len(u.detached) > 0 {
		select {
		case <-probe.C:
			for _, id := range slices.Sorted(maps.Keys(u.detached)) {
				if !u.detached[id].group.Alive() {
					delete(u.detached, id)
				}
			}
		case fr, ok := <-frames:
			if !ok || fr.err != nil {
				frames = nil
				continue
			}
			env := fr.env
			if env.SessionID != u.sid {
				continue
			}
			s, _, ok := decodeUserShell(env.Data)
			if !ok {
				continue
			}
			switch env.Type {
			case "session.shell.started":
				sh := u.open[strings.TrimPrefix(env.ID, "evt_")]
				if sh == nil || sh.closed || sh.shellID != "" {
					continue
				}
				sh.shellID, sh.group = s.ID, u.shellGroup(s.ID, env.Data)
				u.rows[s.ID] = sh
				u.killShell(ctx, sh)
			case "session.shell.ended":
				// It ended: nothing is signalled after what it left in its group. Nobody takes its row any more.
				if sh := u.rows[s.ID]; sh != nil {
					delete(u.rows, s.ID)
					killLeftovers(sh)
				}
			}
		case <-deadline.C:
			if u.unstartedShells() {
				u.log.Warn("opencode shell commands not seen started while stopping")
			}
			return
		}
	}
}

// signalledShells reports whether a command whose process group got SIGTERM has not ended yet.
func (u *userShells) signalledShells() bool {
	for _, sh := range u.rows {
		if sh.termSent {
			return true
		}
	}
	return false
}

// killSignalled sends SIGKILL to every command that got SIGTERM and whose end frame has not come, and to every
// detached group no probe found empty yet; those are forgotten.
func (u *userShells) killSignalled() {
	for _, id := range slices.Sorted(maps.Keys(u.rows)) {
		if sh := u.rows[id]; sh.termSent {
			sh.group.Kill()
		}
	}
	for _, id := range slices.Sorted(maps.Keys(u.detached)) {
		u.detached[id].group.Kill() // forgotten either way
		delete(u.detached, id)
	}
}

// unstartedShells reports whether a command of the owner's runs whose start frame was not seen yet.
func (u *userShells) unstartedShells() bool {
	for _, sh := range u.open {
		if !sh.closed && sh.shellID == "" {
			return true
		}
	}
	return false
}

// killShell stops one command of the owner's; its end frame ends its row, as interrupted. The server's remove ends a
// command it spawned itself (measured on macOS), but on Linux the command runs in serve's pty daemon, where the remove
// leaves it running (opencode 2.4.4): so the adapter also sends SIGTERM to the command's process group (the pid from
// its start frame leads its own group, as the same user in the same container), and SIGKILL when its end frame has
// not come within ShellKillGrace. At the end frame what is left of the group is killed at once (killLeftovers), and
// nothing is signalled after it: a pid is free for reuse then.
func (u *userShells) killShell(ctx context.Context, sh *userShell) {
	sh.killRequested = true
	if err := u.client.KillShell(ctx, sh.shellID); err != nil {
		u.log.Warn("opencode shell command not killed", "shell", sh.shellID, logging.Err(err))
	}
	if sh.group == nil || sh.termSent || u.rows[sh.shellID] != sh {
		return
	}
	sh.termSent = true
	sh.group.Terminate() // a gone group still sends its end frame, which ends the row
	u.startGrace(sh)
}

// shellGraceOver sends SIGKILL to a command whose SIGTERM grace ran out, unless its end frame came meanwhile; to a
// detached one's group unless a probe found it empty meanwhile. A closed command is no longer followed after it.
func (u *userShells) shellGraceOver(sh *userShell) {
	if u.rows[sh.shellID] != sh && u.detached[sh.shellID] != sh {
		return
	}
	sh.graceOver = true
	if sh.group.Kill() {
		u.log.Warn("opencode shell command did not end on SIGTERM", "shell", sh.shellID, "pid", sh.group.PGID)
	} else {
		u.log.Debug("opencode shell process group already gone", "shell", sh.shellID, "pid", sh.group.PGID)
	}
	if sh.closed {
		delete(u.rows, sh.shellID)
	}
}

// killLeftovers kills what a command whose kill was asked for left running in its process group when it ended: the
// stop was for all of it.
func killLeftovers(sh *userShell) {
	if sh.killRequested && sh.group != nil && sh.group.Alive() {
		sh.group.Kill()
	}
}

// shellGroup is the process group the command of a session.shell.started frame leads; nil without a pid. It is the
// server's child: one that is gone (ESRCH) or no longer this user's (EPERM: its id was reused) is nothing to watch or
// to stop, nor is one the probe fails on.
func (u *userShells) shellGroup(shellID string, data json.RawMessage) *adapterkit.ShellGroup {
	pid := shellPID(data)
	if pid <= 0 {
		return nil
	}
	return &adapterkit.ShellGroup{PGID: pid, EPERMAlive: false, Signal: func(pgid int, sig syscall.Signal) error {
		err := KillGroup(pgid, sig)
		gone := errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM)
		switch {
		case err == nil:
		case !gone && sig == 0:
			u.log.Warn("opencode shell process group not probed", "shell", shellID, "pid", pgid, logging.Err(err))
		case !gone:
			u.log.Warn("opencode shell command not signalled", "shell", shellID, "pid", pgid, "sig", sig,
				logging.Err(err))
		case sig != 0: // a probe's answer is no news
			u.log.Debug("opencode shell command not signalled", "shell", shellID, "pid", pgid, "sig", sig,
				logging.Err(err))
		}
		return err
	}}
}

// shellPID is the pid a session.shell.started frame names for the command; 0 without one.
func shellPID(data json.RawMessage) int {
	var d struct {
		Shell struct {
			PID int `json:"pid"`
		} `json:"shell"`
	}
	_ = json.Unmarshal(data, &d)
	return d.Shell.PID
}
