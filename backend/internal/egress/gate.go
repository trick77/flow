package egress

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// The egress gate is the proxy in a process of its own (`flow egress-gate`), so the sandbox's connections outlive a
// restart of Flow. It carries connections and decides nothing: for each one it asks Flow over a unix socket in a
// directory both see (GateClient → GateServer). It holds no database, no secret and no rules. While Flow is away open
// tunnels run on and new connections wait for it, then are refused; never past Flow's decision.

// GateSocket is the socket's name in the gate directory. Flow listens on it, the gate dials.
const GateSocket = "decide.sock"

// The socket's calls. The version is in the path: a gate runs on over many releases of Flow, so a call's meaning never
// changes, a new one gets a new path.
const (
	gateDecidePath = "/v1/decide"
	gateAlivePath  = "/v1/alive"
)

// ErrFlowAway refuses a connection Flow did not come back for in time.
var ErrFlowAway = errors.New("Flow is not running, try again") //nolint:revive,staticcheck // Flow is a name

// ErrStarting says a listener's first outcome is not known yet: no outage.
var ErrStarting = errors.New("starting")

const (
	// gateBeat is how often the gate reports to Flow, gateRetry how soon again after a failed report.
	gateBeat  = 10 * time.Second
	gateRetry = time.Second
	// gateSilence is how long Flow takes the gate for running without a report.
	gateSilence = 30 * time.Second
	// gateWait and gateWaitIntercepted are how long a connection waits for Flow to come back, one a client sent here
	// and one flowd intercepted, whose client gives up its TLS handshake after 10 s. A deploy's gap is a few seconds.
	gateWait            = 20 * time.Second
	gateWaitIntercepted = 8 * time.Second
	// gatePoll is the pause between two tries to reach Flow.
	gatePoll = 250 * time.Millisecond
	// gateBody bounds a call's body, either way.
	gateBody = 64 << 10
)

type gateTarget struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Session     string `json:"session,omitempty"`
	Intercepted bool   `json:"intercepted,omitempty"`
}

// gateAnswer is a grant, or a refusal by its code (gateCodes).
type gateAnswer struct {
	Refused string       `json:"refused,omitempty"`
	Addrs   []netip.Addr `json:"addrs,omitempty"`
	Own     bool         `json:"own,omitempty"`
}

type gateAlive struct {
	Listening bool   `json:"listening"`
	Error     string `json:"error,omitempty"`
}

// gateCodes are the refusals on the wire. One the other side does not know reads as denied.
var gateCodes = []struct {
	code string
	err  error
}{
	{"ip_literal", ErrIPLiteral}, {"refused_ip", ErrRefusedIP}, {"no_address", ErrNoAddress}, {"denied", ErrDenied},
	{"bad_request", ErrBadRequest},
}

func gateCode(err error) string {
	for _, c := range gateCodes {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "denied"
}

func gateErr(code string) error {
	for _, c := range gateCodes {
		if c.code == code {
			return c.err
		}
	}
	return ErrDenied
}

// GateServer is Flow's end of the socket: it answers the gate's targets with Decider and knows from its reports
// whether it listens.
type GateServer struct {
	// Dir is the gate directory; the socket is made in it.
	Dir     string
	Decider Decider
	Log     *slog.Logger
	// Optional: no gate is set. The socket is served all the same, for the units started while one was, and a failing
	// listen (no gate directory) is no error.
	Optional bool
	// Changed is told, without the lock, when Status changed; nil: nobody.
	Changed func()

	mu sync.Mutex
	// since is when Flow began to listen for the gate; zero: it does not yet, or no more, err is then why.
	since time.Time
	err   error
	// beat is the gate's last report, at its time.
	beat gateAlive
	at   time.Time
	// told is the state Changed last heard of.
	told string
}

// Status reports whether the gate listens, as Proxy.Status does: ErrStarting until its first report is due.
func (g *GateServer) Status() (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.statusLocked()
}

func (g *GateServer) statusLocked() (bool, error) {
	switch {
	case g.err != nil:
		return false, fmt.Errorf("the egress gate's socket: %w", g.err)
	case g.since.IsZero():
		return false, ErrStarting
	case time.Since(g.at) < gateSilence:
		if g.beat.Listening {
			return true, nil
		}
		return false, fmt.Errorf("the egress gate does not listen: %s", g.beat.Error)
	case time.Since(g.since) < gateSilence:
		return false, ErrStarting
	}
	return false, errors.New("the egress gate does not report")
}

// look tells Changed of a Status that differs from the last one told.
func (g *GateServer) look() {
	g.mu.Lock()
	on, err := g.statusLocked()
	state := fmt.Sprint(on, err)
	news := state != g.told
	g.told = state
	g.mu.Unlock()
	if news && g.Changed != nil {
		g.Changed()
	}
}

func (g *GateServer) set(since time.Time, err error) {
	g.mu.Lock()
	g.since, g.err = since, err
	g.mu.Unlock()
	g.look()
}

// Run serves the socket until ctx ends. A failing listen (the directory missing or not Flow's) is tried again every
// 5 s and logged once per distinct error.
func (g *GateServer) Run(ctx context.Context) {
	path := filepath.Join(g.Dir, GateSocket)
	var lastErr string
	for {
		l, err := listenGate(ctx, path)
		if err == nil {
			lastErr = ""
			g.set(time.Now(), nil)
			g.Log.Info("listening for the egress gate", "socket", path)
			err = g.serve(ctx, l)
		}
		if ctx.Err() != nil {
			return
		}
		g.set(time.Time{}, err)
		if err.Error() != lastErr {
			lastErr = err.Error()
			level := slog.LevelError
			if g.Optional {
				level = slog.LevelDebug
			}
			g.Log.Log(ctx, level, "not listening for the egress gate, retrying every 5 s", "socket", path, logging.Err(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// listenGate listens on path, taking a socket an earlier Flow left away first. The socket stays at the end: a Flow
// that stops late must not take the next one's away.
func listenGate(ctx context.Context, path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if u, ok := l.(*net.UnixListener); ok {
		u.SetUnlinkOnClose(false)
	}
	return l, nil
}

// serve serves l until ctx ends, looking for a gate gone silent meanwhile.
func (g *GateServer) serve(ctx context.Context, l net.Listener) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+gateDecidePath, g.decide)
	mux.HandleFunc("POST "+gateAlivePath, g.alive)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	ended := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(gateBeat / 2)
		defer t.Stop()
		for {
			select {
			case <-ended:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				g.look()
			}
		}
	})
	err := srv.Serve(l)
	close(ended)
	wg.Wait()
	return err
}

func (g *GateServer) decide(w http.ResponseWriter, r *http.Request) {
	var t gateTarget
	if !readGate(w, r, &t) {
		return
	}
	var out gateAnswer
	if t.Port < 1 || t.Port > 65535 || !validHost(t.Host) || t.Host != NormalizeHost(t.Host) {
		out.Refused = gateCode(ErrBadRequest)
	} else {
		grant, err := g.Decider.Answer(r.Context(), Target(t))
		if r.Context().Err() != nil {
			// The gate hung up, or Flow stops: no answer at all, so the gate asks the next Flow instead of refusing.
			panic(http.ErrAbortHandler)
		}
		if err != nil {
			out.Refused = gateCode(err)
		} else {
			out.Addrs, out.Own = grant.Addrs, grant.Own
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (g *GateServer) alive(w http.ResponseWriter, r *http.Request) {
	var a gateAlive
	if !readGate(w, r, &a) {
		return
	}
	g.heard(a)
	w.WriteHeader(http.StatusNoContent)
}

func (g *GateServer) heard(a gateAlive) {
	g.mu.Lock()
	g.beat, g.at = a, time.Now()
	g.mu.Unlock()
	g.look()
}

// readGate reads the whole body (the server notices a hung-up client only past it) into v.
func readGate(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gateBody))
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// GateClient is the gate's end of the socket: the Decider of its Proxy.
type GateClient struct {
	Dir string
	Log *slog.Logger
	// Wait and WaitIntercepted are how long a connection waits for a Flow that is away; 0: gateWait,
	// gateWaitIntercepted.
	Wait, WaitIntercepted time.Duration
	// beat is the pause between two reports (tests); 0: gateBeat.
	beat time.Duration

	once   sync.Once
	client *http.Client
}

// call posts in and reads the answer into out (nil: none). Any error means Flow did not answer.
func (c *GateClient) call(ctx context.Context, path string, in, out any) error {
	c.once.Do(func() {
		socket := filepath.Join(c.Dir, GateSocket)
		c.client = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
			},
			// A connection kept from before a restart of Flow would only fail the next call.
			DisableKeepAlives: true,
		}}
	})
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://flow"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("flow answered %s", resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, gateBody)).Decode(out)
}

// Answer implements Decider: Flow's answer, asked again while Flow does not give one (it stops, a question it held
// with it) until the wait ran out.
func (c *GateClient) Answer(ctx context.Context, t Target) (Grant, error) {
	wait := cmp.Or(c.Wait, gateWait)
	if t.Intercepted && t.Session == "" {
		wait = cmp.Or(c.WaitIntercepted, gateWaitIntercepted)
	}
	var a gateAnswer
	if err := c.await(ctx, wait, gateDecidePath, gateTarget(t), &a); err != nil {
		if ctx.Err() != nil {
			return Grant{}, ctx.Err()
		}
		c.Log.Warn("egress refused, Flow is away", "host", t.Host, "port", t.Port, logging.Err(err))
		return Grant{}, ErrFlowAway
	}
	if a.Refused != "" {
		return Grant{}, gateErr(a.Refused)
	}
	return Grant{Addrs: a.Addrs, Own: a.Own}, nil
}

// Ready implements Proxy.Ready: whether Flow answers the gate, waiting for one that restarts, inside flowd's 10 s for
// a probe.
func (c *GateClient) Ready(ctx context.Context) error {
	return c.await(ctx, cmp.Or(c.WaitIntercepted, gateWaitIntercepted), gateAlivePath, gateAlive{Listening: true}, nil)
}

// await calls until Flow answers, for wait at most, counted from the first failure; the error is the last one.
func (c *GateClient) await(ctx context.Context, wait time.Duration, path string, in, out any) error {
	var until time.Time
	for {
		err := c.call(ctx, path, in, out)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if until.IsZero() {
			until = time.Now().Add(wait)
		} else if !time.Now().Before(until) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(gatePoll):
		}
	}
}

// Report tells Flow every gateBeat whether the gate listens (status: Proxy.Status), until ctx ends; while Flow does
// not take it, every gateRetry. Both changes are logged once.
func (c *GateClient) Report(ctx context.Context, status func() (bool, error)) {
	away := false
	for {
		wait := gateRetry
		on, serr := status()
		if !errors.Is(serr, ErrStarting) {
			a := gateAlive{Listening: on}
			if serr != nil {
				a.Error = serr.Error()
			}
			callCtx, cancel := context.WithTimeout(ctx, gateBeat)
			err := c.call(callCtx, gateAlivePath, a, nil)
			cancel()
			switch {
			case ctx.Err() != nil:
				return
			case err != nil && !away:
				c.Log.Warn("Flow is away: open connections go on, new ones wait", logging.Err(err))
			case err == nil && away:
				c.Log.Info("Flow is back")
			}
			away = err != nil
			if !away {
				wait = cmp.Or(c.beat, gateBeat)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// RunGate runs the gate on listen until ctx ends: a proxy for the sandbox that asks the Flow behind dir. deny are
// networks refused beside the fixed ones (Targets.Deny), whatever Flow answers.
func RunGate(ctx context.Context, listen netip.AddrPort, sandbox netip.Addr, deny []netip.Prefix, dir string,
	log *slog.Logger) {
	c := &GateClient{Dir: dir, Log: log}
	p := &Proxy{Sandbox: sandbox, Decider: c, Ready: c.Ready, Targets: Targets{Deny: deny}, Log: log}
	var up sync.Once
	p.Changed = func() {
		if on, _ := p.Status(); on {
			up.Do(func() { log.Info("started", "addr", listen.String()) })
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { c.Report(ctx, p.Status) })
	p.Run(ctx, listen.String())
	wg.Wait()
}
