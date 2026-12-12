package notify

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// clock is a controllable time for Presence and Service.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A tab counts as in front for 45 seconds after its report; a report of false forgets only that tab. At most maxTabs
// are kept: a new one pushes out the one that would stop counting first, never itself.
func TestPresence(t *testing.T) {
	c := &clock{now: t0}
	p := &Presence{Now: c.Now}
	p.Mark("a", true)
	c.add(44 * time.Second)
	if !p.Active() {
		t.Error("absent within 45 s")
	}
	c.add(time.Second)
	if p.Active() {
		t.Error("present 45 s after the report")
	}
	p.Mark("a", true)
	p.Mark("b", true)
	p.Mark("a", false)
	if !p.Active() {
		t.Error("forgetting a forgot b too")
	}

	q := &Presence{Now: c.Now}
	for i := range maxTabs {
		q.Mark(fmt.Sprintf("tab%d", i), true)
		c.add(time.Second)
	}
	q.Mark("new", true)
	_, oldest := q.tabs["tab0"]
	_, newest := q.tabs["new"]
	if len(q.tabs) != maxTabs || oldest || !newest {
		t.Errorf("%d tabs kept, oldest %t, new %t", len(q.tabs), oldest, newest)
	}
}
