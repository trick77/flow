package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/gitdiff"
	"github.com/trick77/flow/internal/layout"
)

// Runner runs a short command and returns its combined output; AsAgent runs it as layout.AgentUser when flowd is
// root (git in the work tree: files the agent edits must be its own).
type Runner interface {
	Run(ctx context.Context, c Cmd) ([]byte, error)
}

// Cmd is one command for a Runner.
type Cmd struct {
	Name    string
	Args    []string
	Dir     string
	AsAgent bool
	Env     []string
	// Limit, when set, bounds the output kept: stdout only (stderr goes into the error), at most Limit+1 bytes, so
	// a caller sees it was cut by a result longer than Limit. The command still runs to its end.
	Limit int
	// Tail, with Limit, keeps the output's last Limit+1 bytes instead of its first.
	Tail bool
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= w.max {
		w.buf = append(w.buf[:0], p[len(p)-w.max:]...)
		return n, nil
	}
	if over := len(w.buf) + len(p) - w.max; over > 0 {
		w.buf = append(w.buf[:0], w.buf[over:]...)
	}
	w.buf = append(w.buf, p...)
	return n, nil
}

// ExecRunner is the Runner on the real machine. AgentEnv, when set, adds to every AsAgent command what it needs to
// reach the agent's rootless Docker daemon (New sets it to agentDockerEnv); a command run as root gets none of it.
type ExecRunner struct {
	AgentEnv func() []string
	// GitEnv, when set, adds to every git command what reaches Flow's egress proxy (New sets it to gitProxyEnv);
	// nothing else gets it, Docker least of all.
	GitEnv func() []string
}

// unprivileged makes flowd act as if it were not root. Tests only: run as root they cannot let the agent user
// into their root-owned directories.
var unprivileged atomic.Bool

// asRoot reports whether flowd runs as root: only then does it start the agent's work as the agent user and chown
// what it creates for it.
func asRoot() bool { return !unprivileged.Load() && os.Geteuid() == 0 }

// agentFileUID is the uid the agent's files carry: the agent's when flowd chowns them to it, else flowd's own.
func agentFileUID() int {
	if asRoot() {
		return layout.AgentUID
	}
	return os.Geteuid()
}

// agentCredential is the credential of the agent user with the given supplementary groups.
func agentCredential(groups []uint32) *syscall.Credential {
	return &syscall.Credential{Uid: layout.AgentUID, Gid: layout.AgentGID, Groups: groups}
}

// cancelGrace is how long a cancelled command's processes get after SIGTERM before SIGKILL: git removes its lock
// files on the first, never on the second, and a lock left behind fails every later call.
const cancelGrace = 5 * time.Second

// cancelGroup starts cmd in its own process group and ends the whole group when its context ends (SIGTERM,
// cancelGrace, SIGKILL): a child that outlives it (git-remote-https) holds the output pipe open, and with it the
// caller's wait and lock.
func cancelGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		group := -cmd.Process.Pid
		if err := syscall.Kill(group, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else if err != nil {
			return err
		}
		for kill := time.Now().Add(cancelGrace); time.Now().Before(kill); time.Sleep(10 * time.Millisecond) {
			if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
				return nil
			}
		}
		_ = syscall.Kill(group, syscall.SIGKILL)
		return nil
	}
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, c Cmd) ([]byte, error) {
	// The names are flowd's own (git, systemd-run, systemctl); arguments are validated names and paths.
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) //nolint:gosec // see above
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	if c.AsAgent && r.AgentEnv != nil {
		cmd.Env = append(cmd.Env, r.AgentEnv()...)
	}
	if c.Name == "git" && r.GitEnv != nil {
		cmd.Env = append(cmd.Env, r.GitEnv()...)
	}
	if c.AsAgent && asRoot() {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: agentCredential(nil)}
		cmd.Env = append(cmd.Env, "HOME="+layout.Home, "USER="+layout.AgentUser)
	}
	cancelGroup(cmd)
	if c.Limit > 0 {
		head, tail, errOut := gitdiff.NewCapped(c.Limit+1), &tailWriter{max: c.Limit + 1}, gitdiff.NewCapped(4<<10)
		out := head.Bytes
		cmd.Stdout, cmd.Stderr = head, errOut
		if c.Tail {
			out = func() []byte { return tail.buf }
			cmd.Stdout = tail
		}
		if err := cmd.Run(); err != nil {
			return out(), fmt.Errorf("%s %s: %w: %s", c.Name, strings.Join(c.Args, " "), err,
				strings.TrimSpace(errOut.String()))
		}
		return out(), nil
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s %s: %w: %s", c.Name, strings.Join(c.Args, " "), err,
			strings.TrimSpace(out.String()))
	}
	return out.Bytes(), nil
}

// Units manages the transient systemd units flowd starts. No unit is flowd's child: they outlive its restarts.
type Units interface {
	// Start runs argv as a transient service unit of the agent user with the given systemd properties.
	Start(ctx context.Context, unit string, argv []string, props []string) error
	// StartRoot is Start for a unit that runs as root: a job's runner, which owns the job's log and result and runs
	// the job's command as the agent user itself.
	StartRoot(ctx context.Context, unit string, argv []string, props []string) error
	State(ctx context.Context, unit string) (flowdproto.UnitState, error)
	// List names the loaded units matching a glob such as flow-session-*.
	List(ctx context.Context, glob string) ([]string, error)
	Stop(ctx context.Context, unit string) error
}

// Systemd is Units through systemd-run and systemctl.
type Systemd struct{ Run Runner }

// Start implements Units: a service (not a scope, so it is nobody's child), collected after it ends, never
// restarted by systemd (flowd restarts hosts on the next message, with resume), swap off. OOMPolicy=continue:
// systemd's default for services (stop) ends the whole unit when the kernel kills one of its processes at
// MemoryMax (measured, systemd 257: "Failed with result 'oom-kill'"), so an agent's oversized build would take its
// session host down with it; with continue only that process dies and the host reports the failed command.
func (s Systemd) Start(ctx context.Context, unit string, argv []string, props []string) error {
	return s.start(ctx, unit, argv, props, []string{"--uid=" + strconv.Itoa(layout.AgentUID),
		"--gid=" + strconv.Itoa(layout.AgentGID)})
}

// StartRoot implements Units: as Start, without the agent user.
func (s Systemd) StartRoot(ctx context.Context, unit string, argv []string, props []string) error {
	return s.start(ctx, unit, argv, props, nil)
}

func (s Systemd) start(ctx context.Context, unit string, argv, props, user []string) error {
	args := append([]string{"--unit=" + unit}, user...)
	args = append(args, "--collect", "--service-type=exec", "--quiet", "-p", "Restart=no", "-p", "MemorySwapMax=0",
		"-p", "OOMPolicy=continue", "--setenv=HOME="+layout.Home)
	for _, p := range props {
		args = append(args, "-p", p)
	}
	args = append(append(args, "--"), argv...)
	_, err := s.Run.Run(ctx, Cmd{Name: "systemd-run", Args: args})
	return err
}

// State implements Units.
func (s Systemd) State(ctx context.Context, unit string) (flowdproto.UnitState, error) {
	out, err := s.Run.Run(ctx, Cmd{Name: "systemctl", Args: []string{"show", "-p", "ActiveState,LoadState", unit}})
	if err != nil {
		return "", err
	}
	var active, load string
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "ActiveState":
			active = v
		case "LoadState":
			load = v
		}
	}
	switch {
	case load == "not-found":
		return flowdproto.UnitMissing, nil
	case active == "active", active == "reloading":
		return flowdproto.UnitActive, nil
	case active == "activating":
		return flowdproto.UnitActivating, nil
	case active == "failed":
		return flowdproto.UnitFailed, nil
	}
	return flowdproto.UnitInactive, nil
}

// List implements Units.
func (s Systemd) List(ctx context.Context, glob string) ([]string, error) {
	out, err := s.Run.Run(ctx, Cmd{Name: "systemctl", Args: []string{"list-units", "--all", "--plain", "--no-legend",
		"--type=service", glob}})
	if err != nil {
		return nil, err
	}
	var units []string
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) > 0 {
			units = append(units, f[0])
		}
	}
	return units, nil
}

// Stop implements Units.
// A unit that is not loaded (never started, or collected after it ended) is stopped already.
func (s Systemd) Stop(ctx context.Context, unit string) error {
	_, err := s.Run.Run(ctx, Cmd{Name: "systemctl", Args: []string{"stop", unit}})
	if err != nil && strings.Contains(err.Error(), "not loaded") {
		return nil
	}
	return err
}
