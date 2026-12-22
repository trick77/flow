package runs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// A failing step stops none of the ones after it, and the pass reports every failure.
func TestLoop_passRunsEveryStep(t *testing.T) {
	var l Loop
	first, third := errors.New("first"), errors.New("third")
	var ran []string
	step := func(name string, err error) func(context.Context) error {
		return func(context.Context) error { ran = append(ran, name); return err }
	}
	err := l.Pass(t.Context(), step("one", first), step("two", nil), step("three", third), step("four", nil))
	if !slices.Equal(ran, []string{"one", "two", "three", "four"}) {
		t.Errorf("ran %v", ran)
	}
	if !errors.Is(err, first) || !errors.Is(err, third) {
		t.Errorf("err %v, want both failures", err)
	}
}

// A shutdown during a step starts none of the ones after it.
func TestLoop_passStopsWithItsContext(t *testing.T) {
	var l Loop
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := false
	err := l.Pass(ctx, func(context.Context) error { cancel(); return nil },
		func(context.Context) error { ran = true; return nil })
	if err != nil || ran {
		t.Errorf("err %v, second step ran %t", err, ran)
	}
}

// Wakes that come while a pass runs bring one more pass, not one each and not none.
func TestLoop_keepsOneWakeWhileAPassRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l Loop
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, goOn, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(over)
			l.Run(ctx, time.Hour, func(context.Context) error {
				started <- struct{}{}
				<-goOn
				return nil
			}, func(err error) { t.Errorf("pass failed: %v", err) })
		}()
		waittest.Recv(t, "the first pass", started)
		for range 3 {
			l.Wake()
		}
		goOn <- struct{}{}
		waittest.Recv(t, "the woken pass", started)
		goOn <- struct{}{}
		// The loop is blocked now: at its tick, an hour away on the bubble's clock, or at a pass too many.
		synctest.Wait()
		select {
		case <-started:
			t.Error("a second pass for wakes of the same pass")
			goOn <- struct{}{}
		default:
		}
		cancel()
		waittest.Done(t, "the loop", over)
	})
}

// A failed pass is told, and the next tick tries again.
func TestLoop_failedPassIsToldAndRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l Loop
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		broken := errors.New("broken")
		passes, told := 0, 0
		start := time.Now()
		l.Run(ctx, time.Minute, func(context.Context) error {
			if passes++; passes == 3 {
				cancel()
			}
			return broken
		}, func(err error) {
			if !errors.Is(err, broken) {
				t.Errorf("told %v", err)
			}
			told++
		})
		if passes != 3 || told != 2 || time.Since(start) != 2*time.Minute {
			t.Errorf("%d passes, %d told after %s; want 3, 2 (none for the one shutdown cut off) after 2m", passes, told,
				time.Since(start))
		}
	})
}

// A failed create answers its code, one that hangs is cut off, and a shutdown answers none.
func TestCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if id, code, err := Create(t.Context(), func(context.Context) (string, error) { return "s1", nil }); id != "s1" ||
			code != "" || err != nil {
			t.Errorf("created: %q, %q, %v", id, code, err)
		}
		refused := apitypes.Fail(apitypes.ErrorCodeConflict, "")
		if _, code, err := Create(t.Context(), func(context.Context) (string, error) { return "", refused }); code !=
			string(apitypes.ErrorCodeConflict) || err == nil {
			t.Errorf("refused: %q, %v", code, err)
		}
		hang := func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }
		if _, code, err := Create(t.Context(), hang); code != CodeTimeout || err == nil {
			t.Errorf("hanging: %q, %v", code, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, code, err := Create(ctx, hang); code != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("shutdown: %q, %v", code, err)
		}
	})
}
