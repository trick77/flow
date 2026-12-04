package sandboxes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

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
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		n := len(s.list)
		ended := n > 0 && strings.HasSuffix(s.list[n-1], "/false")
		s.mu.Unlock()
		if !m.Busy() && ended {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("still busy")
		}
		time.Sleep(time.Millisecond)
	}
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

	r.m.Setup()
	idle(t, r.m, &s)
	got = s.take()
	busyThroughout(t, "setup", got, "warm")
	notBusyAs(t, "setup", got, "warm")

	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	idle(t, r.m, &s)
	busyThroughout(t, "rebuild", s.take(), "warm")

	// A project's delete leaves the sandbox alone: no operation, no event.
	if err := r.m.Delete(ctx, pid, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.take(); len(got) != 0 {
		t.Errorf("a project's delete published %v", got)
	}
}

func TestBusy_aSetupLeftBehindIsNot(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.m.Store.Put(ctx, Sandbox{ID: "s1", Instance: InstanceName, State: StateSetup}); err != nil {
		t.Fatal(err)
	}
	sb := r.m.Describe(ctx)
	if sb.State != apitypes.SandboxStateSetup || sb.Busy {
		t.Errorf("describe %+v", sb)
	}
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
	err := r.m.Delete(ctx, pid, nil)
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

func TestBusy_endsOnce(t *testing.T) {
	r := newRig(t)
	outer := r.m.beginOp()
	inner := r.m.beginOp()
	inner.end()
	inner.end()
	if !r.m.Busy() {
		t.Fatal("the outer operation ended with the inner one")
	}
	outer.end()
	if r.m.Busy() {
		t.Fatal("still busy")
	}
	// Changed: once at the outer begin, once at its end.
	if len(r.events) != 2 {
		t.Errorf("events %v", r.events)
	}
}

func TestBusy_aReconnectIsNoOperation(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var s seen
	s.watch(r.m)
	// Nothing cached (a Flow restart) and flowd out of reach: every read's Warm reconnects and fails. None of them
	// may flash the card busy.
	r.m.Forget()
	r.rt.RemoveBridge("flowbr0")
	for range 3 {
		if _, err := r.m.Warm(ctx); err == nil {
			t.Fatal("the reconnect worked with the bridge gone")
		}
	}
	for _, e := range s.take() {
		if strings.HasSuffix(e, "/true") {
			t.Errorf("a failing reconnect published busy: %s", e)
		}
	}
	if r.m.Busy() {
		t.Error("busy")
	}
}

// Open sessions do not hold a rebuild back: their work is on the work volume. A refused one (sandbox_busy) is no
// operation.
func TestBusy_aRebuildWithSessionsProceeds(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var s seen
	s.watch(r.m)
	unlock := r.m.lock()
	err := r.m.Rebuild(ctx)
	unlock()
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxBusy {
		t.Fatalf("rebuild behind a bring-up: %v", err)
	}
	if got := s.take(); len(got) != 0 {
		t.Errorf("a refused rebuild published %v", got)
	}
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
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
