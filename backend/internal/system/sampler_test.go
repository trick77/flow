package system

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
)

// fakeSandbox answers Warm with api, or err when set.
type fakeSandbox struct {
	mu  sync.Mutex
	api flowdproto.API
	err error
}

func (f *fakeSandbox) Warm(context.Context) (flowdproto.API, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.api, nil
}

func (f *fakeSandbox) set(api flowdproto.API, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.api, f.err = api, err
}

// fakeStates answers State with st, or err when set.
type fakeStates struct {
	st  sandbox.State
	err error
}

func (f *fakeStates) State(context.Context, string) (sandbox.State, error) { return f.st, f.err }

var stats = flowdproto.Stats{CPUSomeAvg10: 2.5, CPUFullAvg10: 0.5, MemCurrent: 100 << 20, MemMax: 2 << 30}

func warmFake() *flowdfake.Fake {
	f := flowdfake.New()
	f.SetStats(stats)
	return f
}

// start runs s until the returned stop, and returns once its first prune and sample are done.
func start(s *Sampler) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	synctest.Wait()
	return func() {
		cancel()
		<-done
	}
}

func rows(t *testing.T, s Store) []Sample {
	t.Helper()
	got, err := s.Window(context.Background(), time.Time{}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A warm sandbox gets a row at once with flowd's load and the instance's processes, and one more each interval;
// a sandbox that is not warm writes nothing.
func TestSampler(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		sb := &fakeSandbox{api: warmFake()}
		s := &Sampler{Sandbox: sb, States: &fakeStates{st: sandbox.State{Processes: 7, ProcessLimit: 4096}},
			Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		started := time.Now().UTC()
		stop := start(s)
		defer stop()
		got := rows(t, st)
		want := Sample{CPUSomeAvg10: stats.CPUSomeAvg10,
			MemCurrent: stats.MemCurrent, MemMax: stats.MemMax, Processes: 7, ProcessLimit: 4096}
		if len(got) != 1 || !got[0].At.Equal(started) {
			t.Fatalf("rows after start = %+v, want one at %v", got, started)
		}
		if got[0].At = (time.Time{}); got[0] != want {
			t.Errorf("row = %+v, want %+v", got[0], want)
		}
		time.Sleep(DefaultEvery)
		synctest.Wait()
		if got := rows(t, st); len(got) != 2 || !got[1].At.Equal(started.Add(DefaultEvery)) {
			t.Errorf("rows after a tick = %v, want a second one interval later", ats(got))
		}
		sb.set(nil, sandboxes.ErrNotWarm)
		time.Sleep(DefaultEvery)
		synctest.Wait()
		if got := rows(t, st); len(got) != 2 {
			t.Errorf("rows while not warm = %v, want still two", ats(got))
		}
	})
}

// Samples older than Keep go at the start.
func TestSampler_prune(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		now := time.Now()
		aging := now.Add(-DefaultKeep + 30*time.Minute)
		insert(t, st, Sample{At: now.Add(-DefaultKeep - time.Minute)})
		insert(t, st, Sample{At: aging})
		stop := start(&Sampler{Sandbox: &fakeSandbox{err: sandboxes.ErrNotWarm}, States: &fakeStates{}, Store: st,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		defer stop()
		if got := rows(t, st); len(got) != 1 || !got[0].At.Equal(aging.UTC().Truncate(time.Millisecond)) {
			t.Fatalf("rows after start = %v, want only the one not yet too old", ats(got))
		}
	})
}

// A Warm that runs out of time once is a bring-up still running and logs nothing; a second in a row is logged, once.
// Any other failure is logged at once.
func TestSampler_warmTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		errs []error // Warm's answer per sample
		want []int   // warnings logged after each
	}{
		"in a row": {[]error{context.DeadlineExceeded, context.DeadlineExceeded, context.DeadlineExceeded},
			[]int{0, 1, 1}},
		"apart":   {[]error{context.DeadlineExceeded, sandboxes.ErrNotWarm, context.DeadlineExceeded}, []int{0, 0, 0}},
		"another": {[]error{errors.New("no such instance")}, []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			db := openDB(t)
			synctest.Test(t, func(t *testing.T) {
				var logs strings.Builder
				sb := &fakeSandbox{err: tc.errs[0]}
				stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: SQL{DB: db},
					Log: slog.New(slog.NewTextHandler(&logs, nil))})
				defer stop()
				for i, want := range tc.want {
					if got := strings.Count(logs.String(), "system sample failed"); got != want {
						t.Errorf("after sample %d: %d warnings, want %d:\n%s", i+1, got, want, &logs)
					}
					if i+1 < len(tc.errs) {
						sb.set(nil, tc.errs[i+1])
						time.Sleep(DefaultEvery)
						synctest.Wait()
					}
				}
			})
		})
	}
}
