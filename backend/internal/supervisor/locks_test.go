package supervisor

import (
	"testing"

	"github.com/trick77/ship/kit/waittest"
)

// A key's lock serializes its holders and leaves the map once nobody holds or waits for it.
func TestLock_prunedWhenFree(t *testing.T) {
	t.Parallel()
	s := &Supervisor{}
	refs := func() int {
		s.locks.mu.Lock()
		defer s.locks.mu.Unlock()
		if k := s.locks.m["a"]; k != nil {
			return k.refs
		}
		return 0
	}
	unlock := s.lock("a")
	got := make(chan struct{})
	go func() {
		defer close(got)
		s.lock("a")()
	}()
	waittest.For(t, "the second caller waits", func() bool { return refs() >= 2 })
	select {
	case <-got:
		t.Fatal("second holder got the lock while the first held it")
	default:
	}
	unlock()
	<-got
	s.locks.mu.Lock()
	defer s.locks.mu.Unlock()
	if len(s.locks.m) != 0 {
		t.Errorf("locks left: %v", s.locks.m)
	}
}
