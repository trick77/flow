package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/egressd"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

type nopFirewall struct{}

func (nopFirewall) Apply(netip.Prefix, uint16) error { return nil }
func (nopFirewall) Remove() error                    { return nil }

var egressOn = &flowdproto.Egress{Proxy: "172.30.0.1:3128", Address: "172.30.128.1"}

// fakeEgress is an egress manager on fakes, its files under root; probe nil passes.
func fakeEgress(t *testing.T, root string, probe func(context.Context, string) error) *egressd.Manager {
	t.Helper()
	if probe == nil {
		probe = func(context.Context, string) error { return nil }
	}
	m := egressd.NewManager(egressd.Options{
		StatePath: filepath.Join(root, "egress.json"), PoolPath: filepath.Join(root, "pool.json"),
		DropIn: filepath.Join(root, "dropin.conf"), Firewall: nopFirewall{}, Probe: probe,
		Direct: func(_ context.Context, target string) error {
			if target != "140.82.121.4:443" {
				return context.DeadlineExceeded // unknown: refused only for the target Flow names
			}
			return errors.New("refused")
		},
		ListenDNS: func(string) (net.PacketConn, net.Listener, error) {
			pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				return nil, nil, err
			}
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			return pc, l, err
		},
		ListenIntercept: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") },
		Retry:           time.Millisecond, Log: slog.New(slog.DiscardHandler),
	})
	m.Start(context.Background())
	t.Cleanup(m.Close)
	return m
}

// engagedSupervisor is a supervisor whose egress manager runs on fakes; on engages it (a push with egress on).
func engagedSupervisor(t *testing.T, on bool) *Supervisor {
	t.Helper()
	root := t.TempDir()
	m := fakeEgress(t, root, nil)
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler), Egress: m, Run: ExecRunner{}})
	s.ocNoWorker = true
	if on {
		if err := s.PutEnv(t.Context(), flowdproto.Env{Revision: 1, Egress: egressOn}); err != nil {
			t.Fatal(err)
		}
		waittest.For(t, "engaged", func() bool { return m.Engaged() != nil })
	}
	return s
}

func envLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestEgressEnv_perUnitKind(t *testing.T) {
	s := engagedSupervisor(t, true)
	write := func(rel, session string) []string {
		t.Helper()
		path, err := s.writeSessionEnv(rel, flowdproto.SessionSpec{ID: "x", Provider: event.ProviderClaude,
			ClaudeAuth: event.ClaudeAuthSubscriptionLogin}, session)
		if err != nil {
			t.Fatal(err)
		}
		return envLines(t, path)
	}
	withUser := `"http://s-sess1:@172.30.0.1:3128"`
	// Private networks, local names and the sandbox itself never go to the proxy, which would refuse them.
	no := `"localhost,127.0.0.1,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,.local,.internal,.localhost,172.30.128.1"`
	session := write(layout.SessionEnvFile("sess1"), "sess1")
	for _, want := range []string{"HTTP_PROXY=" + withUser, "HTTPS_PROXY=" + withUser, "http_proxy=" + withUser,
		"https_proxy=" + withUser, `GIT_HTTP_PROXY_AUTHMETHOD="basic"`, `NODE_USE_ENV_PROXY="1"`,
		"NO_PROXY=" + no, "no_proxy=" + no} {
		if !slices.Contains(session, want) {
			t.Errorf("session: no %s in %v", want, session)
		}
	}
	job := write(layout.JobEnvFile("j1"), "")
	if !slices.Contains(job, `HTTPS_PROXY="http://172.30.0.1:3128"`) {
		t.Errorf("job: %v, want the proxy without userinfo", job)
	}
	if got := s.gitProxyEnv(); !slices.Contains(got, "https_proxy=http://172.30.0.1:3128") {
		t.Errorf("git: %v", got)
	}
	plan, err := s.openCodeEnvPlan(filepath.Join(t.TempDir(), "opencode.env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.content, "HTTPS_PROXY=http://172.30.0.1:3128\n") ||
		!strings.HasPrefix(plan.content, "OPENCODE_PASSWORD=") {
		t.Errorf("opencode env %q", plan.content)
	}
	if strings.Contains(strings.Join(s.openCodeProps(), " "), "PROXY") ||
		slices.ContainsFunc(s.agentDockerEnv(), func(v string) bool { return strings.Contains(v, "PROXY") }) {
		t.Error("proxy settings reach Docker or the unit's properties")
	}
}

func TestEgressEnv_noneWhileOff(t *testing.T) {
	s := engagedSupervisor(t, false)
	path, err := s.writeSessionEnv(layout.SessionEnvFile("sess1"), flowdproto.SessionSpec{ID: "sess1",
		Provider: event.ProviderClaude, ClaudeAuth: event.ClaudeAuthSubscriptionLogin}, "sess1")
	if err != nil {
		t.Fatal(err)
	}
	if lines := envLines(t, path); slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(strings.ToLower(l), "proxy")
	}) {
		t.Errorf("proxy env while off: %v", lines)
	}
	if got := s.gitProxyEnv(); len(got) != 0 {
		t.Errorf("git env while off: %v", got)
	}
	// Over the wire: the target Flow names reaches the manager's dial.
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	c := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"),
		Token: "tok"})
	st, err := c.EgressStatus(t.Context(), "140.82.121.4:443")
	if err != nil || st.Wanted || st.Engaged || st.Direct != flowdproto.DirectRefused ||
		st.DirectTarget != "140.82.121.4:443" {
		t.Errorf("%+v %v", st, err)
	}
	if st, err := c.EgressStatus(t.Context(), ""); err != nil || st.Direct != flowdproto.DirectUnknown ||
		st.DirectTarget != egressd.DefaultDirectTarget {
		t.Errorf("no target: %+v %v", st, err)
	}
	if _, err := New(Options{Root: t.TempDir()}).EgressStatus(t.Context(), ""); !errors.Is(err,
		flowdproto.ErrNotImplemented) {
		t.Errorf("without a manager: %v", err)
	}
}

// The egress switch restarts the shared opencode serve only once no OpenCode turn runs, however long that takes, and
// an unchanged file restarts nothing.
func TestEgressOpenCode_restartWaitsForTurns(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	m := fakeEgress(t, t.TempDir(), nil)
	o.o.Egress = m
	o.ocHold = time.Nanosecond // a key change would go over the turn by now; the switch must not
	keys := map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: keys})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.busy.Store(true)
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: keys, Egress: egressOn})
	waittest.For(t, "engaged", func() bool { return m.Engaged() != nil })
	o.sync(t)
	b, _ := os.ReadFile(o.p(layout.OpenCodeEnv))
	if n := openCodeStarts(o.units); n != 1 || strings.Contains(string(b), "PROXY") || !o.ocProxyWait {
		t.Fatalf("during a turn: %d starts, env %q, waiting %v", n, b, o.ocProxyWait)
	}
	o.busy.Store(false)
	o.sync(t)
	b, _ = os.ReadFile(o.p(layout.OpenCodeEnv))
	if n := openCodeStarts(o.units); n != 2 || !strings.Contains(string(b), "HTTPS_PROXY=http://172.30.0.1:3128") {
		t.Fatalf("after the turn: %d starts, env %q", n, b)
	}
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 {
		t.Errorf("an unchanged env restarted the unit: %d starts", n)
	}
}

// Until a restarted flowd's egress has settled (its probe), opencode.env keeps its proxy lines: no restart to off
// and back on.
func TestEgressOpenCode_keepsTheLinesUntilSettled(t *testing.T) {
	root := t.TempDir()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := os.WriteFile(filepath.Join(root, "egress.json"), []byte(`{"proxy":"172.30.0.1:3128","address":"172.30.128.1"}`),
		0o600); err != nil {
		t.Fatal(err)
	}
	probing := make(chan struct{}, 1)
	m := fakeEgress(t, root, func(ctx context.Context, _ string) error {
		select {
		case probing <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	waittest.Recv(t, "the probe", probing)
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler), Egress: m})
	path := filepath.Join(root, "opencode.env")
	old := "OPENCODE_PASSWORD=" + strings.Repeat("a", 64) + "\nHTTPS_PROXY=http://172.30.0.1:3128\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.Settled() {
		t.Fatal("settled while probing")
	}
	plan, err := s.openCodeEnvPlan(path)
	if err != nil {
		t.Fatal(err)
	}
	if plan.differs || plan.content != old {
		t.Errorf("before the probe: differs %v, %q", plan.differs, plan.content)
	}
}
