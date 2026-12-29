// Package sandboxwait is how whoever reads a stream of the sandbox's flowd (the followers, the browsers' streams, the
// control stream) waits for a sandbox that does not run: ever more rarely by the clock, at once when it changes.
package sandboxwait

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/sandboxes"
)

// FollowWaits is a background follower's redial wait and its longest wait for a sandbox that does not run, retry
// and maxRetry where set: 2 s doubling to 30 s. The redial is slower than a browser stream's (relay's 1 s): nobody
// waits on a follower's screen, and every session and chat has one dialling at once after a flowd restart.
func FollowWaits(retry, maxRetry time.Duration) (time.Duration, time.Duration) {
	return cmp.Or(retry, 2*time.Second), cmp.Or(maxRetry, 30*time.Second)
}

// NotRunning reports whether a Warm failed because the sandbox does not run as far as Flow knows (not warm, none
// yet, or not warm while its instance may run): a follower asks again ever more rarely, not at the plain retry.
func NotRunning(err error) bool {
	return errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrMayRun) ||
		errors.Is(err, sandboxes.ErrNotFound)
}

// Changes subscribes to hub's app events, for Wait; nil (the timer alone) without a hub or a place on it.
func Changes(hub *apphub.Hub[apitypes.AppEvent]) (<-chan apitypes.AppEvent, func()) {
	if hub != nil {
		if ch, unsubscribe, ok := hub.Subscribe(""); ok {
			return ch, unsubscribe
		}
	}
	return nil, func() {}
}

// Drain drops the changes delivered so far: called before each look at the sandbox, so only changes after it end the
// next Wait early.
func Drain(ch <-chan apitypes.AppEvent) {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// Wait waits up to d, less when the sandbox changes (any sandbox.updated) or ctx ends.
func Wait(ctx context.Context, changes <-chan apitypes.AppEvent, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case e, ok := <-changes:
			if !ok {
				changes = nil // the hub closed: the timer alone
				continue
			}
			if e.Kind == apitypes.AppEventKindSandboxUpdated {
				return
			}
		}
	}
}
