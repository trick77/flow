// Package mcpservers keeps the http MCP servers the owner defines once (URL and headers, sensitive header values
// sealed) and the projects each is active in. Every session of such a project gets them at its next agent start;
// Resolved is what that delivery reads. Saving a server allows its host:port in egress for every project, because
// the transparent way out (nftables to the proxy) cannot tell which project a connection comes from.
package mcpservers

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

var (
	// ErrNotFound is a server, or a project to activate one in, that is not there.
	ErrNotFound = errors.New("mcpservers: no such server or project")
	// ErrNameTaken is a server name already in use.
	ErrNameTaken = errors.New("mcpservers: server name taken")
)

// InvalidError is a field Add or Update refuses. Reason is a code per rule (the Reason* constants), which the API
// answers as the error's detail and the UI words; it never carries a header value.
type InvalidError struct{ Field, Reason string }

func (e *InvalidError) Error() string { return "mcpservers: invalid " + e.Field + ": " + e.Reason }

// Reasons Add and Update refuse a field for.
const (
	ReasonNameFormat   = "name_format"   // name: not a letter first, then up to 47 of letters, 0-9, _ and -
	ReasonNameReserved = "name_reserved" // name: flow in any case, Flow's own MCP server in every session
	ReasonURLFormat    = "url_format"    // url: not a URL, or a port out of range
	ReasonURLScheme    = "url_scheme"    // url: neither https nor http
	ReasonURLHost      = "url_host"      // url: no host, or one that is no plain DNS name (a wildcard, an empty label)
	ReasonURLUserInfo  = "url_userinfo"  // url: carries user info
	ReasonURLQuery     = "url_query"     // url: carries a query or fragment (a token belongs in a header)
	ReasonURLPublicIP  = "url_public_ip" // url: a public IP address instead of a host name
	ReasonURLHTTP      = "url_http"      // url: http to a host that is not local or private
	ReasonURLEgress    = "url_egress"    // url: a host egress takes no rule for (a single label)
	ReasonHeaderName   = "header_name"   // headers: a name that is no HTTP token
	ReasonHeaderDup    = "header_duplicate"
	ReasonHeaderValue  = "header_value"   // headers: a value with a line break or NUL
	ReasonHeaderEmpty  = "header_missing" // headers: no value, and no stored sensitive one of that name to keep
)

// ReservedName is Flow's own MCP server, which every session has.
const ReservedName = "flow"

var (
	nameRE   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,47}$`)
	headerRE = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	// labelRE is one label of a plain DNS host name, lower case (egress.NormalizeHost).
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Rules is what Service needs of egress: storing a global allow rule, one no project's delete takes.
type Rules interface {
	AllowGlobal(ctx context.Context, host string, port int) (egress.RuleRow, error)
}

// Service keeps the MCP servers.
type Service struct {
	Store  Store
	Sealer credentials.Sealer
	// Egress gets a global allow rule for a saved server's host:port; nil: none (tests).
	Egress Rules
	Log    *slog.Logger
	// Changed is called after a server was added, changed or deleted: its headers are in the set every sandbox holds
	// (Headers), which Flow then pushes again. nil: nobody.
	Changed func()

	// seen is the newest status a session reported per server name (Seen), in memory only: a restarted server knows
	// none until a session reports again. Keyed by agentName, as sessions know a server by the name their spec gave it.
	seenMu sync.Mutex
	seen   map[string]LastSeen
}

// LastSeen is the newest status a session reported for a server.
type LastSeen struct {
	Status    event.McpServerStatus
	Error     string
	SessionID string
	At        time.Time
}

// Seen takes a central server's status from a session's mcp.status logged at at (sessions.Service.MCPSeen); a report
// older than the one held is dropped, since followers of several sessions mirror in no common order. Never blocks on
// the store.
func (s *Service) Seen(sessionID string, at time.Time, st event.McpServerState) {
	if st.Name == "" {
		return
	}
	key := agentName(st.Name)
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	if cur, ok := s.seen[key]; ok && at.Before(cur.At) {
		return
	}
	if s.seen == nil {
		s.seen = map[string]LastSeen{}
	}
	s.seen[key] = LastSeen{Status: st.Status, Error: st.Error, SessionID: sessionID, At: at}
}

// agentName is the name a session knows a server by: the stored one lower-cased. Agents name tools and permission
// rules after it (mcp__<name>__, <name>_*), which must not shift with the case the owner typed; Resolved and Headers
// hand out only this one, so nothing past this package sees the stored case.
func agentName(name string) string { return strings.ToLower(name) }

// lastSeen is the status held for a server name, nil without one.
func (s *Service) lastSeen(name string) *LastSeen {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	ls, ok := s.seen[agentName(name)]
	if !ok {
		return nil
	}
	return &ls
}

// forget drops the status held for a name that names another server now, or none: one deleted or renamed, and the name
// a server was just given, which a session started with its earlier holder may have reported since.
func (s *Service) forget(name string) {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	delete(s.seen, agentName(name))
}

func (s *Service) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

// HeaderInput is a header as the owner sends it. An empty Value on a sensitive header keeps the stored value of the
// same-named sensitive header (Update only).
type HeaderInput struct {
	Name, Value string
	Sensitive   bool
}

// Input is a new server.
type Input struct {
	Name, URL string
	Headers   []HeaderInput
}

// Patch changes a server: nil fields stay. Headers, when not nil, replace the whole list (empty: none).
type Patch struct {
	Name, URL *string
	Headers   []HeaderInput
}

// HeaderView is a header as shown: a sensitive one never with its value.
type HeaderView struct {
	Name, Value string
	Sensitive   bool
	// ValueRedacted: a value is stored and withheld.
	ValueRedacted bool
}

// View is a server as shown, with the projects it is active in, sorted.
type View struct {
	ID, Name, URL        string
	Headers              []HeaderView
	ProjectIDs           []string
	CreatedAt, UpdatedAt time.Time
	// LastSeen is the newest status a session reported for it; nil before any.
	LastSeen *LastSeen
}

// ResolvedHeader is a header with its value opened, for the sessions only.
type ResolvedHeader struct {
	Name, Value string
	Sensitive   bool
}

// ResolvedServer is a server as a session gets it: its headers opened.
type ResolvedServer struct {
	ID, Name, URL string
	Headers       []ResolvedHeader
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func view(sv Server, projectIDs []string) View {
	v := View{ID: sv.ID, Name: sv.Name, URL: sv.URL, Headers: []HeaderView{}, ProjectIDs: projectIDs,
		CreatedAt: sv.CreatedAt, UpdatedAt: sv.UpdatedAt}
	if v.ProjectIDs == nil {
		v.ProjectIDs = []string{}
	}
	for _, h := range sv.Headers {
		hv := HeaderView{Name: h.Name, Sensitive: h.Sensitive, ValueRedacted: h.Sensitive}
		if !h.Sensitive {
			hv.Value = string(h.Value)
		}
		v.Headers = append(v.Headers, hv)
	}
	return v
}

// projectsOf is server id → the projects it is active in, sorted.
func (s *Service) projectsOf(ctx context.Context) (map[string][]string, error) {
	active, err := s.Store.ActiveIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for p, ids := range active {
		for _, id := range ids {
			out[id] = append(out[id], p)
		}
	}
	for _, ps := range out {
		slices.Sort(ps)
	}
	return out, nil
}

// List is every server, by name.
func (s *Service) List(ctx context.Context) ([]View, error) {
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	of, err := s.projectsOf(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(list))
	for _, sv := range list {
		v := view(sv, of[sv.ID])
		v.LastSeen = s.lastSeen(sv.Name)
		out = append(out, v)
	}
	return out, nil
}

// Get is one server; ErrNotFound when there is none.
func (s *Service) Get(ctx context.Context, id string) (View, error) {
	sv, ok, err := s.Store.Get(ctx, id)
	switch {
	case err != nil:
		return View{}, err
	case !ok:
		return View{}, ErrNotFound
	}
	of, err := s.projectsOf(ctx)
	if err != nil {
		return View{}, err
	}
	v := view(sv, of[sv.ID])
	v.LastSeen = s.lastSeen(sv.Name)
	return v, nil
}

func checkName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	switch {
	case !nameRE.MatchString(name):
		return "", &InvalidError{Field: "name", Reason: ReasonNameFormat}
	case agentName(name) == ReservedName:
		return "", &InvalidError{Field: "name", Reason: ReasonNameReserved}
	}
	return name, nil
}

// endpoint is where a server's URL connects. rule: egress gets an allow rule for it; a local or private address
// never passes the egress proxy.
type endpoint struct {
	host string
	port int
	rule bool
}

// same reports whether e and o need the same egress rule: one rule covers 443 and 80.
func (e endpoint) same(o endpoint) bool {
	return e.host == o.host && egress.RulePort(e.port) == egress.RulePort(o.port)
}

// checkURL takes https to any host name, and http only to localhost, a loopback or a private address: a token in a
// header must not cross the internet in clear. An IP literal must be local or private, in either scheme: egress
// allows by host name only (an address rule can only block), so a public address would never be reached. A host name
// must be a plain one: a '*' would become a wildcard global allow. A query or fragment is refused: the URL is shown
// in clear and written to spec.json, so a token there would leak.
func checkURL(raw string) (string, endpoint, error) {
	bad := func(reason string) (string, endpoint, error) {
		return "", endpoint{}, &InvalidError{Field: "url", Reason: reason}
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return bad(ReasonURLFormat)
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "http":
		return bad(ReasonURLScheme)
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return bad(ReasonURLHost)
	case u.User != nil:
		return bad(ReasonURLUserInfo)
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		return bad(ReasonURLQuery)
	}
	host := egress.NormalizeHost(u.Hostname())
	port := 443
	if u.Scheme == "http" {
		port = 80
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return bad(ReasonURLFormat)
		}
		port = n
	}
	local := host == "localhost"
	literal := false
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		literal = true
		if !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() {
			return bad(ReasonURLPublicIP)
		}
		local = true
	} else if !plainHost(host) {
		return bad(ReasonURLHost)
	}
	if u.Scheme == "http" && !local {
		return bad(ReasonURLHTTP)
	}
	return u.String(), endpoint{host: host, port: port, rule: !local && !literal}, nil
}

// plainHost reports whether host is a DNS name of letters, digits and hyphens in non-empty labels.
func plainHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !labelRE.MatchString(label) {
			return false
		}
	}
	return true
}

// sealHeaders checks in and builds the rows to store, sealing sensitive values. A sensitive header without a value
// keeps the sealed value of old's sensitive header of the same name; a non-sensitive one never inherits one, or
// flipping the flag would show a stored secret.
func (s *Service) sealHeaders(in []HeaderInput, old []Header) ([]Header, error) {
	bad := func(reason string) ([]Header, error) {
		return nil, &InvalidError{Field: "headers", Reason: reason}
	}
	out := make([]Header, 0, len(in))
	seen := map[string]bool{}
	for _, h := range in {
		name := strings.TrimSpace(h.Name)
		key := strings.ToLower(name)
		switch {
		case !headerRE.MatchString(name):
			return bad(ReasonHeaderName)
		case seen[key]:
			return bad(ReasonHeaderDup)
		}
		seen[key] = true
		if strings.ContainsAny(h.Value, "\r\n\x00") {
			return bad(ReasonHeaderValue)
		}
		row := Header{Name: name, Sensitive: h.Sensitive}
		switch {
		case strings.TrimSpace(h.Value) == "" && h.Sensitive:
			i := slices.IndexFunc(old, func(o Header) bool { return o.Sensitive && strings.EqualFold(o.Name, name) })
			if i < 0 {
				return bad(ReasonHeaderEmpty)
			}
			row.Value = old[i].Value
		case strings.TrimSpace(h.Value) == "":
			return bad(ReasonHeaderEmpty)
		case h.Sensitive:
			sealed, err := s.Sealer.Seal([]byte(h.Value))
			if err != nil {
				return nil, errors.New("mcpservers: sealing failed")
			}
			row.Value = sealed
		default:
			row.Value = []byte(h.Value)
		}
		out = append(out, row)
	}
	return out, nil
}

// allow stores the global allow rule for e before the server itself: a server stored without its rule would fail
// in every session once egress is on. Global, because the transparent way out cannot tell a connection's project.
func (s *Service) allow(ctx context.Context, e endpoint) error {
	if s.Egress == nil || !e.rule {
		return nil
	}
	// RulePort: 443 and 80 are the rule for both (port 0), as the egress view shows host:443 for one asked.
	_, err := s.Egress.AllowGlobal(ctx, e.host, egress.RulePort(e.port))
	var ie egress.ErrInvalid
	if errors.As(err, &ie) {
		return &InvalidError{Field: "url", Reason: ReasonURLEgress}
	}
	return err
}

// nameFree is ErrNameTaken when a server other than id carries name in any case: both would reach a session under
// one agentName. Asked before the egress rule is put, so a refused save leaves none; the store's own check stays the
// guard against a save racing this one.
func (s *Service) nameFree(ctx context.Context, name, id string) error {
	list, err := s.Store.List(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(sv Server) bool { return strings.EqualFold(sv.Name, name) && sv.ID != id }) {
		return ErrNameTaken
	}
	return nil
}

// Add stores a new server, after allowing its host:port in egress; ErrNameTaken when its name is in use.
func (s *Service) Add(ctx context.Context, in Input) (View, error) {
	name, err := checkName(in.Name)
	if err != nil {
		return View{}, err
	}
	u, ep, err := checkURL(in.URL)
	if err != nil {
		return View{}, err
	}
	headers, err := s.sealHeaders(in.Headers, nil)
	if err != nil {
		return View{}, err
	}
	if err := s.nameFree(ctx, name, ""); err != nil {
		return View{}, err
	}
	if err := s.allow(ctx, ep); err != nil {
		return View{}, err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	sv := Server{ID: store.NewID(), Name: name, URL: u, Headers: headers, CreatedAt: now, UpdatedAt: now}
	if err := s.Store.Create(ctx, sv); err != nil {
		return View{}, err
	}
	s.forget(sv.Name)
	s.changed()
	return view(sv, nil), nil
}

// Update changes a server; ErrNotFound when there is none, ErrNameTaken when the new name is another's. A URL to a
// new host:port gets its egress rule first; the old one's stays (it may serve something else, the owner sees it).
func (s *Service) Update(ctx context.Context, id string, p Patch) (View, error) {
	cur, ok, err := s.Store.Get(ctx, id)
	switch {
	case err != nil:
		return View{}, err
	case !ok:
		return View{}, ErrNotFound
	}
	next := cur
	if p.Name != nil {
		if next.Name, err = checkName(*p.Name); err != nil {
			return View{}, err
		}
	}
	var ep endpoint
	moved := false
	if p.URL != nil {
		if next.URL, ep, err = checkURL(*p.URL); err != nil {
			return View{}, err
		}
		_, was, err := checkURL(cur.URL)
		moved = err != nil || !ep.same(was)
	}
	if p.Headers != nil {
		if next.Headers, err = s.sealHeaders(p.Headers, cur.Headers); err != nil {
			return View{}, err
		}
	}
	if next.Name != cur.Name {
		if err := s.nameFree(ctx, next.Name, id); err != nil {
			return View{}, err
		}
	}
	if moved {
		if err := s.allow(ctx, ep); err != nil {
			return View{}, err
		}
	}
	next.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	ok, err = s.Store.Update(ctx, next)
	switch {
	case err != nil:
		return View{}, err
	case !ok:
		return View{}, ErrNotFound
	}
	if agentName(next.Name) != agentName(cur.Name) {
		s.forget(cur.Name) // a change of case alone keeps the name sessions report it by
		s.forget(next.Name)
	}
	s.changed()
	return s.Get(ctx, id)
}

// Delete removes a server and its activations; false when there was none. Its egress rule stays: the egress view
// shows it, the owner removes it there.
func (s *Service) Delete(ctx context.Context, id string) (bool, error) {
	cur, found, err := s.Store.Get(ctx, id)
	if err != nil {
		return false, err
	}
	ok, err := s.Store.Delete(ctx, id)
	if ok {
		if found {
			s.forget(cur.Name)
		}
		s.changed()
	}
	return ok, err
}

// Activate makes a server active in a project, from its sessions' next agent start on; ErrNotFound when either is
// not there.
func (s *Service) Activate(ctx context.Context, projectID, serverID string) error {
	return s.Store.Activate(ctx, projectID, serverID)
}

// Deactivate makes it inactive there; one not active is no change.
func (s *Service) Deactivate(ctx context.Context, projectID, serverID string) error {
	return s.Store.Deactivate(ctx, projectID, serverID)
}

// ActiveIDs is project id → the ids of the servers active there, sorted; a project without any is absent.
func (s *Service) ActiveIDs(ctx context.Context) (map[string][]string, error) {
	return s.Store.ActiveIDs(ctx)
}

// Resolved is the servers active in a project with their header values opened, for its sessions. A sensitive value
// that no longer opens (sealed under another BACKEND_SEAL_KEY) is left out and logged, so the server still reaches
// the session; it will answer as unauthorized, which its status shows.
func (s *Service) Resolved(ctx context.Context, projectID string) ([]ResolvedServer, error) {
	list, err := s.Store.ActiveForProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]ResolvedServer, 0, len(list))
	for _, sv := range list {
		out = append(out, s.resolve(sv))
	}
	return out, nil
}

// ResolvedOne is one server with its header values opened, whatever project it is active in; false when there is
// none. A value that does not open is left out as in Resolved.
func (s *Service) ResolvedOne(ctx context.Context, id string) (ResolvedServer, bool, error) {
	sv, ok, err := s.Store.Get(ctx, id)
	if err != nil || !ok {
		return ResolvedServer{}, false, err
	}
	return s.resolve(sv), true, nil
}

// resolve is a server with its header values opened; one that does not open is left out and logged (Resolved).
func (s *Service) resolve(sv Server) ResolvedServer {
	rs := ResolvedServer{ID: sv.ID, Name: agentName(sv.Name), URL: sv.URL, Headers: []ResolvedHeader{}}
	for _, h := range sv.Headers {
		value := h.Value
		if h.Sensitive {
			var err error
			if value, err = s.Sealer.Open(h.Value); err != nil {
				s.log().Warn("stored MCP header does not open with this seal key; store it again",
					"server", sv.Name, "header", h.Name, "id", sv.ID)
				continue
			}
		}
		rs.Headers = append(rs.Headers, ResolvedHeader{Name: h.Name, Value: string(value), Sensitive: h.Sensitive})
	}
	return rs
}

// Headers is every server's headers, opened (server name → header name → value), for the set flowd holds
// (credentials.Service.MCPHeaders): every server's, active anywhere or not, as flowd hands a session only those of
// the servers its spec names. A server without a header that opens is absent. A value that does not open is left out
// as in Resolved.
func (s *Service) Headers(ctx context.Context) (map[string]map[string]string, error) {
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, sv := range list {
		rs := s.resolve(sv)
		if len(rs.Headers) == 0 {
			continue
		}
		hs := make(map[string]string, len(rs.Headers))
		for _, h := range rs.Headers {
			hs[h.Name] = h.Value
		}
		out[rs.Name] = hs
	}
	return out, nil
}
