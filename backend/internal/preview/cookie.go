package preview

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CookieTTL is how long a preview host's cookie lasts: as long as a sign-in (config.DefaultSessionTTL).
const CookieTTL = 12 * time.Hour

// Cookie names: __Host- binds the cookie to the exact host over https (no Domain, Path=/, Secure); dev mode serves
// http, where a __Host- cookie cannot be set.
const (
	CookieName    = "__Host-flow-preview"
	DevCookieName = "flow-preview"
)

// cookieInfo is the HKDF info that sets the preview key apart from every other use of the session secret.
const cookieInfo = "flow preview cookie"

// Cookies signs and checks the preview hosts' cookies: <expiry unix>.<base64url HMAC-SHA256(key, host|expiry)>.
type Cookies struct {
	key []byte
	// Secure: https, the __Host- cookie; false in dev mode (http).
	secure bool
	now    func() time.Time
}

// NewCookies derives the key from secret (BACKEND_SESSION_SECRET) by HKDF-SHA256; an empty secret (dev mode) gets
// 32 random bytes, so cookies last as long as the process.
func NewCookies(secret string, secure bool) (*Cookies, error) {
	var key []byte
	if secret == "" {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	} else {
		k, err := hkdf.Key(sha256.New, []byte(secret), nil, cookieInfo, 32)
		if err != nil {
			return nil, err
		}
		key = k
	}
	return &Cookies{key: key, secure: secure, now: time.Now}, nil
}

// Name is the cookie's name: CookieName over https, DevCookieName in dev mode.
func (c *Cookies) Name() string {
	if c.secure {
		return CookieName
	}
	return DevCookieName
}

// Issue is a cookie for host, valid CookieTTL: host-only (no Domain), Path=/, HttpOnly. Over https it is
// SameSite=None and Partitioned (CHIPS): Flow's panel frames the preview, and when the preview domain is another
// site than Flow's a Lax cookie set inside that frame is refused; partitioned, the frame keeps a cookie of its own
// keyed by Flow's site, a new tab another one, each set by its own ticket. Its HMAC still binds it to host, and
// crossSession keeps other sites' requests out. Dev mode (http) stays Lax: SameSite=None needs Secure, which
// browsers do not reliably take on http://*.localhost, so there the frame may stay signed out (open in a new tab).
func (c *Cookies) Issue(host string) *http.Cookie {
	exp := c.now().Add(CookieTTL)
	unix := strconv.FormatInt(exp.Unix(), 10)
	ck := &http.Cookie{Name: c.Name(), Value: unix + "." + c.mac(host, unix), Path: "/", Expires: exp,
		MaxAge: int(CookieTTL / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if c.secure {
		ck.Secure, ck.SameSite, ck.Partitioned = true, http.SameSiteNoneMode, true
	}
	return ck
}

// Valid reports whether r carries an unexpired cookie signed for host.
func (c *Cookies) Valid(r *http.Request, host string) bool {
	for _, ck := range r.CookiesNamed(c.Name()) {
		if c.check(ck.Value, host) {
			return true
		}
	}
	return false
}

// check reports whether value is an unexpired cookie value signed for host.
func (c *Cookies) check(value, host string) bool {
	unix, mac, ok := strings.Cut(value, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(unix, 10, 64)
	if err != nil || strconv.FormatInt(exp, 10) != unix || !c.now().Before(time.Unix(exp, 0)) {
		return false
	}
	return hmac.Equal([]byte(mac), []byte(c.mac(host, unix)))
}

// mac is base64url(HMAC-SHA256(key, host|unix)).
func (c *Cookies) mac(host, unix string) string {
	m := hmac.New(sha256.New, c.key)
	m.Write([]byte(host + "|" + unix))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
