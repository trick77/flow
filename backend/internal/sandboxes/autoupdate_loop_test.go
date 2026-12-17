package sandboxes

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The loop's rhythm is the clock's alone: the first pass DefaultAutoUpdateDelay after its call (the sessions'
// clocks start anew with Flow's start), then every AutoUpdateEvery, none after ctx ends. The pass itself ends at
// its first step here (AutoUpdateOn false); what it does is TestAutoUpdatePass's.
func TestRunAutoUpdate_loop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var passes []time.Duration
		start := time.Now()
		m := &Manager{AutoUpdateOn: func(context.Context) bool {
			mu.Lock()
			defer mu.Unlock()
			passes = append(passes, time.Since(start))
			return false
		}, Quiet: func(context.Context) bool { return true }, AutoUpdateEvery: 2 * time.Minute}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); m.RunAutoUpdate(ctx) }()
		wait := func(d time.Duration) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
		}
		wait(4 * time.Minute)
		wait(3 * time.Minute) // 7 min
		wait(4 * time.Minute) // 11 min
		mu.Lock()
		got := slices.Clone(passes)
		mu.Unlock()
		want := []time.Duration{DefaultAutoUpdateDelay, 7 * time.Minute, 9 * time.Minute, 11 * time.Minute}
		if !slices.Equal(got, want) {
			t.Errorf("passes %v after start, want %v", got, want)
		}
		cancel()
		synctest.Wait()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(passes) != len(want) {
			t.Errorf("%d passes after ctx ended, want %d", len(passes), len(want))
		}
	})
}

// Without either hook the loop does nothing: unwired managers and tests' rigs stay untouched.
func TestRunAutoUpdate_unwired(_ *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	(&Manager{AutoUpdateOn: func(context.Context) bool { return true }}).RunAutoUpdate(ctx)
	(&Manager{Quiet: func(context.Context) bool { return true }}).RunAutoUpdate(ctx)
}
