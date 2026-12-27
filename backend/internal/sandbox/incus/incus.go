// Package incus implements sandbox.Runtime against the Incus REST API (/1.0, ?project=, async operations waited on
// with /1.0/operations/{id}/wait) over HTTPS with the project-restricted client certificate and a pinned server
// certificate: its SAN never names the address Flow dials, so hostname verification is replaced by comparing the
// presented certificate with the one host-setup copied out. Standard library only: exec uses record-output (exit code
// and log files in the operation), not the websocket protocol. Tests that need a real Incus carry the incus build
// tag. Owner: sandboxes and Incus area.
package incus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/sandbox"
)

// Config is where and as whom Flow reaches Incus.
type Config struct {
	// URL is the API, https://127.0.0.1:8443.
	URL     string
	Project string
	// Pool is the storage pool of custom volumes.
	Pool string
	// CertFile and KeyFile are Flow's client certificate, restricted to Project.
	CertFile, KeyFile string
	// ServerCertFile is the Incus server certificate (PEM) to pin.
	ServerCertFile string
	// ReservedCPUs is how many of the host's lowest threads a sandbox without a CPU count is kept off, so the host
	// (server, incusd, sshd) keeps them however many sandboxes build. 0: no reserve, such a sandbox has no limit.
	ReservedCPUs int
}

// Client is sandbox.Runtime over the REST API.
type Client struct {
	base     string
	project  string
	pool     string
	http     *http.Client
	reserved int
	now      func() time.Time

	// cpuMu guards cpuSet, what is known of the CPU set of a sandbox without a CPU count (nil: ask the host).
	cpuMu  sync.Mutex
	cpuSet *cpuSetEntry
}

// cpuSetEntry is a cached answer of the host's threads: the set when known, or that they are unknown until a time
// (zero: for good).
type cpuSetEntry struct {
	set   string
	known bool
	until time.Time
}

// cpuRetry is how long host threads that could not be read stay unknown before /1.0/resources is asked again.
const cpuRetry = time.Minute

var _ sandbox.Runtime = (*Client)(nil)

// New loads the certificates and returns a client.
func New(c Config) (*Client, error) {
	cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("incus client certificate: %w", err)
	}
	pemBytes, err := os.ReadFile(c.ServerCertFile)
	if err != nil {
		return nil, fmt.Errorf("incus server certificate: %w", err)
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("incus server certificate: no PEM certificate")
	}
	return newClient(c, cert, block.Bytes), nil
}

func newClient(c Config, cert tls.Certificate, pinned []byte) *Client {
	pin := sha256.Sum256(pinned)
	tc := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		// Verification is VerifyConnection's pin, not the system roots and the host name.
		InsecureSkipVerify: true, //nolint:gosec // replaced by the certificate pin below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || sha256.Sum256(cs.PeerCertificates[0].Raw) != pin {
				return errors.New("incus: server certificate does not match the pinned one")
			}
			return nil
		},
	}
	if c.Pool == "" {
		c.Pool = "default"
	}
	return &Client{base: strings.TrimRight(c.URL, "/"), project: c.Project, pool: c.Pool, reserved: c.ReservedCPUs,
		now: time.Now, http: &http.Client{Transport: &http.Transport{TLSClientConfig: tc}, Timeout: 10 * time.Minute}}
}

// response is Incus' envelope.
type response struct {
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	Operation string          `json:"operation"`
	ErrorCode int             `json:"error_code"`
	Error     string          `json:"error"`
	Metadata  json.RawMessage `json:"metadata"`
}

type operation struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	StatusCode int             `json:"status_code"`
	Err        string          `json:"err"`
	Metadata   json.RawMessage `json:"metadata"`
}

// apiError maps Incus' status codes to sandbox's errors.
func apiError(code int, msg string) error {
	switch {
	case code == http.StatusNotFound:
		return fmt.Errorf("%w: %s", sandbox.ErrNotFound, msg)
	case code == http.StatusConflict || strings.Contains(msg, "already exists"):
		return fmt.Errorf("%w: %s", sandbox.ErrExists, msg)
	case strings.Contains(msg, "is not running") || strings.Contains(msg, "already running") ||
		strings.Contains(msg, "is running") || strings.Contains(msg, "already stopped"):
		return fmt.Errorf("%w: %s", sandbox.ErrState, msg)
	case strings.Contains(msg, "Parent device") && strings.Contains(msg, "doesn't exist"):
		// Start of an instance whose bridge is gone (measured, Incus 6.0.4: `Failed to start device "eth0": Parent
		// device "flowbr0" doesn't exist`).
		return fmt.Errorf("%w: %s", sandbox.ErrNetworkMissing, msg)
	}
	return fmt.Errorf("incus: %d %s", code, msg)
}

func (c *Client) url(p string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	q.Set("project", c.project)
	return c.base + p + "?" + q.Encode()
}

// do sends one request and returns the envelope; an async one is waited for unless wait is false.
func (c *Client) do(ctx context.Context, method, p string, q url.Values, body any, hdr http.Header) (response, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return response{}, err
		}
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(p, q), rd)
	if err != nil {
		return response{}, err
	}
	if _, raw := body.([]byte); body != nil && !raw {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return response{}, fmt.Errorf("incus: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var r response
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return response{}, fmt.Errorf("incus %s %s: status %d: %w", method, p, resp.StatusCode, err)
	}
	if r.Type == "error" {
		return r, apiError(r.ErrorCode, r.Error)
	}
	return r, nil
}

// sync runs a request and, when Incus answers with an operation, waits for it.
func (c *Client) sync(ctx context.Context, method, p string, body any) error {
	r, err := c.do(ctx, method, p, nil, body, nil)
	if err != nil || r.Type != "async" {
		return err
	}
	_, err = c.wait(ctx, r.Operation, 0)
	return err
}

// wait blocks on an operation; timeout 0 waits as long as ctx allows.
func (c *Client) wait(ctx context.Context, opPath string, timeout time.Duration) (operation, error) {
	q := url.Values{}
	secs := -1
	if timeout > 0 {
		secs = int(timeout.Seconds()) + 1
	}
	q.Set("timeout", strconv.Itoa(secs))
	opPath = strings.SplitN(opPath, "?", 2)[0]
	r, err := c.do(ctx, http.MethodGet, opPath+"/wait", q, nil, nil)
	if err != nil {
		return operation{}, err
	}
	var op operation
	if err := json.Unmarshal(r.Metadata, &op); err != nil {
		return op, err
	}
	switch op.Status {
	case "Success":
		return op, nil
	case "Running", "Pending":
		return op, fmt.Errorf("incus: operation %s still running after %s", op.ID, timeout)
	}
	return op, apiError(0, op.Err)
}

func inst(name string) string { return "/1.0/instances/" + url.PathEscape(name) }

// Create implements sandbox.Runtime: the instance with its NIC, then the guest network configuration pushed into
// the stopped instance (the file API works on stopped containers).
func (c *Client) Create(ctx context.Context, s sandbox.Spec) error {
	config := map[string]string{}
	if s.Nesting {
		config["security.nesting"] = "true"
	}
	c.limits(ctx, config, s.Limits)
	devices := map[string]any{}
	if s.NIC.Address.IsValid() { // Incus refuses a filtered NIC without an address on an unmanaged parent (measured)
		devices["eth0"] = nicDevice(s.NIC)
	}
	body := map[string]any{"name": s.Name, "type": "container",
		"source":  map[string]string{"type": "image", "alias": s.Image},
		"config":  config,
		"devices": devices}
	if err := c.sync(ctx, http.MethodPost, "/1.0/instances", body); err != nil {
		return err
	}
	return c.pushGuest(ctx, s.Name, s.NIC)
}

// Rename implements sandbox.Runtime.
func (c *Client) Rename(ctx context.Context, from, to string) error {
	return c.sync(ctx, http.MethodPost, inst(from), map[string]any{"name": to})
}

// nicDevice is the eth0 device: bridged on the host bridge (an unmanaged parent, so the project needs
// restricted.devices.nic=allow), isolated, filtered. Incus accepts ipv4.address on an unmanaged parent only together
// with ipv4_filtering, and then adds its `bridge incus` nftables chains for the port (measured).
func nicDevice(n sandbox.NIC) map[string]string {
	d := map[string]string{"type": "nic", "nictype": "bridged", "parent": n.Bridge, "name": "eth0",
		"security.port_isolation": "true", "security.mac_filtering": "true", "security.ipv4_filtering": "true"}
	if n.Address.IsValid() {
		d["ipv4.address"] = n.Address.Addr().String()
	}
	return d
}

func (c *Client) pushGuest(ctx context.Context, name string, n sandbox.NIC) error {
	if !n.Address.IsValid() {
		return nil
	}
	for _, f := range n.GuestFiles() {
		if err := c.pushOne(ctx, name, f.Path, f.Content, "file", f.Mode, f.UID, f.GID); err != nil {
			return err
		}
	}
	return nil
}

// SetNIC implements sandbox.Runtime.
func (c *Client) SetNIC(ctx context.Context, name string, n sandbox.NIC) error {
	st, err := c.State(ctx, name)
	if err != nil {
		return err
	}
	if st.Status != sandbox.StatusStopped {
		return fmt.Errorf("%w: set the NIC of %s: instance is %s", sandbox.ErrState, name, st.Status)
	}
	if err := c.sync(ctx, http.MethodPatch, inst(name), map[string]any{"devices": map[string]any{
		"eth0": nicDevice(n)}}); err != nil {
		return err
	}
	return c.pushGuest(ctx, name, n)
}

// BridgePorts implements sandbox.Runtime with the network state Incus reports for host interfaces it does not
// manage; the restricted certificate may read it.
func (c *Client) BridgePorts(ctx context.Context, bridge string) ([]string, error) {
	r, err := c.do(ctx, http.MethodGet, "/1.0/networks/"+url.PathEscape(bridge)+"/state", nil, nil, nil)
	if errors.Is(err, sandbox.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNetworkMissing, bridge)
	}
	if err != nil {
		return nil, err
	}
	var st struct {
		Bridge *struct {
			UpperDevices []string `json:"upper_devices"`
		} `json:"bridge"`
	}
	if err := json.Unmarshal(r.Metadata, &st); err != nil {
		return nil, err
	}
	if st.Bridge == nil {
		return nil, fmt.Errorf("incus: %s is not a bridge", bridge)
	}
	return st.Bridge.UpperDevices, nil
}

// limits sets limits.cpu, limits.memory and limits.processes in config; a limit with nothing to set leaves its key
// as it is, and with the host's threads unknown limits.cpu is taken out, so the instance keeps the one it has. It
// returns the reserve's CPU set it wrote, "" if none.
func (c *Client) limits(ctx context.Context, config map[string]string, l sandbox.Limits) (pinned string) {
	cpu, known := c.cpuLimit(ctx, l.CPUs)
	switch {
	case !known:
		delete(config, "limits.cpu")
	case cpu != "":
		config["limits.cpu"] = cpu
		if l.CPUs <= 0 {
			pinned = cpu
		}
	}
	if l.MemoryBytes > 0 {
		config["limits.memory"] = strconv.FormatInt(l.MemoryBytes, 10)
	}
	if l.Processes > 0 {
		config["limits.processes"] = strconv.Itoa(l.Processes)
	}
	return pinned
}

// cpuLimit is limits.cpu for a CPU count; "" sets none. A count is a plain number, which Incus load-balances over
// that many CPUs: two busy sandboxes can still cover every thread. 0 with a reserve is a CPU set instead, pinned via
// cpuset: all of the host's usable threads but the reserved lowest ones, the same in every sandbox, so those stay
// the host's. known is false when the host's threads could not be read (the certificate may not read
// /1.0/resources, or the request failed): the caller then leaves limits.cpu as it is, so an existing pin is not
// lifted, and a new sandbox still starts, without a limit.
func (c *Client) cpuLimit(ctx context.Context, cpus int) (set string, known bool) {
	if cpus > 0 {
		return strconv.Itoa(cpus), true
	}
	if c.reserved <= 0 {
		return "", true
	}
	if e := c.cachedCPUSet(); e != nil {
		return e.set, e.known
	}
	// Not under cpuMu: concurrent first calls may each ask, the first answer stored wins.
	ids, forbidden, err := c.hostThreads(ctx)
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()
	if e := c.cpuSetLocked(); e != nil {
		return e.set, e.known
	}
	log := slog.Default().With("area", "sandboxes")
	if err != nil {
		if ctx.Err() != nil {
			return "", false
		}
		e := &cpuSetEntry{}
		if !forbidden {
			e.until = c.now().Add(cpuRetry)
		}
		c.cpuSet = e
		log.Warn("Incus host threads unknown, CPU limits left as they are and new sandboxes run without a CPU reserve",
			logging.Err(err), "retry", !forbidden)
		return "", false
	}
	if len(ids) > c.reserved {
		set = cpuSetString(ids[c.reserved:])
	} else {
		log.Warn("the CPU reserve leaves no threads, sandboxes run without one",
			"reserved", c.reserved, "threads", len(ids))
	}
	c.cpuSet = &cpuSetEntry{set: set, known: true}
	return set, true
}

// cachedCPUSet is the cached answer of the host's threads, nil when none is (or its retry time passed).
func (c *Client) cachedCPUSet() *cpuSetEntry {
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()
	return c.cpuSetLocked()
}

func (c *Client) cpuSetLocked() *cpuSetEntry {
	e := c.cpuSet
	if e != nil && !e.until.IsZero() && !c.now().Before(e.until) {
		c.cpuSet = nil
		return nil
	}
	return e
}

// forgetCPUSet drops a cached CPU set an instance refused, so the next call reads the host's threads again (one
// may have gone offline).
func (c *Client) forgetCPUSet(set string) {
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()
	if c.cpuSet != nil && c.cpuSet.known && c.cpuSet.set == set {
		c.cpuSet = nil
	}
}

// hostThreads are the IDs of the host's usable CPU threads (online, not isolated), ascending, from /1.0/resources.
// forbidden reports that the certificate may not read it, which no retry changes.
func (c *Client) hostThreads(ctx context.Context) (ids []int, forbidden bool, err error) {
	r, err := c.do(ctx, http.MethodGet, "/1.0/resources", nil, nil, nil)
	if err != nil {
		return nil, r.ErrorCode == http.StatusForbidden, err
	}
	var res struct {
		CPU struct {
			Sockets []struct {
				Cores []struct {
					Threads []struct {
						ID       int  `json:"id"`
						Online   bool `json:"online"`
						Isolated bool `json:"isolated"`
					} `json:"threads"`
				} `json:"cores"`
			} `json:"sockets"`
		} `json:"cpu"`
	}
	if err := json.Unmarshal(r.Metadata, &res); err != nil {
		return nil, false, err
	}
	for _, s := range res.CPU.Sockets {
		for _, co := range s.Cores {
			for _, t := range co.Threads {
				if t.Online && !t.Isolated {
					ids = append(ids, t.ID)
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), false, nil
}

// cpuSetString writes ascending CPU IDs as an Incus CPU set: ranges and IDs joined by commas ("1-5,7"). A set of
// one ID is written as a range ("4-4"): a bare number is a CPU count to Incus, not a CPU.
func cpuSetString(ids []int) string {
	if len(ids) == 1 {
		return fmt.Sprintf("%d-%d", ids[0], ids[0])
	}
	var b strings.Builder
	for i := 0; i < len(ids); {
		j := i
		for j+1 < len(ids) && ids[j+1] == ids[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		if j == i {
			b.WriteString(strconv.Itoa(ids[i]))
		} else {
			fmt.Fprintf(&b, "%d-%d", ids[i], ids[j])
		}
		i = j + 1
	}
	return b.String()
}

func (c *Client) state(ctx context.Context, name, action string, timeout time.Duration, force bool) error {
	err := c.sync(ctx, http.MethodPut, inst(name)+"/state", map[string]any{"action": action,
		"timeout": int(timeout.Seconds()), "force": force})
	return err
}

// Start implements sandbox.Runtime; starting a running instance is not an error.
func (c *Client) Start(ctx context.Context, name string) error {
	err := c.state(ctx, name, "start", 30*time.Second, false)
	if errors.Is(err, sandbox.ErrState) {
		if st, serr := c.State(ctx, name); serr == nil && st.Status == sandbox.StatusRunning {
			return nil
		}
	}
	return err
}

// Stop implements sandbox.Runtime: a clean shutdown within timeout, then a forced one. An instance that finished
// stopping meanwhile (between the look and the request, or as the clean stop timed out) is stopped, not an error.
func (c *Client) Stop(ctx context.Context, name string, timeout time.Duration) error {
	if st, err := c.State(ctx, name); err != nil {
		return err
	} else if st.Status == sandbox.StatusStopped {
		return nil
	}
	stopped := func(err error) bool {
		if !errors.Is(err, sandbox.ErrState) {
			return false
		}
		st, serr := c.State(ctx, name)
		return serr == nil && st.Status == sandbox.StatusStopped
	}
	if err := c.state(ctx, name, "stop", timeout, false); err == nil || stopped(err) {
		return nil
	}
	if err := c.state(ctx, name, "stop", timeout, true); err != nil && !stopped(err) {
		return err
	}
	return nil
}

// Delete implements sandbox.Runtime.
func (c *Client) Delete(ctx context.Context, name string) error {
	err := c.sync(ctx, http.MethodDelete, inst(name), nil)
	return err
}

// SetLimits implements sandbox.Runtime. A zero CPU, memory or process limit is sent empty, which Incus takes as
// unset: a limit taken back in the settings is then lifted on the instance too, not kept from an earlier start.
func (c *Client) SetLimits(ctx context.Context, name string, l sandbox.Limits) error {
	config := map[string]string{"limits.cpu": "", "limits.memory": "", "limits.processes": ""}
	pinned := c.limits(ctx, config, l)
	err := c.sync(ctx, http.MethodPatch, inst(name), map[string]any{"config": config})
	if err != nil && pinned != "" {
		c.forgetCPUSet(pinned)
	}
	return err
}

// SetLiveLimits implements sandbox.Runtime with one PATCH carrying limits.cpu and, with SetProcesses,
// limits.processes, so limits.memory stays as it is. CPUs 0 is the reserve's CPU set, or sent empty without one,
// which Incus takes as unset; with the host's threads unknown limits.cpu is left out and the instance keeps the one
// it has. Processes 0 is sent empty (unset). Incus applies both to a running container at once (limits.processes
// to its pids.max: measured, Incus 6.0.4). Nothing to send, no PATCH.
func (c *Client) SetLiveLimits(ctx context.Context, name string, l sandbox.LiveLimits) error {
	config := map[string]string{}
	v, known := c.cpuLimit(ctx, l.CPUs)
	if known {
		config["limits.cpu"] = v
	} else {
		slog.Default().Debug("Incus host threads unknown, CPU limit left as it is", "area", "sandboxes", "instance", name)
	}
	if l.SetProcesses {
		config["limits.processes"] = ""
		if l.Processes > 0 {
			config["limits.processes"] = strconv.Itoa(l.Processes)
		}
	}
	if len(config) == 0 {
		return nil
	}
	err := c.sync(ctx, http.MethodPatch, inst(name), map[string]any{"config": config})
	if err != nil && known && l.CPUs <= 0 && v != "" {
		c.forgetCPUSet(v)
	}
	return err
}

// EnsureVolume implements sandbox.Runtime.
func (c *Client) EnsureVolume(ctx context.Context, v sandbox.Volume) error {
	vols := "/1.0/storage-pools/" + url.PathEscape(c.pool) + "/volumes"
	_, err := c.do(ctx, http.MethodGet, vols+"/custom/"+url.PathEscape(v.Name), nil, nil, nil)
	if !errors.Is(err, sandbox.ErrNotFound) {
		return err
	}
	err = c.sync(ctx, http.MethodPost, vols, map[string]any{"name": v.Name, "type": "custom",
		"config": map[string]string{}})
	if errors.Is(err, sandbox.ErrExists) {
		return nil
	}
	return err
}

// ImageStale implements sandbox.Runtime: the instance's volatile.base_image (the fingerprint it was created from)
// against the target of the alias image (measured, Incus 6.0.4; the project-restricted certificate may read both).
// Publishing a new base image deletes the one it replaces, so only the two strings are compared. An instance without
// volatile.base_image, or an image that is no alias (a fingerprint configured, or the alias gone), compares nothing.
func (c *Client) ImageStale(ctx context.Context, name, image string) (bool, error) {
	r, err := c.do(ctx, http.MethodGet, inst(name), nil, nil, nil)
	if err != nil {
		return false, err
	}
	var in instance
	if err := json.Unmarshal(r.Metadata, &in); err != nil {
		return false, err
	}
	base := in.Config["volatile.base_image"]
	if base == "" {
		return false, nil
	}
	r, err = c.do(ctx, http.MethodGet, "/1.0/images/aliases/"+url.PathEscape(image), nil, nil, nil)
	if errors.Is(err, sandbox.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var alias struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(r.Metadata, &alias); err != nil {
		return false, err
	}
	if alias.Target == "" {
		return false, nil
	}
	return alias.Target != base, nil
}

type instance struct {
	Name         string                       `json:"name"`
	Status       string                       `json:"status"`
	Architecture string                       `json:"architecture"`
	Config       map[string]string            `json:"config"`
	Devices      map[string]map[string]string `json:"devices"`
	State        *instanceState               `json:"state"`
}

type instanceState struct {
	Status string `json:"status"`
	// Processes is the instance's process count; Incus reports -1 when it does not know it.
	Processes int `json:"processes"`
	Network   map[string]struct {
		HostName  string `json:"host_name"`
		Addresses []struct {
			Family  string `json:"family"`
			Address string `json:"address"`
			Scope   string `json:"scope"`
		} `json:"addresses"`
	} `json:"network"`
}

// Attach implements sandbox.Runtime; the device is named after the volume.
func (c *Client) Attach(ctx context.Context, name string, m sandbox.Mount) error {
	r, err := c.do(ctx, http.MethodGet, inst(name), nil, nil, nil)
	if err != nil {
		return err
	}
	var in instance
	if err := json.Unmarshal(r.Metadata, &in); err != nil {
		return err
	}
	if d, ok := in.Devices[m.Volume]; ok && d["path"] == m.Path && d["source"] == m.Volume {
		return nil
	}
	err = c.sync(ctx, http.MethodPatch, inst(name), map[string]any{"devices": map[string]any{m.Volume: map[string]string{
		"type": "disk", "pool": c.pool, "source": m.Volume, "path": m.Path}}})
	return err
}

// Push implements sandbox.Runtime: parents are created first (Incus refuses a file in a missing directory), then
// each file replaces what was there.
func (c *Client) Push(ctx context.Context, name string, files ...sandbox.File) error {
	made := map[string]bool{}
	for _, f := range files {
		if !path.IsAbs(f.Path) {
			return fmt.Errorf("incus push: %q is not absolute", f.Path)
		}
		var dirs []string
		for d := path.Dir(f.Path); d != "/" && !made[d]; d = path.Dir(d) {
			dirs = append(dirs, d)
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			if err := c.pushOne(ctx, name, dirs[i], nil, "directory", 0o755, 0, 0); err != nil {
				return err
			}
			made[dirs[i]] = true
		}
		if err := c.pushOne(ctx, name, f.Path, f.Content, "file", f.Mode, f.UID, f.GID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) pushOne(ctx context.Context, name, p string, content []byte, typ string, mode os.FileMode, uid, gid int) error {
	if mode == 0 {
		mode = 0o644
	}
	h := http.Header{}
	h.Set("X-Incus-type", typ)
	h.Set("X-Incus-mode", fmt.Sprintf("%04o", mode.Perm()))
	h.Set("X-Incus-uid", strconv.Itoa(uid))
	h.Set("X-Incus-gid", strconv.Itoa(gid))
	if typ == "file" {
		h.Set("X-Incus-write", "overwrite")
		h.Set("Content-Type", "application/octet-stream")
	}
	if content == nil {
		content = []byte{}
	}
	_, err := c.do(ctx, http.MethodPost, inst(name)+"/files", url.Values{"path": {p}}, content, h)
	if err != nil {
		return fmt.Errorf("push %s: %w", p, err)
	}
	return nil
}

// Exec implements sandbox.Runtime: a non-interactive exec with recorded output, waited for at most c.Timeout;
// the output logs are read and deleted.
func (c *Client) Exec(ctx context.Context, name string, cmd sandbox.Command) (sandbox.Result, error) {
	timeout := cmd.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	body := map[string]any{"command": cmd.Args, "environment": map[string]string{}, "record-output": true,
		"wait-for-websocket": false, "interactive": false, "user": 0, "group": 0}
	r, err := c.do(ctx, http.MethodPost, inst(name)+"/exec", nil, body, nil)
	if err != nil {
		return sandbox.Result{}, err
	}
	op, err := c.wait(ctx, r.Operation, timeout)
	if err != nil {
		// Never leave the command running past its bound.
		_, _ = c.do(context.WithoutCancel(ctx), http.MethodDelete, strings.SplitN(r.Operation, "?", 2)[0], nil, nil, nil)
		return sandbox.Result{}, err
	}
	var md struct {
		Return int               `json:"return"`
		Output map[string]string `json:"output"`
	}
	if err := json.Unmarshal(op.Metadata, &md); err != nil {
		return sandbox.Result{}, err
	}
	res := sandbox.Result{ExitCode: md.Return}
	for fd, dst := range map[string]*[]byte{"1": &res.Stdout, "2": &res.Stderr} {
		p, ok := md.Output[fd]
		if !ok {
			continue
		}
		p = strings.SplitN(p, "?", 2)[0]
		*dst, err = c.raw(ctx, p)
		if err != nil {
			return res, err
		}
		_, _ = c.do(ctx, http.MethodDelete, p, nil, nil, nil)
	}
	return res, nil
}

// raw fetches a file the API serves as is (exec output logs).
func (c *Client) raw(ctx context.Context, p string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(p, nil), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, apiError(resp.StatusCode, p)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// State implements sandbox.Runtime.
func (c *Client) State(ctx context.Context, name string) (sandbox.State, error) {
	r, err := c.do(ctx, http.MethodGet, inst(name), url.Values{"recursion": {"1"}}, nil, nil)
	if err != nil {
		return sandbox.State{}, err
	}
	var in instance
	if err := json.Unmarshal(r.Metadata, &in); err != nil {
		return sandbox.State{}, err
	}
	if in.State == nil {
		r, err := c.do(ctx, http.MethodGet, inst(name)+"/state", nil, nil, nil)
		if err != nil {
			return sandbox.State{}, err
		}
		in.State = &instanceState{}
		if err := json.Unmarshal(r.Metadata, in.State); err != nil {
			return sandbox.State{}, err
		}
	}
	return toState(in), nil
}

func toState(in instance) sandbox.State {
	s := sandbox.State{Name: in.Name, Arch: goArch(in.Architecture)}
	switch strings.ToLower(in.Status) {
	case "running":
		s.Status = sandbox.StatusRunning
	case "stopped":
		s.Status = sandbox.StatusStopped
	default:
		s.Status = sandbox.StatusOther
	}
	if a, err := netip.ParseAddr(in.Devices["eth0"]["ipv4.address"]); err == nil {
		s.Address = a
	}
	if n, err := strconv.Atoi(in.Config["limits.processes"]); err == nil && n > 0 {
		s.ProcessLimit = n
	}
	if st := in.State; st != nil {
		s.Processes = max(st.Processes, 0)
		if n, ok := st.Network["eth0"]; ok {
			s.HostIface = n.HostName
			for _, a := range n.Addresses {
				if a.Family == "inet" && a.Scope == "global" {
					s.IPv4 = a.Address
					break
				}
			}
		}
	}
	return s
}

func goArch(a string) string {
	switch a {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return a
}

// HostMemory implements sandbox.Runtime from /1.0/resources' memory.total (the project-restricted certificate may
// read it, measured).
func (c *Client) HostMemory(ctx context.Context) (int64, error) {
	r, err := c.do(ctx, http.MethodGet, "/1.0/resources", nil, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("resources: %w", err)
	}
	var res struct {
		Memory struct {
			Total int64 `json:"total"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(r.Metadata, &res); err != nil {
		return 0, fmt.Errorf("resources: %w", err)
	}
	if res.Memory.Total <= 0 {
		return 0, errors.New("incus: resources report no host memory")
	}
	return res.Memory.Total, nil
}

// List implements sandbox.Runtime.
func (c *Client) List(ctx context.Context) ([]sandbox.State, error) {
	r, err := c.do(ctx, http.MethodGet, "/1.0/instances", url.Values{"recursion": {"2"}}, nil, nil)
	if err != nil {
		return nil, err
	}
	var ins []instance
	if err := json.Unmarshal(r.Metadata, &ins); err != nil {
		return nil, err
	}
	out := make([]sandbox.State, 0, len(ins))
	for _, in := range ins {
		out = append(out, toState(in))
	}
	return out, nil
}
