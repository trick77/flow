package deploy

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeLookup answers Targeted's lookups from its fields; with hold set each waits for a value on it.
type fakeLookup struct {
	mu      sync.Mutex
	calls   int
	targets []ProjectTarget
	failed  []ServerView
	err     error
	hold    chan struct{}
}

func (f *fakeLookup) lookup(context.Context, string) ([]ProjectTarget, []ServerView, error) {
	f.mu.Lock()
	f.calls++
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.targets, f.failed, f.err
}

func (f *fakeLookup) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeLookup) set(fn func(*fakeLookup)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func targetedSvc(f *fakeLookup) *Service {
	s := &Service{}
	s.targeted.lookup = f.lookup
	return s
}

var aTarget = []ProjectTarget{{Server: ServerInfo{Name: "edge"}, Target: Target{Project: "app", Service: "web"}}}

func mustTargeted(t *testing.T, s *Service, project string, want bool) {
	t.Helper()
	got, err := s.Targeted(t.Context(), project)
	if err != nil || got != want {
		t.Fatalf("Targeted(%s) = %v, %v; want %v", project, got, err, want)
	}
}

func TestTargeted_keptForTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{targets: aTarget}
		s := targetedSvc(f)
		mustTargeted(t, s, "p1", true)
		f.set(func(f *fakeLookup) { f.targets = nil })
		time.Sleep(targetedTTL - time.Second)
		mustTargeted(t, s, "p1", true) // kept
		if n := f.count(); n != 1 {
			t.Fatalf("lookups within the TTL: %d, want 1", n)
		}
		time.Sleep(time.Second)
		mustTargeted(t, s, "p1", false) // the target gone shows once the answer expired
		if n := f.count(); n != 2 {
			t.Fatalf("lookups after the TTL: %d, want 2", n)
		}
	})
}

// A service without the deploy label is no target; a labelled one the agent would not deploy now is.
func TestTargeted_onlyLabelled(t *testing.T) {
	for _, c := range []struct {
		target Target
		want   bool
	}{
		{Target{Deployable: true}, true},
		{Target{Reason: "no_label"}, false},
		{Target{Reason: "self"}, false},
		{Target{Reason: "not_running"}, false},
		{Target{Reason: "not_running", LastDeploy: &LastDeploy{ID: "r1", State: StateFailed}}, true},
		{Target{Reason: "outside_stacks"}, true},
	} {
		mustTargeted(t, targetedSvc(&fakeLookup{targets: []ProjectTarget{{Target: c.target}}}), "p1", c.want)
	}
}

func TestTargeted_callersShareOneLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{targets: aTarget, hold: make(chan struct{})}
		s := targetedSvc(f)
		var wg sync.WaitGroup
		got := make([]bool, 3)
		for i := range got {
			wg.Go(func() { got[i], _ = s.Targeted(t.Context(), "p1") })
		}
		synctest.Wait()
		if n := f.count(); n != 1 {
			t.Fatalf("lookups while one runs: %d, want 1", n)
		}
		close(f.hold)
		wg.Wait()
		for i, g := range got {
			if !g {
				t.Errorf("caller %d: no target", i)
			}
		}
	})
}

func TestTargeted_errorsAreNotKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{err: errors.New("db")}
		s := targetedSvc(f)
		if _, err := s.Targeted(t.Context(), "p1"); err == nil {
			t.Fatal("a failed lookup: no error")
		}
		// A server that could not be asked and no target found: not known, asked again.
		f.set(func(f *fakeLookup) { f.err, f.failed = nil, []ServerView{{Error: ErrorTimeout}} })
		if _, err := s.Targeted(t.Context(), "p1"); !errors.Is(err, errUnasked) {
			t.Fatalf("an unasked server: err %v, want errUnasked", err)
		}
		// A target found answers yes, whatever another server did.
		f.set(func(f *fakeLookup) { f.targets = aTarget })
		mustTargeted(t, s, "p1", true)
		if n := f.count(); n != 3 {
			t.Fatalf("lookups: %d, want 3 (no error kept)", n)
		}
	})
}

func TestTargeted_lookupOutlivesItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{targets: aTarget, hold: make(chan struct{})}
		s := targetedSvc(f)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, err := s.Targeted(ctx, "p1"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a slow lookup: err %v, want the caller's deadline", err)
		}
		close(f.hold)
		synctest.Wait()
		mustTargeted(t, s, "p1", true) // the lookup that went on answers the next caller
		if n := f.count(); n != 1 {
			t.Fatalf("lookups: %d, want 1", n)
		}
	})
}

func TestTargeted_serverChangeDropsAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{targets: aTarget}
		s := targetedSvc(f)
		mustTargeted(t, s, "p1", true)
		s.forgetTargeted()
		f.set(func(f *fakeLookup) { f.targets = nil })
		mustTargeted(t, s, "p1", false)

		// A lookup begun before the change answers its caller but keeps nothing.
		hold := make(chan struct{})
		f.set(func(f *fakeLookup) { f.targets, f.hold = aTarget, hold })
		s.forgetTargeted() // a server added: the kept no goes
		done := make(chan bool)
		go func() {
			got, _ := s.Targeted(t.Context(), "p1")
			done <- got
		}()
		synctest.Wait()
		s.forgetTargeted() // the server removed while the lookup runs
		close(hold)
		if !<-done {
			t.Fatal("the running lookup's caller: no target")
		}
		f.set(func(f *fakeLookup) { f.targets, f.hold = nil, nil })
		mustTargeted(t, s, "p1", false)
		if n := f.count(); n != 4 {
			t.Fatalf("lookups: %d, want 4", n)
		}
	})
}

// Through the real Targets: a server added or removed shows at once, not after the TTL.
func TestTargeted_addAndRemove(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	mustTargeted(t, s, "p1", false)
	a := newAgent(t, target("flow", "web", "ghcr.io/trick77/flow:1"))
	sv, err := s.Add(ctx, "a", a.srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	mustTargeted(t, s, "p1", true)
	mustTargeted(t, s, "p2", false)
	if _, err := s.Remove(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}
	mustTargeted(t, s, "p1", false)
}

func TestTargeted_expiredAnswersAreFreed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLookup{targets: aTarget}
		s := targetedSvc(f)
		mustTargeted(t, s, "gone", true)
		time.Sleep(targetedTTL)
		mustTargeted(t, s, "p1", true)
		s.targeted.mu.Lock()
		_, kept := s.targeted.have["gone"]
		n := len(s.targeted.have)
		s.targeted.mu.Unlock()
		if kept || n != 1 {
			t.Fatalf("answers kept: %d, the expired one still there: %v", n, kept)
		}
	})
}
