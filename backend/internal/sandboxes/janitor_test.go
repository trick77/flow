package sandboxes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// oneArea fails for any line in logged with more than one area key: the janitor's records carry only their logger's.
func (s *syncBuffer) oneArea(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for line := range strings.Lines(s.b.String()) {
		if n := strings.Count(line, `"area":`); n != 1 {
			t.Errorf("%d area keys: %s", n, line)
		}
	}
}

// Without JanitorLog the janitor logs on the manager's logger.
func TestJanitorLog_fallsBackToLog(t *testing.T) {
	r := newRig(t)
	logged := &syncBuffer{}
	r.m.Log, r.m.JanitorLog = slog.New(slog.NewJSONHandler(logged, nil)).With("area", "sandboxes"), nil
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.m.JanitorPass(t.Context())
	if recs := logged.records(t, "janitor"); len(recs) != 1 || recs[0]["area"] != "sandboxes" {
		t.Errorf("records %+v", recs)
	}
	logged.oneArea(t)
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

// After a bring-up the janitor runs without Docker, and only once the project's lock is free: a delivery holds it.
func TestJanitorAfterStart_skipsDockerUnderTheLock(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	logged := jsonLog(r)
	calls := recordLock(r)
	unlock := r.m.lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.m.JanitorAfterStart(ctx, api)
	}()
	select {
	case <-done:
		t.Fatal("the janitor ran while the project's lock was held")
	case <-time.After(50 * time.Millisecond):
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("called under a held lock: %+v", got)
	}
	unlock()
	<-done
	want := []lockedCall{{o: flowdproto.JanitorOptions{SkipDocker: true, SkipDisk: true}, locked: true}}
	if got := calls(); !slices.Equal(got, want) {
		t.Errorf("calls %+v", got)
	}
	if recs := logged.records(t, "janitor"); len(recs) != 1 || recs[0]["run"] != "start" || recs[0]["area"] != "janitor" {
		t.Errorf("records %+v", recs)
	}
}

// Every pass logs one record per sandbox with stable fields; a failure adds err, never stops the pass.
func TestJanitorPass_oneRecordPerSandbox(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	logged := jsonLog(r)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	// The releases call answers the releases, the unlocked one Docker and the caches: the record merges both.
	r.d.fake.JanitorAnswer = func(o flowdproto.JanitorOptions) flowdproto.JanitorReport {
		if o.SkipReleases {
			return flowdproto.JanitorReport{FreedBytes: 40, Docker: "image prune: Total reclaimed space: 0B",
				CachesEmptied: []string{"go-mod"}, CachesDeferred: []string{"npm"}}
		}
		return flowdproto.JanitorReport{ReleasesRemoved: []string{"a", "b"}, FreedBytes: 920, OpenCodeDropped: 1}
	}
	if deferred, reached := r.m.JanitorPass(ctx); !deferred || !reached {
		t.Errorf("pass: deferred %v, reached %v", deferred, reached)
	}
	recs := logged.records(t, "janitor")
	if len(recs) != 1 {
		t.Fatalf("records %+v", recs)
	}
	rec := recs[0]
	if _, ok := rec["project"]; ok {
		t.Errorf("a project on the sandbox's record: %v", rec["project"])
	}
	for k, v := range map[string]any{"area": "janitor", "sandbox": InstanceName,
		"releases_removed": 2.0,
		"freed_bytes":      960.0, "docker": "image prune: Total reclaimed space: 0B", "opencode_dropped": 1.0} {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v", k, rec[k], v)
		}
	}
	for k, v := range map[string]string{"caches_emptied": "[go-mod]", "caches_deferred": "[npm]"} {
		if got := fmt.Sprint(rec[k]); got != v {
			t.Errorf("%s = %s, want %s", k, got, v)
		}
	}
	if _, ok := rec["duration_ms"]; !ok {
		t.Error("no duration_ms")
	}
	run, _ := rec["run"].(string)
	if len(run) != 8 || strings.Trim(run, "0123456789abcdef") != "" {
		t.Errorf("run %q, want 8 hex chars", run)
	}
	if _, ok := rec["err"]; ok {
		t.Errorf("err on success: %v", rec["err"])
	}

	r.d.fake.JanitorErr = errors.New("flowd: disk on fire")
	r.m.JanitorPass(ctx)
	recs = logged.records(t, "janitor")
	if len(recs) != 2 || !strings.Contains(recs[1]["err"].(string), "disk on fire") || recs[1]["level"] != "WARN" {
		t.Fatalf("failure record %+v", recs)
	}
	if recs[1]["run"] == run {
		t.Errorf("two passes share run %q", run)
	}
	logged.oneArea(t)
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
	recs := logged.records(t, "janitor: orphan instance")
	if len(recs) != 1 || recs[0]["instance"] != "flow-leftover" || recs[0]["area"] != "janitor" {
		t.Errorf("orphan records %+v", recs)
	}
	logged.oneArea(t)
	if _, ok := r.rt.Instance("flow-leftover"); !ok {
		t.Error("the orphan was removed")
	}
	if got := r.d.fake.Janitors(); len(got) != 0 {
		t.Errorf("Reconcile ran the janitor: %+v", got)
	}
}

// bringUp brings the project up with the Warmed hook calling hook, and waits for the hook's end.
func bringUp(t *testing.T, r *rig, hook func(flowdproto.API)) {
	t.Helper()
	done := make(chan struct{})
	r.m.Warmed = func(api flowdproto.API) {
		defer close(done)
		hook(api)
	}
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the Warmed hook never ended")
	}
}

// With the janitor off (BACKEND_JANITOR_HOURS=0) a bring-up calls no janitor; on, it makes the releases call.
func TestJanitorHook_offAtZero(t *testing.T) {
	for every, want := range map[time.Duration]int{0: 0, time.Hour: 1} {
		r := newRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		r.m.JanitorEvery, r.m.JanitorDelay = every, time.Hour
		bringUp(t, r, r.m.GoJanitor(ctx))
		if got := r.d.fake.Janitors(); len(got) != want {
			t.Errorf("every %s: janitor calls %+v, want %d", every, got, want)
		}
		cancel()
		r.m.WaitJanitor()
	}
}

// WaitJanitor waits for a bring-up call in flight; after shutdown began the hook returns at once.
func TestWaitJanitor_waitsForTheBringUpCall(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.m.JanitorEvery, r.m.JanitorDelay = time.Hour, time.Hour
	hook := r.m.GoJanitor(ctx)
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	r.d.fake.OnJanitor = func(flowdproto.JanitorOptions) {
		close(entered)
		<-release
	}
	go hook(api)
	<-entered
	cancel()
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		r.m.WaitJanitor()
	}()
	select {
	case <-waited:
		t.Fatal("WaitJanitor returned with a bring-up call in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitJanitor never returned")
	}
	r.d.fake.OnJanitor = nil
	hook(api) // after shutdown: returns at once, no call
	if got := r.d.fake.Janitors(); len(got) != 1 {
		t.Errorf("janitor calls %+v", got)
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
	r.m.JanitorEvery, r.m.JanitorDelay = 10*time.Millisecond, time.Millisecond
	r.m.GoJanitor(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for len(r.d.fake.Janitors()) < 4 { // two passes of two calls
		if time.Now().After(deadline) {
			t.Fatalf("janitor calls %+v", r.d.fake.Janitors())
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	r.m.WaitJanitor()
}

// A pass that left a cache for later sets off a cache-only call every JanitorRetry until one leaves none; then only
// the full passes run.
func TestRunJanitor_retriesDeferredCaches(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	retries := 0
	r.d.fake.JanitorAnswer = func(o flowdproto.JanitorOptions) flowdproto.JanitorReport {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case !o.SkipReleases: // the releases call
			return flowdproto.JanitorReport{}
		case !o.SkipDocker: // the full pass's unlocked call
			return flowdproto.JanitorReport{CachesDeferred: []string{"go-mod"}}
		}
		if retries++; retries < 3 {
			return flowdproto.JanitorReport{CachesDeferred: []string{"go-mod"}}
		}
		return flowdproto.JanitorReport{CachesEmptied: []string{"go-mod"}}
	}
	r.m.JanitorEvery, r.m.JanitorDelay, r.m.JanitorRetry = time.Hour, time.Millisecond, 5*time.Millisecond
	r.m.JanitorCacheLimit = 1 << 30
	r.m.GoJanitor(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for len(r.d.fake.Janitors()) < 5 { // the pass's two calls, three retries
		if time.Now().After(deadline) {
			t.Fatalf("janitor calls %+v", r.d.fake.Janitors())
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // ten retry intervals: none may follow
	cancel()
	r.m.WaitJanitor()
	got := r.d.fake.Janitors()
	if len(got) != 5 {
		t.Fatalf("janitor calls %+v", got)
	}
	retry := flowdproto.JanitorOptions{SkipReleases: true, SkipDocker: true, CacheLimitBytes: 1 << 30}
	for i, o := range got[2:] {
		if o != retry {
			t.Errorf("retry %d: %+v, want %+v", i, o, retry)
		}
	}
}
