package preview

import (
	"net/http"
	"sync"
	"time"
)

// Bounds of the jar: names per preview host (one past it is not recorded, so not forwarded), hosts kept (the least
// recently used goes), and how long a host without traffic is kept.
const (
	maxJarNames = 64
	maxJarHosts = 1024
	jarIdle     = 24 * time.Hour
)

// jar records, per preview host, the names of the cookies its app set there host-only. Only those are forwarded
// to the app: the browser also sends every cookie set for the preview domain's parent (the identity provider's
// sign-in cookie, say), and those must not reach a dev server. In memory: after Flow restarts a host forwards no
// cookie until its app sets them again.
type jar struct {
	mu        sync.Mutex
	hosts     map[string]*hostJar
	now       func() time.Time
	lastPrune time.Time
}

type hostJar struct {
	names map[string]bool
	seen  time.Time
}

func newJar() *jar { return &jar{hosts: map[string]*hostJar{}, now: time.Now} }

// names returns a copy of host's recorded names and counts as traffic on it.
func (j *jar) names(host string) map[string]bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	j.prune(now)
	h := j.hosts[host]
	if h == nil {
		return nil
	}
	h.seen = now
	out := make(map[string]bool, len(h.names))
	for n := range h.names {
		out[n] = true
	}
	return out
}

// set records a cookie the app set on host, or forgets its name when the cookie deletes it (Max-Age<=0, an
// Expires in the past).
func (j *jar) set(host string, c *http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	j.prune(now)
	h := j.hosts[host]
	if c.MaxAge < 0 || !c.Expires.IsZero() && !c.Expires.After(now) {
		if h != nil {
			delete(h.names, c.Name)
		}
		return
	}
	if h == nil {
		if len(j.hosts) >= maxJarHosts {
			j.evictOldest()
		}
		h = &hostJar{names: map[string]bool{}}
		j.hosts[host] = h
	}
	h.seen = now
	if len(h.names) < maxJarNames || h.names[c.Name] {
		h.names[c.Name] = true
	}
}

// prune drops hosts without traffic for jarIdle, at most once a minute; the caller holds mu.
func (j *jar) prune(now time.Time) {
	if now.Sub(j.lastPrune) < time.Minute {
		return
	}
	j.lastPrune = now
	for k, h := range j.hosts {
		if now.Sub(h.seen) >= jarIdle {
			delete(j.hosts, k)
		}
	}
}

// evictOldest drops the least recently used host; the caller holds mu.
func (j *jar) evictOldest() {
	var oldest string
	var at time.Time
	for k, h := range j.hosts {
		if oldest == "" || h.seen.Before(at) {
			oldest, at = k, h.seen
		}
	}
	delete(j.hosts, oldest)
}
