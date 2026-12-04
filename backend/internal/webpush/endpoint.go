package webpush

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// exactHosts and hostSuffixes are the push services a browser may point the
// server at. A new browser vendor's host is a code change on purpose: the list
// is what keeps a subscription from making the server POST to any host.
var (
	exactHosts = []string{"fcm.googleapis.com"}
	// Chrome's newer endpoint host (seen 2026-11). Never all of google.com: a
	// user-controlled script host lives there.
	googleJMT    = regexp.MustCompile(`^jmt[0-9]+\.google\.com$`)
	hostSuffixes = []string{"push.apple.com", "push.services.mozilla.com", "notify.windows.com"}
)

// ValidEndpoint checks a subscription endpoint before the server POSTs to it.
// The endpoint comes from a browser, so this is the guard against being
// pointed at an arbitrary host: https, no userinfo, no port, a non-empty path
// and a host of a known push service.
func ValidEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return errors.New("webpush: endpoint is not a URL")
	}
	if u.Scheme != "https" {
		return errors.New("webpush: endpoint is not https")
	}
	if u.User != nil {
		return errors.New("webpush: endpoint carries userinfo")
	}
	if u.Host != u.Hostname() {
		return errors.New("webpush: endpoint carries a port")
	}
	if strings.Trim(u.Path, "/") == "" {
		return errors.New("webpush: endpoint has no path")
	}
	if !allowedHost(strings.ToLower(u.Hostname())) {
		return errors.New("webpush: endpoint host is not a known push service")
	}
	return nil
}

func allowedHost(h string) bool {
	for _, e := range exactHosts {
		if h == e {
			return true
		}
	}
	if googleJMT.MatchString(h) {
		return true
	}
	if strings.HasPrefix(h, ".") || strings.Contains(h, "..") {
		return false
	}
	for _, s := range hostSuffixes {
		if strings.HasSuffix(h, "."+s) {
			return true
		}
	}
	return false
}
