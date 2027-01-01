package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func tcpRow(local, state, inode string) string {
	return "   0: " + local + " 00000000:0000 " + state + " 00000000:00000000 00:00000000 00000000  1000        0 " +
		inode + " 1 0000000000000000 100 0 0 10 0\n"
}

func TestParseProcNetTCP(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		v6   bool
		in   string
		want []sock
	}{
		{"v4", false, tcpHeader +
			tcpRow("0100007F:0BB8", "0A", "11") + // 127.0.0.1:3000
			tcpRow("00000000:1F41", "0A", "12") + // 0.0.0.0:8001
			tcpRow("0200000A:1F42", "0A", "13") + // 10.0.0.2:8002
			tcpRow("0100007F:0BB8", "01", "0"), // established: skipped
			[]sock{{3000, 11, true, false}, {8001, 12, false, true}, {8002, 13, false, false}}},
		{"v6", true, tcpHeader +
			tcpRow("00000000000000000000000001000000:0BB9", "0A", "21") + // [::1]:3001
			tcpRow("00000000000000000000000000000000:0BBA", "0A", "22") + // [::]:3002
			tcpRow("0000000000000000FFFF00000100007F:0BBB", "0A", "23") + // [::ffff:127.0.0.1]:3003
			tcpRow("0000000000000000FFFF00000200000A:0BBC", "0A", "24") + // [::ffff:10.0.0.2]:3004
			tcpRow("00000000000000000000000001000000:0BB9", "06", "0"), // time-wait: skipped
			[]sock{{3001, 21, true, false}, {3002, 22, false, true}, {3003, 23, true, false}, {3004, 24, false, false}}},
		{"header only", false, tcpHeader, nil},
	} {
		got, err := parseProcNetTCP(strings.NewReader(c.in), c.v6)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	if _, err := parseProcNetTCP(strings.NewReader(tcpHeader+tcpRow("0100007F:0BB8", "0A", "11")), true); err == nil {
		t.Error("a v4 address in tcp6 parsed")
	}
}

func TestSocketInode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]uint64{"socket:[123]": 123, "pipe:[5]": 0, "socket:[x]": 0} {
		if got, ok := socketInode(in); got != want || ok != (want != 0) {
			t.Errorf("socketInode(%q) = %d, %v", in, got, ok)
		}
	}
}

// newPortScan reads the claims under the supervisor's root.
func TestNewPortScanClaims(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	claim := filepath.Join(root, layout.SessionClaim("proj", "a"))
	if err := os.MkdirAll(filepath.Dir(claim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim, []byte("s1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(Options{Root: root}).newPortScan()
	if got := p.sessionOfDir(filepath.Join(root, layout.SessionDir("proj", "a"), "repo")); got != "s1" {
		t.Errorf("claimed directory: %q", got)
	}
}

func TestDockerContainers(t *testing.T) {
	t.Parallel()
	sock, ln := shortSocket(t)
	srv := &http.Server{ReadHeaderTimeout: waittest.HangGuard, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"Names": []string{"/web"},
			"Ports": []map[string]any{{"PrivatePort": 80, "PublicPort": 3004, "Type": "tcp"}}}})
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	cs, err := dockerContainers(context.Background(), sock)
	if want := []container{{Names: []string{"/web"}, Ports: []containerPort{{PublicPort: 3004}}}}; err != nil ||
		!reflect.DeepEqual(cs, want) {
		t.Errorf("%+v, %v", cs, err)
	}
}

func TestUnitOfCgroup(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][2]string{
		"0::/system.slice/flow-session-abc.service\n":            {unitSession, "abc"},
		"0::/system.slice/flow-session-abc.service/sub/deeper\n": {unitSession, "abc"},
		"0::/system.slice/flow-term-t1.service\n":                {unitTerm, "t1"},
		"0::/system.slice/flow-job-setup-1.service/x\n":          {unitJob, "setup-1"},
		"0::/system.slice/flow-opencode.service\n":               {unitOpenCode, ""},
		"0::/system.slice/docker.service\n":                      {unitDocker, ""},
		"0::/system.slice/docker-0123abcd.scope\n":               {unitDocker, ""},
		"0::/system.slice/docker-0123abcd.scope/init\n":          {unitDocker, ""},
		"0::/system.slice/flowd.service\n":                       {"", ""},
		"0::/system.slice/flow-session-Bad.service\n":            {"", ""},
		// The agent's rootless daemon (rootlesskit listens there too) and its containers.
		"0::" + agentManager + "/app.slice/docker.service\n":         {unitDocker, ""},
		"0::" + agentManager + "/user.slice/docker-0123abcd.scope\n": {unitDocker, ""},
		// A user unit the agent names like one of flowd's is not that unit.
		"0::" + agentManager + "/app.slice/flow-session-abc.service\n": {"", ""},
		"0::/system.slice/other.service/flow-session-abc.service\n":    {"", ""},
		"0::/system.slice/other.service/docker-0123abcd.scope\n":       {"", ""},
	} {
		if k, id := unitOfCgroup(in); k != want[0] || id != want[1] {
			t.Errorf("unitOfCgroup(%q) = %q, %q; want %q", in, k, id, want)
		}
	}
}

func TestAllowedPort(t *testing.T) {
	t.Parallel()
	for _, k := range []string{unitSession, unitTerm, unitJob, unitOpenCode, unitDocker} {
		if !allowedPort(k, 3000) {
			t.Errorf("%s on 3000 refused", k)
		}
		if allowedPort(k, flowdproto.Port) || allowedPort(k, layout.OpenCodePort) {
			t.Errorf("%s may reach flowd's or opencode's port", k)
		}
	}
	if allowedPort("", 3000) {
		t.Error("an unknown process's port allowed")
	}
}

// fakeScan is a portScan over a made-up /proc: pid per inode, a process per pid.
type fakeScan struct {
	socks  []sock
	pids   map[uint64]int
	procs  map[int]procInfo
	terms  map[string]string
	claims map[string]string
	cs     []container
	csErr  error
	csHits int
}

func (f *fakeScan) scan() portScan {
	return portScan{
		sockets: func() ([]sock, error) { return f.socks, nil },
		owners: func(inodes map[uint64]bool) map[uint64]int {
			out := map[uint64]int{}
			for n := range inodes {
				if pid, ok := f.pids[n]; ok {
					out[n] = pid
				}
			}
			return out
		},
		proc: func(pid int) (procInfo, bool) {
			p, ok := f.procs[pid]
			return p, ok
		},
		terminalSession: func(_ context.Context, id string) string { return f.terms[id] },
		claim:           func(projectDir, name string) string { return f.claims[projectDir+"/"+name] },
		containers: func(context.Context) ([]container, error) {
			f.csHits++
			return f.cs, f.csErr
		},
		work: layout.Work,
		log:  slog.New(slog.DiscardHandler),
	}
}

func cg(unit string) string { return "0::/system.slice/" + unit + "\n" }

// agentManager is the cgroup of the agent's (uid 65532) lingering user manager.
const agentManager = "/user.slice/user-65532.slice/user@65532.service"

func TestListenersAttribution(t *testing.T) {
	t.Parallel()
	sessDir := layout.SessionDir("proj", "fix-bug")
	f := &fakeScan{
		socks: []sock{
			{3000, 1, true, false},  // session unit
			{3000, 2, false, true},  // same port on v6, any address
			{3001, 3, true, false},  // terminal of a session
			{3002, 4, true, false},  // terminal without a session, working in a session directory
			{3003, 5, false, true},  // job working in a session directory
			{3004, 6, false, true},  // docker-proxy of a compose project in a session directory
			{3005, 7, false, true},  // docker-proxy of a container without compose
			{3006, 8, false, true},  // opencode serve's child outside any session directory
			{3007, 9, false, true},  // flowd's own process
			{3008, 10, false, true}, // no owner found
			{flowdproto.Port, 11, false, true},
			{layout.OpenCodePort, 12, true, false},
			{3009, 13, true, false},  // job in a directory nobody claims
			{3010, 14, true, false},  // allowed on v4 ...
			{3010, 15, false, true},  // ... but an unknown process holds v6: the port is left out
			{3011, 16, false, false}, // session unit bound to one non-loopback address: the proxy can't reach it
			{3012, 17, true, false},  // session unit on loopback ...
			{3012, 18, false, false}, // ... and an unknown process on one other address: not reachable, ignored
		},
		pids: map[uint64]int{1: 101, 2: 101, 3: 103, 4: 104, 5: 105, 6: 106, 7: 107, 8: 108, 9: 109, 11: 109,
			12: 108, 13: 113, 14: 101, 15: 109, 16: 101, 17: 101, 18: 109},
		procs: map[int]procInfo{
			101: {cg("flow-session-s1.service"), "node", "/"},
			103: {cg("flow-term-t1.service"), "vite", "/"},
			104: {cg("flow-term-t2.service"), "python3", sessDir + "/repo/sub"},
			105: {cg("flow-job-j1.service/x"), "npm", sessDir + "/repo"},
			106: {cg("docker.service"), "docker-proxy", "/"},
			107: {cg("docker.service"), "docker-proxy", "/"},
			108: {cg("flow-opencode.service"), "opencode", "/srv/flow-home"},
			109: {cg("flowd.service"), "flowd", "/"},
			113: {cg("flow-job-j2.service"), "npm", layout.SessionDir("proj", "orphan") + "/repo"},
		},
		terms:  map[string]string{"t1": "s2"},
		claims: map[string]string{"proj/fix-bug": "s3"},
		cs: []container{
			{Names: []string{"/other"}, Ports: []containerPort{{PublicPort: 9999}}},
			{Names: []string{"/proj-web-1"}, Ports: []containerPort{{0}, {PublicPort: 3004}},
				Labels: map[string]string{composeWorkingDir: sessDir + "/repo"}},
			{Names: []string{"/plain"}, Ports: []containerPort{{PublicPort: 3005}}},
		},
	}
	got, err := f.scan().listeners(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []flowdproto.Listener{
		{Port: 3000, Session: "s1", Process: "node"},
		{Port: 3001, Loopback: true, Session: "s2", Process: "vite"},
		{Port: 3002, Loopback: true, Session: "s3", Process: "python3"},
		{Port: 3003, Session: "s3", Process: "npm"},
		{Port: 3004, Session: "s3", Process: "proj-web-1"},
		{Port: 3005, Process: "plain"},
		{Port: 3006, Process: "opencode", Stray: true},
		{Port: 3009, Loopback: true, Process: "npm"},
		{Port: 3012, Loopback: true, Session: "s1", Process: "node"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("listeners:\n got %+v\nwant %+v", got, want)
	}
	if f.csHits != 1 {
		t.Errorf("docker asked %d times in one scan", f.csHits)
	}
}

func TestPortCache(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	scans := 0
	c := &portCache{now: func() time.Time { return now }, scan: func(context.Context) ([]flowdproto.Listener, error) {
		scans++
		return []flowdproto.Listener{{Port: 3000 + scans}}, nil
	}}
	ctx := context.Background()
	a, _ := c.get(ctx)
	now = now.Add(500 * time.Millisecond)
	b, _ := c.get(ctx)
	if scans != 1 || !reflect.DeepEqual(a, b) {
		t.Errorf("within a second: %d scans, %+v %+v", scans, a, b)
	}
	b[0].Port = 1 // a caller's copy
	now = now.Add(600 * time.Millisecond)
	d, _ := c.get(ctx)
	if scans != 2 || d[0].Port != 3002 {
		t.Errorf("after a second: %d scans, %+v", scans, d)
	}
	c.scan = func(context.Context) ([]flowdproto.Listener, error) { return nil, errors.New("boom") }
	now = now.Add(2 * time.Second)
	if _, err := c.get(ctx); err == nil {
		t.Error("a failed scan answered")
	}
}

// The route answers an empty array, never null, behind the token.
func TestPortsRoute(t *testing.T) {
	t.Parallel()
	s := New(Options{Root: t.TempDir()})
	h := s.Handler("tok")
	req, _ := http.NewRequest(http.MethodGet, "/v1/ports", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("without token: %d", w.Code)
	}
	req.Header.Set("Authorization", "Bearer tok")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || (strings.TrimSpace(w.Body.String()) != "[]" && !strings.HasPrefix(w.Body.String(), "[{")) {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
}
