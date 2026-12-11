package supervisor

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Ports implements flowdproto.API: the listeners a preview may reach, sorted by port (none off Linux).
func (s *Supervisor) Ports(ctx context.Context) ([]flowdproto.Listener, error) {
	ls, err := s.scanListeners(ctx)
	if err != nil {
		return nil, err
	}
	if ls == nil {
		ls = []flowdproto.Listener{}
	}
	return ls, nil
}

// portsCacheFor is how long one scan answers: a polling UI and the proxy's re-check must not walk /proc on every
// request.
const portsCacheFor = time.Second

// portsScanTimeout bounds one scan, whoever asked for it.
const portsScanTimeout = 5 * time.Second

// portCache serves scan's last answer for portsCacheFor; concurrent requests wait for one scan, and mu is never
// held across it: a proxied request must not queue behind a slow scan for the lock.
type portCache struct {
	scan func(ctx context.Context) ([]flowdproto.Listener, error)
	now  func() time.Time
	// log takes the proxy's upstream failures; nil is slog.Default.
	log *slog.Logger
	// timeout bounds a scan; 0 is portsScanTimeout.
	timeout time.Duration
	mu      sync.Mutex
	at      time.Time
	list    []flowdproto.Listener
	// running is the scan under way, nil when none.
	running *portScanCall
}

// portScanCall is one scan's answer, set before done closes.
type portScanCall struct {
	done chan struct{}
	list []flowdproto.Listener
	err  error
}

// get answers the cached scan, waits for the one under way, or runs one. The scan runs on its own context: it
// answers every waiting caller, so one caller going away must not cut it short. A scan that ran out of time anyway
// (its terminal and Docker lookups swallow that and leave listeners unattributed) keeps the previous list, stale,
// for portsCacheFor; only without one does its own list stand. Either way the next scan waits out portsCacheFor, so
// a scan that keeps timing out does not rerun on every request. A failed scan is not cached.
func (c *portCache) get(ctx context.Context) ([]flowdproto.Listener, error) {
	c.mu.Lock()
	now := c.now()
	if c.list != nil && now.Sub(c.at) < portsCacheFor && !now.Before(c.at) {
		ls := slices.Clone(c.list)
		c.mu.Unlock()
		return ls, nil
	}
	if call := c.running; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return slices.Clone(call.list), call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &portScanCall{done: make(chan struct{})}
	c.running = call
	c.mu.Unlock()

	timeout := c.timeout
	if timeout <= 0 {
		timeout = portsScanTimeout
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	ls, err := c.scan(sctx)
	timedOut := sctx.Err() != nil
	cancel()

	c.mu.Lock()
	if err == nil {
		switch {
		case timedOut && c.list != nil:
			ls = c.list
		case timedOut && ls == nil:
			ls = []flowdproto.Listener{} // cached too: nil would rescan at once
		}
		// Fresh from when the scan ended: one slower than portsCacheFor still answers the next caller.
		c.list, c.at = ls, c.now()
	} else {
		ls = nil
	}
	call.list, call.err = ls, err
	c.running = nil
	c.mu.Unlock()
	close(call.done)
	return slices.Clone(ls), err
}

// route serves flowdproto.RoutePorts.
func (c *portCache) route(w http.ResponseWriter, r *http.Request) {
	ls, err := c.get(r.Context())
	reply(w, ls, err)
}

// sock is a listening TCP socket of /proc/net/tcp or tcp6.
type sock struct {
	port     int
	inode    uint64
	loopback bool
	wildcard bool // bound to 0.0.0.0 or ::
}

// tcpListen is the LISTEN state in /proc/net/tcp.
const tcpListen = "0A"

// parseProcNetTCP reads /proc/net/tcp (v6: tcp6) and returns its listening sockets. The kernel prints an address as
// hex, each 32-bit word in host (little-endian) order.
func parseProcNetTCP(r io.Reader, v6 bool) ([]sock, error) {
	var out []sock
	sc := bufio.NewScanner(r)
	for first := true; sc.Scan(); first = false {
		f := strings.Fields(sc.Text())
		if first || len(f) < 10 || f[3] != tcpListen {
			continue
		}
		host, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			return nil, fmt.Errorf("local address %q", f[1])
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			return nil, fmt.Errorf("local port %q: %w", portHex, err)
		}
		addr, err := procAddr(host, v6)
		if err != nil {
			return nil, err
		}
		inode, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("inode %q: %w", f[9], err)
		}
		addr = addr.Unmap()
		out = append(out, sock{port: int(port), inode: inode, loopback: addr.IsLoopback(), wildcard: addr.IsUnspecified()})
	}
	return out, sc.Err()
}

// procAddr decodes a /proc/net/tcp address: 4 (v6: 16) bytes, every 32-bit word byte-reversed.
func procAddr(h string, v6 bool) (netip.Addr, error) {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 && !v6 || len(b) != 16 && v6 {
		return netip.Addr{}, fmt.Errorf("address %q", h)
	}
	for i := 0; i < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	if v6 {
		return netip.AddrFrom16([16]byte(b)), nil
	}
	return netip.AddrFrom4([4]byte(b)), nil
}

// socketInode is the inode of an fd link "socket:[<inode>]".
func socketInode(link string) (uint64, bool) {
	s, ok := strings.CutPrefix(link, "socket:[")
	if !ok {
		return 0, false
	}
	s, ok = strings.CutSuffix(s, "]")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil && n != 0
}

// Kinds of unit a listening process runs in (unitOfCgroup).
const (
	unitSession  = "session"
	unitTerm     = "term"
	unitJob      = "job"
	unitOpenCode = "opencode"
	unitDocker   = "docker"
)

var (
	cgroupTermRE     = cgroupUnitRE(strings.TrimSuffix(layout.TerminalUnit(""), ".service"))
	cgroupJobRE      = cgroupUnitRE(strings.TrimSuffix(layout.JobUnit(""), ".service"))
	cgroupOpenCodeRE = regexp.MustCompile(cgroupSystemUnitRE + regexp.QuoteMeta(layout.OpenCodeUnit) + `(/|$)`)
	// cgroupDockerRE: the rootful daemon (with docker-proxy) in the system slice and its containers in a chain of
	// slices below the root (system.slice, or the slice of --cgroup-parent), the agent's rootless daemon (with
	// rootlesskit) in its user manager's app.slice and its containers in a chain of slices below that manager.
	// Nowhere else: another user's manager is not the agent's docker, and a slice chain holds no unit in between.
	cgroupDockerRE = regexp.MustCompile(cgroupLineRE + `(/system\.slice/docker\.service|` + cgroupDockerScopeRE +
		`|/user\.slice/user-` + strconv.Itoa(layout.AgentUID) + `\.slice/user@` + strconv.Itoa(layout.AgentUID) +
		`\.service(/app\.slice/docker\.service|` + cgroupDockerScopeRE + `))(/|$)`)
)

// cgroupDockerScopeRE is a container's scope below a chain of one or more slices.
const cgroupDockerScopeRE = `(/[^/]+\.slice)+/docker-[^/]+\.scope`

// unitOfCgroup is the unit a /proc/<pid>/cgroup puts the process in: kind session, term or job with the unit's id,
// opencode, docker (the daemon, docker-proxy, a container's scope; on a rootless image the listener is rootlesskit in
// the agent's user manager), "" for any other (flowd, resolved, ...).
func unitOfCgroup(content string) (kind, id string) {
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		for _, u := range []struct {
			kind string
			re   *regexp.Regexp
		}{{unitSession, cgroupSessionRE}, {unitTerm, cgroupTermRE}, {unitJob, cgroupJobRE}} {
			if m := u.re.FindStringSubmatch(line); m != nil && layout.ValidName(m[1]) {
				return u.kind, m[1]
			}
		}
		if cgroupOpenCodeRE.MatchString(line) {
			return unitOpenCode, ""
		}
		if cgroupDockerRE.MatchString(line) {
			return unitDocker, ""
		}
	}
	return "", ""
}

// allowedPort says whether a preview may reach a port a process of kind listens on: never flowd's own port or opencode
// serve's (both reach every session), never a process outside the units agents and their tools run in.
func allowedPort(kind string, port int) bool {
	if port == flowdproto.Port || port == layout.OpenCodePort {
		return false
	}
	switch kind {
	case unitSession, unitTerm, unitJob, unitOpenCode, unitDocker:
		return true
	}
	return false
}

// procInfo is what a scan reads of a listening process.
type procInfo struct {
	cgroup string
	comm   string
	cwd    string
}

// container is the part of a Docker Engine GET /containers/json entry a port scan and an archive read.
type container struct {
	ID     string            `json:"Id"`
	State  string            `json:"State"`
	Names  []string          `json:"Names"`
	Ports  []containerPort   `json:"Ports"`
	Labels map[string]string `json:"Labels"`
	Mounts []containerMount  `json:"Mounts"`
	// NetworkSettings.Networks are the networks the container is attached to, by name, running or not.
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID string `json:"NetworkID"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// containerMount is one of a container's mounts; Source is the host (here: sandbox) path of a bind mount, Name the
// volume's name of a volume mount.
type containerMount struct {
	Type   string `json:"Type"`
	Source string `json:"Source"`
	Name   string `json:"Name"`
}

// containerInspect is the part of GET /containers/<id>/json the janitor reads: when the container was created and
// when it last ended (the zero time, 0001-01-01T00:00:00Z, for one never started).
type containerInspect struct {
	Created time.Time `json:"Created"`
	State   struct {
		FinishedAt time.Time `json:"FinishedAt"`
	} `json:"State"`
}

// dockerVolume is one entry of GET /volumes; Mountpoint is where the volume's files lie (local driver: below
// dockerVolumeRoot).
type dockerVolume struct {
	Name       string            `json:"Name"`
	Labels     map[string]string `json:"Labels"`
	Mountpoint string            `json:"Mountpoint"`
}

// dockerVolumeRoot is where the rootful daemon's local driver keeps its volumes (rootless: layout.AgentVolumeRoot).
const dockerVolumeRoot = dockerDataRoot + "/volumes"

// dockerDataRoot is the rootful daemon's data root (rootless: agentDockerDataRoot).
const dockerDataRoot = "/var/lib/docker"

// dockerNetwork is the part of an entry of GET /networks and of GET /networks/<id> the janitor reads; Containers is
// filled only by the latter.
type dockerNetwork struct {
	ID         string         `json:"Id"`
	Name       string         `json:"Name"`
	Containers map[string]any `json:"Containers"`
}

// anonymousVolume is the label Docker puts on a volume it made for a container's unnamed mount.
const anonymousVolume = "com.docker.volume.anonymous"

// containerPort is a container's port; PublicPort is the host (here: sandbox) side, 0 when unpublished.
type containerPort struct {
	PublicPort int `json:"PublicPort"`
}

// composeWorkingDir is the label Docker Compose puts the project's directory in.
const composeWorkingDir = "com.docker.compose.project.working_dir"

// portScan is one listener scan; its reads are fields so the attribution runs in tests off Linux.
type portScan struct {
	// sockets lists the listening sockets; owners maps their inodes to the pid holding each (inodes not found are
	// left out); proc reads a process, false when it is gone or unreadable.
	sockets func() ([]sock, error)
	owners  func(inodes map[uint64]bool) map[uint64]int
	proc    func(pid int) (procInfo, bool)
	// terminalSession is the session a terminal belongs to, "" for none or unknown.
	terminalSession func(ctx context.Context, id string) string
	// claim is the session id owning a session directory (layout.SessionClaim), "" for none.
	claim func(projectDir, name string) string
	// containers lists the running containers of the Docker daemon in use.
	containers func(ctx context.Context) ([]container, error)
	// work is layout.Work as the processes see it.
	work string
	log  *slog.Logger
}

// newPortScan is a scan wired to s; the platform fills sockets, owners and proc.
func (s *Supervisor) newPortScan() portScan {
	return portScan{
		terminalSession: func(ctx context.Context, id string) string {
			qctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			st, err := s.terminalState(ctx, qctx, id)
			if err != nil {
				return ""
			}
			return st.Session
		},
		claim: func(projectDir, name string) string {
			b, err := os.ReadFile(s.p(layout.SessionClaim(projectDir, name))) //nolint:gosec // layout path of checked names
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		},
		containers: func(ctx context.Context) ([]container, error) { return dockerContainers(ctx, s.activeDockerSock()) },
		work:       s.p(layout.Work),
		log:        s.o.Log,
	}
}

// listeners scans: every listening port an allowed process holds, attributed to its session, sorted by port. A port
// with a socket a preview may not reach (flowd's, an unknown process's) is left out entirely. A socket bound to one
// non-loopback address (--host 10.10.0.5) is ignored: the proxy dials loopback only and would never reach it. A port
// no session owns is a stray when all its sockets are OpenCode's unit's, else shared.
func (p portScan) listeners(ctx context.Context) ([]flowdproto.Listener, error) {
	all, err := p.sockets()
	if err != nil {
		return nil, err
	}
	socks := slices.DeleteFunc(all, func(sk sock) bool { return !sk.loopback && !sk.wildcard })
	inodes := map[uint64]bool{}
	for _, sk := range socks {
		inodes[sk.inode] = true
	}
	owners := p.owners(inodes)
	containers := sync.OnceValue(func() []container {
		cs, err := p.containers(ctx)
		if err != nil {
			p.log.Debug("docker unreachable, published ports stay unattributed", "err", err)
			return nil
		}
		return cs
	})
	type entry struct {
		l       flowdproto.Listener
		refused bool
		shared  bool // an unattributed socket outside OpenCode's unit
	}
	byPort := map[int]*entry{}
	for _, sk := range socks {
		e := byPort[sk.port]
		if e == nil {
			e = &entry{l: flowdproto.Listener{Port: sk.port, Loopback: true}}
			byPort[sk.port] = e
		}
		e.l.Loopback = e.l.Loopback && sk.loopback
		var info procInfo
		pid, ok := owners[sk.inode]
		if ok {
			info, ok = p.proc(pid)
		}
		kind, id := "", ""
		if ok {
			kind, id = unitOfCgroup(info.cgroup)
		}
		if !allowedPort(kind, sk.port) {
			e.refused = true
			continue
		}
		if e.l.Session != "" {
			continue
		}
		session, process := p.attribute(ctx, kind, id, info, sk.port, containers)
		e.l.Session = session
		e.shared = e.shared || session == "" && kind != unitOpenCode
		if process != "" && (e.l.Process == "" || session != "") {
			e.l.Process = process
		}
	}
	out := []flowdproto.Listener{}
	for _, e := range byPort {
		if !e.refused {
			e.l.Stray = e.l.Session == "" && !e.shared
			out = append(out, e.l)
		}
	}
	slices.SortFunc(out, func(a, b flowdproto.Listener) int { return a.Port - b.Port })
	return out, nil
}

// attribute names the session owning an allowed listener and its process: the session unit's id, a terminal's
// session, the session directory the process works in, a published container's compose directory; "" for none. In
// OpenCode's unit, which runs every OpenCode session, only the directory tells.
func (p portScan) attribute(ctx context.Context, kind, id string, info procInfo, port int,
	containers func() []container) (session, process string) {
	process = info.comm
	switch kind {
	case unitSession:
		return id, process
	case unitTerm:
		if sid := p.terminalSession(ctx, id); sid != "" {
			return sid, process
		}
	}
	if sid := p.sessionOfDir(info.cwd); sid != "" {
		return sid, process
	}
	if kind != unitDocker {
		return "", process
	}
	for _, c := range containers() {
		if !slices.Contains(c.Ports, containerPort{PublicPort: port}) {
			continue
		}
		if len(c.Names) > 0 {
			process = strings.TrimPrefix(c.Names[0], "/")
		}
		return p.sessionOfDir(c.Labels[composeWorkingDir]), process
	}
	return "", process
}

// sessionOfDir is the session owning the session directory dir lies in (Work/<project>/.sessions/<name>/...), ""
// for a directory outside every one or one no session claims.
func (p portScan) sessionOfDir(dir string) string {
	if dir == "" || p.work == "" {
		return ""
	}
	rel, ok := strings.CutPrefix(path.Clean(dir), p.work+"/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rel, "/", 4)
	if len(parts) < 3 || !layout.ValidProjectDir(parts[0]) || !layout.ValidName(parts[2]) ||
		path.Join(parts[0], parts[1]) != strings.TrimPrefix(layout.SessionsRoot(parts[0]), layout.Work+"/") {
		return ""
	}
	if id := p.claim(parts[0], parts[2]); layout.ValidName(id) {
		return id
	}
	return ""
}

// dockerSocket is the rootful daemon's Docker Engine API inside the sandbox (rootless: layout.AgentDockerSock).
const dockerSocket = "/var/run/docker.sock"

// dockerContainers asks the Docker Engine at the unix socket sock for its running containers.
func dockerContainers(ctx context.Context, sock string) ([]container, error) {
	return listContainers(ctx, dockerClient(sock, 2*time.Second), false)
}

// dockerClient talks to the Docker Engine at the unix socket sock, each request bounded by timeout.
func dockerClient(sock string, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

// Read limits of a container listing: the running ones a port scan reads, and every one an archive reads, exited
// included, which a sandbox may hold many of: cut short, the listing fails instead of missing the session's.
const (
	runningContainersMax = 8 << 20
	allContainersMax     = 64 << 20
)

// listContainers is GET /containers/json: the running containers, every one with all.
func listContainers(ctx context.Context, hc *http.Client, all bool) ([]container, error) {
	u, limit := "http://docker/containers/json", int64(runningContainersMax)
	if all {
		u, limit = u+"?all=1", allContainersMax
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker: GET /containers/json: %s", resp.Status)
	}
	var cs []container
	if err := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(&cs); err != nil {
		return nil, fmt.Errorf("docker: containers: %w", err)
	}
	return cs, nil
}
