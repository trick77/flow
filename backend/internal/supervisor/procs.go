package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/layout"
)

// An archived OpenCode session's processes outlive it: opencode serve runs every session's commands in its own unit
// (layout.OpenCodeUnit), so a background server or a `setsid` child an agent started stays in that unit's cgroup,
// with the session's worktree as its cwd, after serve deleted the session. A Claude session's own processes end with
// its host unit. Processes (and containers) are found by the archived session's own directory, so what an OpenCode
// session that works in another one (WorkIn) leaves in that shared directory stays until the other's archive: every
// archive looks, whatever its provider.

// procKill is how killOpenCodeProcs finds and signals processes: the cgroup v2 mount, the /proc mount, the signal
// and how long a process has to go after SIGTERM (poll: how often that is checked); readFile reads a cgroup.procs
// (nil: os.ReadFile). Replaced by tests.
type procKill struct {
	cgroupRoot string
	procRoot   string
	signal     func(pid int, sig syscall.Signal) error
	readFile   func(name string) ([]byte, error)
	grace      time.Duration
	poll       time.Duration
}

func defaultProcKill() procKill {
	return procKill{cgroupRoot: "/sys/fs/cgroup", procRoot: "/proc", signal: syscall.Kill, readFile: os.ReadFile,
		grace: 2 * time.Second, poll: 50 * time.Millisecond}
}

// killRounds bounds how often killOpenCodeProcs lists and kills again while new processes keep appearing.
const killRounds = 10

// killOpenCodeProcs ends every process of opencode serve's cgroup tree (layout.OpenCodeUnit) whose cwd is one of
// sessionDirs (sandbox-absolute forms of the session directory, sessionDirs) or lies below one, never serve's main
// process: SIGTERM, up to procKill.grace to go, then SIGKILL for what is left; one that appears meanwhile is ended too.
// Only processes still in that cgroup tree are ever signalled. Serve without a cgroup has nothing to end; a process
// gone meanwhile counts as ended. A signal that fails does not spare the others: the failures come back joined after
// the SIGKILL pass.
func (s *Supervisor) killOpenCodeProcs(ctx context.Context, sessionDirs []string) error {
	if len(sessionDirs) == 0 {
		return errors.New("refusing to end processes: no session directory")
	}
	dirs := make([]string, 0, len(sessionDirs))
	for _, d := range sessionDirs {
		dir := path.Clean(s.p(d))
		if !path.IsAbs(dir) || dir == "/" {
			return fmt.Errorf("refusing to end processes below %q", d)
		}
		dirs = append(dirs, dir)
	}
	unit := layout.OpenCodeUnit
	cg := filepath.Join(s.procs.cgroupRoot, "system.slice", unit)
	pids, err := s.sessionProcs(cg, dirs, 0)
	if err != nil || len(pids) == 0 {
		return err
	}
	// The main process is serve itself, whatever its cwd: only systemd knows which one it is.
	main, err := s.openCodeMainPID(ctx)
	if err != nil {
		return err
	}
	if pids, err = s.sessionProcs(cg, dirs, main); err != nil || len(pids) == 0 {
		return err
	}
	var errs []error
	// send signals those of pids not in sent yet, adds them to it and returns them.
	send := func(sig syscall.Signal, sent map[int]bool) []int {
		var fresh []int
		for _, pid := range pids {
			if sent[pid] {
				continue
			}
			sent[pid] = true
			fresh = append(fresh, pid)
			if err := s.signalProc(pid, sig); err != nil {
				errs = append(errs, err)
			}
		}
		return fresh
	}
	termed, killed := map[int]bool{}, map[int]bool{}
	deadline := time.Now().Add(s.procs.grace)
	for {
		if fresh := send(syscall.SIGTERM, termed); len(fresh) > 0 {
			s.areaLog("archive").Info("ending the session's processes", "unit", unit, "dir", sessionDirs[0],
				"pids", fresh)
		}
		if pids, err = s.sessionProcs(cg, dirs, main); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if len(pids) == 0 {
			return errors.Join(errs...)
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case <-time.After(s.procs.poll):
		}
	}
	// A process with SIGKILL pending forks no more: a listing without a new one is complete.
	for range killRounds {
		fresh := send(syscall.SIGKILL, killed)
		if len(fresh) == 0 {
			return errors.Join(errs...)
		}
		s.areaLog("archive").Warn("killed the session's processes left after SIGTERM", "unit", unit,
			"dir", sessionDirs[0], "pids", fresh)
		if pids, err = s.sessionProcs(cg, dirs, main); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	if slices.ContainsFunc(pids, func(p int) bool { return !killed[p] }) {
		errs = append(errs, fmt.Errorf("new processes keep appearing below %s", sessionDirs[0]))
	}
	return errors.Join(errs...)
}

// signalProc sends sig to pid; a process already gone is no error.
func (s *Supervisor) signalProc(pid int, sig syscall.Signal) error {
	if err := s.procs.signal(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %v to %d: %w", sig, pid, err)
	}
	return nil
}

// sessionProcs lists the processes of the cgroup tree cg whose cwd is one of dirs or lies below one, main left out
// (0: none).
func (s *Supervisor) sessionProcs(cg string, dirs []string, main int) ([]int, error) {
	pids, err := s.cgroupPids(cg)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, pid := range pids {
		if pid <= 1 || pid == main {
			continue
		}
		cwd, err := os.Readlink(filepath.Join(s.procs.procRoot, strconv.Itoa(pid), "cwd"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // gone meanwhile
		}
		if err != nil {
			return nil, err
		}
		// A cwd removed under the process reads as "<path> (deleted)".
		cwd = strings.TrimSuffix(cwd, " (deleted)")
		if slices.ContainsFunc(dirs, func(d string) bool { return pathAtOrBelow(cwd, d) }) && !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	return out, nil
}

// cgroupPids reads the cgroup.procs of cg and of every cgroup below it; a cgroup that does not exist (the unit is not
// running) or goes meanwhile has none. A threaded sub-cgroup refuses cgroup.procs (EOPNOTSUPP; EINVAL on some
// kernels): its processes are listed by the domain cgroup above it, so it is skipped. cg's own file stays strict.
func (s *Supervisor) cgroupPids(cg string) ([]int, error) {
	read := s.procs.readFile
	if read == nil {
		read = os.ReadFile
	}
	var pids []int
	err := filepath.WalkDir(cg, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			return nil
		}
		b, err := read(filepath.Join(p, "cgroup.procs"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV) {
			return nil
		}
		if p != cg && (errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL)) {
			s.o.Log.Debug("cgroup.procs not readable: skipped", "cgroup", p, logging.Err(err))
			return nil
		}
		if err != nil {
			return err
		}
		for f := range strings.FieldsSeq(string(b)) {
			pid, err := strconv.Atoi(f)
			if err != nil {
				return fmt.Errorf("%s/cgroup.procs: %q", p, f)
			}
			pids = append(pids, pid)
		}
		return nil
	})
	return pids, err
}

// openCodeMainPID is opencode serve's main process as systemd knows it; 0 when it has none.
func (s *Supervisor) openCodeMainPID(ctx context.Context) (int, error) {
	unit := layout.OpenCodeUnit
	if s.o.Run == nil {
		return 0, errors.New("no runner to ask systemd for the main process")
	}
	out, err := s.o.Run.Run(ctx, Cmd{Name: "systemctl", Args: []string{"show", "-p", "MainPID", "--value", unit}})
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid < 0 {
		return 0, fmt.Errorf("main process of %s: %q", unit, strings.TrimSpace(string(out)))
	}
	return pid, nil
}
