package sandboxwait

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/sse"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sandboxes"
)

func TestFollowWaits(t *testing.T) {
	if r, m := FollowWaits(0, 0); r != 2*time.Second || m != 30*time.Second {
		t.Errorf("defaults %v %v", r, m)
	}
	if r, m := FollowWaits(time.Millisecond, time.Minute); r != time.Millisecond || m != time.Minute {
		t.Errorf("set %v %v", r, m)
	}
}

func TestNotRunning(t *testing.T) {
	for _, err := range []error{sandboxes.ErrNotWarm, sandboxes.ErrMayRun, sandboxes.ErrNotFound} {
		if !NotRunning(fmt.Errorf("warm: %w", err)) {
			t.Errorf("%v counts as running", err)
		}
	}
	if NotRunning(nil) || NotRunning(errors.New("busy")) {
		t.Error("nil or another failure counts as not running")
	}
}

// Without a hub, and on one that is closed, Changes and Drain do not block and the timer alone ends a Wait.
func TestWait_timerAlone(t *testing.T) {
	closed := make(chan apitypes.AppEvent)
	close(closed)
	none, unsubscribe := Changes(nil)
	defer unsubscribe()
	for name, ch := range map[string]<-chan apitypes.AppEvent{"no hub": none, "closed": closed} {
		synctest.Test(t, func(t *testing.T) {
			Drain(ch)
			start := time.Now()
			Wait(t.Context(), ch, time.Minute)
			if d := time.Since(start); d != time.Minute {
				t.Errorf("%s: waited %v", name, d)
			}
		})
	}
}

// Only a sandbox.updated that comes after the Drain ends a Wait early.
func TestWait_change(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := sse.NewHub[apitypes.AppEvent](sse.HubOptions{})
		defer hub.Close()
		ch, unsubscribe := Changes(hub)
		defer unsubscribe()
		hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated})
		synctest.Wait()
		Drain(ch)
		start := time.Now()
		go func() {
			time.Sleep(time.Second)
			hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionUpdated})
			time.Sleep(time.Second)
			hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated})
		}()
		Wait(t.Context(), ch, time.Minute)
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("waited %v, want 2s", d)
		}
	})
}

func TestWait_ctx(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		start := time.Now()
		Wait(ctx, nil, time.Minute)
		if d := time.Since(start); d != 0 {
			t.Errorf("waited %v past the end", d)
		}
	})
}
