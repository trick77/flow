package egressd

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestPool_stablePerNameAndInThePool(t *testing.T) {
	p := OpenPool(filepath.Join(t.TempDir(), "pool.json"), nil)
	a, err := p.Addr("github.com")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := p.Addr("example.org")
	again, _ := p.Addr("github.com")
	if a != again || a == b || !PoolPrefix.Contains(a) || !PoolPrefix.Contains(b) {
		t.Errorf("github.com %s then %s, example.org %s", a, again, b)
	}
	if a == PoolPrefix.Addr() {
		t.Error("handed out the network's own address")
	}
	if n, ok := p.Name(a); !ok || n != "github.com" {
		t.Errorf("Name(%s) = %q %v", a, n, ok)
	}
	if _, ok := p.Name(PoolPrefix.Addr().Next().Next().Next()); ok {
		t.Error("an address nobody holds has a name")
	}
}

func TestPool_persistsAcrossARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	p := OpenPool(path, nil)
	a, _ := p.Addr("github.com")
	if err := p.Save(); err != nil {
		t.Fatal(err)
	}
	q := OpenPool(path, nil)
	if n, ok := q.Name(a); !ok || n != "github.com" {
		t.Fatalf("after reopening: %q %v", n, ok)
	}
	if b, _ := q.Addr("github.com"); b != a {
		t.Errorf("address changed across the restart: %s, %s", a, b)
	}
}

func TestPool_recyclesNeverUsedAndHoldsUsed(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	p := OpenPool(filepath.Join(t.TempDir(), "pool.json"), c.now)
	used, _ := p.Addr("used.example")
	p.Name(used) // a connection went through it
	fresh, _ := p.Addr("fresh.example")
	// Wrap the cursor around so the next hand-out tries the first addresses again.
	p.mu.Lock()
	p.next = 1
	p.mu.Unlock()
	if a, _ := p.Addr("other.example"); a == used || a == fresh {
		t.Fatalf("handed out %s while both are held", a)
	}
	c.add(FreshHold + time.Second)
	p.mu.Lock()
	p.next = 1
	p.mu.Unlock()
	a, _ := p.Addr("next.example")
	if a != fresh {
		t.Errorf("got %s, want the never-used %s recycled after FreshHold", a, fresh)
	}
	if _, ok := p.Name(fresh); !ok {
		t.Fatal("recycled address lost its new name")
	}
	if n, _ := p.Name(fresh); n != "next.example" {
		t.Errorf("recycled address names %q", n)
	}
	if n, ok := p.Name(used); !ok || n != "used.example" {
		t.Errorf("used address lost its name before UsedHold: %q", n)
	}
	c.add(UsedHold + time.Second)
	p.mu.Lock()
	p.next = 1
	p.mu.Unlock()
	if a, _ := p.Addr("late.example"); a != used {
		t.Errorf("got %s, want %s free again after UsedHold", a, used)
	}
}
