package incus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandbox"
)

// fake is a small Incus: instances, files, exec, volumes, operations that finish at once.
type fake struct {
	mu        sync.Mutex
	instances map[string]*fakeInst
	volumes   map[string]bool
	ops       map[string]map[string]any // id -> metadata (status "Success" or err)
	logs      map[string]string
	n         int
	projects  []string
	// bridges are the host bridges and their ports; a NIC's parent not in it is missing.
	bridges map[string][]string
	// threads are the host's CPU threads /1.0/resources serves, one slice per socket (thread ID -> online); nil
	// answers 403 as Incus does to a certificate without access. resourceGets counts the requests.
	threads      []map[int]bool
	resourceGets int
	// isolated are thread IDs /1.0/resources reports isolated; resourcesDown answers it with a 500.
	isolated      map[int]bool
	resourcesDown bool
	// memTotal is the host RAM /1.0/resources reports in memory.total.
	memTotal int64
	// aliases are the image aliases and the fingerprints they name.
	aliases map[string]string
	// patchConfigFails refuses every PATCH carrying config, as Incus does to a CPU set naming a gone CPU.
	patchConfigFails bool
	// patches counts the instance PATCHes and PUTs carrying config.
	patches int
}

type fakeInst struct {
	status  string
	config  map[string]string
	devices map[string]map[string]string
	files   map[string]string // path -> content; "" + dir marker for directories
	dirs    map[string]bool
	// processes is the count the state reports; 0 reports 14.
	processes int
}

func newFake() *fake {
	return &fake{instances: map[string]*fakeInst{}, volumes: map[string]bool{}, ops: map[string]map[string]any{},
		logs: map[string]string{}, bridges: map[string][]string{"flowbr0": {"veth0"}}}
}

func stringMap(v any) map[string]string {
	m := map[string]string{}
	for k, vv := range v.(map[string]any) {
		m[k] = vv.(string)
	}
	return m
}

func write(w http.ResponseWriter, v map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func sync200(w http.ResponseWriter, md any) {
	write(w, map[string]any{"type": "sync", "status": "Success", "status_code": 200, "metadata": md})
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	write(w, map[string]any{"type": "error", "error_code": code, "error": msg})
}

// async records an operation with the given outcome and answers with it.
func (f *fake) async(w http.ResponseWriter, errMsg string, md map[string]any) {
	f.n++
	id := "op" + string(rune('a'+f.n))
	op := map[string]any{"id": id, "status": "Success", "status_code": 200, "metadata": md}
	if errMsg != "" {
		op["status"], op["status_code"], op["err"] = "Failure", 400, errMsg
	}
	f.ops[id] = op
	w.WriteHeader(http.StatusAccepted)
	write(w, map[string]any{"type": "async", "status": "Operation created", "operation": "/1.0/operations/" + id,
		"metadata": op})
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects = append(f.projects, r.URL.Query().Get("project"))
	p := r.URL.Path
	parts := strings.Split(strings.TrimPrefix(p, "/1.0/"), "/")
	var body map[string]any
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case parts[0] == "resources":
		f.resourceGets++
		switch {
		case f.resourcesDown:
			fail(w, 500, "Failed to load resources")
			return
		case f.threads == nil:
			fail(w, 403, "Forbidden")
			return
		}
		var sockets []any
		for _, s := range f.threads {
			var cores []any
			for id, online := range s { // one thread per core
				cores = append(cores, map[string]any{"threads": []any{map[string]any{"id": id, "online": online,
					"isolated": f.isolated[id]}}})
			}
			sockets = append(sockets, map[string]any{"cores": cores})
		}
		sync200(w, map[string]any{"cpu": map[string]any{"sockets": sockets},
			"memory": map[string]any{"used": f.memTotal / 2, "total": f.memTotal}})
	case parts[0] == "operations" && len(parts) == 3 && parts[2] == "wait":
		op, ok := f.ops[parts[1]]
		if !ok {
			fail(w, 404, "Operation not found")
			return
		}
		if parts[1] == "hang" {
			op = map[string]any{"id": "hang", "status": "Running"}
		}
		sync200(w, op)
	case parts[0] == "operations" && r.Method == http.MethodDelete:
		sync200(w, map[string]any{})
	case parts[0] == "instances" && len(parts) == 1 && r.Method == http.MethodPost:
		name := body["name"].(string)
		if _, ok := f.instances[name]; ok {
			fail(w, 409, "Instance \""+name+"\" already exists")
			return
		}
		in := &fakeInst{status: "Stopped", config: map[string]string{}, devices: map[string]map[string]string{},
			files: map[string]string{}, dirs: map[string]bool{"/": true, "/etc": true, "/opt": true,
				"/etc/systemd/network": true}}
		if c, ok := body["config"].(map[string]any); ok {
			for k, v := range c {
				in.config[k] = v.(string)
			}
		}
		if d, ok := body["devices"].(map[string]any); ok {
			for k, v := range d {
				in.devices[k] = stringMap(v)
			}
		}
		f.instances[name] = in
		f.async(w, "", nil)
	case parts[0] == "instances" && len(parts) == 1:
		var out []map[string]any
		for name, in := range f.instances {
			out = append(out, f.describe(name, in, true))
		}
		sync200(w, out)
	case parts[0] == "instances":
		in, ok := f.instances[parts[1]]
		if !ok {
			fail(w, 404, "Instance not found")
			return
		}
		f.instance(w, r, parts, in, body)
	case parts[0] == "networks" && len(parts) == 3 && parts[2] == "state":
		ports, ok := f.bridges[parts[1]]
		switch {
		case !ok:
			fail(w, 404, "Network not found")
		case parts[1] == "eth0":
			sync200(w, map[string]any{"type": "broadcast"})
		default:
			sync200(w, map[string]any{"type": "broadcast", "bridge": map[string]any{"upper_devices": ports}})
		}
	case parts[0] == "storage-pools" && len(parts) == 5 && r.Method == http.MethodGet:
		if !f.volumes[parts[4]] {
			fail(w, 404, "Storage pool volume not found")
			return
		}
		sync200(w, map[string]any{})
	case parts[0] == "storage-pools" && r.Method == http.MethodPost:
		f.volumes[body["name"].(string)] = true
		f.async(w, "", nil)
	case parts[0] == "images" && len(parts) == 3 && parts[1] == "aliases" && r.Method == http.MethodGet:
		target, ok := f.aliases[parts[2]]
		if !ok {
			fail(w, 404, "Image alias not found")
			return
		}
		sync200(w, map[string]any{"name": parts[2], "target": target, "type": "container"})
	default:
		fail(w, 404, "not found "+p)
	}
}

func (f *fake) describe(name string, in *fakeInst, state bool) map[string]any {
	md := map[string]any{"name": name, "status": in.status, "architecture": "aarch64", "devices": in.devices,
		"config": in.config, "created_at": "2026-11-26T12:00:00Z"}
	if state {
		md["state"] = f.state(in)
	}
	return md
}

func (f *fake) state(in *fakeInst) map[string]any {
	procs := 14
	if in.processes != 0 {
		procs = in.processes
	}
	st := map[string]any{"status": in.status, "processes": procs, "memory": map[string]any{"usage": 1000},
		"disk": map[string]any{"root": map[string]any{"usage": 5}}}
	if in.status == "Running" {
		st["network"] = map[string]any{"eth0": map[string]any{"hwaddr": "00:16:3e:00:00:01", "host_name": "veth0",
			"addresses": []any{
				map[string]any{"family": "inet6", "address": "fe80::1", "scope": "link"},
				map[string]any{"family": "inet", "address": in.devices["eth0"]["ipv4.address"], "scope": "global"}}}}
	}
	return st
}

func (f *fake) instance(w http.ResponseWriter, r *http.Request, parts []string, in *fakeInst, body map[string]any) {
	name := parts[1]
	sub := ""
	if len(parts) > 2 {
		sub = parts[2]
	}
	switch {
	case sub == "" && r.Method == http.MethodGet:
		sync200(w, f.describe(name, in, r.URL.Query().Get("recursion") == "1"))
	case sub == "" && r.Method == http.MethodDelete:
		if in.status == "Running" {
			f.async(w, "Instance is running", nil)
			return
		}
		delete(f.instances, name)
		f.async(w, "", nil)
	case sub == "" && (r.Method == http.MethodPatch || r.Method == http.MethodPut):
		// PATCH replaces each device it is given whole and keeps the others; PUT replaces them all. Incus refuses
		// IPv4 filtering on an unmanaged parent without an address (measured).
		if d, ok := body["devices"].(map[string]any); ok {
			for _, v := range d {
				if m := stringMap(v); m["security.ipv4_filtering"] == "true" && m["ipv4.address"] == "" {
					fail(w, 500, `Invalid devices: Device validation failed for "eth0": IPv4 filtering requires a manually specified ipv4.address when using an unmanaged parent bridge`)
					return
				}
			}
			if r.Method == http.MethodPut {
				in.devices = map[string]map[string]string{}
			}
			for k, v := range d {
				in.devices[k] = stringMap(v)
			}
		}
		if c, ok := body["config"].(map[string]any); ok {
			f.patches++
			if f.patchConfigFails {
				fail(w, 400, "Invalid config: Invalid CPU set")
				return
			}
			for k, v := range c {
				if v.(string) == "" { // Incus stores no empty value: the key is unset
					delete(in.config, k)
					continue
				}
				in.config[k] = v.(string)
			}
		}
		f.async(w, "", nil)
	case sub == "state" && r.Method == http.MethodGet:
		sync200(w, f.state(in))
	case sub == "state":
		switch body["action"] {
		case "start":
			if in.status == "Running" {
				f.async(w, "The instance is already running", nil)
				return
			}
			if p := in.devices["eth0"]["parent"]; p != "" && f.bridges[p] == nil {
				f.async(w, `Failed to start device "eth0": Parent device "`+p+`" doesn't exist`, nil)
				return
			}
			in.status = "Running"
		case "stop":
			if in.status == "Stopped" {
				f.async(w, "The instance is already stopped", nil)
				return
			}
			if body["force"] != true && in.config["late"] == "true" { // the shutdown ends just past the timeout
				in.status = "Stopped"
				f.async(w, "shutdown timed out", nil)
				return
			}
			if body["force"] != true && in.config["stuck"] == "true" {
				f.async(w, "shutdown timed out", nil)
				return
			}
			in.status = "Stopped"
		}
		f.async(w, "", nil)
	case sub == "files":
		// Incus serves the file API on stopped containers too (measured).
		p := r.URL.Query().Get("path")
		if !in.dirs[path.Dir(p)] {
			fail(w, 404, "Not Found")
			return
		}
		if r.Header.Get("X-Incus-type") == "directory" {
			in.dirs[p] = true
		} else {
			b, _ := io.ReadAll(r.Body)
			in.files[p] = r.Header.Get("X-Incus-mode") + ":" + string(b)
		}
		sync200(w, map[string]any{})
	case sub == "exec":
		cmd := body["command"].([]any)
		if cmd[0] == "hang" {
			w.WriteHeader(http.StatusAccepted)
			write(w, map[string]any{"type": "async", "operation": "/1.0/operations/hang"})
			return
		}
		f.n++
		out := "/1.0/instances/" + name + "/logs/exec-output/exec_" + string(rune('a'+f.n))
		f.logs[out+".stdout"], f.logs[out+".stderr"] = "out:"+cmd[len(cmd)-1].(string), "err"
		f.async(w, "", map[string]any{"return": 3, "output": map[string]any{"1": out + ".stdout", "2": out + ".stderr"}})
	case sub == "logs":
		p := r.URL.Path
		if r.Method == http.MethodDelete {
			delete(f.logs, p)
			sync200(w, map[string]any{})
			return
		}
		_, _ = io.WriteString(w, f.logs[p])
	default:
		fail(w, 404, "not found")
	}
}

func selfSigned(t *testing.T, cn string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{cn}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der
}

func serve(t *testing.T, f *fake) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewUnstartedServer(f)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cert, _ := selfSigned(t, "flow-backend")
	return srv, newClient(Config{URL: srv.URL, Project: "flow"}, cert, srv.Certificate().Raw)
}

func TestLifecycle(t *testing.T) {
	f := newFake()
	_, c := serve(t, f)
	ctx := context.Background()
	spec := sandbox.Spec{Name: "sb1", Image: "flow-base", NIC: testNIC("172.30.128.1"), Nesting: true,
		Limits: sandbox.Limits{CPUs: 2, MemoryBytes: 1 << 30, Processes: 32768}}
	if err := c.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, spec); !errors.Is(err, sandbox.ErrExists) {
		t.Errorf("second create: %v", err)
	}
	if got := f.instances["sb1"].config; got["security.nesting"] != "true" || got["limits.memory"] != "1073741824" ||
		got["limits.processes"] != "32768" {
		t.Errorf("config %v", got)
	}
	want := map[string]string{"type": "nic", "nictype": "bridged", "parent": "flowbr0", "name": "eth0",
		"security.port_isolation": "true", "security.mac_filtering": "true", "security.ipv4_filtering": "true",
		"ipv4.address": "172.30.128.1"}
	if got := f.instances["sb1"].devices["eth0"]; !maps.Equal(got, want) {
		t.Errorf("eth0 = %v", got)
	}
	if got := f.instances["sb1"].files[layout.NetworkConfig]; !strings.HasPrefix(got, "0644:") ||
		!strings.Contains(got, "Address=172.30.128.1/16\n") {
		t.Errorf("guest network config of the stopped instance: %q", got)
	}
	if err := c.Start(ctx, "sb1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx, "sb1"); err != nil {
		t.Errorf("starting a running instance: %v", err)
	}
	st, err := c.State(ctx, "sb1")
	if err != nil || st.Status != sandbox.StatusRunning || st.IPv4 != "172.30.128.1" || st.Arch != "arm64" ||
		st.Address.String() != "172.30.128.1" || st.HostIface != "veth0" || st.Processes != 14 ||
		st.ProcessLimit != 32768 {
		t.Fatalf("State = %+v, %v", st, err)
	}
	// Incus reports -1 processes when it does not know the count: unknown, 0.
	f.instances["sb1"].processes = -1
	if st, err := c.State(ctx, "sb1"); err != nil || st.Processes != 0 {
		t.Errorf("State with processes -1 = %+v, %v", st, err)
	}
	f.instances["sb1"].processes = 0
	if err := c.SetNIC(ctx, "sb1", testNIC("172.30.128.2")); !errors.Is(err, sandbox.ErrState) {
		t.Errorf("SetNIC on a running instance: %v", err)
	}
	err = c.Push(ctx, "sb1", sandbox.File{Path: "/opt/flow/releases/v1/flowd", Content: []byte("bin"), Mode: 0o755},
		sandbox.File{Path: "/opt/flow/releases/v1/sidecar.tar", Content: []byte("tar")},
		sandbox.File{Path: "/etc/flow/flowd.json", Content: []byte("{}"), Mode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb1"].files["/opt/flow/releases/v1/flowd"]; got != "0755:bin" {
		t.Errorf("pushed %q", got)
	}
	if err := c.Push(ctx, "sb1", sandbox.File{Path: "relative"}); err == nil {
		t.Error("relative path pushed")
	}
	res, err := c.Exec(ctx, "sb1", sandbox.Command{Args: []string{"sh", "-c", "true"}, Timeout: time.Second})
	if err != nil || res.ExitCode != 3 || string(res.Stdout) != "out:true" || string(res.Stderr) != "err" {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	if len(f.logs) != 0 {
		t.Errorf("exec logs left: %v", f.logs)
	}
	if _, err := c.Exec(ctx, "sb1", sandbox.Command{Args: []string{"hang"}, Timeout: time.Millisecond}); err == nil {
		t.Error("a hanging exec returned no error")
	}
	if err := c.EnsureVolume(ctx, sandbox.Volume{Name: "home"}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureVolume(ctx, sandbox.Volume{Name: "home"}); err != nil {
		t.Fatal(err)
	}
	m := sandbox.Mount{Volume: "home", Path: "/srv/flow-home"}
	if err := c.Attach(ctx, "sb1", m); err != nil {
		t.Fatal(err)
	}
	n := f.n
	if err := c.Attach(ctx, "sb1", m); err != nil || f.n != n {
		t.Errorf("second attach changed something: %v", err)
	}
	if err := c.SetLimits(ctx, "sb1", sandbox.Limits{CPUs: 4}); err != nil {
		t.Error(err)
	}
	// A limit set back to 0 is lifted, not kept from before: memory and processes were set at create, CPUs just now.
	if got := f.instances["sb1"].config; got["limits.cpu"] != "4" || got["limits.memory"] != "" ||
		got["limits.processes"] != "" {
		t.Errorf("limits after SetLimits{CPUs: 4}: %v", got)
	}
	if err := c.SetLimits(ctx, "sb1", sandbox.Limits{Processes: 4096}); err != nil {
		t.Error(err)
	}
	if got := f.instances["sb1"].config["limits.processes"]; got != "4096" {
		t.Errorf("limits.processes after SetLimits{Processes: 4096}: %q", got)
	}
	if err := c.SetLimits(ctx, "sb1", sandbox.Limits{}); err != nil {
		t.Error(err)
	}
	if got := f.instances["sb1"].config; got["limits.cpu"] != "" || got["limits.memory"] != "" ||
		got["limits.processes"] != "" {
		t.Errorf("limits after SetLimits{}: %v", got)
	}
	// SetLiveLimits touches limits.cpu and, when asked, limits.processes, in one PATCH: memory set before stays.
	if err := c.SetLimits(ctx, "sb1", sandbox.Limits{MemoryBytes: 1 << 30, Processes: 4096}); err != nil {
		t.Error(err)
	}
	patches := f.patches
	if err := c.SetLiveLimits(ctx, "sb1", sandbox.LiveLimits{CPUs: 2, Processes: 8192, SetProcesses: true}); err != nil {
		t.Error(err)
	}
	if got := f.instances["sb1"].config; got["limits.cpu"] != "2" || got["limits.processes"] != "8192" ||
		got["limits.memory"] != "1073741824" || f.patches != patches+1 {
		t.Errorf("limits after SetLiveLimits{2, 8192}: %v, %d PATCHes", got, f.patches-patches)
	}
	// Without SetProcesses the process limit stays as it is.
	if err := c.SetLiveLimits(ctx, "sb1", sandbox.LiveLimits{Processes: 100}); err != nil {
		t.Error(err)
	}
	if got := f.instances["sb1"].config; got["limits.cpu"] != "" || got["limits.processes"] != "8192" ||
		got["limits.memory"] != "1073741824" {
		t.Errorf("limits after SetLiveLimits{0}: %v", got)
	}
	// Processes 0 is sent empty: the key goes only then, 8192 before proves it was sent.
	if err := c.SetLiveLimits(ctx, "sb1", sandbox.LiveLimits{SetProcesses: true}); err != nil {
		t.Error(err)
	}
	if got := f.instances["sb1"].config; got["limits.processes"] != "" || got["limits.memory"] != "1073741824" {
		t.Errorf("limits after SetLiveLimits{processes 0}: %v", got)
	}
	if err := c.SetLimits(ctx, "sb1", sandbox.Limits{}); err != nil {
		t.Error(err)
	}
	if err := c.Delete(ctx, "sb1"); !errors.Is(err, sandbox.ErrState) {
		t.Errorf("delete of a running instance: %v", err)
	}
	f.instances["sb1"].config["stuck"] = "true"
	if err := c.Stop(ctx, "sb1", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(ctx, "sb1", time.Second); err != nil {
		t.Errorf("stopping a stopped instance: %v", err)
	}
	if err := c.SetNIC(ctx, "sb1", testNIC("172.30.128.9")); err != nil {
		t.Fatal(err)
	}
	if d, g := f.instances["sb1"].devices["eth0"], f.instances["sb1"].files[layout.NetworkConfig]; d["ipv4.address"] != "172.30.128.9" ||
		!strings.Contains(g, "Address=172.30.128.9/16\n") {
		t.Errorf("SetNIC: device %v, guest %q", d, g)
	}
	if err := c.SetNIC(ctx, "sb1", sandbox.NIC{Bridge: "flowbr0"}); err == nil {
		t.Error("a filtered NIC without address was accepted")
	}
	if err := c.Create(ctx, sandbox.Spec{Name: "sb2", Image: "flow-base", NIC: testNIC("172.30.128.10")}); err != nil {
		t.Fatal(err)
	}
	list, err := c.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if err := c.Delete(ctx, "sb2"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.State(ctx, "sb2"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("state of a deleted instance: %v", err)
	}
	for _, p := range f.projects {
		if p != "flow" {
			t.Fatalf("a request outside the project: %q", p)
		}
	}
}

// A guest that finishes its shutdown just past the clean stop's timeout is stopped: the forced stop's "already
// stopped" is no failure.
func TestStop_finishedMeanwhile(t *testing.T) {
	f := newFake()
	_, c := serve(t, f)
	ctx := context.Background()
	if err := c.Create(ctx, sandbox.Spec{Name: "sb1", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx, "sb1"); err != nil {
		t.Fatal(err)
	}
	f.instances["sb1"].config["late"] = "true"
	if err := c.Stop(ctx, "sb1", time.Second); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if st, err := c.State(ctx, "sb1"); err != nil || st.Status != sandbox.StatusStopped {
		t.Errorf("State = %+v, %v", st, err)
	}
}

func testNIC(addr string) sandbox.NIC {
	return sandbox.NIC{Bridge: "flowbr0", Address: netip.PrefixFrom(netip.MustParseAddr(addr), 16),
		Gateway: netip.MustParseAddr("172.30.0.1"), Resolvers: []netip.Addr{netip.MustParseAddr("1.1.1.1")}}
}

// A missing bridge is ErrNetworkMissing both when asked for and when Incus refuses a start for it.
func TestHostMemory(t *testing.T) {
	f := newFake()
	_, c := serve(t, f)
	ctx := context.Background()
	if _, err := c.HostMemory(ctx); err == nil {
		t.Error("refused resources: no error")
	}
	f.threads = []map[int]bool{{0: true}}
	if _, err := c.HostMemory(ctx); err == nil {
		t.Error("no memory.total: no error")
	}
	f.memTotal = 16816517120 // flow-dev
	got, err := c.HostMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != 16816517120 {
		t.Errorf("HostMemory = %d, want 16816517120", got)
	}
	if !slices.Contains(f.projects, "flow") {
		t.Error("resources not asked for Flow's project")
	}
}

// ImageStale compares the instance's volatile.base_image with the alias' target; nothing to compare is false.
func TestImageStale(t *testing.T) {
	f := newFake()
	_, c := serve(t, f)
	ctx := context.Background()
	if _, err := c.ImageStale(ctx, "missing", "flow-base"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("missing instance: %v", err)
	}
	if err := c.Create(ctx, sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	f.aliases = map[string]string{"flow-base": "aaa"}
	if stale, err := c.ImageStale(ctx, "sb", "flow-base"); err != nil || stale {
		t.Errorf("no base image recorded: %v, %v", stale, err)
	}
	f.instances["sb"].config["volatile.base_image"] = "aaa"
	if stale, err := c.ImageStale(ctx, "sb", "flow-base"); err != nil || stale {
		t.Errorf("same image: %v, %v", stale, err)
	}
	f.aliases["flow-base"] = "bbb"
	if stale, err := c.ImageStale(ctx, "sb", "flow-base"); err != nil || !stale {
		t.Errorf("newer image: %v, %v", stale, err)
	}
	if stale, err := c.ImageStale(ctx, "sb", "aaa"); err != nil || stale {
		t.Errorf("no alias: %v, %v", stale, err)
	}
	if !slices.Contains(f.projects, "flow") {
		t.Error("not asked in Flow's project")
	}
}

func TestBridge(t *testing.T) {
	f := newFake()
	_, c := serve(t, f)
	ctx := context.Background()
	if ports, err := c.BridgePorts(ctx, "flowbr0"); err != nil || !slices.Equal(ports, []string{"veth0"}) {
		t.Errorf("ports %v, %v", ports, err)
	}
	if _, err := c.BridgePorts(ctx, "gone"); !errors.Is(err, sandbox.ErrNetworkMissing) {
		t.Errorf("missing bridge: %v", err)
	}
	f.bridges["eth0"] = nil
	if _, err := c.BridgePorts(ctx, "eth0"); err == nil || errors.Is(err, sandbox.ErrNetworkMissing) {
		t.Errorf("not a bridge: %v", err)
	}
	if err := c.Create(ctx, sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	delete(f.bridges, "flowbr0")
	if err := c.Start(ctx, "sb"); !errors.Is(err, sandbox.ErrNetworkMissing) {
		t.Errorf("start without bridge: %v", err)
	}
	if err := c.SetNIC(ctx, "missing", testNIC("172.30.128.1")); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("SetNIC of a missing instance: %v", err)
	}
}

func TestPinRefusesAnotherServer(t *testing.T) {
	srv := httptest.NewTLSServer(newFake())
	defer srv.Close()
	cert, other := selfSigned(t, "other")
	c := newClient(Config{URL: srv.URL, Project: "flow"}, cert, other)
	if _, err := c.List(context.Background()); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("unpinned server accepted: %v", err)
	}
}

func TestNew_readsTheFiles(t *testing.T) {
	dir := t.TempDir()
	cert, der := selfSigned(t, "flow-backend")
	keyDER, _ := x509.MarshalECPrivateKey(cert.PrivateKey.(*ecdsa.PrivateKey))
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	files := map[string][]byte{"client.crt": certPEM, "server.crt": certPEM,
		"client.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), "bad.crt": []byte("x")}
	for name, b := range files {
		_ = os.WriteFile(filepath.Join(dir, name), b, 0o600)
	}
	cfg := Config{URL: "https://127.0.0.1:8443/", Project: "flow", CertFile: filepath.Join(dir, "client.crt"),
		KeyFile: filepath.Join(dir, "client.key"), ServerCertFile: filepath.Join(dir, "server.crt")}
	if c, err := New(cfg); err != nil || c.base != "https://127.0.0.1:8443" || c.pool != "default" {
		t.Fatalf("New = %+v, %v", c, err)
	}
	for _, mod := range []func(*Config){
		func(c *Config) { c.CertFile = "missing" },
		func(c *Config) { c.ServerCertFile = "missing" },
		func(c *Config) { c.ServerCertFile = filepath.Join(dir, "bad.crt") },
	} {
		bad := cfg
		mod(&bad)
		if _, err := New(bad); err == nil {
			t.Errorf("New(%+v) succeeded", bad)
		}
	}
}

func TestErrors(t *testing.T) {
	for msg, want := range map[string]error{"Instance is not running": sandbox.ErrState,
		`Failed to start device "eth0": Parent device "flowbr0" doesn't exist`: sandbox.ErrNetworkMissing} {
		if err := apiError(400, msg); !errors.Is(err, want) {
			t.Errorf("%q → %v", msg, err)
		}
	}
	if err := apiError(500, "boom"); errors.Is(err, sandbox.ErrState) || errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("500 mapped to %v", err)
	}
	if goArch("x86_64") != "amd64" || goArch("riscv64") != "riscv64" {
		t.Error("goArch")
	}
	if s := toState(instance{Status: "Frozen"}); s.Status != sandbox.StatusOther {
		t.Errorf("frozen → %s", s.Status)
	}
}

// A sandbox without a CPU count is pinned off the host's lowest online threads, the set read from the host once;
// an explicit count stays a plain number, and a reserve leaving no thread is no reserve.
func TestCPUReserve(t *testing.T) {
	ctx := context.Background()
	twoSockets := []map[int]bool{{3: true, 0: true, 1: true, 2: true}, {4: true, 5: true, 6: false, 7: true}}
	for _, tc := range []struct {
		name     string
		threads  []map[int]bool
		reserved int
		cpus     int
		want     string
	}{
		{"reserve 1", twoSockets, 1, 0, "1-5,7"},
		{"reserve 2", twoSockets, 2, 0, "2-5,7"},
		{"no reserve", twoSockets, 0, 0, ""},
		{"explicit count", twoSockets, 1, 4, "4"},
		{"one thread left", []map[int]bool{{0: true, 1: true}}, 1, 0, "1-1"},
		{"one thread", []map[int]bool{{0: true, 1: false}}, 1, 0, ""},
		{"reserve all", []map[int]bool{{0: true, 1: true}}, 2, 0, ""},
		{"reserve above", []map[int]bool{{0: true, 1: true}}, 3, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.threads = tc.threads
			_, c := serve(t, f)
			c.reserved = tc.reserved
			spec := sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1"),
				Limits: sandbox.Limits{CPUs: tc.cpus}}
			if err := c.Create(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if got := f.instances["sb"].config["limits.cpu"]; got != tc.want {
				t.Errorf("create: limits.cpu %q, want %q", got, tc.want)
			}
			if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{CPUs: 2}); err != nil {
				t.Fatal(err)
			}
			if err := c.SetLimits(ctx, "sb", sandbox.Limits{CPUs: tc.cpus}); err != nil {
				t.Fatal(err)
			}
			if got := f.instances["sb"].config["limits.cpu"]; got != tc.want {
				t.Errorf("SetLimits: limits.cpu %q, want %q", got, tc.want)
			}
			if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{CPUs: 2}); err != nil {
				t.Fatal(err)
			}
			if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{CPUs: tc.cpus}); err != nil {
				t.Fatal(err)
			}
			if got := f.instances["sb"].config["limits.cpu"]; got != tc.want {
				t.Errorf("SetLiveLimits(%d): limits.cpu %q, want %q", tc.cpus, got, tc.want)
			}
			wantGets := 1
			if tc.reserved == 0 || tc.cpus > 0 {
				wantGets = 0
			}
			if f.resourceGets != wantGets {
				t.Errorf("/1.0/resources asked %d times, want %d", f.resourceGets, wantGets)
			}
		})
	}
}

func TestCPUSetString(t *testing.T) {
	for _, tc := range []struct {
		ids  []int
		want string
	}{
		{[]int{1, 2, 3, 4, 5, 6, 7}, "1-7"},
		{[]int{1, 2, 3, 5, 6, 7}, "1-3,5-7"},
		{[]int{1, 3, 4, 9}, "1,3-4,9"},
		{[]int{4}, "4-4"},
		{nil, ""},
	} {
		if got := cpuSetString(tc.ids); got != tc.want {
			t.Errorf("cpuSetString(%v) = %q, want %q", tc.ids, got, tc.want)
		}
	}
}

// reserveClient serves f with a reserve of 1 and a clock the test moves.
func reserveClient(t *testing.T, f *fake) (*Client, *time.Time) {
	t.Helper()
	_, c := serve(t, f)
	c.reserved = 1
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

// Host threads that cannot be read lift no pin: SetLiveLimits with CPUs 0 sends nothing, SetLimits leaves limits.cpu out and
// still writes memory, a new sandbox starts without a limit. A transient failure is asked again after a minute.
func TestCPUReserve_unknownKeepsThePin(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.threads = []map[int]bool{{0: true, 1: true, 2: true, 3: true}, {4: true, 5: true, 6: true, 7: true}}
	c, now := reserveClient(t, f)
	if err := c.Create(ctx, sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb"].config["limits.cpu"]; got != "1-7" {
		t.Fatalf("create: limits.cpu %q, want 1-7", got)
	}
	f.instances["sb"].status = "Running"
	// The cached set expires only by a failed PATCH: refuse one, then let /1.0/resources fail.
	f.patchConfigFails = true
	if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{}); err == nil {
		t.Fatal("refused PATCH: no error")
	}
	f.patchConfigFails = false
	f.resourcesDown = true
	patches := f.patches
	if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{}); err != nil {
		t.Fatal(err)
	}
	if f.patches != patches || f.instances["sb"].config["limits.cpu"] != "1-7" {
		t.Errorf("SetLiveLimits(0) with threads unknown: %d PATCHes, limits.cpu %q", f.patches-patches,
			f.instances["sb"].config["limits.cpu"])
	}
	// The process limit still goes out, without limits.cpu.
	if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{Processes: 8192, SetProcesses: true}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb"].config; got["limits.cpu"] != "1-7" || got["limits.processes"] != "8192" {
		t.Errorf("SetLiveLimits(processes) with threads unknown: %v", got)
	}
	if err := c.SetLimits(ctx, "sb", sandbox.Limits{MemoryBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb"].config; got["limits.cpu"] != "1-7" || got["limits.memory"] != "1073741824" {
		t.Errorf("SetLimits with threads unknown: %v", got)
	}
	if err := c.Create(ctx, sandbox.Spec{Name: "sb2", Image: "flow-base", NIC: testNIC("172.30.128.2")}); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.instances["sb2"].config["limits.cpu"]; ok {
		t.Errorf("create with threads unknown: limits.cpu %q", got)
	}
	if f.resourceGets != 2 {
		t.Errorf("/1.0/resources asked %d times within the retry window, want 2", f.resourceGets)
	}
	f.resourcesDown = false
	*now = now.Add(cpuRetry)
	if err := c.SetLiveLimits(ctx, "sb2", sandbox.LiveLimits{}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb2"].config["limits.cpu"]; got != "1-7" || f.resourceGets != 3 {
		t.Errorf("after the retry window: limits.cpu %q, %d asks", got, f.resourceGets)
	}
}

// A certificate that may not read /1.0/resources is asked once; sandboxes still start, without a limit.
func TestCPUReserve_forbidden(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	c, now := reserveClient(t, f)
	if err := c.Create(ctx, sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.instances["sb"].config["limits.cpu"]; ok {
		t.Errorf("create: limits.cpu %q", got)
	}
	*now = now.Add(time.Hour)
	if err := c.SetLimits(ctx, "sb", sandbox.Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetLiveLimits(ctx, "sb", sandbox.LiveLimits{}); err != nil {
		t.Fatal(err)
	}
	if f.resourceGets != 1 {
		t.Errorf("/1.0/resources asked %d times, want 1", f.resourceGets)
	}
}

// Isolated threads are no sandbox's; a PATCH refused drops the cached set, the next call reads the host again.
func TestCPUReserve_isolatedAndRefused(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.threads = []map[int]bool{{0: true, 1: true, 2: true, 3: true}}
	f.isolated = map[int]bool{2: true}
	c, _ := reserveClient(t, f)
	if err := c.Create(ctx, sandbox.Spec{Name: "sb", Image: "flow-base", NIC: testNIC("172.30.128.1")}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb"].config["limits.cpu"]; got != "1,3" {
		t.Errorf("create: limits.cpu %q, want 1,3", got)
	}
	f.patchConfigFails = true
	if err := c.SetLimits(ctx, "sb", sandbox.Limits{}); err == nil {
		t.Fatal("refused PATCH: no error")
	}
	f.patchConfigFails = false
	f.threads = []map[int]bool{{0: true, 1: true, 2: true, 3: false}}
	f.isolated = nil
	if err := c.SetLimits(ctx, "sb", sandbox.Limits{}); err != nil {
		t.Fatal(err)
	}
	if got := f.instances["sb"].config["limits.cpu"]; got != "1-2" || f.resourceGets != 2 {
		t.Errorf("after a refused PATCH: limits.cpu %q, %d asks, want 1-2 and 2", got, f.resourceGets)
	}
}
