package egress

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// ProbeHost is the host of flowd's probe, GET http://<ProbeHost>/ through the proxy: answered 204 by the proxy itself,
// never decided or logged (.invalid never resolves anywhere).
const ProbeHost = "probe.flow.invalid"

// InterceptHeader marks a CONNECT of flowd's interceptor: its client waits in a TLS handshake, which some give up on
// after 10 s, so a question holds it shorter. Only a shorter wait: a client sending it gains nothing.
const InterceptHeader = "Flow-Intercepted"

// Target is one connection's target as the proxy read it from the request: host normalized (NormalizeHost) and valid.
type Target struct {
	Host string
	Port int
	// Session is the id in Proxy-Authorization, "" for none; nobody checked it yet.
	Session string
	// Intercepted: flowd's interceptor sent it (InterceptHeader).
	Intercepted bool
}

// Grant lets one connection go ahead: the checked addresses to dial, Own for a preview host (Proxy.Preview).
type Grant struct {
	Addrs []netip.Addr
	Own   bool
}

// Decider answers whether a connection goes ahead and where to; a refusal is the error (refuse knows the texts). It
// may hold the call while the owner is asked.
type Decider interface {
	Answer(ctx context.Context, t Target) (Grant, error)
}

// Proxy is the sandbox's way out: an explicit HTTP proxy (CONNECT and plain http) that takes connections only from
// the sandbox's address, decides each target (Decide), checks where it resolves (Targets), dials exactly the checked
// address and records the outcome. A client names its session in Proxy-Authorization's user, s-<session id> with an
// empty password; no or an unknown one is an unknown origin, never a 407 (no client must be asked for a password).
type Proxy struct {
	// Sandbox is the only source address served; any other connection is closed unanswered.
	Sandbox netip.Addr
	// Decider answers for each target; nil: the Proxy itself (Answer), with the fields below up to HoldIntercepted.
	Decider Decider
	// Ready is asked before flowd's probe is answered: an error keeps flowd from sending the sandbox here; nil: ready.
	Ready func(ctx context.Context) error
	// Targets checks each address once more right before it is dialed, whoever decided.
	Targets Targets
	// Policy is read per connection; nil: no rules, ModeOff.
	Policy func() Policy
	// Preview reports a preview host (preview-<short>-<port>.<preview domain>); nil: previews are off. A preview
	// host on 443 or 80 is Flow's own: allowed without a rule or a question, and dialed although it resolves to
	// Flow's own address (Targets.Own).
	Preview func(host string) bool
	// Project names a session's project; ok false for a session Flow does not know.
	Project func(ctx context.Context, sessionID string) (projectID string, ok bool)
	// Recorder gets every decision; nil records none.
	Recorder interface{ Record(Entry) }
	// Asker holds a connection the mode asks the owner about until the answer or wait ran out (Service.Hold); nil
	// refuses it at once.
	Asker interface {
		Hold(ctx context.Context, host string, port int, o Origin, wait time.Duration) Verdict
	}
	// Hold and HoldIntercepted are how long a connection waits for the owner's answer, one a client sent here and one
	// flowd intercepted (InterceptHeader); 0: HoldExplicit, HoldIntercepted.
	Hold, HoldIntercepted time.Duration
	// Dial connects to a checked address (tests); nil: a net.Dialer with a 10 s timeout.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	Log  *slog.Logger
	// Changed is told, without the lock, when the proxy starts or stops listening (not when Run's context ended it),
	// and at the first listen's outcome (the watch reads Status again: proxy_down shows and alarms at once, not at
	// flowd's next check); nil: nobody.
	Changed func()
	// listen opens Run's listener (tests); nil: net.ListenConfig.
	listen func(ctx context.Context, network, address string) (net.Listener, error)

	mu        sync.Mutex
	projects  map[string]string
	listening bool
	listenErr error
	statusSet bool
}

// Status reports whether the proxy listens, and the last listen error while it does not: ErrStarting before the first
// listen's outcome.
func (p *Proxy) Status() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.statusSet {
		return false, ErrStarting
	}
	return p.listening, p.listenErr
}

// Run listens on addr until ctx ends, which Changed is not told. A listen that fails (the bridge not there yet) is
// retried every 5 s and logged once per distinct error: the sandbox has no way out meanwhile, the rest of Flow runs on.
func (p *Proxy) Run(ctx context.Context, addr string) {
	listen := p.listen
	if listen == nil {
		listen = (&net.ListenConfig{}).Listen
	}
	var lastErr string
	for {
		l, err := listen(ctx, "tcp4", addr)
		if err == nil {
			lastErr = "" // the same failure after a good listen is news again
			p.setStatus(true, nil)
			p.Log.Info("egress proxy listening", "addr", addr, "sandbox", p.Sandbox)
			if err = p.Serve(ctx, l); err != nil {
				p.Log.Error("egress proxy stopped", "addr", addr, logging.Err(err))
			}
			if ctx.Err() != nil {
				// Flow itself stops: every deploy ends here, and no outage may be logged or alarmed for it.
				return
			}
			p.setStatus(false, err)
		} else {
			p.setStatus(false, err)
			if err.Error() != lastErr {
				lastErr = err.Error()
				p.Log.Error("egress proxy not listening, retrying every 5 s", "addr", addr, logging.Err(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (p *Proxy) setStatus(on bool, err error) {
	p.mu.Lock()
	flipped := p.listening != on || !p.statusSet // the first listen that fails is news too
	p.listening, p.listenErr, p.statusSet = on, err, true
	p.mu.Unlock()
	if flipped && p.Changed != nil {
		p.Changed()
	}
}

// Serve serves l until ctx ends; tunnels still open then are closed.
func (p *Proxy) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err := srv.Serve(sourceFilter{Listener: l, allow: p.Sandbox, log: p.Log})
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// sourceFilter drops every connection not from the sandbox's address before a byte is read.
type sourceFilter struct {
	net.Listener
	allow netip.Addr
	log   *slog.Logger
}

func (f sourceFilter) Accept() (net.Conn, error) {
	for {
		c, err := f.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if fromAddr(c.RemoteAddr().String()) == f.allow {
			return c, nil
		}
		f.log.Warn("egress proxy refused a connection from a foreign address",
			"ip", fromAddr(c.RemoteAddr().String()))
		_ = c.Close()
	}
}

func fromAddr(hostport string) netip.Addr {
	ap, err := netip.ParseAddrPort(hostport)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if fromAddr(r.RemoteAddr) != p.Sandbox {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet && r.URL.Host == ProbeHost {
		// flowd's probe: the proxy is reachable from the sandbox, and has someone to decide.
		if p.Ready != nil {
			if err := p.Ready(r.Context()); err != nil {
				p.Log.Warn("the sandbox's egress probe refused, Flow does not answer", logging.Err(err))
				refuse(w, ErrFlowAway)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var host, port string
	if r.Method == http.MethodConnect {
		var err error
		if host, port, err = net.SplitHostPort(r.Host); err != nil {
			refuse(w, ErrBadRequest)
			return
		}
	} else {
		if r.URL.Scheme != "http" || r.URL.Host == "" {
			refuse(w, ErrBadRequest)
			return
		}
		host, port = r.URL.Hostname(), r.URL.Port()
		if port == "" {
			port = "80"
		}
	}
	host = NormalizeHost(host)
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || !validHost(host) {
		refuse(w, ErrBadRequest)
		return
	}
	t := Target{Host: host, Port: n, Session: sessionOf(r.Header.Get("Proxy-Authorization")),
		Intercepted: r.Header.Get(InterceptHeader) != ""}
	r.Header.Del(InterceptHeader)
	var d Decider = p
	if p.Decider != nil {
		d = p.Decider
	}
	g, err := d.Answer(r.Context(), t)
	if err != nil {
		refuse(w, err)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r, g.Addrs, port, g.Own)
		return
	}
	p.forward(w, r, g.Addrs, port, g.Own)
}

// Answer implements Decider with the Proxy's own rules, questions and target check.
func (p *Proxy) Answer(ctx context.Context, t Target) (Grant, error) {
	origin := p.origin(ctx, t.Session)
	own := OwnPreview(p.Preview, t.Host, t.Port)
	addrs, err := p.check(ctx, t.Host, t.Port, origin, t.Intercepted && origin.SessionID == "", own)
	if err != nil {
		p.Log.Info("egress refused", "host", t.Host, "port", t.Port, "project", origin.ProjectID, "reason", err.Error())
		return Grant{}, err
	}
	return Grant{Addrs: addrs, Own: own}, nil
}

// OwnPreview reports a preview host the proxy lets through as Flow's own (Proxy.Preview, nil: none). Only the front
// door's ports: any other port on Flow's own address stays refused.
func OwnPreview(preview func(host string) bool, host string, port int) bool {
	return (port == 443 || port == 80) && preview != nil && preview(host)
}

// check decides host:port and resolves it, recording the outcome; a refusal is the error, its text the 403's. A host
// the mode asks about waits for the owner's answer (shorter for an intercepted connection). own: a preview host,
// allowed whatever the rules and the mode say.
func (p *Proxy) check(ctx context.Context, host string, port int, o Origin, intercepted, own bool) ([]netip.Addr,
	error) {
	var policy Policy
	if p.Policy != nil {
		policy = p.Policy()
	}
	v := Allow
	if !own {
		v = Decide(host, port, policy)
	}
	if v == AskOwner && !ValidPattern(host) {
		// No rule could ever name it (an address, a single-label name): refused without a question.
		v = Deny
	}
	var since time.Time
	if v == AskOwner {
		v = Deny
		if p.Asker != nil {
			// Held from here: its row starts where the question did (the Unapproved tab showed it waiting).
			since = time.Now()
			wait := cmp.Or(p.Hold, HoldExplicit)
			if intercepted {
				wait = cmp.Or(p.HoldIntercepted, HoldIntercepted)
			}
			v = p.Asker.Hold(ctx, host, port, o, wait)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err() // the client went away: nothing to answer, nothing to log
		}
	}
	// A rule removed after the decision forgets it (Recorder.Forget), the lookup's time included.
	decided := time.Now()
	var addrs []netip.Addr
	var err error
	if !v.Allowed() {
		err = ErrDenied
	} else if addrs, err = p.Targets.Resolve(ctx, host, own); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err() // the lookup was cut off, not refused
		}
		v = Deny
	}
	if p.Recorder != nil {
		// At is the hand-over, after the lookup: a read of the log before it never takes this row for one it showed.
		p.Recorder.Record(Entry{Host: host, Port: port, Verdict: v, ProjectID: o.ProjectID, Since: since,
			Decided: decided, At: time.Now()})
	}
	return addrs, err
}

// tunnel dials before it answers: a client that goes away meanwhile cancels the dial (the request's context ends
// with the connection).
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, addrs []netip.Addr, port string, own bool) {
	up, err := p.dialAny(r.Context(), addrs, port, own)
	if err != nil {
		if r.Context().Err() == nil {
			http.Error(w, "Bad Gateway: "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = up.Close()
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_ = conn.Close()
		_ = up.Close()
		return
	}
	// Bytes the client sent after its request (a TLS hello) may sit in the server's buffer.
	var client io.Reader = conn
	if n := brw.Reader.Buffered(); n > 0 {
		client = io.MultiReader(io.LimitReader(brw.Reader, int64(n)), conn)
	}
	Splice(r.Context(), conn, client, up)
}

// forward relays one plain http request to the checked address.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, addrs []netip.Addr, port string, own bool) {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dialAny(ctx, addrs, port, own)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	rp := &httputil.ReverseProxy{
		// The request's absolute URL and Host stay; ReverseProxy drops the hop-by-hop headers,
		// Proxy-Authorization among them.
		Rewrite:       func(*httputil.ProxyRequest) {},
		Transport:     tr,
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(p.Log.Handler(), slog.LevelDebug),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			if r.Context().Err() == nil {
				http.Error(w, "Bad Gateway", http.StatusBadGateway)
			}
		},
	}
	rp.ServeHTTP(w, r)
}

func (p *Proxy) dialAny(ctx context.Context, addrs []netip.Addr, port string, own bool) (net.Conn, error) {
	dial := p.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	var last error
	for _, a := range addrs {
		if !p.Targets.Allowed(a, own) {
			continue // Resolve checked them; never dial one that is not
		}
		c, err := dial(ctx, "tcp4", net.JoinHostPort(a.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	if last == nil {
		last = ErrRefusedIP
	}
	return nil, last
}

// origin looks a session's project up, cached.
func (p *Proxy) origin(ctx context.Context, id string) Origin {
	if id == "" || p.Project == nil {
		return Origin{}
	}
	p.mu.Lock()
	project, ok := p.projects[id]
	p.mu.Unlock()
	if ok {
		return Origin{SessionID: id, ProjectID: project}
	}
	project, known := p.Project(ctx, id)
	if !known {
		return Origin{}
	}
	p.mu.Lock()
	if p.projects == nil || len(p.projects) >= 4096 {
		p.projects = map[string]string{}
	}
	p.projects[id] = project
	p.mu.Unlock()
	return Origin{SessionID: id, ProjectID: project}
}

// sessionOf is the session id in a Basic proxy credential "s-<id>:" (password ignored), "" for anything else.
func sessionOf(h string) string {
	enc, ok := strings.CutPrefix(h, "Basic ")
	if !ok {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return ""
	}
	user, _, _ := strings.Cut(string(raw), ":")
	id, ok := strings.CutPrefix(user, "s-")
	if !ok || id == "" || len(id) > 64 {
		return ""
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return ""
		}
	}
	return id
}

// validHost reports whether h, normalized (NormalizeHost), can be a DNS name or an IPv4 literal: letters, digits, '-',
// '_' and dots, no label empty.
func validHost(h string) bool {
	if h == "" || len(h) > 253 || h[0] == '.' || h[len(h)-1] == '.' || strings.Contains(h, "..") {
		return false
	}
	for _, c := range h {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func refuse(w http.ResponseWriter, err error) {
	status, text := http.StatusForbidden, "Forbidden by Flow: "
	switch {
	case errors.Is(err, ErrBadRequest):
		status, text = http.StatusBadRequest, "Bad Request: "
	case errors.Is(err, ErrFlowAway):
		status, text = http.StatusServiceUnavailable, "Service Unavailable: "
	}
	http.Error(w, text+refusalText(err), status)
}

// refusalText is the refusal without the resolver's own words.
func refusalText(err error) string {
	for _, e := range []error{ErrIPLiteral, ErrRefusedIP, ErrNoAddress, ErrDenied, ErrBadRequest} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return err.Error()
}

// Splice copies both ways between a client and an upstream connection until both directions ended or ctx ends;
// client reads from in (the client connection, maybe behind bytes already buffered). A direction that ends half-
// closes its writer, so a client's EOF reaches the upstream. Both connections are closed on return.
func Splice(ctx context.Context, client net.Conn, in io.Reader, up net.Conn) {
	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = up.Close()
	})
	defer stop()
	done := make(chan struct{}, 2)
	half := func(dst net.Conn, src io.Reader) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go half(up, in)
	go half(client, up)
	<-done
	<-done
	_ = client.Close()
	_ = up.Close()
}
