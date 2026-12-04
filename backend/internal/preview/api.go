package preview

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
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

// Options configures a Service.
type Options struct {
	// Domain is the preview domain (config.PreviewDomain).
	Domain string
	// Scheme of the preview URLs: https, http in dev mode (also the cookie's Secure).
	Scheme string
	// Port is appended to the preview URLs: "" in production, Flow's listen port in dev mode.
	Port string
	// Secret is BACKEND_SESSION_SECRET, the cookie key's source; "" makes a key per process.
	Secret   string
	Sessions SessionStore
	Sandbox  Sandbox
	Activity Activity
	Log      *slog.Logger
}

// Service is the preview area: the API (API) and the preview hosts (Handler) share its tickets, cookie key and the
// ports opened by hand.
type Service struct {
	domain, scheme, port string
	sessions             SessionStore
	sandbox              Sandbox
	activity             Activity
	log                  *slog.Logger
	tickets              *Tickets
	cookies              *Cookies

	mu      sync.Mutex
	opened  map[string]map[int]bool // session id: ports opened through OpenPreview
	touched map[string]time.Time    // session id: last Touch
	now     func() time.Time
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
	return &Service{domain: o.Domain, scheme: o.Scheme, port: o.Port, sessions: o.Sessions, sandbox: o.Sandbox,
		activity: o.Activity, log: log, tickets: NewTickets(), cookies: cookies,
		opened: map[string]map[int]bool{}, touched: map[string]time.Time{}, now: time.Now}, nil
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

// ListPreviews answers the session's previews: its own listeners, unattributed ones (shared) and the ports opened by
// hand, by port.
func (a *API) ListPreviews(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	api, err := a.s.ready(r.Context(), id)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	items, err := a.s.list(r.Context(), api, id)
	if err != nil {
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
	api, err := a.s.ready(r.Context(), id)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	a.s.mu.Lock()
	if a.s.opened[id] == nil {
		a.s.opened[id] = map[int]bool{}
	}
	a.s.opened[id][in.Port] = true
	a.s.mu.Unlock()
	items, err := a.s.list(r.Context(), api, id)
	if err != nil {
		httpapi.WriteError(w, err)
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

// CreatePreviewTicket answers a one-use URL that signs the browser in to the port's preview host.
func (a *API) CreatePreviewTicket(w http.ResponseWriter, r *http.Request) {
	port, ok := parsePort(r.PathValue("port"))
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("port"))
		return
	}
	id := r.PathValue("sessionId")
	if _, err := a.s.ready(r.Context(), id); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	short := ShortID(id)
	if short == "" {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, "session id has no short id"))
		return
	}
	h := Host{Short: short, Port: port}
	token, exp := a.s.tickets.Issue(h.Name(a.s.domain))
	httpapi.WriteJSON(w, http.StatusOK, apitypes.PreviewTicket{
		URL: URL(h, a.s.domain, a.s.scheme, a.s.port) + ticketPath + "?t=" + token, ExpiresAt: exp})
}

// ready checks the session (not_found, session_archived) and returns the warm sandbox's flowd
// (sandbox_unavailable otherwise; never started for it).
func (s *Service) ready(ctx context.Context, id string) (flowdproto.API, error) {
	se, err := s.sessions.Get(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) {
		return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return nil, err
	}
	if se.ArchivedAt != nil {
		return nil, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	api, err := s.sandbox.Warm(ctx)
	if err != nil {
		return nil, apitypes.OrSandboxUnavailable(err)
	}
	return api, nil
}

// list merges flowd's port scan with the ports opened by hand: the session's listeners, unattributed ones (shared),
// and opened ports (listening false while nothing listens). A flowd without the scan lists none.
func (s *Service) list(ctx context.Context, api flowdproto.API, id string) ([]apitypes.Preview, error) {
	ls, err := api.Ports(ctx)
	if errors.Is(err, flowdclient.ErrUnsupported) {
		ls, err = nil, nil
	}
	if err != nil {
		return nil, apitypes.OrSandboxUnavailable(err)
	}
	s.mu.Lock()
	opened := maps.Clone(s.opened[id])
	s.mu.Unlock()
	byPort := map[int]apitypes.Preview{}
	for _, l := range ls {
		switch {
		case l.Session == id, l.Session == "", opened[l.Port]:
		default:
			continue // another session's
		}
		p := s.item(id, l.Port)
		p.Listening, p.Shared, p.Process = true, l.Session == "", l.Process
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

// item is a preview of port without scan facts.
func (s *Service) item(id string, port int) apitypes.Preview {
	return apitypes.Preview{Port: port, URL: URL(Host{Short: ShortID(id), Port: port}, s.domain, s.scheme, s.port)}
}

// touch marks the session in use, at most once per touchEvery.
func (s *Service) touch(id string) {
	if s.activity == nil {
		return
	}
	s.mu.Lock()
	now := s.now()
	due := now.Sub(s.touched[id]) >= touchEvery
	if due {
		s.touched[id] = now
	}
	s.mu.Unlock()
	if due {
		s.activity.Touch(id)
	}
}
