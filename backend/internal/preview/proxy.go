package preview

import (
	"bufio"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// ticketPath is where a preview host redeems a ticket; the app behind it never sees this path.
const ticketPath = "/__flow/ticket"

// Handler serves the preview hosts (httpapi.Options.Preview): ticket redemption, the cookie check, and the reverse
// proxy through flowd's Port to the session's dev server.
func (s *Service) Handler() http.Handler { return http.HandlerFunc(s.serve) }

func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	name := hostname(r.Host)
	h, ok := ParseHost(name, s.domain)
	if !ok {
		page(w, http.StatusNotFound, "No such preview", "This address is not a Flow preview.")
		return
	}
	list, err := s.sessions.GetByShortID(r.Context(), h.Short)
	if err != nil {
		s.log.ErrorContext(r.Context(), "preview session lookup", "host", name, "err", err)
		page(w, http.StatusInternalServerError, "Preview failed", "Flow could not look up this preview's session.")
		return
	}
	if len(list) > 1 {
		s.log.WarnContext(r.Context(), "preview short id matches several sessions", "host", name, "sessions", len(list))
	}
	if len(list) != 1 || list[0].ArchivedAt != nil {
		page(w, http.StatusNotFound, "No such preview", "This preview's session does not exist or is archived.")
		return
	}
	id := list[0].ID
	if s.crossSession(r, h) {
		s.log.WarnContext(r.Context(), "preview request from another session's preview refused", "host", name)
		page(w, http.StatusForbidden, "Refused", "A preview of another session cannot reach this one.")
		return
	}
	if r.URL.Path == ticketPath {
		s.redeem(w, r, name)
		return
	}
	if !s.cookies.Valid(r, name) {
		page(w, http.StatusForbidden, "Open the preview from Flow",
			"This preview is signed out. Open it from its session in Flow.")
		return
	}
	api, err := s.sandbox.Warm(r.Context())
	if err != nil {
		page(w, http.StatusServiceUnavailable, "Sandbox not running",
			"The sandbox is not running. Start it from Flow, then reload.")
		return
	}
	out := r.Clone(r.Context())
	out.Header.Del("Authorization")
	stripCookie(out.Header, CookieName, DevCookieName)
	s.touch(id)
	api.Port(h.Port).ServeHTTP(&cookieFilter{ResponseWriter: w}, out)
}

// redeem turns a ticket into this host's cookie and sends the browser to the root; the token never goes to a log.
func (s *Service) redeem(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet || !s.tickets.Redeem(r.URL.Query().Get("t"), name) {
		s.log.WarnContext(r.Context(), "preview ticket refused", "host", name, "method", r.Method)
		page(w, http.StatusForbidden, "Link expired", "This preview link is used up or expired. Open the preview from "+
			"Flow again.")
		return
	}
	http.SetCookie(w, s.cookies.Issue(name))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// crossSession reports whether r comes from a page of another session's preview host: its Origin, or its Referer
// when Sec-Fetch-Site does not vouch for the request (same-origin, none). Flow's own origin and this session's other
// ports pass.
func (s *Service) crossSession(r *http.Request, h Host) bool {
	from := []string{r.Header.Get("Origin")}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "same-origin" && site != "none" {
		from = append(from, r.Header.Get("Referer"))
	}
	for _, v := range from {
		if v == "" || v == "null" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil {
			continue
		}
		if o, ok := ParseHost(u.Hostname(), s.domain); ok && o.Short != h.Short {
			return true
		}
	}
	return false
}

// stripCookie drops the named cookies from every Cookie header; the app's own cookies pass as they came.
func stripCookie(hd http.Header, names ...string) {
	var keep []string
	for _, line := range hd.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			n, _, _ := strings.Cut(p, "=")
			drop := false
			for _, name := range names {
				if strings.TrimSpace(n) == name {
					drop = true
				}
			}
			if !drop {
				keep = append(keep, p)
			}
		}
	}
	hd.Del("Cookie")
	if len(keep) > 0 {
		hd.Set("Cookie", strings.Join(keep, "; "))
	}
}

// cookieFilter drops every Set-Cookie with a Domain attribute before the header goes out, so an app cannot set a
// cookie for the whole preview domain; host-only ones pass. A WebSocket upgrade is covered as well: the reverse
// proxy hijacks first and writes the 101 itself, so the head written to the hijacked connection is filtered too.
type cookieFilter struct {
	http.ResponseWriter
	done bool
}

func (c *cookieFilter) filter() {
	if c.done {
		return
	}
	c.done = true
	hd := c.ResponseWriter.Header()
	vals := hd.Values("Set-Cookie")
	if len(vals) == 0 {
		return
	}
	hd.Del("Set-Cookie")
	for _, v := range vals {
		if widening(v) {
			continue
		}
		hd.Add("Set-Cookie", v)
	}
}

// widening reports whether a Set-Cookie value may set a cookie beyond its host: a Domain attribute, or a value
// that does not parse (dropped rather than guessed).
func widening(v string) bool {
	ck, err := http.ParseSetCookie(v)
	return err != nil || ck.Domain != "" || hasDomainAttr(v)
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
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *cookieFilter) Write(b []byte) (int, error) {
	// net/http sends the head with the first write.
	c.filter()
	return c.ResponseWriter.Write(b)
}

// Hijack hands out the connection. When no head went out yet (the reverse proxy: it copies the backend's header and
// writes the 101 only after hijacking), the first head written to it is filtered as well.
func (c *cookieFilter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	headPending := !c.done
	c.filter()
	conn, brw, err := http.NewResponseController(c.ResponseWriter).Hijack()
	if err != nil || !headPending {
		return conn, brw, err
	}
	return conn, bufio.NewReadWriter(brw.Reader, bufio.NewWriter(&headFilter{w: brw.Writer})), nil
}

// maxHead bounds what headFilter buffers looking for the end of a head; past it the bytes pass as they are.
const maxHead = 64 << 10

// headFilter drops widening Set-Cookie lines from the first HTTP response head written through it, then passes
// everything on; each write is flushed to the connection's own buffer.
type headFilter struct {
	w    *bufio.Writer
	buf  []byte
	done bool
}

func (h *headFilter) Write(p []byte) (int, error) {
	if h.done {
		if _, err := h.w.Write(p); err != nil {
			return 0, err
		}
		return len(p), h.w.Flush()
	}
	h.buf = append(h.buf, p...)
	end := strings.Index(string(h.buf), "\r\n\r\n")
	if end < 0 && len(h.buf) <= maxHead {
		return len(p), nil
	}
	out := h.buf
	if end >= 0 {
		out = append(filterHead(h.buf[:end+2]), h.buf[end+2:]...)
	}
	h.done, h.buf = true, nil
	if _, err := h.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), h.w.Flush()
}

// filterHead drops the widening Set-Cookie lines of a response head (status line and header lines, each ending in
// CRLF).
func filterHead(head []byte) []byte {
	var out []byte
	for line := range strings.SplitAfterSeq(string(head), "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "Set-Cookie") && widening(strings.TrimSpace(value)) {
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

// page answers a minimal HTML page of fixed text.
func page(w http.ResponseWriter, status int, title, text string) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html>\n<meta charset=\"utf-8\">\n<title>" + title + "</title>\n<h1>" + title +
		"</h1>\n<p>" + text + "</p>\n"))
}
