package preview

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"sync"
	"time"
)

// TicketTTL is how long a ticket can be redeemed: the UI opens its URL at once.
const TicketTTL = 60 * time.Second

// maxTo bounds a ticket's landing path (path and query).
const maxTo = 2048

// Tickets are the one-use sign-in tickets of preview hosts, in memory: a restart voids every open one, which costs
// the owner a click.
type Tickets struct {
	mu  sync.Mutex
	m   map[string]ticket
	now func() time.Time
}

type ticket struct {
	host string
	to   string
	exp  time.Time
}

// NewTickets returns an empty store.
func NewTickets() *Tickets {
	return &Tickets{m: map[string]ticket{}, now: time.Now}
}

// Issue makes a ticket for host (a preview host name) that lands on to ("" is the root; validTo is the caller's):
// 32 random bytes, base64url, valid TicketTTL.
func (t *Tickets) Issue(host, to string) (token string, exp time.Time) {
	if to == "" {
		to = "/"
	}
	var b [32]byte
	_, _ = rand.Read(b[:])
	token = base64.RawURLEncoding.EncodeToString(b[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.prune(now)
	exp = now.Add(TicketTTL)
	t.m[token] = ticket{host: host, to: to, exp: exp}
	return token, exp
}

// Redeem reports whether token is an unexpired ticket for host, with the path it lands on, and uses it up: a second
// redemption fails, as does one on another host (that one burns it as well, a token that leaked to the wrong host
// is not tried again).
func (t *Tickets) Redeem(token, host string) (to string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.prune(now)
	tk, ok := t.m[token]
	if !ok {
		return "", false
	}
	delete(t.m, token)
	if tk.host != host || !now.Before(tk.exp) {
		return "", false
	}
	return tk.to, true
}

// prune drops expired tickets; the caller holds mu.
func (t *Tickets) prune(now time.Time) {
	for k, tk := range t.m {
		if !now.Before(tk.exp) {
			delete(t.m, k)
		}
	}
}

// validTo reports whether to may be a ticket's landing path: an absolute path on the preview host itself (a single
// leading slash, no backslash a browser might read as one, no control characters), query allowed, at most maxTo
// bytes. It is only ever sent as a relative Location, so it cannot leave the preview host's origin.
func validTo(to string) bool {
	if to == "" || len(to) > maxTo || to[0] != '/' || strings.HasPrefix(to, "//") || strings.Contains(to, `\`) {
		return false
	}
	for i := range len(to) {
		if c := to[i]; c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
