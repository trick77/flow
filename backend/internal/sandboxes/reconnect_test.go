package sandboxes

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandbox"
)

// failingRepo fails EnsureRepo while fails is above zero with flowd unreachable, as during a flowd restart: the
// sandbox's trouble (a repository's own fetch error only blocks its project, setup.go).
type failingRepo struct {
	flowdproto.API
	fails *atomic.Int32
}

func (f failingRepo) EnsureRepo(ctx context.Context, r flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	if f.fails.Add(-1) >= 0 {
		return flowdproto.RepoState{}, fmt.Errorf("%w: connection refused", flowdproto.ErrUnavailable)
	}
	return f.API.EnsureRepo(ctx, r)
}

type failingRepoDialer struct {
	d     flowdproto.Dialer
	fails *atomic.Int32
}

func (d failingRepoDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return failingRepo{API: d.d.Dial(e), fails: d.fails}
}

// A reconnect through Warm that fails (a fetch while GitHub is away) leaves the running sandbox warm: the next Warm
// tries again and succeeds, instead of every later Warm answering not warm.
func TestWarm_failedReconnectKeepsTheSandboxWarm(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	fails := &atomic.Int32{}
	fails.Store(1)
	r.m.Dialer = failingRepoDialer{d: r.d, fails: fails}
	r.m.Forget() // as after Flow's restart
	if _, err := r.m.Warm(ctx); err == nil || errors.Is(err, ErrNotWarm) {
		t.Fatalf("Warm with a failing fetch: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != "warm" {
		t.Errorf("state after a failed reconnect: %s", d.State)
	}
	if _, err := r.m.Warm(ctx); err != nil {
		t.Errorf("Warm after the fetch recovered: %v", err)
	}
}

// An instance recorded stopped that something outside Flow started (Incus at the host's boot, `incus start`) is taken
// up by the next Warm: recorded warm, its flowd given the environment.
func TestWarm_takesUpAnInstanceStartedOutsideFlow(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.Env = func(context.Context) (flowdproto.Env, error) { return flowdproto.Env{}, nil }
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	if err := r.rt.Stop(ctx, InstanceName, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Fatalf("Warm on a stopped instance: %v", err)
	}
	if err := r.rt.Start(ctx, InstanceName); err != nil {
		t.Fatal(err)
	}
	pushes := r.d.fake.EnvPushes()
	_, err := r.m.Warm(ctx)
	if d := r.m.Describe(ctx); err != nil || d.State != "warm" || r.d.fake.EnvPushes() == pushes {
		t.Errorf("Warm on the started instance: %v, state %s, %d environment pushes", err, d.State,
			r.d.fake.EnvPushes()-pushes)
	}
}

// slowHello is a flowd whose first Hellos time out, as in a loaded sandbox.
type slowHello struct {
	flowdproto.API
	slow *atomic.Int32
}

func (s slowHello) Hello(ctx context.Context) (flowdproto.Hello, error) {
	if s.slow.Add(-1) >= 0 {
		return flowdproto.Hello{}, fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, context.DeadlineExceeded)
	}
	return s.API.Hello(ctx)
}

type slowHelloDialer struct {
	d    flowdproto.Dialer
	slow *atomic.Int32
}

func (d slowHelloDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return slowHello{API: d.d.Dial(e), slow: d.slow}
}

// A reconnect to a flowd that runs the recorded release but is slow to answer greets it again instead of delivering
// it anew, which restarts it under the running turns.
func TestWarm_slowFlowdIsNotDeliveredAgain(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(r.rt.Execs)
	slow := &atomic.Int32{}
	slow.Store(2)
	r.m.Dialer = slowHelloDialer{d: r.d, slow: slow}
	r.m.Forget() // as after Flow's restart
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if left := slow.Load(); left >= 0 {
		t.Fatalf("flowd was not greeted past its slow answers: %d left", left)
	}
	if n := len(r.rt.Execs) - before; n != 0 {
		t.Errorf("flowd delivered again: %d execs", n)
	}
}

// While a bring-up holds the project, Warm answers at once (not warm, may run) and an Ensure whose caller leaves
// returns instead of waiting minutes for the lock.
func TestLock_bringUpHoldsNoWaiter(t *testing.T) {
	r := newRig(t)
	unlock := r.m.lock()
	r.m.setBringing(true)
	defer unlock()
	warm, ensure := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := r.m.Warm(t.Context())
		warm <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	go func() {
		_, err := r.m.Ensure(ctx)
		ensure <- err
	}()
	for _, w := range []struct {
		c    chan error
		want error
	}{{warm, ErrMayRun}, {ensure, context.DeadlineExceeded}} {
		select {
		case err := <-w.c:
			if !errors.Is(err, w.want) {
				t.Errorf("waiter during a bring-up: %v, want %v", err, w.want)
			}
		case <-time.After(waittest.HangGuard):
			t.Fatal("a waiter stayed parked behind the bring-up")
		}
	}
}

// A reconnect that finds the sandbox cut off from its bridge does record it failed: only a start helps it, and the
// owner is told so.
func TestWarm_cutOffSandboxIsRecordedFailed(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.rt.RemoveBridge("flowbr0")
	r.rt.AddBridge("flowbr0")
	r.m.Forget()
	if _, err := r.m.Warm(ctx); err == nil {
		t.Fatal("Warm on a cut-off sandbox: no error")
	}
	if d := r.m.Describe(ctx); d.State != "failed" || d.ErrorCode != "sandbox_network_missing" {
		t.Errorf("cut-off sandbox after Warm: %+v", d)
	}
}

// bridgeGoneBlind is a runtime that reads the bridge's ports once and fails every later look.
type bridgeGoneBlind struct {
	sandbox.Runtime
	looks atomic.Int32
}

func (b *bridgeGoneBlind) BridgePorts(ctx context.Context, bridge string) ([]string, error) {
	if b.looks.Add(1) > 1 {
		return nil, errors.New("incus away")
	}
	return b.Runtime.BridgePorts(ctx, bridge)
}

// A look at the bridge that fails says nothing about the sandbox: the bring-up ends with the error and never restarts
// a running one for it, which would end every running turn.
func TestEnsure_failedLookAtTheBridgeRestartsNothing(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	blind := &bridgeGoneBlind{Runtime: r.rt}
	r.m.Runtime = blind
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Error("Ensure with a failed look at the bridge: no error")
	}
	if n := blind.looks.Load(); n != 2 {
		t.Errorf("%d looks at the bridge, want 2", n)
	}
	if in, _ := r.rt.Instance(instance); in.Status != sandbox.StatusRunning || r.rt.Starts != starts {
		t.Errorf("instance %s, starts %d → %d", in.Status, starts, r.rt.Starts)
	}
	if sb, err := r.m.Store.Get(ctx); err != nil || sb.State != StateWarm {
		t.Errorf("row %+v, %v, want warm", sb, err)
	}
}

// A sandbox that is not warm by the records while its instance runs is not reported as stopped: its hosts and
// shells may run. Only a stopped or missing instance is ErrNotWarm.
func TestWarm_notWarmButRunningIsNotStopped(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetState(ctx, sb.ID, StateFailed, "sandbox_unavailable"); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	_, err := r.m.Warm(ctx)
	if !errors.Is(err, ErrMayRun) || errors.Is(err, ErrNotWarm) {
		t.Errorf("Warm on a failed, running sandbox: %v", err)
	}
	if err := r.rt.Stop(ctx, sb.Instance, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotWarm) {
		t.Errorf("Warm on a failed, stopped sandbox: %v", err)
	}
}
