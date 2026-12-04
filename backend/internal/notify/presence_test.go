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

// A tab counts as in front for 45 seconds after its report; a report of false forgets only that tab.
func TestPresence(t *testing.T) {
	c := &clock{now: t0}
	p := &Presence{Now: c.Now}
	if p.Active() {
		t.Fatal("present before any report")
	}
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
	p.Mark("b", false)
	if p.Active() {
		t.Error("present after both tabs left")
	}
	// The zero value with the real clock works.
	var z Presence
	z.Mark("x", false)
	z.Mark("x", true)
	if !z.Active() {
		t.Error("zero value: absent after a report")
	}
}

// At most 32 tabs are kept: a new one pushes out the one that would stop counting first, never itself.
func TestPresence_Bound(t *testing.T) {
	c := &clock{now: t0}
	p := &Presence{Now: c.Now}
	for i := range maxTabs {
		p.Mark(fmt.Sprintf("tab%d", i), true)
		c.add(time.Second)
	}
	p.Mark("new", true)
	if len(p.tabs) != maxTabs {
		t.Fatalf("%d tabs kept", len(p.tabs))
	}
	if _, ok := p.tabs["tab0"]; ok {
		t.Error("the oldest tab stayed")
	}
	if _, ok := p.tabs["new"]; !ok {
		t.Error("the new tab went")
	}
	// All at the same time: the new one still stays.
	q := &Presence{Now: c.Now}
	for i := range maxTabs + 1 {
		q.Mark(fmt.Sprintf("tab%d", i), true)
	}
	if _, ok := q.tabs[fmt.Sprintf("tab%d", maxTabs)]; !ok || len(q.tabs) != maxTabs {
		t.Errorf("same time: %d tabs, the newest kept %t", len(q.tabs), ok)
	}
}
