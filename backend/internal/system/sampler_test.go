package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
)

// fakeSandbox answers Warm with api, or err when set.
type fakeSandbox struct {
	mu    sync.Mutex
	api   flowdproto.API
	err   error
	calls int
}

func (f *fakeSandbox) Warm(context.Context) (flowdproto.API, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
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

func (f *fakeSandbox) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeStates answers State with st, or err when set.
type fakeStates struct {
	st   sandbox.State
	err  error
	mu   sync.Mutex
	name string
}

func (f *fakeStates) State(_ context.Context, name string) (sandbox.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.name = name
	return f.st, f.err
}

func (f *fakeStates) asked() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.name
}

// statsAPI is a flowd whose Stats fails with err while it is set.
type statsAPI struct {
	*flowdfake.Fake
	mu  sync.Mutex
	err error
}

func (a *statsAPI) Stats(ctx context.Context, sizes bool) (flowdproto.Stats, error) {
	a.mu.Lock()
	err := a.err
	a.mu.Unlock()
	if err != nil {
		return flowdproto.Stats{}, err
	}
	return a.Fake.Stats(ctx, sizes)
}

func (a *statsAPI) fail(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err
}

// logBuf collects the log lines.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuf) warns() int { return strings.Count(l.String(), "level=WARN") }

func logger(l *logBuf) *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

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

// tick lets one interval pass and waits for the sampler to finish it.
func tick() {
	time.Sleep(DefaultEvery)
	synctest.Wait()
}

func rows(t *testing.T, s Store) []Sample {
	t.Helper()
	got, err := s.Window(context.Background(), time.Time{}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A warm sandbox gets a row at once with flowd's load and the instance's processes, and one more each interval.
func TestSampler_warm(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		states := &fakeStates{st: sandbox.State{Processes: 7, ProcessLimit: 4096}}
		var log logBuf
		s := &Sampler{Sandbox: &fakeSandbox{api: warmFake()}, States: states, Store: st, Log: logger(&log)}
		started := time.Now().UTC()
		stop := start(s)
		defer stop()
		got := rows(t, st)
		want := Sample{At: started, CPUSomeAvg10: stats.CPUSomeAvg10, CPUFullAvg10: stats.CPUFullAvg10,
			MemCurrent: stats.MemCurrent, MemMax: stats.MemMax, Processes: 7, ProcessLimit: 4096}
		if len(got) != 1 {
			t.Fatalf("rows after start = %+v, want one", got)
		}
		if !got[0].At.Equal(want.At) || !sameLoad(got[0], want) {
			t.Errorf("row = %+v, want %+v", got[0], want)
		}
		if n := states.asked(); n != sandboxes.InstanceName {
			t.Errorf("State asked for %q, want %q", n, sandboxes.InstanceName)
		}
		tick()
		if got := rows(t, st); len(got) != 2 || !got[1].At.Equal(started.Add(DefaultEvery)) {
			t.Errorf("rows after a tick = %v, want a second one interval later", ats(got))
		}
		if l := log.String(); l != "" {
			t.Errorf("logged %q", l)
		}
	})
}

func sameLoad(a, b Sample) bool {
	return a.CPUSomeAvg10 == b.CPUSomeAvg10 && a.CPUFullAvg10 == b.CPUFullAvg10 && a.MemCurrent == b.MemCurrent &&
		a.MemMax == b.MemMax && a.Processes == b.Processes && a.ProcessLimit == b.ProcessLimit
}

// A sandbox that is not warm writes nothing and logs nothing; once it is warm, the next tick writes.
func TestSampler_notWarm(t *testing.T) {
	for _, err := range []error{sandboxes.ErrNotWarm, sandboxes.ErrMayRun, sandboxes.ErrNotFound} {
		t.Run(err.Error(), func(t *testing.T) {
			db := openDB(t)
			synctest.Test(t, func(t *testing.T) {
				st := SQL{DB: db}
				sb := &fakeSandbox{err: fmt.Errorf("warm: %w", err)}
				var log logBuf
				stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: st, Log: logger(&log)})
				defer stop()
				tick()
				if n := sb.count(); n != 2 {
					t.Fatalf("Warm called %d times, want 2", n)
				}
				if got := rows(t, st); len(got) != 0 {
					t.Errorf("rows while not warm = %v, want none", ats(got))
				}
				sb.set(warmFake(), nil)
				tick()
				if got := rows(t, st); len(got) != 1 {
					t.Errorf("rows once warm = %v, want one", ats(got))
				}
				if l := log.String(); l != "" {
					t.Errorf("logged %q", l)
				}
			})
		})
	}
}

// An older flowd without stats is not a failure: no row, no log.
func TestSampler_unsupported(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		api := &statsAPI{Fake: warmFake(), err: flowdclient.ErrUnsupported}
		sb := &fakeSandbox{api: api}
		var log logBuf
		stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: st, Log: logger(&log)})
		defer stop()
		tick()
		if n := sb.count(); n != 2 {
			t.Fatalf("Warm called %d times, want 2", n)
		}
		if got := rows(t, st); len(got) != 0 {
			t.Errorf("rows = %v, want none", ats(got))
		}
		if l := log.String(); l != "" {
			t.Errorf("logged %q", l)
		}
	})
}

// Without the process count the load is still written, processes 0.
func TestSampler_stateFails(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		states := &fakeStates{st: sandbox.State{Processes: 7, ProcessLimit: 4096}, err: errors.New("incus down")}
		stop := start(&Sampler{Sandbox: &fakeSandbox{api: warmFake()}, States: states, Store: st,
			Log: logger(&logBuf{})})
		defer stop()
		got := rows(t, st)
		if len(got) != 1 {
			t.Fatalf("rows = %v, want one", ats(got))
		}
		if got[0].Processes != 0 || got[0].ProcessLimit != 0 || got[0].MemCurrent != stats.MemCurrent {
			t.Errorf("row = %+v, want the load with processes 0", got[0])
		}
	})
}

// A failure is logged once while it repeats, and again after a success.
func TestSampler_failureLoggedOnce(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		boom := errors.New("cgroup gone")
		api := &statsAPI{Fake: warmFake(), err: boom}
		var log logBuf
		stop := start(&Sampler{Sandbox: &fakeSandbox{api: api}, States: &fakeStates{}, Store: st, Log: logger(&log)})
		defer stop()
		if n := log.warns(); n != 1 {
			t.Fatalf("warns after the first failure = %d, want 1: %s", n, log.String())
		}
		tick()
		if n := log.warns(); n != 1 {
			t.Fatalf("warns after the same failure again = %d, want 1: %s", n, log.String())
		}
		api.fail(nil)
		tick()
		if got := rows(t, st); len(got) != 1 {
			t.Fatalf("rows after the success = %v, want one", ats(got))
		}
		api.fail(boom)
		tick()
		if n := log.warns(); n != 2 {
			t.Errorf("warns after a failure following a success = %d, want 2: %s", n, log.String())
		}
		if !strings.Contains(log.String(), "cgroup gone") {
			t.Errorf("log lacks the error: %s", log.String())
		}
	})
}

// Samples older than Keep go at the start, and a row that ages past Keep goes at the first tick an hour after the
// last prune, not before.
func TestSampler_prune(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		now := time.Now()
		old := now.Add(-DefaultKeep - time.Minute)
		aging := now.Add(-DefaultKeep + 30*time.Minute)
		insert(t, st, Sample{At: old})
		insert(t, st, Sample{At: aging})
		sb := &fakeSandbox{err: sandboxes.ErrNotWarm}
		stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: st, Log: logger(&logBuf{})})
		defer stop()
		if got := rows(t, st); len(got) != 1 || !got[0].At.Equal(aging.UTC().Truncate(time.Millisecond)) {
			t.Fatalf("rows after start = %v, want only the one not yet too old", ats(got))
		}
		for range 59 {
			tick()
		}
		if got := rows(t, st); len(got) != 1 {
			t.Fatalf("rows before an hour passed = %v, want the aged one still there", ats(got))
		}
		tick()
		if n := sb.count(); n != 61 {
			t.Fatalf("Warm called %d times, want 61", n)
		}
		if got := rows(t, st); len(got) != 0 {
			t.Errorf("rows after an hour = %v, want none", ats(got))
		}
	})
}

// slowSandbox answers Warm with api after delay.
type slowSandbox struct {
	api   flowdproto.API
	delay time.Duration
}

func (f *slowSandbox) Warm(context.Context) (flowdproto.API, error) {
	time.Sleep(f.delay)
	return f.api, nil
}

// A sample is stamped with its tick truncated to the interval, not when the calls answered: consecutive ticks give
// consecutive stamps however long the calls take, the first one included.
func TestSampler_stamps(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		delay := 7 * time.Second
		// Start off the minute: the first stamp is now truncated to it.
		time.Sleep(13 * time.Second)
		first := time.Now().Truncate(DefaultEvery).UTC()
		stop := start(&Sampler{Sandbox: &slowSandbox{api: warmFake(), delay: delay}, States: &fakeStates{},
			Store: st, Log: logger(&logBuf{})})
		defer stop()
		time.Sleep(delay)
		synctest.Wait()
		for i := range 3 {
			tick()
			time.Sleep(delay)
			synctest.Wait()
			got := rows(t, st)
			if len(got) != i+2 {
				t.Fatalf("rows after %d ticks = %v, want %d", i+1, ats(got), i+2)
			}
			for j, x := range got {
				if want := first.Add(time.Duration(j) * DefaultEvery); !x.At.Equal(want) {
					t.Errorf("row %d at %v, want %v", j, x.At, want)
				}
			}
		}
	})
}

// A sample stuck in Warm past its deadline is not started again while it runs; the ticks meanwhile skip, its late
// answer is not written, and the tick after it ends samples again.
func TestSampler_stuck(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		st := SQL{DB: db}
		sb := &stuckSandbox{gate: make(chan struct{}), api: warmFake()}
		var log logBuf
		stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: st, Log: logger(&log)})
		defer stop()
		for range 3 {
			tick()
		}
		if n := sb.count(); n != 1 {
			t.Fatalf("Warm called %d times while stuck, want 1", n)
		}
		close(sb.gate)
		synctest.Wait()
		if got := rows(t, st); len(got) != 0 {
			t.Errorf("rows after the late answer = %v, want none", ats(got))
		}
		if n := log.warns(); n != 1 {
			t.Errorf("warns after the late answer = %d, want 1: %s", n, log.String())
		}
		tick()
		if n, got := sb.count(), rows(t, st); n != 2 || len(got) != 1 {
			t.Errorf("after release: Warm called %d times, rows %v; want 2 and one row", n, ats(got))
		}
	})
}

// Run returns on cancel while a sample is stuck in Warm, without waiting for it.
func TestSampler_stopsWhileStuck(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(t *testing.T) {
		sb := &stuckSandbox{gate: make(chan struct{}), api: warmFake()}
		stop := start(&Sampler{Sandbox: sb, States: &fakeStates{}, Store: SQL{DB: db}, Log: logger(&logBuf{})})
		stop()
		if n := sb.count(); n != 1 {
			t.Errorf("Warm called %d times, want 1", n)
		}
		// The stuck call ends after Run returned; the bubble waits for it.
		close(sb.gate)
		synctest.Wait()
	})
}

// Run returns once its context ends.
func TestSampler_stops(t *testing.T) {
	db := openDB(t)
	synctest.Test(t, func(_ *testing.T) {
		stop := start(&Sampler{Sandbox: &fakeSandbox{api: warmFake()}, States: &fakeStates{}, Store: SQL{DB: db},
			Log: logger(&logBuf{})})
		stop()
	})
}
