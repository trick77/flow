package preview

import (
	"bufio"
	"context"
	"errors"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
)

// ticketPath is where a preview host redeems a ticket; the app behind it never sees this path.
const ticketPath = "/__flow/ticket"

// Handler serves the preview hosts (httpapi.Options.Preview): ticket redemption, the cookie check, and the reverse
// proxy through flowd's Port to the session's dev server.
func (s *Service) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// serve checks everything that needs no database first (host form, request site, cookie), so a request without a
// valid cookie never reaches the session lookup.
func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	name := hostname(r.Host)
	h, ok := ParseHost(name, s.domain)
	if !ok {
		s.refused(r, slog.LevelInfo, name, http.StatusNotFound, "not a preview host")
		page(w, http.StatusNotFound, "No such preview", "This address is not a Flow preview.")
		return
	}
	if s.crossSession(r, h) {
		s.refused(r, slog.LevelWarn, name, http.StatusForbidden, "another site", "fetch_site", r.Header.Get("Sec-Fetch-Site"))
		page(w, http.StatusForbidden, "Refused", "Only Flow and this session's own previews can reach this preview.")
		return
	}
	if r.URL.Path == ticketPath {
		s.redeem(w, r, name, h)
		return
	}
	if !s.cookies.Valid(r, name) {
		s.refused(r, slog.LevelInfo, name, http.StatusForbidden, "signed out")
		s.signedOut(w, r, name)
		return
	}
	// Held until the request touched the session, not for the proxied stream: Forget keeps only what a request in
	// this window needs.
	gen, end := s.begin()
	defer end()
	id, ok := s.session(w, r, name, h, gen)
	if !ok {
		return
	}
	// From here on every request goes to the session's request log, its path without the query. The log is taken
	// now, inside begin's window: a Forget since then leaves it nil, one later takes it from the session.
	start, status, lg := s.now(), 0, s.logFor(id, gen)
	var cf *cookieFilter
	var rf *refusalCatcher
	defer func() {
		if rf != nil { // the proxy ran, or panicked out (an aborted copy)
			status = proxyStatus(rf, cf)
		}
		s.record(id, lg, previewRequest{at: start, method: r.Method, path: r.URL.Path, port: h.Port,
			status: status, dur: s.now().Sub(start)})
	}()
	api, err := s.warm(r.Context())
	if err != nil {
		status = http.StatusServiceUnavailable
		page(w, status, "Sandbox not running", "The sandbox is not running. Start it from Flow, then reload.")
		return
	}
	var l flowdproto.Listener // stays zero for the files
	if !h.Files() {
		l = s.listener(r.Context(), api, h.Port)
	}
	if ownedByOther(l, id) {
		status = http.StatusForbidden
		page(w, status, "Another session's port",
			"This port belongs to another session. Open it from that session in Flow.")
		return
	}
	out := r.Clone(r.Context())
	out.Header.Del("Authorization")
	s.forwardCookies(out.Header)
	if h.Files() {
		status = s.files(w, out, api, id, gen, end)
		return
	}
	if l.Stray {
		// The host's cookie outlives a restart of Flow: a tab still in use opens the port again without a new ticket.
		s.openStray(id, h.Port, gen)
	}
	s.touch(id, gen)
	end()
	cf = &cookieFilter{ResponseWriter: w, keep: s.keepSetCookie}
	rf = &refusalCatcher{ResponseWriter: cf, refuse: portRefused}
	api.Port(h.Port).ServeHTTP(rf, out)
	if rf.refused {
		clear(w.Header())
		page(w, http.StatusNotFound, "Nothing listening",
			"Nothing listens on this port yet. Start the dev server, then reload.")
		return
	}
	// An answer that wrote nothing has its header sent by net/http after this returns: filter it here too.
	cf.filter()
	// flowdclient's proxy answers 502 when flowd cannot be reached; an app's own 502 costs only one Warm more.
	if cf.status == http.StatusBadGateway {
		s.dropWarm(api)
	}
}

// proxyStatus is the status a proxied request answered: flowd's refusal is the 404 page, an answer that wrote
// nothing a 200.
func proxyStatus(rf *refusalCatcher, cf *cookieFilter) int {
	switch {
	case rf.refused:
		return http.StatusNotFound
	case cf.status == 0:
		return http.StatusOK
	}
	return cf.status
}

// files serves a port 0 host: the files of the session's directory, worktrees included, through flowd, read-only. The
// path is cleaned first: flowd's mux answers an unclean one (a double slash, a dot segment, encoded or not) with a
// redirect to its own route's path, which means nothing on the preview host. flowd's 404 (a missing file, .git,
// anything outside the session's directory), a redirect to an absolute path or URL, and the root, which names no file,
// answer a page; everything else, a directory's relative redirect included, passes as flowd sent it. r is the caller's
// clone; gen and end are its begin, ended once the session is touched. It returns the status answered.
func (s *Service) files(w http.ResponseWriter, r *http.Request, api flowdproto.API, id string, gen uint64,
	end func()) int {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		page(w, http.StatusMethodNotAllowed, "Read-only", "A preview of the session's files only reads them.")
		return http.StatusMethodNotAllowed
	}
	s.touch(id, gen)
	end()
	p, ok := cleanFilesPath(r.URL.Path)
	if !ok || p == "/" {
		noFile(w)
		return http.StatusNotFound
	}
	if p != r.URL.Path {
		r.URL.Path, r.URL.RawPath = p, ""
	}
	rf := &refusalCatcher{ResponseWriter: w, refuse: func(code int, hd http.Header) bool {
		return code == http.StatusNotFound || (code >= 300 && code < 400 && !relativeLocation(hd.Get("Location")))
	}}
	api.Files(id).ServeHTTP(rf, r)
	if rf.refused {
		clear(w.Header())
		noFile(w)
		return http.StatusNotFound
	}
	if rf.status == http.StatusBadGateway {
		s.dropWarm(api)
	}
	if rf.status == 0 {
		return http.StatusOK
	}
	return rf.status
}

// cleanFilesPath is the decoded request path p cleaned (no empty or dot segments), a trailing slash kept; false for
// one that does not start with a slash.
func cleanFilesPath(p string) (string, bool) {
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c, true
}

// relativeLocation reports whether a redirect's Location stays below the requested path's directory: no scheme, no
// host, not rooted (a slash or a backslash a browser reads as one). flowd's directory redirect (./name/) is one.
func relativeLocation(loc string) bool {
	if loc == "" || strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, `\`) {
		return false
	}
	u, err := url.Parse(loc)
	return err == nil && !u.IsAbs() && u.Host == ""
}

// noFile is the page of a file flowd does not serve.
func noFile(w http.ResponseWriter) {
	page(w, http.StatusNotFound, "No such file", "This file is not in the session's directory.")
}

// signedOut answers a request without the host's cookie: a page linking to Flow, which opens the preview from its
// session (preview: the host's label, to: the path asked for, left out when a ticket would refuse it). Nothing about
// the session is looked up for it.
func (s *Service) signedOut(w http.ResponseWriter, r *http.Request, name string) {
	link := ""
	if len(s.flowOrigins) > 0 {
		label, _, _ := strings.Cut(name, ".")
		href := s.flowOrigins[0] + "/?preview=" + url.QueryEscape(label)
		if to := r.URL.RequestURI(); validTo(to) {
			href += "&to=" + url.QueryEscape(to)
		}
		link = "<p><a href=\"" + html.EscapeString(href) + "\">Open Flow</a></p>\n"
	}
	pageHTML(w, http.StatusForbidden, "Open the preview from Flow", "Previews open from their session in Flow.", link)
}

// warmTTL is how long a proxied request reuses the flowd Warm returned: Warm takes the sandbox manager's lock and
// asks the database and Incus, and a page's hundreds of module requests must not queue on it.
const warmTTL = 5 * time.Second

// warm is Sandbox.Warm behind a warmTTL cache; an error is never cached.
func (s *Service) warm(ctx context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	api, at := s.warmAPI, s.warmAt
	now := s.now()
	s.mu.Unlock()
	if api != nil && now.Sub(at) < warmTTL {
		return api, nil
	}
	api, err := s.sandbox.Warm(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.warmAPI, s.warmAt = api, now
	s.mu.Unlock()
	return api, nil
}

// dropWarm forgets the cached flowd when it is api, so the next request asks Warm again.
func (s *Service) dropWarm(api flowdproto.API) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.warmAPI == api {
		s.warmAPI = nil
	}
}

// session finds the preview host's session (reused for lookupTTL); a host whose short id matches no session, more
// than one, or an archived one, is answered with a 404 page. gen is the caller's begin.
func (s *Service) session(w http.ResponseWriter, r *http.Request, name string, h Host, gen uint64) (string, bool) {
	l, err := s.lookup(r.Context(), h.Short, gen)
	if err != nil {
		s.log.ErrorContext(r.Context(), "preview session lookup", "host", name, logging.Err(err))
		page(w, http.StatusInternalServerError, "Preview failed", "Flow could not look up this preview's session.")
		return "", false
	}
	if l.id == "" || l.archived {
		s.refused(r, slog.LevelInfo, name, http.StatusNotFound, "no such session")
		page(w, http.StatusNotFound, "No such preview", "This preview's session does not exist or is archived.")
		return "", false
	}
	return l.id, true
}

// refused logs a request a preview host turned away before its session was known: no session's request log has
// it, and the access log leaves preview hosts out. reason is a short fixed string; the path goes without its query
// (a ticket or a token can sit there). A cross-site refusal is WARN (a page on another site reached for the owner's
// preview), the rest INFO.
func (s *Service) refused(r *http.Request, level slog.Level, host string, status int, reason string, attrs ...any) {
	s.log.Log(r.Context(), level, "preview refused", append([]any{"host", host, "status", status,
		"reason", reason, "method", r.Method, "path", storedPath(r.URL.Path)}, attrs...)...)
}

// lookup is GetByShortID behind a lookupTTL cache. Any count but one is no session (more than one is logged); an
// archived session's kept state is dropped. gen is the caller's begin: a session Forget named since then counts as
// archived and is not cached, since the read may predate the archive.
func (s *Service) lookup(ctx context.Context, short string, gen uint64) (lookup, error) {
	s.mu.Lock()
	now := s.now()
	for k, l := range s.shorts {
		if now.Sub(l.at) >= lookupTTL {
			delete(s.shorts, k)
		}
	}
	l, ok := s.shorts[short]
	s.mu.Unlock()
	if ok {
		return l, nil
	}
	list, err := s.sessions.GetByShortID(ctx, short)
	if err != nil {
		return lookup{}, err
	}
	if len(list) > 1 {
		s.log.WarnContext(ctx, "preview short id matches several sessions", "short", short, "sessions", len(list))
	}
	l = lookup{at: now}
	// One hold from the check to the store: a Forget before it is seen, one after it finds the entry to drop.
	s.mu.Lock()
	defer s.mu.Unlock()
	stale := false
	if len(list) == 1 {
		stale = s.forgottenLocked(list[0].ID, gen)
		l.id, l.archived = list[0].ID, over(list[0]) || stale
	}
	if l.archived {
		s.forgetLocked(l.id)
	}
	if !stale {
		s.shorts[short] = l
	}
	return l, nil
}

// redeem turns a ticket into this host's cookie and sends the browser to the ticket's path (the root unless it named
// one); the token never goes to a log.
// The redirect's Referrer-Policy is strict-origin, not no-referrer: the redirected request keeps the referrer of
// the navigation that brought the ticket (Flow's origin), which crossSession needs to admit it.
func (s *Service) redeem(w http.ResponseWriter, r *http.Request, name string, h Host) {
	w.Header().Set("Cache-Control", "no-store")
	to, ok := "", false
	if r.Method == http.MethodGet {
		to, ok = s.tickets.Redeem(r.URL.Query().Get("t"), name)
	}
	if !ok {
		s.log.WarnContext(r.Context(), "preview ticket refused", "host", name, "method", r.Method)
		w.Header().Set("Referrer-Policy", "no-referrer")
		page(w, http.StatusForbidden, "Link expired", "This preview link is used up or expired. Open the preview from "+
			"Flow again.")
		return
	}
	gen, end := s.begin()
	_, ok = s.session(w, r, name, h, gen)
	end()
	if !ok {
		return
	}
	w.Header().Set("Referrer-Policy", "strict-origin")
	http.SetCookie(w, s.cookies.Issue(name))
	// to passed validTo when the ticket was made: a path on this host, sent as is (http.Redirect would clean it).
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// crossSession reports whether r must be refused for where it comes from. A same-site or cross-site request
// (Sec-Fetch-Site) is admitted only when its Origin, or without one its Referer, is Flow's own origin or a preview
// host of this session: a page of another session's preview, or any other site, cannot reach this one, not even
// with a no-cors GET that carries neither. same-origin, none or no fetch metadata (an older browser, a tool): refused
// when Origin, or the Referer without Sec-Fetch-Site vouching, names anything else than Flow's own origin, a preview
// host of this session or the request's own host; neither sent passes.
func (s *Service) crossSession(r *http.Request, h Host) bool {
	origin, referer := r.Header.Get("Origin"), r.Header.Get("Referer")
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "same-site", "cross-site":
		if origin != "" && origin != "null" {
			return !s.trusted(origin, h)
		}
		return !s.trusted(referer, h)
	case "same-origin", "none":
		referer = ""
	}
	for _, v := range []string{origin, referer} {
		if v == "" || v == "null" {
			continue
		}
		if !s.trusted(v, h) && !ownHost(v, r.Host) {
			return true
		}
	}
	return false
}

// ownHost reports whether an Origin or Referer value names host (the request's Host, port included).
func ownHost(v, host string) bool {
	u, err := url.Parse(v)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, host)
}

// trusted reports whether an Origin or Referer value names Flow's own origin or a preview host of h's session.
func (s *Service) trusted(v string, h Host) bool {
	if v == "" || v == "null" {
		return false
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return false
	}
	if slices.Contains(s.flowOrigins, strings.ToLower(u.Scheme+"://"+u.Host)) {
		return true
	}
	if s.trustLoopback && strings.EqualFold(u.Scheme, "http") {
		switch strings.ToLower(u.Hostname()) {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
	}
	o, ok := ParseHost(u.Hostname(), s.domain)
	return ok && o.Short == h.Short
}

// dropped reports whether a cookie name never reaches an app: Flow's preview cookie, or a name on the drop list
// (exact, case-sensitive, as browsers match cookie names).
func (s *Service) dropped(name string) bool {
	return name == CookieName || name == DevCookieName || s.dropCookies[name]
}

// forwardCookies passes the browser's cookies to the app as sent, but for the dropped ones. A preview domain under
// Flow's shares its site: the browser sends it every cookie of the parent domain, and the drop list keeps the
// identity provider's sign-in out.
func (s *Service) forwardCookies(hd http.Header) {
	var keep []string
	for _, line := range hd.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			p := strings.TrimSpace(part)
			n, _, _ := strings.Cut(p, "=")
			if p == "" || s.dropped(strings.TrimSpace(n)) {
				continue
			}
			keep = append(keep, p)
		}
	}
	hd.Del("Cookie")
	if len(keep) > 0 {
		hd.Set("Cookie", strings.Join(keep, "; "))
	}
}

// keepSetCookie judges one of the app's Set-Cookie values: a widening one (a Domain attribute: it would reach every
// session's previews on the preview domain, and Flow's site; or unparsable) or one naming a dropped cookie (Flow's,
// the drop list's) is dropped, host-only ones pass.
func (s *Service) keepSetCookie(v string) bool {
	ck, err := http.ParseSetCookie(v)
	return err == nil && ck.Domain == "" && !hasDomainAttr(v) && !s.dropped(ck.Name)
}

// cookieFilter passes the app's Set-Cookie values through keep before the header goes out, so an app cannot set a
// cookie for the whole preview domain; host-only ones pass. A WebSocket upgrade is covered as
// well: the reverse proxy hijacks first and writes the 101 itself, so the head written to the hijacked connection
// is filtered too.
type cookieFilter struct {
	http.ResponseWriter
	keep   func(v string) bool
	done   bool
	status int // the final status written, 0 before
}

func (c *cookieFilter) filter() {
	if c.done {
		return
	}
	c.done = true
	hd := c.Header()
	vals := hd.Values("Set-Cookie")
	if len(vals) == 0 {
		return
	}
	hd.Del("Set-Cookie")
	for _, v := range vals {
		if c.keep(v) {
			hd.Add("Set-Cookie", v)
		}
	}
}

// hasDomainAttr reports a Domain attribute ParseSetCookie may have left empty (Domain=. or a bad value): any
// attempt to widen a cookie is dropped.
func hasDomainAttr(v string) bool {
	_, attrs, _ := strings.Cut(v, ";")
	for a := range strings.SplitSeq(attrs, ";") {
		k, val, _ := strings.Cut(strings.TrimSpace(a), "=")
		if strings.EqualFold(strings.TrimSpace(k), "domain") && strings.TrimSpace(val) != "" {
			return true
		}
	}
	return false
}

func (c *cookieFilter) WriteHeader(code int) {
	// 1xx responses (103 Early Hints) are not the final header: it may still change.
	if code >= 200 || code == http.StatusSwitchingProtocols {
		c.filter()
		if c.status == 0 {
			c.status = code
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *cookieFilter) Write(b []byte) (int, error) {
	// net/http sends the head with the first write.
	c.filter()
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.ResponseWriter.Write(b)
}

// Hijack hands out the connection. When no head went out yet (the reverse proxy: it copies the backend's header and
// writes the 101 only after hijacking), the first head written to it is filtered as well.
func (c *cookieFilter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	headPending := !c.done
	c.filter()
	conn, brw, err := http.NewResponseController(c.ResponseWriter).Hijack()
	// A taken connection is an upgrade (a WebSocket, Vite's HMR): its 101 goes to the connection, never through
	// WriteHeader, so status says it here.
	if err == nil && c.status == 0 {
		c.status = http.StatusSwitchingProtocols
	}
	if err != nil || !headPending {
		return conn, brw, err
	}
	return conn, bufio.NewReadWriter(brw.Reader, bufio.NewWriter(&headFilter{w: brw.Writer, keep: c.keep})), nil
}

// maxHead bounds what headFilter buffers looking for the end of a head; a longer head is never written.
const maxHead = 64 << 10

// errHeadTooLong fails the hijacked connection's writes when the head outgrows maxHead: unfiltered it could carry a
// domain-wide Set-Cookie, so the reverse proxy aborts and the connection closes instead.
var errHeadTooLong = errors.New("preview: upgrade response head over 64 KiB")

// headFilter passes the Set-Cookie lines of the first HTTP response head written through it through keep, then
// passes everything on; each write is flushed to the connection's own buffer.
type headFilter struct {
	w    *bufio.Writer
	keep func(v string) bool
	buf  []byte
	done bool
	err  error
}

func (h *headFilter) Write(p []byte) (int, error) {
	if h.err != nil {
		return 0, h.err
	}
	if h.done {
		if _, err := h.w.Write(p); err != nil {
			return 0, err
		}
		return len(p), h.w.Flush()
	}
	h.buf = append(h.buf, p...)
	end := strings.Index(string(h.buf), "\r\n\r\n")
	if end < 0 || end+4 > maxHead {
		if end < 0 && len(h.buf) <= maxHead {
			return len(p), nil
		}
		h.err, h.buf = errHeadTooLong, nil
		return 0, h.err
	}
	out := append(filterHead(h.buf[:end+2], h.keep), h.buf[end+2:]...)
	h.done, h.buf = true, nil
	if _, err := h.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), h.w.Flush()
}

// filterHead drops the Set-Cookie lines keep refuses from a response head (status line and header lines, each
// ending in CRLF).
func filterHead(head []byte, keep func(v string) bool) []byte {
	var out []byte
	for line := range strings.SplitAfterSeq(string(head), "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "Set-Cookie") && !keep(strings.TrimSpace(value)) {
			continue
		}
		out = append(out, line...)
	}
	return out
}

// Unwrap lets http.ResponseController reach Flush and the deadlines.
func (c *cookieFilter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// Flush passes on (the reverse proxy flushes streams at once).
func (c *cookieFilter) Flush() {
	c.filter()
	_ = http.NewResponseController(c.ResponseWriter).Flush()
}

// headerPortRefused marks flowd's own 404 for a port its scan does not list (flowd's supervisor sets it and strips
// it from every app answer, so an app's own 404 never carries it).
const headerPortRefused = flowdproto.HeaderPortRefused

// portRefused reports flowd's own 404 for a port it does not reach (headerPortRefused), not an app's.
func portRefused(code int, hd http.Header) bool {
	return code == http.StatusNotFound && hd.Get(headerPortRefused) != ""
}

// refusalCatcher holds back an answer refuse picks by its final status and header (flowd's own refusal) so the
// caller can answer its page instead; every other answer passes on, headerPortRefused stripped.
type refusalCatcher struct {
	http.ResponseWriter
	refuse  func(code int, hd http.Header) bool
	refused bool
	wrote   bool
	status  int // the final status, 0 before
}

func (c *refusalCatcher) check(code int) {
	if c.wrote {
		return
	}
	c.wrote, c.status = true, code
	hd := c.Header()
	c.refused = c.refuse(code, hd)
	hd.Del(headerPortRefused)
}

func (c *refusalCatcher) WriteHeader(code int) {
	// 1xx responses are not the final header.
	if code >= 200 || code == http.StatusSwitchingProtocols {
		c.check(code)
	}
	if !c.refused {
		c.ResponseWriter.WriteHeader(code)
	}
}

func (c *refusalCatcher) Write(b []byte) (int, error) {
	c.check(http.StatusOK)
	if c.refused {
		return len(b), nil
	}
	return c.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush, Hijack and the deadlines.
func (c *refusalCatcher) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// Flush passes on unless the answer is held back.
func (c *refusalCatcher) Flush() {
	if !c.refused {
		_ = http.NewResponseController(c.ResponseWriter).Flush()
	}
}

// page answers a minimal HTML page of fixed text.
func page(w http.ResponseWriter, status int, title, text string) {
	pageHTML(w, status, title, text, "")
}

// pageHTML is page with extra, already escaped, HTML after the text.
func pageHTML(w http.ResponseWriter, status int, title, text, extra string) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html>\n<meta charset=\"utf-8\">\n<title>" + title + "</title>\n<h1>" + title +
		"</h1>\n<p>" + text + "</p>\n" + extra))
}
