package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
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
	// shellIOWait bounds the wait for the output of a command that exited while a process it left behind still
	// holds its stdout or stderr.
	shellIOWait = 5 * time.Second
	// shellPath runs every user command; SHELL says the same to what it starts.
	shellPath = "/bin/bash"
	// shellKilled ends the stderr Claude Code hears for a command that did not run to its end.
	shellKilled = "Command was killed"
)

// shells are the run's user commands: the running ones by runId, and the context of the finished ones that the
// next message.send carries to Claude Code. The commands' goroutines and the Run loop share them.
type shells struct {
	mu      sync.Mutex
	running map[string]chan struct{} // closed to kill the run
	pending []string
	wg      sync.WaitGroup
}

// killAll ends every running user command; each reports its own end.
func (s *shells) killAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, kill := range s.running {
		close(kill)
		delete(s.running, id)
	}
}

// take returns the pending context and forgets it; "" when none.
func (s *shells) take() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := strings.Join(s.pending, "\n")
	s.pending = nil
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
		sh.mu.Lock()
		delete(sh.running, p.RunID)
		sh.pending = append(sh.pending, shellContext(p.Command, res))
		sh.mu.Unlock()
		end := adapterkit.Draft(event.KindToolFinished, f)
		end.Cmd = c.ID
		select {
		case r.out <- end:
		case <-r.ctx.Done(): // the host stops: it writes nothing more
		}
	}()
}

// withShellContext is a message.send whose text begins with the context of the user commands that finished since
// the last message; the command itself when none did or it does not read.
func (r *run) withShellContext(c event.Command) event.Command {
	var m event.MessageSend
	if json.Unmarshal(c.Data, &m) != nil {
		return c
	}
	pending := r.shells.take()
	if pending == "" {
		return c
	}
	m.Text = pending + "\n\n" + m.Text
	out, err := event.NewCommand(c.ID, c.Session, c.Kind, m)
	if err != nil {
		return c
	}
	return out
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
// only when the command did not start.
func (a *Adapter) runShell(ctx context.Context, command string, kill <-chan struct{}) (shellResult, error) {
	cmd := exec.Command(shellPath, "-c", command) //nolint:gosec // the owner's own command, run as the agent user
	cmd.Dir, cmd.Env = a.cfg.Dir, shellEnv(a.cfg.Env)
	cmd.Stdin = nil // /dev/null
	stdout, stderr := &headTail{max: adapterkit.Cap}, &headTail{max: adapterkit.Cap}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A process the command left behind may hold the output open: Wait returns after this much once the command
	// exited.
	cmd.WaitDelay = shellIOWait
	if err := cmd.Start(); err != nil {
		return shellResult{}, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	pgid := cmd.Process.Pid
	limit := time.NewTimer(a.cfg.ShellTimeout)
	defer limit.Stop()
	var res shellResult
	var werr error
	select {
	case werr = <-exited:
	case <-limit.C:
		res.killed = true
		werr = endShell(pgid, exited)
	case <-kill:
		res.killed = true
		werr = endShell(pgid, exited)
	case <-ctx.Done():
		res.killed = true
		werr = endShell(pgid, exited)
	}
	res.stdout, res.stderr = stdout.String(), stderr.String()
	res.truncated = stdout.cut || stderr.cut
	var ee *exec.ExitError
	switch {
	case werr == nil, errors.Is(werr, exec.ErrWaitDelay):
	case errors.As(werr, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.code = 128 + int(ws.Signal())
		} else {
			res.code = ee.ExitCode()
		}
	default:
		res.code = -1
	}
	return res, nil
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
}

func (w *headTail) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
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

// String is head and tail, the cut mark between them when bytes were dropped.
func (w *headTail) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut {
		return strings.ToValidUTF8(string(w.head)+adapterkit.CutMark+string(w.tail), "")
	}
	return string(w.head) + string(w.tail)
}
