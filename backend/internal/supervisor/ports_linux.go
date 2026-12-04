//go:build linux

package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
)

// scanListeners reads the listening sockets from /proc and attributes each to its session (portScan).
func (s *Supervisor) scanListeners(ctx context.Context) ([]flowdproto.Listener, error) {
	p := s.newPortScan()
	p.sockets, p.owners, p.proc = procSockets, procOwners, procInfoOf
	return p.listeners(ctx)
}

// procSockets lists the listening sockets of /proc/net/tcp and tcp6 (absent without IPv6).
func procSockets() ([]sock, error) {
	var out []sock
	for _, f := range []struct {
		name string
		v6   bool
	}{{"/proc/net/tcp", false}, {"/proc/net/tcp6", true}} {
		fh, err := os.Open(f.name)
		if err != nil {
			if f.v6 && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		socks, err := parseProcNetTCP(fh, f.v6)
		_ = fh.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, socks...)
	}
	return out, nil
}

// procOwners walks /proc/*/fd for the pids holding the sockets; a process gone or unreadable is skipped.
func procOwners(inodes map[uint64]bool) map[uint64]int {
	out := map[uint64]int{}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := "/proc/" + e.Name() + "/fd"
		fds, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(dir + "/" + fd.Name())
			if err != nil {
				continue
			}
			if n, ok := socketInode(link); ok && inodes[n] {
				if _, had := out[n]; !had {
					out[n] = pid
				}
			}
		}
		if len(out) == len(inodes) {
			break
		}
	}
	return out
}

// procInfoOf reads a process's cgroup, comm and cwd; false when its cgroup cannot be read.
func procInfoOf(pid int) (procInfo, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	cg, err := os.ReadFile(dir + "/cgroup") //nolint:gosec // a /proc path of a pid
	if err != nil {
		return procInfo{}, false
	}
	comm, _ := os.ReadFile(dir + "/comm") //nolint:gosec // a /proc path of a pid
	cwd, _ := os.Readlink(dir + "/cwd")
	return procInfo{cgroup: string(cg), comm: strings.TrimSpace(string(comm)), cwd: cwd}, true
}
