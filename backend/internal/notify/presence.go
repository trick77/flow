package notify

import (
	"sync"
	"time"
)

// presenceTTL is how long a tab counts as in front after it said so: the tab repeats it more often than that.
const presenceTTL = 45 * time.Second

// maxTabs bounds the tabs remembered, so a client cannot grow the map without end.
const maxTabs = 32

// Presence knows whether a Flow tab is in front. In memory only: after a restart nobody is present until a tab
// reports. The zero value is ready.
type Presence struct {
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Ended is told when a tab's report of no longer being in front leaves no tab in front (Service.PresenceEnded),
	// after Presence released its lock. nil: nobody.
	Ended func()

	mu   sync.Mutex
	tabs map[string]time.Time // tab id → when it stops counting
}

func (p *Presence) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// expire drops the tabs past their time. Called with mu held.
func (p *Presence) expire(now time.Time) {
	for tab, until := range p.tabs {
		if !until.After(now) {
			delete(p.tabs, tab)
		}
	}
}

// Mark records a tab's report: active counts it as in front for presenceTTL, not active forgets it at once. At most
// maxTabs are kept; of the others, the one that would stop counting first goes.
func (p *Presence) Mark(tab string, active bool) {
	if !active {
		p.mu.Lock()
		p.expire(p.now())
		delete(p.tabs, tab)
		ended := len(p.tabs) == 0
		p.mu.Unlock()
		if ended && p.Ended != nil {
			p.Ended()
		}
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.expire(now)
	if p.tabs == nil {
		p.tabs = map[string]time.Time{}
	}
	p.tabs[tab] = now.Add(presenceTTL)
	for len(p.tabs) > maxTabs {
		oldest := ""
		for t, until := range p.tabs {
			if t != tab && (oldest == "" || until.Before(p.tabs[oldest])) {
				oldest = t
			}
		}
		delete(p.tabs, oldest)
	}
}

// Active reports whether any tab is in front.
func (p *Presence) Active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(p.now())
	return len(p.tabs) > 0
}
