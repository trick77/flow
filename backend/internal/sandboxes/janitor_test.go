package sandboxes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandbox"
)

// syncBuffer is a log sink the janitor's goroutines may write to while the test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// records returns the JSON log records with message msg.
func (s *syncBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for line := range strings.Lines(s.b.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// jsonLog sets the manager's loggers as main does (area sandboxes, the janitor's area janitor) on one JSON sink.
func jsonLog(r *rig) *syncBuffer {
	logged := &syncBuffer{}
	base := slog.New(slog.NewJSONHandler(logged, nil))
	r.m.Log, r.m.JanitorLog = base.With("area", "sandboxes"), base.With("area", "janitor")
	return logged
}

// lockedCall is one Janitor call with whether the project's lock was held during it.
type lockedCall struct {
	o      flowdproto.JanitorOptions
	locked bool
}

// recordLock has the fake flowd note, per Janitor call, whether the project's lock is held.
func recordLock(r *rig) func() []lockedCall {
	var mu sync.Mutex
	var calls []lockedCall
	l := r.m.sandboxLock()
	r.d.fake.OnJanitor = func(o flowdproto.JanitorOptions) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, lockedCall{o: o, locked: len(l) == 1})
	}
	return func() []lockedCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

// The daily pass makes the releases call under the project's lock, then the Docker and cache call without it; a
// stopped sandbox is never started for it.
func TestJanitorPass_dockerWithoutTheLock(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.JanitorCacheLimit = 10 << 30
	r.d.fake.JanitorReport = flowdproto.JanitorReport{ReleasesRemoved: []string{"0.1.0-abc"}, FreedBytes: 480 << 20}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	calls := recordLock(r)
	r.m.JanitorPass(ctx)
	want := []lockedCall{{o: flowdproto.JanitorOptions{SkipDocker: true, SkipDisk: true}, locked: true},
		{o: flowdproto.JanitorOptions{SkipReleases: true, CacheLimitBytes: 10 << 30}, locked: false}}
	if got := calls(); !slices.Equal(got, want) {
		t.Errorf("running: calls %+v, want %+v", got, want)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.JanitorPass(ctx)
	if got := calls(); len(got) != 2 {
		t.Errorf("stopped: calls %+v", got)
	}
	if in, _ := r.rt.Instance(InstanceName); in.Status != sandbox.StatusStopped {
		t.Errorf("the pass started the sandbox: %s", in.Status)
	}
}

// Every pass logs one record per sandbox merging both calls; a failure adds err, never stops the pass.
func TestJanitorPass_oneRecordPerSandbox(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	logged := jsonLog(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.JanitorAnswer = func(o flowdproto.JanitorOptions) flowdproto.JanitorReport {
		if o.SkipReleases {
			return flowdproto.JanitorReport{FreedBytes: 40, CachesDeferred: []string{"npm"}}
		}
		return flowdproto.JanitorReport{ReleasesRemoved: []string{"a", "b"}, FreedBytes: 920}
	}
	if deferred, reached := r.m.JanitorPass(ctx); !deferred || !reached {
		t.Errorf("pass: deferred %v, reached %v", deferred, reached)
	}
	recs := logged.records(t, "janitor")
	if len(recs) != 1 || recs[0]["area"] != "janitor" || recs[0]["releases_removed"] != 2.0 ||
		recs[0]["freed_bytes"] != 960.0 {
		t.Fatalf("records %+v", recs)
	}

	r.d.fake.JanitorErr = errors.New("flowd: disk on fire")
	r.m.JanitorPass(ctx)
	recs = logged.records(t, "janitor")
	if len(recs) != 2 || !strings.Contains(recs[1]["err"].(string), "disk on fire") {
		t.Fatalf("failure record %+v", recs)
	}
	if got := r.d.fake.Janitors(); len(got) != 4 {
		t.Errorf("a failed releases call skipped Docker: %+v", got)
	}
}

// Flow's start reports every instance without a sandbox row, with the janitor off, and removes none.
func TestReconcile_reportsOrphansWithTheJanitorOff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	logged := jsonLog(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.rt.Create(ctx, sandbox.Spec{Name: "flow-leftover"}); err != nil {
		t.Fatal(err)
	}
	r.m.JanitorEvery = 0
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	recs := logged.records(t, "orphan instance")
	if len(recs) != 1 || recs[0]["instance"] != "flow-leftover" {
		t.Errorf("orphan records %+v", recs)
	}
	if _, ok := r.rt.Instance("flow-leftover"); !ok {
		t.Error("the orphan was removed")
	}
	if got := r.d.fake.Janitors(); len(got) != 0 {
		t.Errorf("Reconcile ran the janitor: %+v", got)
	}
}

// silentRuntime is an Incus that takes each look and never answers: one with a deadline ends with it (at once here),
// one without would wait for good and is kept in unbounded.
type silentRuntime struct {
	sandbox.Runtime
	asked, unbounded []string
}

func (s *silentRuntime) look(ctx context.Context, what string) error {
	s.asked = append(s.asked, what)
	if _, ok := ctx.Deadline(); !ok {
		s.unbounded = append(s.unbounded, what)
	}
	return context.DeadlineExceeded
}

func (s *silentRuntime) State(ctx context.Context, _ string) (sandbox.State, error) {
	return sandbox.State{}, s.look(ctx, "state")
}

func (s *silentRuntime) List(ctx context.Context) ([]sandbox.State, error) {
	return nil, s.look(ctx, "list")
}

// Flow serves only once Reconcile has returned: an Incus that does not answer must not hold it, so every look is
// bounded and its failure is no error.
func TestReconcile_silentIncusHoldsNoStart(t *testing.T) {
	r := newRig(t)
	ctx := context.WithoutCancel(t.Context())
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, err := r.m.Store.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil { // its instance's state is asked too
		t.Fatal(err)
	}
	silent := &silentRuntime{Runtime: r.rt}
	r.m.Runtime = silent
	if err := r.m.Reconcile(ctx); err != nil {
		t.Errorf("reconcile: %v", err)
	}
	if want := []string{"state", "list"}; !slices.Equal(silent.asked, want) {
		t.Errorf("asked %v, want %v", silent.asked, want)
	}
	if len(silent.unbounded) != 0 {
		t.Errorf("looks without a deadline: %v", silent.unbounded)
	}
}

// With the janitor off (BACKEND_JANITOR_HOURS=0) a bring-up calls no janitor; on, it makes the releases call.
func TestJanitorHook_offAtZero(t *testing.T) {
	for every, want := range map[time.Duration]int{0: 0, time.Hour: 1} {
		r := newRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		r.m.JanitorEvery, r.m.JanitorDelay = every, time.Hour
		done := make(chan struct{})
		hook := r.m.GoJanitor(ctx)
		r.m.Warmed = func(api flowdproto.API) {
			defer close(done)
			hook(api)
		}
		if _, err := r.m.Ensure(t.Context()); err != nil {
			t.Fatal(err)
		}
		waittest.Done(t, "the Warmed hook ended", done)
		if got := r.d.fake.Janitors(); len(got) != want {
			t.Errorf("every %s: janitor calls %+v, want %d", every, got, want)
		}
		cancel()
		r.m.WaitJanitor()
	}
}

// RunJanitor is off at 0; otherwise it passes after its delay, then on every tick until ctx ends.
func TestRunJanitor(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.RunJanitor(ctx) // off: returns at once
	if got := r.d.fake.Janitors(); len(got) != 0 {
		t.Fatalf("off, yet called: %+v", got)
	}
	r.m.JanitorEvery, r.m.JanitorDelay = 10*time.Millisecond, 5*time.Millisecond
	r.m.GoJanitor(ctx)
	waittest.For(t, "two janitor passes", func() bool { return len(r.d.fake.Janitors()) >= 4 }) // two calls each
	cancel()
	r.m.WaitJanitor()
}
