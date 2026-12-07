package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// Bash mode: the user's own shell commands (shell.run). The adapter runs them itself, sidecar or not, turn or not,
// and hands their output to Claude Code with the next message in the form the CLI's own bash mode uses, so the
// agent knows what the user ran and saw.
const (
	// DefaultShellTimeout bounds one user command; at the limit its process group is ended like an interrupt's.
	DefaultShellTimeout = 10 * time.Minute
	// shellGrace is how long a user command's processes get after SIGTERM before SIGKILL.
	shellGrace = 5 * time.Second
	// shellIOWait bounds the wait for the output of a command whose process group is empty at its exit while a
	// process that left the group (setsid, a daemon) still holds its stdout or stderr.
	shellIOWait = 5 * time.Second
	// shellDrainWait bounds the wait for the rest of the output once a stop killed the group, or once the processes
	// a detached command left ended.
	shellDrainWait = time.Second
	// shellSettle bounds how long a detached command's first row waits for more output once its pipes were emptied,
	// and how long a drain reads on to empty a pipe: a process the command left in the background may keep writing.
	// shellQuiet without new output ends the wait sooner. shellPipe is the most a pipe holds (Linux and macOS
	// default): a drain that read that much has all the command wrote before it exited.
	shellSettle = 200 * time.Millisecond
	shellQuiet  = 20 * time.Millisecond
	shellPipe   = 64 << 10
	// shellPath runs every user command; SHELL says the same to what it starts.
	shellPath = "/bin/bash"
	// shellKilled ends the stderr Claude Code hears for a command that did not run to its end.
	shellKilled = "Command was killed"
)

// shellProbe is how often the process group of a command that exited is checked for processes it left running.
var shellProbe = 2 * time.Second

// shellGraceProbe is how often a group in its grace after SIGTERM is checked for its end.
const shellGraceProbe = 50 * time.Millisecond

// maxPendingContext bounds the context of finished user commands that waits for the next message: past it the
// oldest commands are dropped whole and one line says how many.
const maxPendingContext = 4 * adapterkit.Cap

// shells are the run's user commands: the live ones by runId (running, or exited with processes they started still
// running in their group: detached), and the context of the finished ones that the
// next message.send carries to Claude Code. The commands' goroutines and the Run loop share them.
type shells struct {
	mu      sync.Mutex
	running map[string]chan struct{} // closed to kill the run
	ctx     shellCtx
	wg      sync.WaitGroup
}

// shellCtx is the context of finished user commands, oldest first: one entry per command, and how many older ones
// were dropped to keep it within maxPendingContext.
type shellCtx struct {
	entries []string
	omitted int
}

// empty reports a context with nothing to say.
func (c shellCtx) empty() bool { return len(c.entries) == 0 && c.omitted == 0 }

// text is the context as Claude Code reads it.
func (c shellCtx) text() string {
	lines := c.entries
	if c.omitted > 0 {
		lines = append([]string{"<bash-stderr>[" + strconv.Itoa(c.omitted) + " earlier bash-mode commands omitted]" +
			"</bash-stderr>"}, lines...)
	}
	return strings.Join(lines, "\n")
}

// trim drops the oldest entries while the entries are over maxPendingContext.
func (c *shellCtx) trim() {
	size := 0
	for _, e := range c.entries {
		size += len(e) + 1
	}
	for size > maxPendingContext && len(c.entries) > 0 {
		size -= len(c.entries[0]) + 1
		c.entries = c.entries[1:]
		c.omitted++
	}
}

// add appends one finished command's context.
func (s *shells) add(entry string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx.entries = append(s.ctx.entries, entry)
	s.ctx.trim()
}

// restore puts a context taken for a message that never reached Claude Code back in front of what came since.
func (s *shells) restore(c shellCtx) {
	if c.empty() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx = shellCtx{entries: append(append([]string{}, c.entries...), s.ctx.entries...),
		omitted: c.omitted + s.ctx.omitted}
	s.ctx.trim()
}

// killAll ends every live user command and the processes detached ones left; each reports its own end.
func (s *shells) killAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, kill := range s.running {
		close(kill)
		delete(s.running, id)
	}
}

// kill ends one live user command, or the processes it left when it is detached; it reports its own end.
func (s *shells) kill(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kill, ok := s.running[runID]; ok {
		close(kill)
		delete(s.running, runID)
	}
}

// done forgets a run that ended, unless a kill already did (and a new run of the same id may have come since).
func (s *shells) done(runID string, kill chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[runID] == kill {
		delete(s.running, runID)
	}
}

// take returns the pending context and forgets it.
func (s *shells) take() shellCtx {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.ctx
	s.ctx = shellCtx{}
	return out
}

// shellResult is how a user command ended.
type shellResult struct {
	stdout, stderr string
	// truncated: stdout or stderr lost bytes in the middle while it ran.
	truncated bool
	code      int
	// killed: an interrupt, a shutdown or the time limit ended it.
	killed bool
	// pgid is the command's process group; detached: the command exited on its own while processes of that group
	// still run.
	pgid     int
	detached bool
	// out is a detached command's output, still drained while its leftovers run; the caller closes it.
	out *shellOutput
}

// shell starts one user command: its tool row now, its end when it ends. A command that does not read is dropped.
func (r *run) shell(c event.Command) {
	var p event.ShellRun
	if err := json.Unmarshal(c.Data, &p); err != nil || p.RunID == "" {
		r.a.cfg.Log.Warn("shell run does not read", "cmd", c.ID)
		return
	}
	id := "shell-" + p.RunID
	start := adapterkit.Draft(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash",
		Kind: event.ToolKindBash, Command: p.Command, Origin: event.ToolOriginUser})
	start.Cmd = c.ID
	kill := make(chan struct{})
	sh := &r.shells
	sh.mu.Lock()
	if sh.running == nil {
		sh.running = map[string]chan struct{}{}
	}
	if _, dup := sh.running[p.RunID]; dup {
		sh.mu.Unlock()
		return
	}
	sh.running[p.RunID] = kill
	sh.wg.Add(1)
	sh.mu.Unlock()
	r.forward(start)
	began := r.a.cfg.Now()
	go func() {
		defer sh.wg.Done()
		res, err := r.a.runShell(r.ctx, p.Command, kill)
		f := event.ToolFinished{ToolID: id, DurationMs: r.a.cfg.Now().Sub(began).Milliseconds()}
		switch {
		case err != nil:
			r.a.cfg.Log.Error("shell run did not start", "cmd", c.ID, "err", err)
			f.Status, f.Output = event.ToolStatusError, err.Error()
			res = shellResult{stderr: err.Error(), code: -1}
		case res.killed:
			f.Status = event.ToolStatusInterrupted
		case res.code == 0:
			f.Status = event.ToolStatusOk
		default:
			f.Status = event.ToolStatusError
		}
		if err == nil {
			f.Output, f.OutputTruncated = adapterkit.CutHeadTail(merged(res.stdout, res.stderr), adapterkit.Cap)
			f.OutputTruncated = f.OutputTruncated || res.truncated
			f.Result = &event.ToolResult{ExitCode: res.code}
		}
		// The agent hears of the command now, also when it left processes running: the command itself is done.
		sh.add(shellContext(p.Command, res))
		if !res.detached {
			sh.done(p.RunID, kill)
			r.finishShell(c.ID, f)
			return
		}
		// What the command started in the background (`server &`) runs on and is watched until it ends or a stop
		// kills it; the final row repeats the first, interrupted when a stop ended it, with the output they wrote
		// since.
		f.Detached = true
		r.finishShell(c.ID, f)
		if watchShell(r.ctx, res.pgid, kill) {
			f.Status = event.ToolStatusInterrupted
		}
		res.out.close(shellDrainWait, &res)
		f.Output, f.OutputTruncated = adapterkit.CutHeadTail(merged(res.stdout, res.stderr), adapterkit.Cap)
		f.OutputTruncated = f.OutputTruncated || res.truncated
		sh.done(p.RunID, kill)
		if r.ctx.Err() != nil {
			// The host stops: a detached row gets no final row then (the UI ends it on the next session.resumed).
			return
		}
		f.Detached = false
		r.finishShell(c.ID, f)
	}()
}

// finishShell hands a user command's tool.finished to the host, unless the host stops: it writes nothing more then.
func (r *run) finishShell(cmd string, f event.ToolFinished) {
	end := adapterkit.Draft(event.KindToolFinished, f)
	end.Cmd = cmd
	select {
	case r.out <- end:
	case <-r.ctx.Done():
	}
}

// groupAlive reports whether any process of the group pgid still exists. Only ESRCH says none does: a process the
// adapter may not signal (EPERM) is still one.
func groupAlive(pgid int) bool {
	return !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// watchShell waits for the processes a user command left in its group pgid to end, or for a kill or ctx's end to
// end them (killGroup); it reports whether it killed them. The group is never signalled once a probe found it empty:
// its id may belong to another group by then.
func watchShell(ctx context.Context, pgid int, kill <-chan struct{}) bool {
	tick := time.NewTicker(shellProbe)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if !groupAlive(pgid) {
				return false
			}
		case <-kill:
			return killGroup(pgid)
		case <-ctx.Done():
			return killGroup(pgid)
		}
	}
}

// killGroup ends the processes left in a detached command's group: SIGTERM, up to shellGrace for them to go, SIGKILL.
// It reports false when the group was already gone, so nothing was killed.
func killGroup(pgid int) bool {
	if errors.Is(syscall.Kill(-pgid, syscall.SIGTERM), syscall.ESRCH) {
		return false
	}
	deadline := time.Now().Add(shellGrace)
	for time.Now().Before(deadline) {
		time.Sleep(shellGraceProbe)
		if !groupAlive(pgid) {
			return true
		}
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	return true
}

// withShellContext is a message.send whose text begins with the context of the user commands that finished since
// the last message; the command itself when none did or it does not read. The context taken is kept in sentShell
// until Claude Code shows it got the message (sentShellReached), so a message that never ran gives it back.
func (r *run) withShellContext(c event.Command) event.Command {
	var m event.MessageSend
	if json.Unmarshal(c.Data, &m) != nil {
		return c
	}
	pending := r.shells.take()
	if pending.empty() {
		return c
	}
	m.Text = pending.text() + "\n\n" + m.Text
	out, err := event.NewCommand(c.ID, c.Session, c.Kind, m)
	if err != nil {
		r.shells.restore(pending)
		return c
	}
	r.sentShell = pending
	return out
}

// sentShellReached takes a draft of the sidecar's during the turn. Only work on the message proves Claude Code took
// it, context included: the agent's text or thinking, a tool call of the agent's, or the query's session.started.
// A background task's passthrough, a turn.started announcement or a user's own tool row prove nothing. A turn.ended
// before any proof that did not complete (refused, failed, interrupted before it began) gives the context back
// for the next message.
func (r *run) sentShellReached(d event.EventDraft) {
	if r.sentShell.empty() {
		return
	}
	switch d.Kind {
	case event.KindAssistantText, event.KindAssistantTextDelta, event.KindAssistantThinking, event.KindSessionStarted:
	case event.KindToolStarted:
		var t event.ToolStarted
		if json.Unmarshal(d.Data, &t) != nil || t.Origin == event.ToolOriginUser {
			return
		}
	case event.KindTurnEnded:
		var t event.TurnEnded
		if json.Unmarshal(d.Data, &t) != nil || t.Outcome != event.TurnOutcomeCompleted {
			r.shells.restore(r.sentShell)
		}
	default:
		return
	}
	r.sentShell = shellCtx{}
}

// sentShellLost gives the context of a message the sidecar never took back for the next message.
func (r *run) sentShellLost() {
	r.shells.restore(r.sentShell)
	r.sentShell = shellCtx{}
}

// shellContext is one finished command as Claude Code's own bash mode hands it to the model.
func shellContext(command string, res shellResult) string {
	stdout, _ := adapterkit.CutHeadTail(res.stdout, adapterkit.Cap)
	stderr, _ := adapterkit.CutHeadTail(res.stderr, adapterkit.Cap)
	if res.killed {
		if stderr != "" && !strings.HasSuffix(stderr, "\n") {
			stderr += "\n"
		}
		stderr += shellKilled
	}
	return "<bash-input>" + command + "</bash-input>\n<bash-stdout>" + stdout + "</bash-stdout><bash-stderr>" +
		stderr + "</bash-stderr>"
}

// merged is what the tool row shows: stdout, then stderr.
func merged(stdout, stderr string) string {
	if stdout == "" || stderr == "" || strings.HasSuffix(stdout, "\n") {
		return stdout + stderr
	}
	return stdout + "\n" + stderr
}

// shellEnv is the user command's environment: the sidecar's without any Claude credential (the user's shell must
// not see the session's token), SHELL set to the shell it runs in.
func shellEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case OAuthTokenVar, APIKeyVar, MCPTokenVar, "SHELL":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "SHELL="+shellPath)
}

// runShell runs command in the agent's directory in its own process group, its stdin empty, to its end, the time
// limit, a kill or ctx's end; it returns the output and the exit status (128 + the signal that ended it). err is set
// only when the command did not start. A command that exits on its own leaves its process group alone: what it
// started in the background (`server &`) is what the user asked for and runs on; the result says so (detached) and
// the caller watches the group. Only a kill, the time limit or ctx's end signals the group here.
func (a *Adapter) runShell(ctx context.Context, command string, kill <-chan struct{}) (shellResult, error) {
	cmd := exec.Command(shellPath, "-c", command) //nolint:gosec // the owner's own command, run as the agent user
	cmd.Dir, cmd.Env = a.cfg.Dir, shellEnv(a.cfg.Env)
	cmd.Stdin = nil // /dev/null
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The adapter owns the pipes: Wait returns when the shell exits, and what the command left in the background keeps
	// writing into pipes still read (never EPIPE) until its output is collected for the final row.
	out, err := newShellOutput()
	if err != nil {
		return shellResult{}, err
	}
	cmd.Stdout, cmd.Stderr = out.wOut, out.wErr
	if err := cmd.Start(); err != nil {
		out.abort()
		return shellResult{}, err
	}
	out.started()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	pgid := cmd.Process.Pid
	limit := time.NewTimer(a.cfg.ShellTimeout)
	defer limit.Stop()
	var res shellResult
	var werr error
	// end is a kill, the limit or ctx's end; a command that exited by then ended on its own: no signal goes to its
	// group here (what it left in the background is detached; the caller's watch takes the kill or ctx's end).
	// The process may also have exited while Wait still reaps it: then the signal meets an empty group and the exit
	// status shows no signal, so only a death by signal after the stop counts as killed.
	stopped := false
	end := func() error {
		select {
		case err := <-exited:
			return err
		default:
		}
		stopped = true
		return endShell(pgid, exited)
	}
	select {
	case werr = <-exited:
	case <-limit.C:
		werr = end()
	case <-kill:
		werr = end()
	case <-ctx.Done():
		werr = end()
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.As(werr, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.code = 128 + int(ws.Signal())
			res.killed = stopped
		} else {
			res.code = ee.ExitCode()
		}
	default:
		res.code = -1
	}
	// A command that ended on its own may have left processes in its group; a stopped one had its group killed.
	res.pgid = pgid
	res.detached = !stopped && groupAlive(pgid)
	switch {
	case res.detached:
		// The output so far, once the drains caught up: they go on until the caller's watch ends (res.out.close).
		res.out = out
		out.settle()
		out.collect(&res)
	case stopped:
		out.close(shellDrainWait, &res)
	default:
		// The group is empty; a process that left it (setsid) may still hold the pipes: bounded, then cut off.
		out.close(shellIOWait, &res)
	}
	return res, nil
}

// shellOutput is a user command's stdout and stderr: pipes the adapter owns, each drained into a headTail by its own
// goroutine until EOF or until close cuts it off.
type shellOutput struct {
	stdout, stderr *headTail
	rOut, rErr     *os.File
	wOut, wErr     *os.File
	drained        chan struct{} // closed once both drains returned
	// outEmpty and errEmpty get a token when that stream's drain emptied its pipe for settle, and are closed when the
	// drain returned. Only the drain sends on them.
	outEmpty, errEmpty chan struct{}
}

// newShellOutput makes the two pipes.
func newShellOutput() (*shellOutput, error) {
	rOut, wOut, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		_, _ = rOut.Close(), wOut.Close()
		return nil, err
	}
	return &shellOutput{stdout: &headTail{max: adapterkit.Cap}, stderr: &headTail{max: adapterkit.Cap},
		rOut: rOut, rErr: rErr, wOut: wOut, wErr: wErr, drained: make(chan struct{}),
		outEmpty: make(chan struct{}, 1), errEmpty: make(chan struct{}, 1)}, nil
}

// abort closes all four ends of a command that did not start.
func (o *shellOutput) abort() {
	_, _, _, _ = o.rOut.Close(), o.wOut.Close(), o.rErr.Close(), o.wErr.Close()
}

// started closes the adapter's copies of the write ends (the command has its own: EOF comes when the last process
// holding them closes them) and starts the drains.
func (o *shellOutput) started() {
	_, _ = o.wOut.Close(), o.wErr.Close()
	var wg sync.WaitGroup
	wg.Add(2)
	drain := func(dst *headTail, src *os.File, empty chan struct{}) {
		defer wg.Done()
		defer close(empty) // at EOF the pipe stays empty
		buf := make([]byte, 32*1024)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				_, _ = dst.Write(buf[:n])
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				// settle's wake-up, everything read so far is in dst.
				if !emptyPipe(dst, src, buf) {
					return
				}
				signalEmpty(empty)
				continue
			}
			if err != nil {
				return
			}
		}
	}
	go drain(o.stdout, o.rOut, o.outEmpty)
	go drain(o.stderr, o.rErr, o.errEmpty)
	go func() {
		wg.Wait()
		close(o.drained)
	}()
}

// collect puts the output read so far into res.
func (o *shellOutput) collect(res *shellResult) {
	var outCut, errCut bool
	res.stdout, outCut = o.stdout.snapshot()
	res.stderr, errCut = o.stderr.snapshot()
	res.truncated = outCut || errCut
}

// settle waits until the drains have copied what the exited command left in the pipes, and what a helper that
// outlives the shell by a moment (`make > >(tee build.log) 2>&1`) still writes: it empties the pipes every shellQuiet
// until a round brought nothing new, both streams ended, or shellSettle passed. That limit starts once the pipes were
// emptied first: a drain that a busy machine runs late does not use it up.
func (o *shellOutput) settle() {
	o.emptyPipes()
	end := time.Now().Add(shellSettle)
	for {
		seen := o.written()
		select {
		case <-o.drained:
			return
		case <-time.After(shellQuiet):
		}
		o.emptyPipes()
		if o.written() == seen || !time.Now().Before(end) {
			return
		}
	}
}

// written is how many bytes the drains have read so far.
func (o *shellOutput) written() int64 { return o.stdout.written() + o.stderr.written() }

// emptyPipes waits until the drains have copied what is in the pipes: an expired read deadline wakes each drain, which
// then empties its pipe (emptyPipe) and says so; one at EOF has closed its channel. The wait has no limit of its own,
// as a busy machine may run a drain late; emptyPipe never blocks and is bounded.
func (o *shellOutput) emptyPipes() {
	now := time.Now()
	if o.rOut.SetReadDeadline(now) == nil {
		<-o.outEmpty
	}
	if o.rErr.SetReadDeadline(now) == nil {
		<-o.errEmpty
	}
}

// emptyPipe clears src's read deadline and reads src into dst without waiting: until a read finds the pipe empty, or
// after shellSettle once it read all the pipe can have held at the start (true), or until src ends or fails (false).
// Only the drain reads src, so nothing read is still in flight then.
func emptyPipe(dst *headTail, src *os.File, buf []byte) bool {
	if src.SetReadDeadline(time.Time{}) != nil {
		return false
	}
	rc, err := src.SyscallConn()
	if err != nil {
		return false
	}
	start, total := time.Now(), 0
	for total < shellPipe || time.Since(start) < shellSettle {
		var n int
		var rerr error
		if err := rc.Read(func(fd uintptr) bool {
			n, rerr = syscall.Read(int(fd), buf)
			return true
		}); err != nil {
			return false
		}
		switch {
		case errors.Is(rerr, syscall.EAGAIN):
			return true
		case errors.Is(rerr, syscall.EINTR):
		case rerr != nil, n <= 0:
			return false
		default:
			_, _ = dst.Write(buf[:n])
			total += n
		}
	}
	return true
}

// signalEmpty hands settle a token on empty unless one is already waiting.
func signalEmpty(empty chan struct{}) {
	select {
	case empty <- struct{}{}:
	default:
	}
}

// close waits up to wait for both streams to reach EOF, then closes the read ends (which ends the drains; a process
// still writing then gets EPIPE, it left the group and is not tracked), waits for the drains and puts the full output
// into res.
func (o *shellOutput) close(wait time.Duration, res *shellResult) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-o.drained:
	case <-t.C:
	}
	_, _ = o.rOut.Close(), o.rErr.Close()
	<-o.drained
	o.collect(res)
}

// endShell ends a user command's process group: SIGTERM, shellGrace, SIGKILL; it returns the command's wait result.
func endShell(pgid int, exited <-chan error) error {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case err := <-exited:
		_ = syscall.Kill(-pgid, syscall.SIGKILL) // whatever of the group is left
		return err
	case <-time.After(shellGrace):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return <-exited
	}
}

// headTail keeps the first and the last max bytes written to it; cut is set once bytes between them were dropped.
type headTail struct {
	mu   sync.Mutex
	max  int
	head []byte
	tail []byte
	cut  bool
	n    int64 // bytes written, dropped ones included
}

// written is how many bytes were written, dropped ones included: the capped buffers alone do not show growth.
func (w *headTail) written() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

func (w *headTail) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	w.n += int64(n)
	if room := w.max - len(w.head); room > 0 {
		k := min(room, len(b))
		w.head = append(w.head, b[:k]...)
		b = b[k:]
	}
	if len(b) == 0 {
		return n, nil
	}
	w.tail = append(w.tail, b...)
	if over := len(w.tail) - w.max; over > 0 {
		w.tail = append(w.tail[:0], w.tail[over:]...)
		w.cut = true
	}
	return n, nil
}

// snapshot is head and tail, the cut mark between them when bytes were dropped, and whether they were: one read
// under the lock, as the drain may write meanwhile.
func (w *headTail) snapshot() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut {
		return strings.ToValidUTF8(string(w.head)+adapterkit.CutMark+string(w.tail), ""), true
	}
	return string(w.head) + string(w.tail), false
}
