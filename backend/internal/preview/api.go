package preview

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
)

// SessionStore finds sessions: by id (the API) and by short id (a preview host). sessions.SQL is one.
type SessionStore interface {
	Get(ctx context.Context, id string) (sessions.Session, error)
	GetByShortID(ctx context.Context, short string) ([]sessions.Session, error)
}

// Sandbox hands out the flowd of a warm sandbox and never starts one (*sandboxes.Manager).
type Sandbox interface {
	Warm(ctx context.Context) (flowdproto.API, error)
}

// Activity marks a session in use, pushing out its idle stop (*sessions.Service).
type Activity interface {
	Touch(id string)
}

// touchEvery bounds Touch calls: one per session and minute is enough for an idle rule counted in minutes.
const touchEvery = time.Minute

// touchKeep is how long a session's last Touch is remembered; older entries are pruned (touchEvery is all that
// needs them).
const touchKeep = 10 * time.Minute

// lookupTTL is how long a preview host's session lookup is reused: asset and HMR requests do not each scan the
// sessions table, and an archive takes effect within it.
const lookupTTL = 30 * time.Second

// Options configures a Service.
type Options struct {
	// Domain is the preview domain (config.PreviewDomain).
	Domain string
	// Scheme of the preview URLs: https, http in dev mode (also the cookie's Secure).
	Scheme string
	// Port is appended to the preview URLs: "" in production, Flow's listen port in dev mode.
	Port string
	// FlowOrigins are Flow's own origins (https://<BACKEND_PUBLIC_FQDN>): a same-site or cross-site request to a
	// preview host is admitted from them or from the session's own previews.
	FlowOrigins []string
	// TrustLoopback (dev mode) admits every http origin on localhost, 127.0.0.1 or [::1], whatever its port: the UI
	// may run on Vite's dev server (http://localhost:5173) rather than on Flow's port.
	TrustLoopback bool
	// DropCookies are cookie names never forwarded to an app nor taken from its answers, besides Flow's own
	// (config.PreviewDropCookies): a preview domain under Flow's gets the parent domain's cookies.
	DropCookies []string
	// Secret is BACKEND_SESSION_SECRET, the cookie key's source; "" makes a key per process.
	Secret   string
	Sessions SessionStore
	Sandbox  Sandbox
	Activity Activity
	Log      *slog.Logger
}

// Service is the preview area: the API (API) and the preview hosts (Handler) share its tickets, cookie key and the
// ports opened.
type Service struct {
	domain, scheme, port string
	flowOrigins          []string
	trustLoopback        bool
	dropCookies          map[string]bool
	sessions             SessionStore
	sandbox              Sandbox
	activity             Activity
	log                  *slog.Logger
	tickets              *Tickets
	cookies              *Cookies

	mu      sync.Mutex
	opened  map[string]map[int]bool // session id: ports opened through OpenPreview
	strays  map[string]map[int]bool // session id: stray listeners' ports opened there (openStray); list prunes the gone
	touched map[string]time.Time    // session id: last Touch
	shorts  map[string]lookup       // short id: the session it found, for lookupTTL
	// gen counts Forget calls; reading counts lookups whose store read is in flight, and forgotten holds, only
	// while one is, the gen of each session's Forget meanwhile (emptied when the last read ends).
	gen       uint64
	reading   int
	forgotten map[string]uint64
	warmAPI   flowdproto.API // what Warm returned at warmAt, for warmTTL (nil: ask again)
	warmAt    time.Time
	// reqs is each session's request log, in memory on purpose (a restart empties it); sweptAt the last sweep.
	reqs    map[string]*requestLog
	sweptAt time.Time
	// portsList is what portsAPI's Ports answered at portsAt, for portsTTL (listener).
	portsList []flowdproto.Listener
	portsAPI  flowdproto.API
	portsAt   time.Time
	// dirty and drops are the sessions whose log RunPush copies into the sandbox, or removes there, next; kick wakes
	// it (cap 1). pushWarnAt and pushHeld bound its WARN; pushUnsupported is a flowd without the route, skipped
	// until the next bring-up.
	dirty, drops    map[string]bool
	kick            chan struct{}
	pushDelay       time.Duration
	pushWarnAt      time.Time
	pushHeld        int
	pushUnsupported flowdproto.API
	now             func() time.Time
}

// lookup is a preview host's session as GetByShortID found it.
type lookup struct {
	id       string // "" when no single session matched
	archived bool
	at       time.Time
}

// New returns the area.
func New(o Options) (*Service, error) {
	cookies, err := NewCookies(o.Secret, o.Scheme == "https")
	if err != nil {
		return nil, err
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	origins := make([]string, 0, len(o.FlowOrigins))
	for _, v := range o.FlowOrigins {
		origins = append(origins, strings.TrimSuffix(strings.ToLower(v), "/"))
	}
	drop := make(map[string]bool, len(o.DropCookies))
	for _, n := range o.DropCookies {
		drop[n] = true
	}
	return &Service{domain: o.Domain, scheme: o.Scheme, port: o.Port, flowOrigins: origins,
		trustLoopback: o.TrustLoopback, dropCookies: drop, sessions: o.Sessions,
		sandbox: o.Sandbox, activity: o.Activity, log: log, tickets: NewTickets(), cookies: cookies,
		opened: map[string]map[int]bool{}, strays: map[string]map[int]bool{}, touched: map[string]time.Time{},
		shorts: map[string]lookup{}, forgotten: map[string]uint64{}, reqs: map[string]*requestLog{}, dirty: map[string]bool{},
		drops: map[string]bool{}, kick: make(chan struct{}, 1), pushDelay: pushDelay, now: time.Now}, nil
}

// reqIdle is how long a request log goes unwritten before it is dropped: the backstop for a session forgotten
// nowhere else (deleted with its project, say). sweepEvery bounds how often the logs are looked at.
const (
	reqIdle    = 24 * time.Hour
	sweepEvery = time.Minute
)

// over reports a session that serves nothing any more: archived, or ended, its servers stopped with it. A later server
// on the same port is another session's and never shows under this one's address.
func over(se sessions.Session) bool { return se.ArchivedAt != nil || se.EndedAt != nil }

// forget drops what the service keeps of a session that is gone or archived, its request log included.
func (s *Service) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.opened, id)
	delete(s.strays, id)
	delete(s.touched, id)
	s.dropLogLocked(id)
}

// logFor is the session's request log, made when it has none; nil when Forget named the session since begin
// returned gen. Taken while the request's begin holds (its end comes before a proxied stream ends): record later
// adds to it only while it is still the session's.
func (s *Service) logFor(id string, gen uint64) *requestLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forgottenLocked(id, gen) {
		return nil
	}
	now := s.now()
	s.sweep(now)
	l := s.reqs[id]
	if l == nil {
		l = newRequestLog(now)
		s.reqs[id] = l
	}
	return l
}

// record adds a request (storedPath) to l, the log logFor gave, unless the session lost it meanwhile (a Forget, the
// idle sweep): a request that outlived its session's archive is not kept, nor does it make the log again.
func (s *Service) record(id string, l *requestLog, e previewRequest) {
	if l == nil {
		return
	}
	e.path = storedPath(e.path)
	s.mu.Lock()
	live, now := s.reqs[id] == l, s.now()
	s.mu.Unlock()
	if !live {
		return
	}
	l.add(e, now)
	s.mu.Lock()
	if s.reqs[id] == l {
		s.dirty[id] = true
	}
	s.mu.Unlock()
	s.kickPush()
}

// requests reads the session's log (requestLog.read) and names it (requestLog.id); none and "" for a session
// without one.
func (s *Service) requests(id string, after int64, tail int, errs bool) (string, []previewRequest) {
	s.mu.Lock()
	s.sweep(s.now())
	l := s.reqs[id]
	s.mu.Unlock()
	if l == nil {
		return "", nil
	}
	return l.id, l.read(after, tail, errs)
}

// sweep drops the request logs unwritten for reqIdle, at most once per sweepEvery. s.mu is held.
func (s *Service) sweep(now time.Time) {
	if now.Sub(s.sweptAt) < sweepEvery {
		return
	}
	s.sweptAt = now
	for id, l := range s.reqs {
		if l.idleSince(now.Add(-reqIdle)) {
			s.dropLogLocked(id)
		}
	}
}

// Forget drops what the service keeps of a session the server just archived or ended, its preview host's cached lookup and
// its request log included: the next preview request asks the store again and answers as for an archived session, instead of
// passing through for up to lookupTTL.
// A request in flight meanwhile (begin) may have read the session before the archive: it learns from forgotten that
// the session is gone, and neither caches, serves, touches, logs nor opens a port for it.
func (s *Service) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.opened, id)
	delete(s.strays, id)
	delete(s.touched, id)
	s.dropLogLocked(id)
	s.gen++
	if s.reading > 0 {
		s.forgotten[id] = s.gen
	}
	for short, l := range s.shorts {
		if l.id == id {
			delete(s.shorts, short)
		}
	}
}

// begin marks a request that looks a session up and then records state for it: Forget calls from now on are kept
// for it in forgotten until end, which may be called more than once. gen is what forgottenLocked compares to.
func (s *Service) begin() (gen uint64, end func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reading++
	ended := false
	return s.gen, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if ended {
			return
		}
		ended = true
		s.reading--
		if s.reading == 0 {
			clear(s.forgotten)
		}
	}
}

// forgottenLocked reports whether Forget named id after begin returned gen. Under s.mu.
func (s *Service) forgottenLocked(id string, gen uint64) bool {
	f, ok := s.forgotten[id]
	return ok && f > gen
}

// IsPreviewHost reports whether host (lower case, no port) is a preview host name (httpapi.Options.IsPreviewHost).
func (s *Service) IsPreviewHost(host string) bool {
	_, ok := ParseHost(host, s.domain)
	return ok
}

// API is the previews area of the JSON API (httpapi.Previews).
func (s *Service) API() *API { return &API{s: s} }

// API implements httpapi.Previews.
type API struct{ s *Service }

var _ httpapi.Previews = (*API)(nil)

// routineIfGone marks the answer Routine when the client left: a poll cut off mid-request is no fault.
func routineIfGone(r *http.Request) {
	if r.Context().Err() != nil {
		httpapi.Routine(r.Context())
	}
}

// ListPreviews answers the session's previews: its own listeners, unattributed ones (shared, or flagged a stray
// until opened here) and the ports opened by hand, by port.
func (a *API) ListPreviews(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	// The list is polled: its flowd comes from the warmTTL cache the proxy uses, dropped when flowd cannot be reached.
	// The poll runs on while the sandbox stops or comes up: a sandbox not warm, a flowd gone with it, or a client that
	// left is expected there (Routine); a flowd that answers an error or garbage, or a sandbox missing, is not.
	api, err := a.s.ready(r.Context(), id, func(ctx context.Context) (flowdproto.API, error) {
		api, err := a.s.warm(ctx)
		if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrMayRun) {
			httpapi.Routine(r.Context())
		}
		return api, err
	})
	if err != nil {
		routineIfGone(r)
		httpapi.WriteError(w, err)
		return
	}
	items, err := a.s.list(r.Context(), api, id)
	if err != nil {
		if errors.Is(err, flowdproto.ErrUnavailable) {
			httpapi.Routine(r.Context())
		}
		err = scanError(err)
		if ae := (*apitypes.Error)(nil); errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeSandboxUnavailable {
			a.s.dropWarm(api)
		}
		routineIfGone(r)
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.PreviewList{Items: items})
}

// OpenPreview adds a port to the session's previews, listening or not.
func (a *API) OpenPreview(w http.ResponseWriter, r *http.Request) {
	var in apitypes.PreviewCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if in.Port < 1 || in.Port > 65535 {
		httpapi.WriteError(w, apitypes.Invalid("port"))
		return
	}
	id := r.PathValue("sessionId")
	gen, end := a.s.begin()
	defer end()
	// Opening is a click, not a poll: it asks Warm uncached, so a sandbox that just stopped answers at once.
	api, err := a.s.ready(r.Context(), id, a.s.sandbox.Warm)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	a.s.mu.Lock()
	if a.s.forgottenLocked(id, gen) { // archived since ready read it
		a.s.mu.Unlock()
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSessionArchived, ""))
		return
	}
	if a.s.opened[id] == nil {
		a.s.opened[id] = map[int]bool{}
	}
	a.s.opened[id][in.Port] = true
	a.s.mu.Unlock()
	items, err := a.s.list(r.Context(), api, id)
	if err != nil {
		httpapi.WriteError(w, scanError(err))
		return
	}
	for _, p := range items {
		if p.Port == in.Port {
			httpapi.WriteJSON(w, http.StatusCreated, p)
			return
		}
	}
	// list always holds an opened port; this is only a guard.
	httpapi.WriteJSON(w, http.StatusCreated, a.s.item(id, in.Port))
}

// openStray records a stray listener's port as opened in the session; false when Forget named the session since begin
// returned gen: then nothing is recorded.
func (s *Service) openStray(id string, port int, gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forgottenLocked(id, gen) {
		return false
	}
	if s.strays[id][port] {
		return true
	}
	if s.strays[id] == nil {
		s.strays[id] = map[int]bool{}
	}
	s.strays[id][port] = true
	return true
}

// CreatePreviewTicket answers a one-use URL that signs the browser in to the port's preview host (port 0: the
// session's files) and lands on the query's to, a path on that host, or its root. A stray listener's ticket opens
// its port in the session.
func (a *API) CreatePreviewTicket(w http.ResponseWriter, r *http.Request) {
	port, ok := parseHostPort(r.PathValue("port"))
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("port"))
		return
	}
	q := r.URL.Query()
	to := q.Get("to")
	if q.Has("to") && !validTo(to) {
		httpapi.WriteError(w, apitypes.Invalid("to"))
		return
	}
	id := r.PathValue("sessionId")
	gen, end := a.s.begin()
	defer end()
	// A click too, uncached as OpenPreview.
	api, err := a.s.ready(r.Context(), id, a.s.sandbox.Warm)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	var l flowdproto.Listener // stays zero for the files
	if port != 0 {
		l = a.s.listener(r.Context(), api, port)
	}
	if ownedByOther(l, id) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, "port belongs to another session"))
		return
	}
	short := ShortID(id)
	if short == "" {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, "session id has no short id"))
		return
	}
	if l.Stray && !a.s.openStray(id, port, gen) { // archived since ready read it
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSessionArchived, ""))
		return
	}
	h := Host{Short: short, Port: port}
	token, exp := a.s.tickets.Issue(h.Name(a.s.domain), to)
	httpapi.WriteJSON(w, http.StatusOK, apitypes.PreviewTicket{
		URL: URL(h, a.s.domain, a.s.scheme, a.s.port) + ticketPath + "?t=" + token, ExpiresAt: exp})
}

// ReadPreviewLog answers the session's preview requests, kept in Flow: the sandbox is never asked or warmed.
func (a *API) ReadPreviewLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var after int64
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			httpapi.WriteError(w, apitypes.Invalid("after"))
			return
		}
		after = n
	}
	tail := 0
	if v := q.Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		// An empty or zero after is none: only a real one excludes tail.
		if err != nil || n < 1 || n > maxRead || after > 0 {
			httpapi.WriteError(w, apitypes.Invalid("tail"))
			return
		}
		tail = n
	}
	errs := false
	if v := q.Get("errors"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("errors"))
			return
		}
		errs = b
	}
	id := r.PathValue("sessionId")
	se, err := a.s.sessions.Get(r.Context(), id)
	if errors.Is(err, sessions.ErrNotFound) {
		a.s.forget(id)
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	items := []apitypes.PreviewRequest{}
	if over(se) {
		// Its log went with the archive or the end.
		a.s.forget(id)
		httpapi.WriteJSON(w, http.StatusOK, apitypes.PreviewLog{Items: items})
		return
	}
	logID, es := a.s.requests(id, after, tail, errs)
	for _, e := range es {
		items = append(items, apitypes.PreviewRequest{Seq: int(e.seq), At: e.at, Method: e.method, Path: e.path,
			Port: e.port, Status: e.status, DurationMs: float64(e.dur.Microseconds()) / 1000})
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.PreviewLog{Log: logID, Items: items})
}

// ready checks the session (not_found, session_archived) and returns the warm sandbox's flowd from warm
// (sandbox_unavailable otherwise; never started for it).
func (s *Service) ready(ctx context.Context, id string, warm func(context.Context) (flowdproto.API, error)) (flowdproto.API, error) {
	se, err := s.sessions.Get(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) {
		s.forget(id)
		return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return nil, err
	}
	if over(se) {
		s.forget(id)
		return nil, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	api, err := warm(ctx)
	if err != nil {
		return nil, apitypes.OrSandboxUnavailable(err)
	}
	return api, nil
}

// list merges flowd's port scan with the session's opened ports: its own listeners, unattributed ones (shared, or a
// stray, flagged until opened), and ports opened by hand (listening false while nothing listens). A flowd without the
// scan lists the latter alone. An opened stray the scan no longer holds is dropped: the next one on its port starts
// unopened. A failed scan is returned as it came, for the caller to tell a flowd gone from one at fault (scanError
// maps it).
func (s *Service) list(ctx context.Context, api flowdproto.API, id string) ([]apitypes.Preview, error) {
	// Only a stray opened before the scan is dropped for missing in it: one opened meanwhile may be newer.
	s.mu.Lock()
	known := maps.Clone(s.strays[id])
	s.mu.Unlock()
	ls, err := api.Ports(ctx)
	if errors.Is(err, flowdclient.ErrUnsupported) {
		ls, err, known = nil, nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, l := range ls {
		if l.Stray {
			delete(known, l.Port)
		}
	}
	s.mu.Lock()
	for port := range known {
		delete(s.strays[id], port)
	}
	if len(s.strays[id]) == 0 {
		delete(s.strays, id)
	}
	opened, strays := maps.Clone(s.opened[id]), maps.Clone(s.strays[id])
	s.mu.Unlock()
	byPort := map[int]apitypes.Preview{}
	for _, l := range ls {
		if l.Session != "" && l.Session != id && !opened[l.Port] {
			continue // another session's
		}
		p := s.item(id, l.Port)
		p.Listening, p.Process = true, l.Process
		p.Shared = l.Session == "" && !l.Stray
		p.Stray = l.Stray && !strays[l.Port] && !opened[l.Port]
		byPort[l.Port] = p
	}
	for port := range opened {
		if _, ok := byPort[port]; !ok {
			byPort[port] = s.item(id, port)
		}
	}
	items := slices.Collect(maps.Values(byPort))
	slices.SortFunc(items, func(a, b apitypes.Preview) int { return a.Port - b.Port })
	if items == nil {
		items = []apitypes.Preview{}
	}
	return items, nil
}

// portsTTL is how long the preview hosts and tickets reuse a port scan (listener): flowd caches its scan for as long,
// and a page's hundreds of module requests must not each ask it.
const portsTTL = time.Second

// ownedByOther reports whether l belongs to a session other than id. A shared or stray listener, none at all (a port
// opened by hand before its server runs) and a scan that failed do not: flowd's proxy still reaches only the ports
// its scan lists.
func ownedByOther(l flowdproto.Listener, id string) bool { return l.Session != "" && l.Session != id }

// listener is port's current listener, from a scan at most portsTTL old; the zero Listener when the scan lists none
// or failed.
func (s *Service) listener(ctx context.Context, api flowdproto.API, port int) flowdproto.Listener {
	s.mu.Lock()
	ls, fresh := s.portsList, s.portsAPI == api && s.now().Sub(s.portsAt) < portsTTL
	s.mu.Unlock()
	if !fresh {
		var err error
		if ls, err = api.Ports(ctx); err != nil {
			return flowdproto.Listener{}
		}
		s.mu.Lock()
		s.portsList, s.portsAPI, s.portsAt = ls, api, s.now()
		s.mu.Unlock()
	}
	for _, l := range ls {
		if l.Port == port {
			return l
		}
	}
	return flowdproto.Listener{}
}

// scanError maps a failed port scan: flowd's own error answer is upstream (the sandbox runs, starting it would not
// help); a flowd that cannot be reached, or answers busy, is sandbox_unavailable.
func scanError(err error) error {
	var fe *flowdclient.Error
	if errors.As(err, &fe) && !errors.Is(err, flowdproto.ErrUnavailable) {
		return apitypes.Fail(apitypes.ErrorCodeUpstream, err.Error())
	}
	return apitypes.OrSandboxUnavailable(err)
}

// item is a preview of port without scan facts.
func (s *Service) item(id string, port int) apitypes.Preview {
	return apitypes.Preview{Port: port, URL: URL(Host{Short: ShortID(id), Port: port}, s.domain, s.scheme, s.port)}
}

// touch marks the session in use, at most once per touchEvery; not one Forget named since begin returned gen.
func (s *Service) touch(id string, gen uint64) {
	if s.activity == nil {
		return
	}
	s.mu.Lock()
	if s.forgottenLocked(id, gen) {
		s.mu.Unlock()
		return
	}
	now := s.now()
	due := now.Sub(s.touched[id]) >= touchEvery
	if due {
		s.touched[id] = now
		for k, t := range s.touched {
			if now.Sub(t) >= touchKeep {
				delete(s.touched, k)
			}
		}
	}
	s.mu.Unlock()
	if due {
		s.activity.Touch(id)
	}
}
