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
)

// An archived OpenCode session's processes outlive it: opencode serve runs every session's commands in its own unit
// (layout.OpenCodeUnit), so a background server or a `setsid` child an agent started stays in that unit's cgroup,
// with the session's worktree as its cwd, after serve deleted the session. Claude sessions need none of this: their
// processes end with the session's host unit.

// procKill is how killUnitProcs finds and signals processes: the cgroup v2 mount, the /proc mount, the signal and
// how long a process has to go after SIGTERM (poll: how often that is checked). Replaced by tests.
type procKill struct {
	cgroupRoot string
	procRoot   string
	signal     func(pid int, sig syscall.Signal) error
	grace      time.Duration
	poll       time.Duration
}

func defaultProcKill() procKill {
	return procKill{cgroupRoot: "/sys/fs/cgroup", procRoot: "/proc", signal: syscall.Kill, grace: 2 * time.Second,
		poll: 50 * time.Millisecond}
}

// killUnitProcs ends every process of unit's cgroup tree whose cwd is sessionDir (a layout path) or lies below it,
// never the unit's main process: SIGTERM, up to procKill.grace to go, then SIGKILL for what is left. Only processes
// still in the unit's cgroup tree are ever signalled. A unit without a cgroup has nothing to end; a process gone
// meanwhile counts as ended.
func (s *Supervisor) killUnitProcs(ctx context.Context, unit, sessionDir string) error {
	dir := path.Clean(s.p(sessionDir))
	if !path.IsAbs(dir) || dir == "/" {
		return fmt.Errorf("refusing to end processes below %q", sessionDir)
	}
	if strings.ContainsAny(unit, "/\\") || unit == "" || unit == "." || unit == ".." {
		return fmt.Errorf("refusing unit %q", unit)
	}
	cg := filepath.Join(s.procs.cgroupRoot, "system.slice", unit)
	pids, err := s.sessionProcs(cg, dir, 0)
	if err != nil || len(pids) == 0 {
		return err
	}
	// The main process is serve itself, whatever its cwd: only systemd knows which one it is.
	main, err := s.unitMainPID(ctx, unit)
	if err != nil {
		return err
	}
	if pids, err = s.sessionProcs(cg, dir, main); err != nil || len(pids) == 0 {
		return err
	}
	for _, pid := range pids {
		if err := s.signalProc(pid, syscall.SIGTERM); err != nil {
			return err
		}
	}
	s.o.Log.Info("archive: ending the session's processes", "unit", unit, "dir", sessionDir, "pids", pids)
	deadline := time.Now().Add(s.procs.grace)
	for {
		left, err := s.sessionProcs(cg, dir, main)
		if err != nil {
			return err
		}
		pids = slices.DeleteFunc(pids, func(p int) bool { return !slices.Contains(left, p) })
		if len(pids) == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.procs.poll):
		}
	}
	for _, pid := range pids {
		if err := s.signalProc(pid, syscall.SIGKILL); err != nil {
			return err
		}
	}
	s.o.Log.Warn("archive: killed the session's processes that ignored SIGTERM", "unit", unit, "dir", sessionDir,
		"pids", pids)
	return nil
}

// signalProc sends sig to pid; a process already gone is no error.
func (s *Supervisor) signalProc(pid int, sig syscall.Signal) error {
	if err := s.procs.signal(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %v to %d: %w", sig, pid, err)
	}
	return nil
}

// sessionProcs lists the processes of the cgroup tree cg whose cwd is dir or lies below it, main left out (0: none).
func (s *Supervisor) sessionProcs(cg, dir string, main int) ([]int, error) {
	pids, err := cgroupPids(cg)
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
		if pathAtOrBelow(strings.TrimSuffix(cwd, " (deleted)"), dir) && !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	return out, nil
}

// cgroupPids reads the cgroup.procs of cg and of every cgroup below it; a cgroup that does not exist (the unit is not
// running) or goes meanwhile has none.
func cgroupPids(cg string) ([]int, error) {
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
		b, err := os.ReadFile(filepath.Join(p, "cgroup.procs")) //nolint:gosec // below the fixed cgroup mount
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV) {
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

// unitMainPID is unit's main process as systemd knows it; 0 when it has none.
func (s *Supervisor) unitMainPID(ctx context.Context, unit string) (int, error) {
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
