package sandboxes

import (
	"context"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sandbox"
)

// hangingDelete is the fake runtime with a delete that waits until its context ends (Incus not answering).
type hangingDelete struct{ sandbox.Runtime }

func (h hangingDelete) Delete(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// A rebuild's removal that runs out of its time still records failed: the write must not use the expired context.
func TestRebuild_timeoutRecordsFailed(t *testing.T) {
	old := removeTimeout
	removeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { removeTimeout = old })
	r := newRig(t)
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.m.Runtime = hangingDelete{Runtime: r.m.Runtime}
	if err := r.m.Rebuild(t.Context()); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("rebuild: %v", err)
	}
	if d := r.m.Describe(t.Context()); d.State != apitypes.SandboxStateFailed {
		t.Errorf("state %s after the removal timed out, want failed", d.State)
	}
}

// A short holder of the lock (a Warm, an environment push) makes neither a delete nor a setup mark give up; a long
// one (a bring-up) does, after LockWait.
func TestTryLock_waitsForShortHolders(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.LockWait = waittest.HangGuard // must not run out behind a 50 ms holder, however busy the machine
	hold := func(d time.Duration) {
		unlock := r.m.lock()
		go func() {
			time.Sleep(d)
			unlock()
		}()
	}
	hold(50 * time.Millisecond)
	r.m.markSetup()
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateSetup {
		t.Errorf("setup mark behind a short holder: %s", d.State)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	hold(50 * time.Millisecond)
	if err := r.m.Delete(ctx, pid, nil); err != nil {
		t.Errorf("delete behind a short holder: %v", err)
	}
	r2 := newRig(t)
	r2.m.LockWait = 50 * time.Millisecond
	unlock := r2.m.lock()
	defer unlock()
	t0 := time.Now()
	if err := r2.m.Delete(ctx, pid, nil); code(err) != apitypes.ErrorCodeSandboxBusy {
		t.Errorf("delete behind a bring-up: %v", err)
	}
	if time.Since(t0) < 50*time.Millisecond {
		t.Error("answered busy without waiting")
	}
}

// At Flow's start a row left in setup or stopping turns failed, from which the sandbox starts again; other states
// stay.
func TestReconcile(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	for _, state := range []string{StateSetup, StateStopping, StateWarm, StateStopped} {
		if err := r.m.Store.SetState(ctx, sb.ID, state, ""); err != nil {
			t.Fatal(err)
		}
		if err := r.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		want := apitypes.SandboxState(state)
		if state == StateSetup || state == StateStopping {
			want = apitypes.SandboxStateFailed
		}
		if d := r.m.Describe(ctx); d.State != want {
			t.Errorf("%s: %s, want %s", state, d.State, want)
		}
	}
	_ = r.m.Store.SetState(ctx, sb.ID, StateSetup, "")
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Errorf("start after a reconciled setup: %v", err)
	}
	_ = r.db.Close()
	if err := r.m.Reconcile(ctx); err == nil {
		t.Error("closed database: no error")
	}
}

// Lookup tells no row (none) from a row that cannot be read.
func TestLookup(t *testing.T) {
	r := newRig(t)
	if sb, err := r.m.Lookup(t.Context()); err != nil || sb.State != apitypes.SandboxStateNone {
		t.Errorf("no row: %+v, %v", sb, err)
	}
	_ = r.db.Close()
	if _, err := r.m.Lookup(t.Context()); err == nil {
		t.Error("closed database: no error")
	}
}
