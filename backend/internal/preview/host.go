package preview

import (
	"net"
	"strconv"
	"strings"
)

// shortLen is the length of a session's short id: the last group of its UUIDv7, all random bits.
const shortLen = 12

// labelPrefix starts every preview host's label.
const labelPrefix = "preview-"

// Host is a preview host: the session's short id and the sandbox port it serves; port 0 serves the files of
// the session's directory.
type Host struct {
	Short string
	Port  int
}

// Files reports whether the host serves the files of the session's directory rather than a dev server's port.
func (h Host) Files() bool { return h.Port == 0 }

// ParseHost reads a preview host name, preview-<short>-<port>.<domain>: exactly one label before the domain, short
// 12 lowercase hex digits, port canonical 0-65535 (0: the session's files). host is compared lower-cased and must
// carry no port.
func ParseHost(host, domain string) (Host, bool) {
	host, domain = strings.ToLower(host), strings.ToLower(domain)
	if domain == "" {
		return Host{}, false
	}
	label, ok := strings.CutSuffix(host, "."+domain)
	if !ok || strings.ContainsAny(label, ".:") {
		return Host{}, false
	}
	rest, ok := strings.CutPrefix(label, labelPrefix)
	if !ok || len(rest) < shortLen+2 || rest[shortLen] != '-' {
		return Host{}, false
	}
	short, port := rest[:shortLen], rest[shortLen+1:]
	if !hex(short) {
		return Host{}, false
	}
	n, ok := parseHostPort(port)
	if !ok {
		return Host{}, false
	}
	return Host{Short: short, Port: n}, true
}

// parseHostPort reads a preview host's port: "0" (the session's files) or a canonical dev-server port.
func parseHostPort(s string) (int, bool) {
	if s == "0" {
		return 0, true
	}
	return parsePort(s)
}

// parsePort reads a canonical port, 1-65535: decimal digits only, no sign, no leading zero.
func parsePort(s string) (int, bool) {
	if s == "" || len(s) > 5 || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != s {
		return 0, false
	}
	return n, true
}

// hex reports whether s is lowercase hex digits only.
func hex(s string) bool {
	return strings.Trim(s, "0123456789abcdef") == ""
}

// ShortID is a session's short id, the last 12 hex digits of its id (a UUIDv7's random last group); "" for an id
// that does not end in them.
func ShortID(sessionID string) string {
	id := strings.ToLower(sessionID)
	if len(id) < shortLen || !hex(id[len(id)-shortLen:]) {
		return ""
	}
	return id[len(id)-shortLen:]
}

// Name is the host name, preview-<short>-<port>.<domain>.
func (h Host) Name(domain string) string {
	return labelPrefix + h.Short + "-" + strconv.Itoa(h.Port) + "." + strings.ToLower(domain)
}

// URL is the preview's origin, scheme://<name>[:port]; port is "" in production (Traefik's 443), Flow's listen
// port in dev mode.
func URL(h Host, domain, scheme, port string) string {
	name := h.Name(domain)
	if port != "" {
		name = net.JoinHostPort(name, port)
	}
	return scheme + "://" + name
}

// hostname is r.Host lower-cased, without its port.
func hostname(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}
