package preview

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// TicketTTL is how long a ticket can be redeemed: the UI opens its URL at once.
const TicketTTL = 60 * time.Second

// Tickets are the one-use sign-in tickets of preview hosts, in memory: a restart voids every open one, which costs
// the owner a click.
type Tickets struct {
	mu  sync.Mutex
	m   map[string]ticket
	now func() time.Time
}

type ticket struct {
	host string
	exp  time.Time
}

// NewTickets returns an empty store.
func NewTickets() *Tickets {
	return &Tickets{m: map[string]ticket{}, now: time.Now}
}

// Issue makes a ticket for host (a preview host name): 32 random bytes, base64url, valid TicketTTL.
func (t *Tickets) Issue(host string) (token string, exp time.Time) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token = base64.RawURLEncoding.EncodeToString(b[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.prune(now)
	exp = now.Add(TicketTTL)
	t.m[token] = ticket{host: host, exp: exp}
	return token, exp
}

// Redeem reports whether token is an unexpired ticket for host, and uses it up: a second redemption fails, as does
// one on another host (that one burns it as well, a token that leaked to the wrong host is not tried again).
func (t *Tickets) Redeem(token, host string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.prune(now)
	tk, ok := t.m[token]
	if !ok {
		return false
	}
	delete(t.m, token)
	return tk.host == host && now.Before(tk.exp)
}

// prune drops expired tickets; the caller holds mu.
func (t *Tickets) prune(now time.Time) {
	for k, tk := range t.m {
		if !now.Before(tk.exp) {
			delete(t.m, k)
		}
	}
}
