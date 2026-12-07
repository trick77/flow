package sandboxes

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandbox/sandboxfake"
)

// 1. A cached connection is not handed out for a sandbox that is running but cut off from its bridge.
func TestEnsure_cacheSeesACutOff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	first, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.rt.RemoveBridge("flowbr0")
	r.rt.AddBridge("flowbr0") // no Forget: the cache still holds the connection
	if _, err := r.m.Warm(ctx); err == nil {
		t.Error("Warm handed out the cached connection of a cut-off sandbox")
	}
	starts := r.rt.Starts
	again, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.rt.Reachable("flow-sandbox") || r.rt.Starts != starts+1 || again == nil || first == nil {
		t.Errorf("Ensure kept the dead connection (starts %d → %d)", starts, r.rt.Starts)
	}
}

// settling reports the instance still starting on its first look and lets it finish starting then, as an
// instance does that Incus is still bringing up when Flow comes by.
type settling struct {
	*sandboxfake.Runtime
	once sync.Once
	name string
}

func (s *settling) State(ctx context.Context, name string) (sandbox.State, error) {
	first := false
	s.once.Do(func() { first = true })
	if first && name == s.name {
		_ = s.Start(ctx, name)
		st, err := s.Runtime.State(ctx, name)
		st.Status = sandbox.StatusOther
		return st, err
	}
	return s.Runtime.State(ctx, name)
}

// 4. An instance that finishes starting during the bring-up is not taken for cut off and restarted.
func TestEnsure_settlingInstanceIsNotRestarted(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	_ = r.m.Stop(ctx)
	r.m.Runtime = &settling{Runtime: r.rt, name: "flow-sandbox"}
	starts := r.rt.Starts
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if r.rt.Starts != starts+1 {
		t.Errorf("started %d times, want once (no restart of a settling instance)", r.rt.Starts-starts)
	}
}

// failingFlowd fails the first delivery.
func (r *rig) failFirstDelivery() {
	calls := 0
	ok := r.m.Flowd
	r.m.Flowd = func(arch string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("no binary yet")
		}
		return ok(arch)
	}
}

// 5. The cleared flowd version of a re-created instance outlives a failed bring-up: the next start does not wait
// for a flowd the instance never had.
func TestEnsure_recreatedVersionClearIsPersisted(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second)
	_ = r.rt.Delete(ctx, "flow-sandbox")
	r.m.Forget()
	r.m.Dialer, r.m.Wait = deliveredDialer{r.d, r.release(t)}, 5*time.Minute
	r.failFirstDelivery()
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Fatal("first delivery did not fail")
	}
	_ = r.rt.Stop(ctx, "flow-sandbox", time.Second)
	t0 := time.Now()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d >= 30*time.Second { // waiting out Wait costs minutes
		t.Errorf("waited %s for a flowd that was never delivered", d)
	}
}

// stoppingBehind stops the instance right after the first look at it, as a stop behind Flow's back between
// Warm's check and the bring-up.
type stoppingBehind struct {
	*sandboxfake.Runtime
	calls int
}

func (s *stoppingBehind) State(ctx context.Context, name string) (sandbox.State, error) {
	s.calls++
	st, err := s.Runtime.State(ctx, name)
	if s.calls == 1 {
		_ = s.Stop(ctx, name, time.Second)
	}
	return st, err
}

// 6. Warm never starts a sandbox, not even one that stopped after Warm looked.
func TestWarm_neverStartsInBring(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	r.m.Runtime = &stoppingBehind{Runtime: r.rt}
	starts := r.rt.Starts
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Errorf("Warm: %v", err)
	}
	if r.rt.Starts != starts {
		t.Error("Warm started the sandbox")
	}
	if d := r.m.Describe(ctx); d.State != "stopped" {
		t.Errorf("state %s", d.State)
	}
}

// 7. A sandbox on another address than its fixed one (BACKEND_SANDBOX_ADDRESS changed while it ran) is not reported
// as a missing bridge; Ensure restarts it onto the new address.
func TestWarm_addressMismatchIsNotABridgeError(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Address = a("172.30.128.9")
	r.m.Forget()
	_, err := r.m.Warm(ctx)
	if err == nil || errors.Is(err, sandbox.ErrNetworkMissing) || strings.Contains(err.Error(), "bridge missing") ||
		!strings.Contains(err.Error(), "172.30.128.9") {
		t.Errorf("Warm on a mismatched address: %v", err)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if in, _ := r.rt.Instance("flow-sandbox"); in.NIC.Address.Addr() != a("172.30.128.9") {
		t.Errorf("Ensure left it on %s", in.NIC.Address)
	}
}
