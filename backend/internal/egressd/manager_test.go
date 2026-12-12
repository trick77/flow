package egressd

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

type fakeFirewall struct {
	mu sync.Mutex
	on bool
}

func (f *fakeFirewall) Apply(netip.Prefix, uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = true
	return nil
}

func (f *fakeFirewall) Remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = false
	return nil
}

func (f *fakeFirewall) state() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on
}

type rigM struct {
	m       *Manager
	fw      *fakeFirewall
	dir     string
	mu      sync.Mutex
	probeOK bool
	probes  int
}

func (r *rigM) setProbe(ok bool) {
	r.mu.Lock()
	r.probeOK = ok
	r.mu.Unlock()
}

func (r *rigM) probeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probes
}

// newManagerRig shares fw, the kernel's rules, with an earlier rig when given: a flowd restart.
func newManagerRig(t *testing.T, dir string, probeOK bool, fw *fakeFirewall) *rigM {
	t.Helper()
	if fw == nil {
		fw = &fakeFirewall{}
	}
	r := &rigM{fw: fw, dir: dir, probeOK: probeOK}
	r.m = NewManager(Options{
		StatePath: filepath.Join(dir, "egress.json"), PoolPath: filepath.Join(dir, "pool.json"),
		DropIn:   filepath.Join(dir, "network.d", "flow-egress.conf"),
		Reload:   func(context.Context) error { return nil },
		Firewall: r.fw,
		Probe: func(context.Context, string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.probes++
			if !r.probeOK {
				return errors.New("connection refused")
			}
			return nil
		},
		Direct: func(context.Context, string) error { return errors.New("refused") },
		ListenDNS: func(string) (net.PacketConn, net.Listener, error) {
			pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				return nil, nil, err
			}
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			return pc, l, err
		},
		ListenIntercept: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") },
		Retry:           time.Millisecond,
		Log:             slog.New(slog.DiscardHandler),
	})
	r.m.Start(context.Background())
	t.Cleanup(r.m.Close)
	return r
}

func (r *rigM) dropIn() string {
	b, err := os.ReadFile(filepath.Join(r.dir, "network.d", "flow-egress.conf"))
	if err != nil {
		return ""
	}
	return string(b)
}

var on = &flowdproto.Egress{Proxy: "172.30.0.1:3128", Address: "172.30.128.1"}

func TestManager_engagesAfterTheProbeAndDisengages(t *testing.T) {
	r := newManagerRig(t, t.TempDir(), true, nil)
	r.m.Set(1, on)
	waittest.For(t, "engaged with rules", func() bool { return r.m.Engaged() != nil && r.fw.state() })
	if got, want := r.dropIn(), "# Written by flowd: the sandbox's resolvers while egress runs through Flow.\n"+
		"[Network]\nDNS=\nDNS=172.30.128.1\n"; got != want {
		t.Errorf("drop-in %q", got)
	}
	if fi, err := os.Stat(filepath.Join(r.dir, "network.d")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("drop-in directory %v %v: networkd (systemd-network) must list it", fi.Mode(), err)
	}
	if st := r.m.Status(t.Context(), ""); !st.Engaged || !st.DNS || !st.Interceptor {
		t.Errorf("status %+v", st)
	}
	r.m.Set(2, nil)
	waittest.For(t, "disengaged", func() bool { return r.m.Engaged() == nil && !r.fw.state() && r.dropIn() == "" })
	if _, err := os.Stat(filepath.Join(r.dir, "egress.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("kept setting not removed: %v", err)
	}
}

// A restarted flowd re-engages the kept setting; one whose probe fails takes the earlier flowd's rules and resolvers
// away (nobody listens behind them, the sandbox would have no DNS) and engages on a retry once the probe passes.
func TestManager_restart(t *testing.T) {
	for _, probeOK := range []bool{true, false} {
		dir := t.TempDir()
		r := newManagerRig(t, dir, true, nil)
		r.m.Set(1, on)
		waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
		a, _ := r.m.pool.Addr("github.com")
		r.m.Close()
		r2 := newManagerRig(t, dir, probeOK, r.fw)
		if probeOK {
			waittest.For(t, "re-engaged", func() bool { return r2.m.Engaged() != nil })
			if !r2.fw.state() || r2.dropIn() == "" {
				t.Error("re-engaged without rules or resolvers")
			}
			// A name keeps its pool address across the restart: open connections stay on the right host.
			if n, ok := r2.m.pool.Name(a); !ok || n != "github.com" {
				t.Errorf("%s names %q after the restart", a, n)
			}
			continue
		}
		waittest.For(t, "probed twice", func() bool { return r2.probeCount() >= 2 })
		if r2.fw.state() || r2.dropIn() != "" || r2.m.Engaged() != nil {
			t.Errorf("drop-in %q or rules left behind with no listener", r2.dropIn())
		}
		r2.setProbe(true)
		waittest.For(t, "engaged on a retry", func() bool { return r2.m.Engaged() != nil })
	}
}
