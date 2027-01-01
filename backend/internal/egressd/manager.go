package egressd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/flowdproto"
)

// InterceptPort is where flowd's interception listener takes the redirected connections.
const InterceptPort = 7435

// DefaultDirectTarget is what the status check tries to reach past Flow's proxy when Flow names no address (Flow
// resolves a host of the built-in list: 1.1.1.1:443 is often filtered, which reads as unknown).
const DefaultDirectTarget = "1.1.1.1:443"

// directTarget is target when it is an IPv4 address:port, else DefaultDirectTarget.
func directTarget(target string) string {
	if ap, err := netip.ParseAddrPort(target); err == nil && ap.Addr().Is4() && ap.Port() != 0 {
		return ap.String()
	}
	return DefaultDirectTarget
}

// Options are the Manager's paths and seams; zero values are the real thing where one exists.
type Options struct {
	// StatePath keeps the wanted setting (flowdproto.Egress) and PoolPath the fake address map, both on /run.
	StatePath, PoolPath string
	// DropIn is the networkd drop-in for eth0 that switches the sandbox's resolvers; Reload makes networkd read it.
	DropIn string
	Reload func(ctx context.Context) error
	// Firewall sets the interception rules.
	Firewall Firewall
	// Probe checks that the sandbox reaches Flow's proxy (nil: GET of egress.ProbeHost through it).
	Probe func(ctx context.Context, proxy string) error
	// Direct tries target (address:port) past the proxy (nil: a TCP dial, 3 s).
	Direct func(ctx context.Context, target string) error
	// ListenDNS and ListenIntercept open the listeners (nil: UDP and TCP on address:53, TCP on :InterceptPort).
	ListenDNS       func(address string) (net.PacketConn, net.Listener, error)
	ListenIntercept func() (net.Listener, error)
	OrigDst         func(net.Conn) (netip.AddrPort, error)
	// DialProxy reaches Flow's proxy from the interceptor (nil: net.Dialer).
	DialProxy func(ctx context.Context, network, address string) (net.Conn, error)
	// Retry is the wait between attempts while egress is wanted but not engaged (0: 30 s).
	Retry time.Duration
	Log   *slog.Logger
}

// Manager engages and disengages the sandbox's routing through Flow. Engaging probes the proxy first: a wrong
// address or a missing firewall hole leaves the sandbox as it was (running hosts keep their way out) and is retried.
// Order on: DNS and interceptor, then the rules, then the resolvers; off in reverse.
type Manager struct {
	o    Options
	pool *Pool

	mu      sync.Mutex
	want    *flowdproto.Egress
	rev     int64 // the push want came from: an older one arriving late changes nothing
	engaged *flowdproto.Egress
	pub     atomic.Pointer[flowdproto.Egress]
	wantPub atomic.Pointer[flowdproto.Egress] // want, for ForUnits without the lock
	lastErr error
	// halfDone: the last engage or disengage failed on the way, so listeners, rules and resolvers may not be engaged's.
	halfDone bool
	// reloadPending: the drop-in changed and networkd has not read it yet (kept in reloadMarker too).
	reloadPending bool
	dnsUDP        *dns.Server
	dnsTCP        *dns.Server
	// The DNS servers' sockets, closed by stopDNS itself: Shutdown of a server whose ActivateAndServe has not
	// run yet answers "server not started" and closes nothing, the goroutine then serves on and holds :53.
	dnsPC   net.PacketConn
	dnsL    net.Listener
	stopInt context.CancelFunc
	intDone chan struct{}

	// settled is set once the first sync after Start ran (engaged, or the probe failed): until then Engaged says nil
	// for a sandbox that may be engaged in a moment.
	settled  atomic.Bool
	kick     chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	loopDone chan struct{}
	// Changed is told after the engaged setting changed (the OpenCode unit's environment follows it). nil: nobody.
	Changed func()
}

// NewManager makes a manager; nothing runs until Start.
func NewManager(o Options) *Manager {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Retry <= 0 {
		o.Retry = 30 * time.Second
	}
	if o.Probe == nil {
		o.Probe = probe
	}
	if o.Direct == nil {
		o.Direct = direct
	}
	if o.ListenDNS == nil {
		o.ListenDNS = listenDNS
	}
	if o.ListenIntercept == nil {
		o.ListenIntercept = func() (net.Listener, error) {
			// redir rewrites the destination to the receiving interface's address: loopback from nat output, a
			// container bridge's from nat prerouting.
			return net.Listen("tcp4", ":"+strconv.Itoa(InterceptPort)) //nolint:gosec // redirected TCP arrives on every interface's address
		}
	}
	if o.OrigDst == nil {
		o.OrigDst = OrigDst
	}
	if o.Firewall == nil {
		o.Firewall = NFT{}
	}
	return &Manager{o: o, kick: make(chan struct{}, 1)}
}

// Start restores the setting /run kept and runs the worker until Close. A flowd restart finds the rules still in the
// kernel and the resolvers still pointing here, with nobody listening: both go first, so the sandbox resolves and
// connects directly until the probe passes again (a missing proxy must not leave it without DNS).
func (m *Manager) Start(ctx context.Context) {
	m.ctx, m.cancel = context.WithCancel(context.WithoutCancel(ctx))
	m.loopDone = make(chan struct{})
	m.pool = OpenPool(m.o.PoolPath, nil)
	var kept *flowdproto.Egress
	if b, err := os.ReadFile(filepath.Clean(m.o.StatePath)); err == nil {
		var e flowdproto.Egress
		if json.Unmarshal(b, &e) == nil && e.Proxy != "" {
			kept = &e
		}
	}
	m.mu.Lock()
	if _, err := os.Lstat(m.reloadMarker()); err == nil {
		m.reloadPending = true
	}
	m.want = kept
	m.wantPub.Store(cloneEgress(kept))
	if !m.disengage(m.ctx) {
		m.o.Log.Error("removing what an earlier flowd set")
	}
	m.mu.Unlock()
	if kept != nil {
		m.o.Log.Info("restoring the kept setting", "proxy", kept.Proxy)
	}
	go m.loop()
	m.poke()
}

// Close stops the worker and the listeners; the rules and the resolvers stay (a restarted flowd restores them, a
// sandbox stop takes them).
func (m *Manager) Close() {
	if m.cancel == nil {
		return
	}
	m.cancel()
	<-m.loopDone
	m.mu.Lock()
	m.stopListeners()
	m.mu.Unlock()
	_ = m.pool.Save()
}

// Set is Flow's push of revision rev: e on, nil off. A revision older than the last one set changes nothing (pushes
// run concurrently). It is kept on /run at once, under the lock so the file follows want, and applied by the worker.
func (m *Manager) Set(rev int64, e *flowdproto.Egress) {
	m.mu.Lock()
	if rev < m.rev {
		m.mu.Unlock()
		return
	}
	m.rev = rev
	if !equal(m.want, e) {
		m.want = cloneEgress(e)
		m.wantPub.Store(cloneEgress(e))
		if err := m.keep(e); err != nil {
			m.o.Log.Error("keeping the setting", logging.Err(err))
		}
	}
	m.mu.Unlock()
	m.poke()
}

// Engaged is the setting in effect: units started now get its proxy; nil while not engaged.
// Read without the lock, which an engage holds through networkd's reload: a host start never waits for it.
func (m *Manager) Engaged() *flowdproto.Egress {
	return cloneEgress(m.pub.Load())
}

// Settled reports whether the first sync after Start ran; Changed is told when it did.
func (m *Manager) Settled() bool { return m.settled.Load() }

// ForUnits is the setting a unit started now gets: the engaged one while Flow still wants it, nil while off or while
// a push to off (or to another proxy) waits for the worker. A unit then starts without the proxy and the sandbox
// carries it either way; opencode serve, synced by a push before the worker ran, restarts once, not twice.
// Lock-free like Engaged.
func (m *Manager) ForUnits() *flowdproto.Egress {
	e := m.pub.Load()
	if !equal(m.wantPub.Load(), e) {
		return nil
	}
	return cloneEgress(e)
}

func (m *Manager) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *Manager) loop() {
	defer close(m.loopDone)
	save := time.NewTicker(2 * time.Second)
	defer save.Stop()
	var retry <-chan time.Time
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.kick:
		case <-retry:
		case <-save.C:
			if err := m.pool.Save(); err != nil {
				m.o.Log.Warn("saving the address map", logging.Err(err))
			}
			continue
		}
		retry = nil
		if !m.sync(m.ctx) {
			retry = time.After(m.o.Retry)
		}
		if !m.settled.Swap(true) && m.Changed != nil {
			go m.Changed()
		}
	}
}

// sync brings the sandbox in line with want; false: retry later.
func (m *Manager) sync(ctx context.Context) bool {
	m.mu.Lock()
	want := cloneEgress(m.want)
	running := want != nil && equal(m.engaged, want) && !m.halfDone && m.dnsUDP != nil && m.stopInt != nil
	if running {
		m.lastErr = nil // a failed switch to another setting, which Flow took back
	}
	m.mu.Unlock()
	if running {
		return true
	}
	var err error
	if want != nil { // probed without the lock: Status and Engaged answer meanwhile
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = m.o.Probe(pctx, want.Proxy)
		cancel()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !equal(m.want, want) {
		m.poke() // Flow pushed meanwhile: sync again
		return true
	}
	if want == nil {
		return m.disengage(ctx)
	}
	if err != nil {
		if m.lastErr == nil || m.lastErr.Error() != err.Error() {
			m.o.Log.Error("Flow's proxy not reachable from the sandbox, not engaged (retrying)",
				"proxy", want.Proxy, logging.Err(err))
		}
		m.lastErr = err
		return false
	}
	if err := m.engage(ctx, want); err != nil {
		m.o.Log.Error("engaging failed (retrying)", logging.Err(err))
		m.lastErr = err
		return false
	}
	m.lastErr = nil
	return true
}

func (m *Manager) engage(ctx context.Context, want *flowdproto.Egress) error {
	addr, err := netip.ParseAddr(want.Address)
	if err != nil {
		return fmt.Errorf("sandbox address %q: %w", want.Address, err)
	}
	restart := m.dnsUDP == nil || m.stopInt == nil || m.halfDone || !equal(m.engaged, want)
	m.halfDone = true
	if restart {
		// The new listeners need the old ones' ports (53 on the address, the interception port): stopped first. One
		// that fails to start leaves the rules and resolvers of an engaged setting in place, pointing at nothing: no
		// DNS, no way out, until a retry engages. Fails closed on purpose: disengaging would let the sandbox go
		// direct, past deny rules and strict mode.
		m.stopListeners()
		if err := m.startListeners(want); err != nil {
			m.stopListeners()
			return err
		}
	}
	if err := m.o.Firewall.Apply(PoolPrefix, InterceptPort); err != nil {
		return fmt.Errorf("rules: %w", err)
	}
	if err := m.setResolvers(ctx, []string{addr.String()}); err != nil {
		return fmt.Errorf("resolvers: %w", err)
	}
	m.halfDone = false
	changed := !equal(m.engaged, want)
	m.engaged = cloneEgress(want)
	m.pub.Store(cloneEgress(want))
	if changed {
		m.o.Log.Info("egress engaged: the sandbox reaches the internet through Flow", "proxy", want.Proxy,
			"dns", want.Address)
		if m.Changed != nil {
			go m.Changed()
		}
	}
	return nil
}

// disengage: resolvers back first (when flowd switched them), then the rules, then the listeners.
func (m *Manager) disengage(ctx context.Context) bool {
	ok := true
	m.halfDone = true
	if err := m.revertResolvers(ctx); err != nil {
		m.o.Log.Error("resolvers back", logging.Err(err))
		ok = false
	}
	if err := m.o.Firewall.Remove(); err != nil {
		if m.engaged != nil {
			m.o.Log.Error("removing the rules", logging.Err(err))
			ok = false
		} else {
			// The cleanup at start, with nothing engaged: a kernel without nf_tables has no rules to remove.
			m.o.Log.Debug("removing stale rules", logging.Err(err))
		}
	}
	if !ok {
		return false // the listeners stay while the sandbox may still be sent to them
	}
	m.stopListeners()
	m.halfDone = false
	if m.engaged != nil {
		m.engaged = nil
		m.pub.Store(nil)
		m.o.Log.Info("egress disengaged: the sandbox reaches the internet directly")
		if m.Changed != nil {
			go m.Changed()
		}
	}
	m.lastErr = nil
	return true
}

func (m *Manager) startListeners(want *flowdproto.Egress) error {
	pc, tl, err := m.o.ListenDNS(want.Address)
	if err != nil {
		return fmt.Errorf("dns on %s: %w", want.Address, err)
	}
	h := &DNS{Pool: m.pool}
	m.dnsPC, m.dnsL = pc, tl
	m.dnsUDP = &dns.Server{PacketConn: pc, Handler: h}
	m.dnsTCP = &dns.Server{Listener: tl, Handler: h}
	dnsStarted := time.Now()
	for _, s := range []*dns.Server{m.dnsUDP, m.dnsTCP} {
		go func() { m.dnsEnded(s, dnsStarted, s.ActivateAndServe()) }()
	}
	l, err := m.o.ListenIntercept()
	if err != nil {
		return fmt.Errorf("interception listener: %w", err)
	}
	ictx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	m.stopInt, m.intDone = cancel, done
	in := &Interceptor{Pool: m.pool, Proxy: want.Proxy, OrigDst: m.o.OrigDst, Dial: m.o.DialProxy, Log: m.o.Log}
	started := time.Now()
	go func() {
		err := in.Serve(ictx, l)
		stopped := ictx.Err() != nil
		close(done) // before the lock: stopListeners waits for it under the lock
		if !stopped {
			m.interceptorEnded(done, started, err)
		}
	}()
	return nil
}

// interceptorEnded clears the interceptor that ended by itself (done is its intDone), so Status says so and the next
// sync starts it again; one that ended right after its start waits Retry first.
func (m *Manager) interceptorEnded(done chan struct{}, started time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.intDone != done {
		return // stopped meanwhile
	}
	if err == nil {
		err = net.ErrClosed
	}
	m.stopInt()
	m.stopInt, m.intDone = nil, nil
	m.lastErr = fmt.Errorf("interception stopped: %w", err)
	m.o.Log.Error("egress interception stopped (restarting)", logging.Err(err))
	m.pokeEnded(started)
}

// dnsEnded is interceptorEnded for a DNS server: the other transport's goes with it, the next sync starts both.
func (m *Manager) dnsEnded(s *dns.Server, started time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s != m.dnsUDP && s != m.dnsTCP {
		return // stopped meanwhile
	}
	if err == nil {
		err = net.ErrClosed
	}
	m.stopDNS()
	m.lastErr = fmt.Errorf("dns stopped: %w", err)
	m.o.Log.Error("egress dns stopped (restarting)", logging.Err(err))
	m.pokeEnded(started)
}

// pokeEnded has the worker start a listener that ended by itself again, after Retry when it ended right after its
// start.
func (m *Manager) pokeEnded(started time.Time) {
	if time.Since(started) < m.o.Retry {
		time.AfterFunc(m.o.Retry, m.poke)
		return
	}
	m.poke()
}

func (m *Manager) stopListeners() {
	m.stopDNS()
	if m.stopInt != nil {
		m.stopInt()
		<-m.intDone
		m.stopInt, m.intDone = nil, nil
	}
}

func (m *Manager) stopDNS() {
	for _, s := range []*dns.Server{m.dnsUDP, m.dnsTCP} {
		if s != nil {
			_ = s.Shutdown()
		}
	}
	if m.dnsPC != nil {
		_ = m.dnsPC.Close()
	}
	if m.dnsL != nil {
		_ = m.dnsL.Close()
	}
	m.dnsUDP, m.dnsTCP, m.dnsPC, m.dnsL = nil, nil, nil, nil
}

// setResolvers points eth0's DNS at servers through the drop-in (an empty DNS= first resets the base file's list),
// reloading networkd only when the file changes or an earlier reload is still owed.
func (m *Manager) setResolvers(ctx context.Context, servers []string) error {
	var b strings.Builder
	b.WriteString("# Written by flowd: the sandbox's resolvers while egress runs through Flow.\n[Network]\nDNS=\n")
	for _, s := range servers {
		b.WriteString("DNS=" + s + "\n")
	}
	old, err := os.ReadFile(filepath.Clean(m.o.DropIn))
	if err == nil && string(old) == b.String() {
		return m.reloadIfPending(ctx)
	}
	// networkd runs as systemd-network: it must list the directory, or it skips the drop-in without a word
	// (measured: a 0711 directory left eth0 on the real resolvers).
	dir := filepath.Dir(m.o.DropIn)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // networkd reads it
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // networkd reads it
		return err
	}
	m.markReload()
	if err := writeFileAtomic(m.o.DropIn, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return m.reloadIfPending(ctx)
}

// revertResolvers removes flowd's drop-in when it is there: the base file Flow writes always names the real
// resolvers.
func (m *Manager) revertResolvers(ctx context.Context) error {
	if _, err := os.Lstat(m.o.DropIn); err == nil {
		m.markReload()
	}
	if err := os.Remove(m.o.DropIn); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return m.reloadIfPending(ctx)
}

// reloadMarker keeps reloadPending across a flowd restart: after a removed drop-in whose reload failed nothing else
// tells that networkd still holds the old resolvers.
func (m *Manager) reloadMarker() string { return m.o.StatePath + ".reload" }

// markReload notes, before the drop-in changes, that networkd has to read it again.
func (m *Manager) markReload() {
	m.reloadPending = true
	if err := writeFileAtomic(m.reloadMarker(), nil, 0o600); err != nil {
		m.o.Log.Warn("noting the networkd reload", logging.Err(err))
	}
}

// reloadIfPending makes networkd read a changed drop-in; only a reload that worked settles it, so the retry of a
// failed one reloads although the file is already right.
func (m *Manager) reloadIfPending(ctx context.Context) error {
	if !m.reloadPending {
		return nil
	}
	if m.o.Reload != nil {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := m.o.Reload(rctx); err != nil {
			return err
		}
	}
	m.reloadPending = false
	if err := os.Remove(m.reloadMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.o.Log.Warn("noting the networkd reload", logging.Err(err))
	}
	return nil
}

// keep writes the wanted setting to /run, removed when off: a restarted flowd re-engages it, or cleans up after it.
func (m *Manager) keep(e *flowdproto.Egress) error {
	if e == nil {
		if err := os.Remove(m.o.StatePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return writeFileAtomic(m.o.StatePath, b, 0o600)
}

// Status reports the state, with a direct connection attempt past the proxy.
func (m *Manager) Status(ctx context.Context, target string) flowdproto.EgressStatus {
	target = directTarget(target)
	m.mu.Lock()
	st := flowdproto.EgressStatus{Wanted: m.want != nil, Engaged: m.engaged != nil, DNS: m.dnsUDP != nil,
		Interceptor: m.stopInt != nil, DirectTarget: target}
	if m.want != nil {
		st.Proxy = m.want.Proxy
	}
	if m.lastErr != nil {
		st.Error = m.lastErr.Error()
	}
	m.mu.Unlock()
	if m.pool != nil {
		st.Names = m.pool.Len()
	}
	st.Direct = DirectOutcome(m.o.Direct(ctx, target))
	return st
}

// DirectOutcome reads a direct connection attempt: reached without an error; unknown when it timed out or was cut
// off (nothing came back, which a lock that drops would also do, but a network that is down too); refused for an
// answer that says no (a firewall's reject: connection refused, host or network unreachable, a reset).
func DirectOutcome(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return flowdproto.DirectReached
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return flowdproto.DirectUnknown
	}
	return flowdproto.DirectRefused
}

func probe(ctx context.Context, proxy string) error {
	u, err := url.Parse("http://" + proxy)
	if err != nil {
		return err
	}
	tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+egress.ProbeHost+"/", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("probe answered %s, not Flow's proxy", resp.Status)
	}
	return nil
}

func direct(ctx context.Context, target string) error {
	c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp4", target)
	if err != nil {
		return err
	}
	return c.Close()
}

func listenDNS(address string) (net.PacketConn, net.Listener, error) {
	hp := net.JoinHostPort(address, "53")
	pc, err := net.ListenPacket("udp4", hp)
	if err != nil {
		return nil, nil, err
	}
	l, err := net.Listen("tcp4", hp)
	if err != nil {
		_ = pc.Close()
		return nil, nil, err
	}
	return pc, l, nil
}

func equal(a, b *flowdproto.Egress) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func cloneEgress(e *flowdproto.Egress) *flowdproto.Egress {
	if e == nil {
		return nil
	}
	c := *e
	return &c
}
