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
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

type fakeFirewall struct {
	mu     sync.Mutex
	on     bool
	broken bool
}

func (f *fakeFirewall) Apply(netip.Prefix, uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken {
		return errors.New("nft busy")
	}
	f.on = true
	return nil
}

func (f *fakeFirewall) setBroken(broken bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken = broken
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
func newManagerRig(t *testing.T, dir string, probeOK bool, fw *fakeFirewall, mods ...func(*Options)) *rigM {
	t.Helper()
	if fw == nil {
		fw = &fakeFirewall{}
	}
	r := &rigM{fw: fw, dir: dir, probeOK: probeOK}
	o := Options{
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
	}
	for _, mod := range mods {
		mod(&o)
	}
	r.m = NewManager(o)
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

// A settings change whose new listeners fail to start fails closed: the rules and resolvers stay (no DNS, no way
// out) until a retry engages the new setting; the sandbox never goes direct past the egress decision.
func TestManager_failedListenersOnAChangeFailClosed(t *testing.T) {
	var mu sync.Mutex
	failing, failed := false, 0
	r := newManagerRig(t, t.TempDir(), true, nil, func(o *Options) {
		listen := o.ListenDNS
		o.ListenDNS = func(addr string) (net.PacketConn, net.Listener, error) {
			mu.Lock()
			defer mu.Unlock()
			if failing {
				failed++
				return nil, nil, errors.New("address in use")
			}
			return listen(addr)
		}
	})
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil && r.fw.state() })
	mu.Lock()
	failing = true
	mu.Unlock()
	moved := &flowdproto.Egress{Proxy: on.Proxy, Address: "172.30.128.2"}
	r.m.Set(2, moved)
	waittest.For(t, "a failed start", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return failed >= 1
	})
	if !r.fw.state() || r.dropIn() == "" {
		t.Error("a failed listener start removed the rules or resolvers: the sandbox goes direct")
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	waittest.For(t, "engaged on the new address", func() bool {
		e := r.m.Engaged()
		return e != nil && e.Address == moved.Address && r.fw.state()
	})
}

// A switch whose proxy does not answer leaves the earlier setting engaged; pushed again, that one is in order: the
// failed switch's error goes.
func TestManager_revertedSettingClearsTheFailedSwitch(t *testing.T) {
	away := &flowdproto.Egress{Proxy: "172.30.0.9:3128", Address: on.Address}
	r := newManagerRig(t, t.TempDir(), true, nil, func(o *Options) {
		o.Probe = func(_ context.Context, proxy string) error {
			if proxy == away.Proxy {
				return errors.New("connection refused")
			}
			return nil
		}
	})
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	r.m.Set(2, away)
	waittest.For(t, "the switch failed", func() bool { return r.m.Status(t.Context(), "").Error != "" })
	r.m.Set(3, on)
	// A whole sync after the push, besides the worker's own.
	if !r.m.sync(t.Context()) {
		t.Fatal("the reverted setting is not settled")
	}
	if st := r.m.Status(t.Context(), ""); st.Error != "" || !st.Engaged || st.Proxy != on.Proxy {
		t.Errorf("status after the revert %+v, want engaged on %s without an error", st, on.Proxy)
	}
}

// networkd fakes the reload: it fails while broken, else takes over the drop-in as it is.
type networkd struct {
	mu     sync.Mutex
	broken bool
	calls  int
	has    string
	dropIn string
}

func (n *networkd) options(o *Options) {
	n.dropIn = o.DropIn
	o.Reload = func(context.Context) error {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.calls++
		if n.broken {
			return errors.New("reload failed")
		}
		b, _ := os.ReadFile(n.dropIn)
		n.has = string(b)
		return nil
	}
}

func (n *networkd) setBroken(broken bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.broken, n.calls = broken, 0
}

func (n *networkd) state() (calls int, has string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls, n.has
}

// A networkd reload that failed is tried again although the drop-in is already written (or already gone), also by a
// flowd restarted in between.
func TestManager_retriesAFailedReload(t *testing.T) {
	dir := t.TempDir()
	n := &networkd{broken: true}
	r := newManagerRig(t, dir, true, nil, n.options)
	r.m.Set(1, on)
	waittest.For(t, "reload tried twice", func() bool { c, _ := n.state(); return c >= 2 })
	if r.m.Engaged() != nil {
		t.Error("engaged while networkd never read the drop-in")
	}
	n.setBroken(false)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	if _, has := n.state(); has == "" {
		t.Error("engaged without a reload: networkd still has the old resolvers")
	}

	n.setBroken(true)
	r.m.Set(2, nil)
	waittest.For(t, "reload tried twice for off", func() bool { c, _ := n.state(); return c >= 2 })
	r.m.Close()
	n.setBroken(false)
	newManagerRig(t, dir, true, r.fw, n.options)
	waittest.For(t, "networkd reads the removal after a restart", func() bool { _, has := n.state(); return has == "" })
}

// A change that failed half way leaves the earlier setting engaged by name only: pushed again before the retry, it is
// put in place again.
func TestManager_halfDoneChangeTakenBackIsDoneAgain(t *testing.T) {
	// Only the pushes and the test's own syncs run.
	noRetry := func(o *Options) { o.Retry = time.Hour }
	t.Run("off", func(t *testing.T) {
		n := &networkd{}
		r := newManagerRig(t, t.TempDir(), true, nil, n.options, noRetry)
		r.m.Set(1, on)
		waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
		n.setBroken(true)
		r.m.Set(2, nil)
		waittest.For(t, "rules gone, resolvers failed", func() bool {
			calls, _ := n.state()
			return calls >= 1 && !r.fw.state()
		})
		n.setBroken(false)
		r.m.Set(3, on)
		if !r.m.sync(t.Context()) {
			t.Fatal("the setting pushed again is not settled")
		}
		if _, has := n.state(); !r.fw.state() || r.dropIn() == "" || has == "" {
			t.Errorf("status %+v, but rules %v, drop-in %q, networkd has %q", r.m.Status(t.Context(), ""),
				r.fw.state(), r.dropIn(), has)
		}
	})
	t.Run("another proxy", func(t *testing.T) {
		var opened atomic.Int32
		r := newManagerRig(t, t.TempDir(), true, nil, noRetry, func(o *Options) {
			listen := o.ListenIntercept
			o.ListenIntercept = func() (net.Listener, error) {
				opened.Add(1)
				return listen()
			}
		})
		r.m.Set(1, on)
		waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
		r.fw.setBroken(true)
		r.m.Set(2, &flowdproto.Egress{Proxy: "172.30.0.9:3128", Address: on.Address})
		waittest.For(t, "the switch failed", func() bool { return r.m.Status(t.Context(), "").Error != "" })
		r.fw.setBroken(false)
		before := opened.Load() // no fixed number: the worker may have tried the switch twice
		r.m.Set(3, on)
		if !r.m.sync(t.Context()) {
			t.Fatal("the setting pushed again is not settled")
		}
		// An interceptor keeps the proxy it was opened for.
		if opened.Load() == before {
			t.Error("interceptor not opened again: it still sends to the other proxy")
		}
	})
}

// An interception listener that fails for good is closed and opened again; until then Status does not call it healthy.
func TestManager_restartsAnEndedInterceptor(t *testing.T) {
	var mu sync.Mutex
	var opened []*scriptedListener
	fail := make(chan error)
	r := newManagerRig(t, t.TempDir(), true, nil, func(o *Options) {
		o.ListenIntercept = func() (net.Listener, error) {
			mu.Lock()
			defer mu.Unlock()
			l := newScriptedListener(fail)
			opened = append(opened, l)
			return l, nil
		}
	})
	r.m.Set(1, on)
	waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
	r.setProbe(false)
	fail <- errors.New("bad file descriptor")
	waittest.For(t, "reported as gone", func() bool {
		st := r.m.Status(t.Context(), "")
		return !st.Interceptor && st.Error != ""
	})
	mu.Lock()
	waittest.Done(t, "the failed listener closed", opened[0].closed)
	mu.Unlock()
	r.setProbe(true)
	waittest.For(t, "opened again", func() bool { return r.m.Status(t.Context(), "").Interceptor })
	mu.Lock()
	defer mu.Unlock()
	if len(opened) != 2 {
		t.Errorf("%d listeners opened, want 2", len(opened))
	}
}

// A DNS listener that fails for good, on either transport, is opened again with its sibling; until then Status does
// not call DNS healthy, and the rules and resolvers stay.
func TestManager_restartsAnEndedDNSListener(t *testing.T) {
	type pair struct {
		udp net.PacketConn
		tcp net.Listener
	}
	for name, end := range map[string]func(pair) error{
		"udp": func(p pair) error { return p.udp.Close() },
		"tcp": func(p pair) error { return p.tcp.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			opened := make(chan pair, 8)
			r := newManagerRig(t, t.TempDir(), true, nil, func(o *Options) {
				listen := o.ListenDNS
				o.ListenDNS = func(addr string) (net.PacketConn, net.Listener, error) {
					pc, l, err := listen(addr)
					opened <- pair{pc, l}
					return pc, l, err
				}
			})
			r.m.Set(1, on)
			waittest.For(t, "engaged", func() bool { return r.m.Engaged() != nil })
			r.setProbe(false)
			if err := end(waittest.Recv(t, "the first listeners", opened)); err != nil {
				t.Fatal(err)
			}
			waittest.For(t, "reported as gone", func() bool {
				st := r.m.Status(t.Context(), "")
				return !st.DNS && st.Error != ""
			})
			if !r.fw.state() || r.dropIn() == "" {
				t.Error("rules or resolvers gone with the listener: the sandbox goes direct")
			}
			r.setProbe(true)
			waittest.For(t, "opened again", func() bool { return r.m.Status(t.Context(), "").DNS })
			if n := len(opened); n != 1 {
				t.Errorf("listeners opened again %d times, want once", n)
			}
		})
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
