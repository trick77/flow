package opencode

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/trick77/ship/kit/waittest"
)

// limitsRead is what the fake read answers one call with.
type limitsRead struct {
	limits map[string]int64
	err    error
}

// limitsFixture is a modelLimits whose reads answer what the test puts into replies, one per call.
type limitsFixture struct {
	modelLimits
	replies chan limitsRead
	calls   atomic.Int32
	journal bytes.Buffer
}

func newLimitsFixture(t *testing.T) *limitsFixture {
	t.Helper()
	f := &limitsFixture{replies: make(chan limitsRead, 1)}
	f.modelLimits = newModelLimits(t.Context(), slog.New(slog.NewTextHandler(&f.journal, nil)),
		func(ctx context.Context) (map[string]int64, error) {
			f.calls.Add(1)
			select {
			case r := <-f.replies:
				return r.limits, r.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	return f
}

// answer lets the read in flight return r, takes its answer in as the loop does, and returns the model it was asked
// for and what answered reported.
func (f *limitsFixture) answer(t *testing.T, r limitsRead) (string, bool) {
	t.Helper()
	if !f.busy {
		t.Fatal("no read in flight")
	}
	f.replies <- r
	a := waittest.Recv(t, "the read's answer", f.answers)
	return a.model, f.answered(a)
}

// idle checks that no read is in flight and that calls reads were made. ask sets busy before its read starts, so an
// idle modelLimits has none that is yet to be counted.
func (f *limitsFixture) idle(t *testing.T, calls int32) {
	t.Helper()
	if f.busy {
		t.Error("a read is in flight, want none")
	}
	if n := f.calls.Load(); n != calls {
		t.Errorf("%d reads, want %d", n, calls)
	}
}

func TestLimits_firstRead(t *testing.T) {
	f := newLimitsFixture(t)
	if got := f.of("p/a"); got != 0 {
		t.Errorf("limit %d before the first answer, want 0", got)
	}
	f.ask("")
	model, ok := f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}})
	if model != "" || !ok {
		t.Errorf("answer for %q, good %v; want the first read's, good", model, ok)
	}
	if got := f.of("p/a"); got != 1000 {
		t.Errorf("limit %d, want 1000", got)
	}
	if got := f.of("p/b"); got != 0 {
		t.Errorf("limit %d of a model the answer lacks, want 0", got)
	}
	// A model the answer holds is not asked for again, nor is a step without a model.
	f.want("p/a")
	f.want("")
	f.idle(t, 1)
}

func TestLimits_failureLoggedOnce(t *testing.T) {
	f := newLimitsFixture(t)
	for range 2 {
		f.ask("")
		// Wanted while the read is in flight: a failure drops it instead of calling the server again at once.
		f.want("p/a")
		if _, ok := f.answer(t, limitsRead{err: errors.New("no list")}); ok {
			t.Error("a failed read reported as good")
		}
	}
	f.idle(t, 2)
	if got := f.of("p/a"); got != 0 {
		t.Errorf("limit %d after failures, want 0", got)
	}
	if n := strings.Count(f.journal.String(), "opencode model limits not read"); n != 1 {
		t.Errorf("failure logged %d times, want once:\n%s", n, f.journal.String())
	}
	// The next step on the model asks.
	f.want("p/a")
	if model, _ := f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}}); model != "p/a" {
		t.Errorf("asked for %q, want p/a", model)
	}
	if got := f.of("p/a"); got != 1000 {
		t.Errorf("limit %d, want 1000", got)
	}
}

func TestLimits_missingModelOncePerTurn(t *testing.T) {
	f := newLimitsFixture(t)
	f.ask("")
	f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}})
	for turn := range int32(2) {
		f.newTurn()
		f.want("p/b")
		if model, _ := f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}}); model != "p/b" {
			t.Errorf("asked for %q, want p/b", model)
		}
		f.want("p/b")
		f.idle(t, 2+turn)
	}
}

func TestLimits_wantedWhileReading(t *testing.T) {
	f := newLimitsFixture(t)
	f.ask("")
	f.want("p/a")
	f.want("p/b")
	f.want("p/c")
	// The answer holds p/a; the other two are asked for with one read, and neither again in the turn.
	f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}})
	model, _ := f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}})
	if model != "p/b" && model != "p/c" {
		t.Errorf("asked for %q, want p/b or p/c", model)
	}
	f.want("p/b")
	f.want("p/c")
	f.idle(t, 2)
}

func TestLimits_newTurnDropsWanted(t *testing.T) {
	f := newLimitsFixture(t)
	f.ask("")
	f.want("p/b")
	f.newTurn()
	f.answer(t, limitsRead{limits: map[string]int64{"p/a": 1000}})
	f.idle(t, 1)
}
