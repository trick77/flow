package config

import (
	"fmt"

	"github.com/trick77/ship/kit/env"
)

// Resource defaults. One project's full check (loom's make check) peaks at about 4 GiB in its sandbox, page cache
// included, with about 2.4 GiB anonymous; an idle sandbox with Docker running holds about 108 MiB (measured in the
// image lab).
const (
	// DefaultSandboxCPUs: no CPU count, a build may use all of the host's threads but the reserved ones (measured: a
	// race-enabled Go test run held exactly the 3-core session quota for about 10 min). The memory and tasks bounds
	// stay.
	DefaultSandboxCPUs = 0
	// DefaultSandboxReservedCPUs: with no CPU count, the sandbox is pinned off the host's lowest thread, so the
	// server, incusd and sshd keep one however much the sandbox builds.
	DefaultSandboxReservedCPUs = 1
	// DefaultSessionTasks bounds the threads and processes of one session (agent, its builds, test binaries,
	// browsers): far above a race-enabled Go build or a Playwright run, low enough to stop a fork bomb before the
	// sandbox's own units (flowd, terminals, other sessions) starve.
	DefaultSessionTasks = 4096
	// DefaultSandboxProcesses bounds the one sandbox's processes as a whole: units have their TasksMax, but a
	// `docker run` from a session lands in the inner docker.service, which has none, or on a rootless image in the
	// agent's user slice, whose TasksMax the image lifts: this limit caps both. Without it a loop in an inner
	// container reached 10'678 processes in 12 s, still growing (measured on Incus 6.0.4); this ends it at room for
	// eight sessions at DefaultSessionTasks.
	DefaultSandboxProcesses = 8 * DefaultSessionTasks
	// DefaultSandboxMemoryReserveMiB is the host RAM kept out of the one sandbox: Flow, Traefik and the host.
	DefaultSandboxMemoryReserveMiB = 4 << 10
	// MinSandboxMemoryMiB is the least the one sandbox may get: a guard against a reserve that leaves the sandbox
	// next to nothing, not a sizing.
	MinSandboxMemoryMiB = 2 << 10
)

// retiredMemory are the per-sandbox memory settings of the sandbox-per-project era, refused at start: one sandbox
// sized from host RAM has no fixed limit and nothing to admit.
var retiredMemory = []string{"BACKEND_SANDBOX_MEMORY_MIB", "BACKEND_SANDBOX_MEMORY_TOTAL_MIB",
	"BACKEND_SANDBOX_MEMORY_HEADROOM_MIB"}

// refuseRetiredMemory fails the start for each retired memory setting that is set, naming the replacement.
func refuseRetiredMemory(r *env.Reader) {
	for _, name := range retiredMemory {
		if r.String(name, "") != "" {
			r.Fail("%s is no longer read: the sandbox gets the host's RAM less BACKEND_SANDBOX_MEMORY_RESERVE_MIB", name)
		}
	}
}

// loadSandboxMemoryReserve reads BACKEND_SANDBOX_MEMORY_RESERVE_MIB, the host RAM the one sandbox leaves to Flow,
// Traefik and the host, in MiB.
func loadSandboxMemoryReserve(r *env.Reader) int64 {
	mib := r.Int("BACKEND_SANDBOX_MEMORY_RESERVE_MIB", DefaultSandboxMemoryReserveMiB)
	if mib < 0 {
		r.Fail("BACKEND_SANDBOX_MEMORY_RESERVE_MIB: want 0 or more")
	}
	return int64(mib)
}

// SandboxMemoryFromHost is the one sandbox's memory limit in bytes: one sandbox holds all projects, so it gets the
// host's RAM less the reserve for Flow, Traefik and the host. A result under MinSandboxMemoryMiB is an error, never
// 0: Incus reads 0 as no limit, and an unbounded sandbox could starve the host.
func SandboxMemoryFromHost(hostBytes, reserveMiB int64) (int64, error) {
	if hostBytes <= 0 {
		return 0, fmt.Errorf("host memory unknown (%d bytes)", hostBytes)
	}
	if reserveMiB < 0 {
		return 0, fmt.Errorf("BACKEND_SANDBOX_MEMORY_RESERVE_MIB: %d, want 0 or more", reserveMiB)
	}
	limit := hostBytes - reserveMiB<<20
	if limit < MinSandboxMemoryMiB<<20 {
		return 0, fmt.Errorf("host RAM %d MiB less BACKEND_SANDBOX_MEMORY_RESERVE_MIB %d MiB leaves %d MiB for the "+
			"sandbox, want at least %d MiB", hostBytes>>20, reserveMiB, limit>>20, MinSandboxMemoryMiB)
	}
	return limit, nil
}

// sandboxProcessHeadroom is the room a sandbox process limit keeps above one session's TasksMax: flowd, systemd,
// dockerd, terminals and the other units keep room to run when one session hits its own cap.
const sandboxProcessHeadroom = 1024

// loadSandboxProcesses reads BACKEND_SANDBOX_PROCESSES, the sandbox's limits.processes (0: no limit). A limit is
// refused when one session could take every process the sandbox has and starve flowd: with sessions unbounded, or
// below the session's TasksMax plus sandboxProcessHeadroom.
func loadSandboxProcesses(r *env.Reader, sessionTasks int) int {
	n := r.Int("BACKEND_SANDBOX_PROCESSES", DefaultSandboxProcesses)
	switch {
	case n < 0:
		r.Fail("BACKEND_SANDBOX_PROCESSES: %d, want 0 (no limit) or more", n)
	case n == 0:
	case sessionTasks == 0:
		r.Fail("BACKEND_SANDBOX_PROCESSES needs BACKEND_SESSION_TASKS_MAX > 0: one unbounded session could starve flowd")
	case n < sessionTasks+sandboxProcessHeadroom:
		r.Fail("BACKEND_SANDBOX_PROCESSES: %d, below BACKEND_SESSION_TASKS_MAX %d plus %d headroom: one session could "+
			"starve flowd", n, sessionTasks, sandboxProcessHeadroom)
	}
	return n
}

// SessionLimits bound one session host unit and everything its agent runs. Zero leaves a bound unset.
type SessionLimits struct {
	// MemoryBytes is BACKEND_SESSION_MEMORY_MIB; with MemoryFromSandbox (unset) ForSandbox derives it.
	MemoryBytes       int64
	MemoryFromSandbox bool
	CPUPercent        int
	Tasks             int
}

// ForSandbox resolves the memory bound against the sandbox's limit, known only once the host's RAM is: unset, the
// sandbox's less 1 GiB (a full check plus Claude Code and the sidecar, and room left for flowd, Docker's daemon and
// a terminal; half on a small sandbox), so the session past its bound is what the kernel kills, never the sandbox.
// A set bound above the sandbox's is an error.
func (l SessionLimits) ForSandbox(sandboxMemory int64) (SessionLimits, error) {
	if l.MemoryFromSandbox {
		mib := sandboxMemory >> 20
		l.MemoryBytes, l.MemoryFromSandbox = max(mib-1024, mib/2)<<20, false
		return l, nil
	}
	if l.MemoryBytes > sandboxMemory {
		return l, fmt.Errorf("BACKEND_SESSION_MEMORY_MIB: %d MiB, above the sandbox's %d MiB", l.MemoryBytes>>20,
			sandboxMemory>>20)
	}
	return l, nil
}

// loadSessionLimits reads BACKEND_SESSION_MEMORY_MIB, _CPU_PERCENT and _TASKS_MAX. Memory unset follows the
// sandbox's limit (ForSandbox); CPU defaults to all but one of the sandbox's CPUs only when the sandbox has a CPU
// limit (none by default).
func loadSessionLimits(r *env.Reader, sandboxCPUs int) SessionLimits {
	defCPU := 0
	if sandboxCPUs > 0 {
		defCPU = max(sandboxCPUs-1, 1) * 100
	}
	l := SessionLimits{
		MemoryFromSandbox: r.String("BACKEND_SESSION_MEMORY_MIB", "") == "",
		CPUPercent:        r.Int("BACKEND_SESSION_CPU_PERCENT", defCPU),
		Tasks:             r.Int("BACKEND_SESSION_TASKS_MAX", DefaultSessionTasks),
	}
	if !l.MemoryFromSandbox {
		l.MemoryBytes = int64(r.Int("BACKEND_SESSION_MEMORY_MIB", 0)) << 20
		if l.MemoryBytes < 0 {
			r.Fail("BACKEND_SESSION_MEMORY_MIB: %d MiB, want 0 (no bound) or more; unset follows the sandbox",
				l.MemoryBytes>>20)
		}
	}
	switch {
	case l.CPUPercent < 0, sandboxCPUs > 0 && l.CPUPercent > sandboxCPUs*100:
		r.Fail("BACKEND_SESSION_CPU_PERCENT: %d, want 0 (unset) up to the sandbox's %d CPUs × 100", l.CPUPercent,
			sandboxCPUs)
	}
	if l.Tasks < 0 {
		r.Fail("BACKEND_SESSION_TASKS_MAX: %d, want 0 (unset) or more", l.Tasks)
	}
	if sandboxCPUs < 0 {
		r.Fail("BACKEND_SANDBOX_CPUS: want 0 (all of the host's threads but the reserved ones) or more")
	}
	return l
}
