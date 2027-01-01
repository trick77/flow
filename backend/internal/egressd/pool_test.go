package egressd

import (
	"path/filepath"
	"testing"
	"time"
)

// An address whose last connection is older than UsedHold, handed out again a moment ago: a client has it cached, so
// it stays its name's, in the running pool and over a flowd restart, until FreshHold has passed.
func TestPool_handedOutAgainIsHeld(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "pool.json")
	running := OpenPool(path, clock)
	x, err := running.Addr("x.example.com")
	if err != nil {
		t.Fatal(err)
	}
	running.Name(x)
	now = now.Add(UsedHold + time.Hour)
	if a, err := running.Addr("x.example.com"); err != nil || a != x {
		t.Fatalf("looked up again: %v %v, want %v", a, err, x)
	}
	if err := running.Save(); err != nil {
		t.Fatal(err)
	}
	running.next = 1 // round the whole pool: x's address is the next to try, as it is after a restart
	restarted := OpenPool(path, clock)
	for name, p := range map[string]*Pool{"running": running, "restarted": restarted} {
		if y, err := p.Addr("y.example.com"); err != nil || y == x {
			t.Errorf("%s: y got %v, %v: the address x's client has cached", name, y, err)
		}
	}
	now = now.Add(FreshHold)
	running.next = 1
	if z, err := running.Addr("z.example.com"); err != nil || z != x {
		t.Errorf("after FreshHold: z got %v, %v, want the free %v", z, err, x)
	}
}
