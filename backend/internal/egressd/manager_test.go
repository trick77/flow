package egressd

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

type fakeFirewall struct {
	mu              sync.Mutex
	on              bool
	applies, remove int
}

func (f *fakeFirewall) Apply(pool netip.Prefix, port uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pool != PoolPrefix || port != InterceptPort {
		return errors.New("wrong rule")
	}
	f.on = true
	f.applies++
	return nil
}

func (f *fakeFirewall) Remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = false
	f.remove++
	return nil
}

func (f *fakeFirewall) state() (bool, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on, f.applies, f.remove
}

type rigM struct {
	m       *Manager
	fw      *fakeFirewall
	dir     string
	mu      sync.Mutex
	probeOK bool
	probes  int
	reloads int
	directs []string
}

func (r *rigM) setProbe(ok bool) {
	r.mu.Lock()
	r.probeOK = ok
	r.mu.Unlock()
}

func (r *rigM) counts() (probes, reloads int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probes, r.reloads
}

func newManagerRig(t *testing.T, dir string, probeOK bool) *rigM {
	t.Helper()
	return newManagerRigFW(t, dir, probeOK, &fakeFirewall{})
}

// newManagerRigFW shares fw, the kernel's rules, with an earlier rig: a flowd restart.
func newManagerRigFW(t *testing.T, dir string, probeOK bool, fw *fakeFirewall) *rigM {
	t.Helper()
	r := &rigM{fw: fw, dir: dir, probeOK: probeOK}
	r.m = NewManager(Options{
		StatePath: filepath.Join(dir, "egress.json"), PoolPath: filepath.Join(dir, "pool.json"),
		DropIn: filepath.Join(dir, "network.d", "flow-egress.conf"),
		Reload: func(context.Context) error {
			r.mu.Lock()
			r.reloads++
			r.mu.Unlock()
			return nil
		},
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
		Direct: func(_ context.Context, target string) error {
			r.mu.Lock()
			r.directs = append(r.directs, target)
			r.mu.Unlock()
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
	r := newManagerRig(t, t.TempDir(), true)
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	if fw, _, _ := r.fw.state(); !fw {
		t.Error("rules not applied")
	}
	if got, want := r.dropIn(), "# Written by flowd: the sandbox's resolvers while egress runs through Flow.\n"+
		"[Network]\nDNS=\nDNS=172.30.128.1\n"; got != want {
		t.Errorf("drop-in %q", got)
	}
	if fi, err := os.Stat(filepath.Join(r.dir, "network.d")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("drop-in directory %v %v: networkd (systemd-network) must list it", fi.Mode(), err)
	}
	st := r.m.Status(t.Context(), "140.82.121.4:443")
	if !st.Wanted || !st.Engaged || !st.DNS || !st.Interceptor || st.Direct != flowdproto.DirectRefused ||
		st.Proxy != on.Proxy || st.DirectTarget != "140.82.121.4:443" {
		t.Errorf("status %+v", st)
	}
	// Anything but an IPv4 address:port is flowd's own target.
	for _, bad := range []string{"", "github.com:443", "[2001:db8::1]:443", "140.82.121.4:0"} {
		if st := r.m.Status(t.Context(), bad); st.DirectTarget != DefaultDirectTarget {
			t.Errorf("%q: %s", bad, st.DirectTarget)
		}
	}
	r.mu.Lock()
	directs := slices.Clone(r.directs)
	r.mu.Unlock()
	if want := []string{"140.82.121.4:443", DefaultDirectTarget, DefaultDirectTarget, DefaultDirectTarget,
		DefaultDirectTarget}; !slices.Equal(directs, want) {
		t.Errorf("dialled %v", directs)
	}
	r.m.Set(2, nil)
	waittest.For(t, "disengaged", func() bool {
		fw, _, _ := r.fw.state()
		return r.m.Engaged() == nil && !fw && r.dropIn() == ""
	})
	st = r.m.Status(t.Context(), "")
	if st.Wanted || st.Engaged || st.DNS || st.Interceptor {
		t.Errorf("status after off %+v", st)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "egress.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("kept setting not removed: %v", err)
	}
}

func TestManager_probeFailureLeavesTheSandboxAloneAndRetries(t *testing.T) {
	r := newManagerRig(t, t.TempDir(), false)
	r.m.Set(1, on)
	waittest.For(t, "probed twice", func() bool { p, _ := r.counts(); return p >= 2 })
	if r.m.Engaged() != nil || r.dropIn() != "" {
		t.Error("engaged without a probe through the proxy")
	}
	if fw, applies, _ := r.fw.state(); fw || applies != 0 {
		t.Error("rules set without a probe through the proxy")
	}
	if st := r.m.Status(t.Context(), ""); !st.Wanted || st.Engaged || st.Error == "" {
		t.Errorf("status %+v", st)
	}
	r.setProbe(true)
	waittest.For(t, "engaged on a retry", func() bool { return r.m.Engaged() != nil })
}

func TestManager_restartReengagesTheKeptSetting(t *testing.T) {
	dir := t.TempDir()
	r := newManagerRig(t, dir, true)
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	r.m.Close()
	// A new flowd: no push yet.
	r2 := newManagerRigFW(t, dir, true, r.fw)
	waittest.For(t, "re-engaged", func() bool { return r2.m.Engaged() != nil })
	if e := r2.m.Engaged(); *e != *on {
		t.Errorf("engaged %+v", e)
	}
	if fw, _, _ := r2.fw.state(); !fw || r2.dropIn() == "" {
		t.Error("re-engaged without rules or resolvers")
	}
}

// A restarted flowd whose probe fails takes the earlier flowd's rules and resolvers away: nobody listens behind
// them, the sandbox would have no DNS.
func TestManager_restartWithAFailingProbeRevertsTheSandbox(t *testing.T) {
	dir := t.TempDir()
	r := newManagerRig(t, dir, true)
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	r.m.Close()
	r2 := newManagerRigFW(t, dir, false, r.fw)
	waittest.For(t, "probed", func() bool { p, _ := r2.counts(); return p >= 1 })
	if fw, _, _ := r2.fw.state(); fw || r2.dropIn() != "" || r2.m.Engaged() != nil {
		t.Errorf("rules %v, drop-in %q left behind with no listener", fw, r2.dropIn())
	}
	if st := r2.m.Status(t.Context(), ""); !st.Wanted || st.Engaged || st.Error == "" {
		t.Errorf("status %+v", st)
	}
	r2.setProbe(true)
	waittest.For(t, "engaged once the probe passes", func() bool { return r2.m.Engaged() != nil })
}

// Units get the engaged setting only while Flow still wants it: a push elsewhere that the worker has not carried out
// (here: its probe fails) leaves them without the proxy, not on the one about to go.
func TestManager_forUnitsFollowsWantAndEngaged(t *testing.T) {
	r := newManagerRig(t, t.TempDir(), true)
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.ForUnits() != nil })
	r.setProbe(false)
	other := &flowdproto.Egress{Proxy: "172.30.0.9:3128", Address: on.Address}
	r.m.Set(2, other)
	waittest.For(t, "probed", func() bool { p, _ := r.counts(); return p >= 2 })
	if e := r.m.Engaged(); e == nil || *e != *on {
		t.Fatalf("engaged %+v, want the old setting still in force", e)
	}
	if e := r.m.ForUnits(); e != nil {
		t.Errorf("units get %+v while Flow wants %+v", e, other)
	}
}

// Pushes run concurrently: an older revision arriving after a newer one changes neither want nor the kept file.
func TestManager_olderPushChangesNothing(t *testing.T) {
	r := newManagerRig(t, t.TempDir(), true)
	r.m.Set(2, on)
	r.m.Set(1, nil)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	if _, err := os.Stat(filepath.Join(r.dir, "egress.json")); err != nil {
		t.Errorf("kept setting gone: %v", err)
	}
	if st := r.m.Status(t.Context(), ""); !st.Wanted {
		t.Errorf("status %+v", st)
	}
}

// Stopping the DNS servers right after starting them closes their sockets: the next engage can bind port 53 again.
// Checked on the sockets themselves, not by rebinding a port: a freed ephemeral port is fair game for any process.
func TestManager_listenersStopRightAfterStart(t *testing.T) {
	var pc net.PacketConn
	var l net.Listener
	m := NewManager(Options{Log: slog.New(slog.DiscardHandler),
		ListenDNS: func(string) (net.PacketConn, net.Listener, error) {
			var err error
			if pc, err = net.ListenPacket("udp4", "127.0.0.1:0"); err != nil {
				return nil, nil, err
			}
			if l, err = net.Listen("tcp4", "127.0.0.1:0"); err != nil {
				_ = pc.Close()
				return nil, nil, err
			}
			return pc, l, nil
		},
		ListenIntercept: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }})
	m.ctx = t.Context()
	m.pool = OpenPool(filepath.Join(t.TempDir(), "pool.json"), nil)
	for i := range 50 {
		if err := m.startListeners(on); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		m.stopListeners()
		if err := pc.SetReadDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("round %d: udp socket open after stop: %v", i, err)
		}
		if err := l.(*net.TCPListener).SetDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("round %d: tcp listener open after stop: %v", i, err)
		}
	}
}

func TestManager_startWithoutAKeptSettingRemovesStaleRules(t *testing.T) {
	r := newManagerRig(t, t.TempDir(), true)
	r.fw.Apply(PoolPrefix, InterceptPort) //nolint:errcheck // the rig's own fake
	r.m.Close()
	r = newManagerRigFW(t, r.dir, true, r.fw)
	waittest.For(t, "stale rules removed", func() bool { on, _, n := r.fw.state(); return n >= 2 && !on })
	if p, _ := r.counts(); p != 0 || r.m.Engaged() != nil {
		t.Error("engaged without a setting")
	}
}
