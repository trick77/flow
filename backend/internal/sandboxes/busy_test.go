package sandboxes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// seen records what each Changed would publish: the state and whether busy.
type seen struct {
	mu   sync.Mutex
	list []string
}

func (s *seen) watch(m *Manager) {
	m.Changed = func() {
		sb, _ := m.Lookup(context.Background())
		s.mu.Lock()
		defer s.mu.Unlock()
		s.list = append(s.list, fmt.Sprintf("%s/%v", sb.State, sb.Busy))
	}
}

func (s *seen) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.list
	s.list = nil
	return out
}

// idle waits until no operation runs on the project any more and the event of the last one's end is in (it is
// told just after the count drops).
func idle(t *testing.T, m *Manager, s *seen) {
	t.Helper()
	waittest.For(t, "project idle", func() bool {
		s.mu.Lock()
		n := len(s.list)
		ended := n > 0 && strings.HasSuffix(s.list[n-1], "/false")
		s.mu.Unlock()
		return !m.Busy() && ended
	})
}

// busyThroughout: every event but the last says busy, the last one not, and the last state is want.
func busyThroughout(t *testing.T, what string, got []string, want string) {
	t.Helper()
	if len(got) < 2 {
		t.Fatalf("%s: events %v", what, got)
	}
	for _, e := range got[:len(got)-1] {
		if e[len(e)-4:] != "true" {
			t.Errorf("%s: %v: an event before the end not busy", what, got)
		}
	}
	if last := got[len(got)-1]; last != want+"/false" {
		t.Errorf("%s: last event %s, want %s/false (%v)", what, last, want, got)
	}
}

func TestBusy_spansEachOperation(t *testing.T) {
	r := newRig(t)
	var s seen
	s.watch(r.m)
	ctx := t.Context()

	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	got := s.take()
	// The first event of the bring-up says busy already: the card never shows a setup left behind.
	if got[0] != "setup/true" {
		t.Errorf("first event %v", got)
	}
	busyThroughout(t, "bring-up", got, "warm")
	// The outcome arrives with busy over, never as busy for a moment.
	notBusyAs(t, "bring-up", got, "warm")

	// A reconnect to a cached warm sandbox is no operation.
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.take(); len(got) != 0 {
		t.Errorf("cached Ensure published %v", got)
	}

	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	got = s.take()
	busyThroughout(t, "stop", got, "stopped")
	notBusyAs(t, "stop", got, "stopped")

	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	idle(t, r.m, &s)
	busyThroughout(t, "rebuild", s.take(), "warm")
}

func TestBusy_whileASetupWaitsTheDeleteIsRefused(t *testing.T) {
	r := newRig(t)
	var s seen
	s.watch(r.m)
	ctx := t.Context()
	// A holder of the project's lock: a setup started now waits for it, busy all along.
	unlock := r.m.lock()
	r.m.Setup()
	if !r.m.Busy() || !r.m.Describe(ctx).Busy {
		t.Fatal("a waiting setup is not busy")
	}
	err := r.m.Delete(ctx, pid, r.deleteRows)
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxBusy {
		t.Errorf("delete while busy: %v", err)
	}
	unlock()
	idle(t, r.m, &s)
	if sb := r.m.Describe(ctx); sb.State != apitypes.SandboxStateWarm || sb.Busy {
		t.Errorf("after: %+v", sb)
	}
}

// A shutdown cuts a background setup off through Base, and WaitBackground returns only once it has ended: Flow closes
// the database after it.
func TestWaitBackground_cancelledSetupEnds(t *testing.T) {
	r := newRig(t)
	base, cancel := context.WithCancel(t.Context())
	r.m.Base = base
	unlock := r.m.lock()
	defer unlock()
	r.m.Setup()
	if !r.m.Busy() {
		t.Fatal("setup not started")
	}
	cancel()
	done := make(chan struct{})
	go func() {
		r.m.WaitBackground()
		close(done)
	}()
	waittest.Done(t, "background work", done)
	if r.m.Busy() {
		t.Error("the setup's operation still counts after WaitBackground")
	}
}

// notBusyAs: no event shows the outcome state as busy (it is told once the operation ended).
func notBusyAs(t *testing.T, what string, got []string, outcome string) {
	t.Helper()
	for _, e := range got {
		if e == outcome+"/true" {
			t.Errorf("%s: the outcome shown busy (%v)", what, got)
		}
	}
}

// A project's delete removes its rows and nothing else: the sandbox stays warm, its instance running, and no
// sandbox.updated goes out.
func TestBusy_aProjectDeleteLeavesTheSandbox(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var s seen
	s.watch(r.m)
	ran := false
	if err := r.m.Delete(ctx, pid, func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("delete: %v, rows ran %v", err, ran)
	}
	if got := s.take(); len(got) != 0 {
		t.Errorf("events %v", got)
	}
	if r.m.Busy() {
		t.Error("still busy")
	}
	if in, ok := r.rt.Instance(InstanceName); !ok || in.Status != "running" {
		t.Errorf("instance after a project's delete: %+v", in)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("state after a project's delete: %+v", d)
	}
}
