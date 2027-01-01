package sandboxes

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/store"
)

// changes counts the app events the rig's Changed saw.
func changes(r *rig) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// runFrom is the harness set an auto-update run records before it starts.
func runFrom() map[string]string {
	return map[string]string{harness.Claude: "2.0.0", harness.OpenCode: "1.0.0"}
}

// storedRunFrom is the row's auto_update_run_from: the versions a run records before it starts (no Sandbox field
// reads them; FinishAutoUpdate moves them to the notice).
func storedRunFrom(t *testing.T, r *rig) map[string]string {
	t.Helper()
	var s string
	if err := r.db.QueryRowContext(t.Context(), `SELECT auto_update_run_from FROM sandboxes ORDER BY created_at, id LIMIT 1`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if s != "" {
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

// wantFrom is runFrom as the API lists it, in harness.IDs order.
func wantFrom() []apitypes.HarnessVersion {
	return []apitypes.HarnessVersion{{ID: harness.Claude, Version: "2.0.0"},
		{ID: harness.OpenCode, Version: "1.0.0"}}
}

// failingCreate is the fake runtime with Create refused while it is on; with only set just that instance's, and the
// Rename to it too: the replacement is made, the bring-up after the drop fails. attempts counts every Create asked for.
type failingCreate struct {
	sandbox.Runtime
	only     string
	on       atomic.Bool
	attempts atomic.Int32
}

func (f *failingCreate) Create(ctx context.Context, s sandbox.Spec) error {
	f.attempts.Add(1)
	if f.on.Load() && (f.only == "" || f.only == s.Name) {
		return errors.New("fake: create refused")
	}
	return f.Runtime.Create(ctx, s)
}

func (f *failingCreate) Rename(ctx context.Context, from, to string) error {
	if f.on.Load() && f.only == to {
		return errors.New("fake: rename refused")
	}
	return f.Runtime.Rename(ctx, from, to)
}

// gatedCreate is the fake runtime whose Create of the instance named gate waits for the test's release, as does the
// Rename to it: with InstanceName a bring-up in flight the test holds (an auto-update mid-rebuild), with
// NextInstanceName the replacement made ahead.
type gatedCreate struct {
	sandbox.Runtime
	gate    string
	started chan struct{}
	release chan struct{}
}

func newGatedCreate(rt sandbox.Runtime, gate string) *gatedCreate {
	return &gatedCreate{Runtime: rt, gate: gate, started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *gatedCreate) wait(ctx context.Context, name string) error {
	if name != g.gate {
		return nil
	}
	select {
	case g.started <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (g *gatedCreate) Create(ctx context.Context, s sandbox.Spec) error {
	if err := g.wait(ctx, s.Name); err != nil {
		return err
	}
	return g.Runtime.Create(ctx, s)
}

func (g *gatedCreate) Rename(ctx context.Context, from, to string) error {
	if err := g.wait(ctx, to); err != nil {
		return err
	}
	return g.Runtime.Rename(ctx, from, to)
}

// switches turns the auto-update hooks on or off.
func switches(r *rig, on, quiet bool) {
	r.m.AutoUpdateOn = func(context.Context) bool { return on }
	r.m.Quiet = func(context.Context) bool { return quiet }
}

// failingDelete is the fake runtime with a delete that refuses: the drop keeps the old instance.
type failingDelete struct{ sandbox.Runtime }

func (failingDelete) Delete(context.Context, string) error { return errors.New("fake: delete refused") }

// The store methods write the run and notice columns; Finish is a no-op without a run.
func TestAutoUpdate_store(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	s := r.m.Store
	sb := Sandbox{ID: store.NewID(), Instance: InstanceName, State: StateSetup}
	if err := s.Put(ctx, sb); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	if err := s.FinishAutoUpdate(ctx, sb.ID, at); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx); got.AutoUpdateRunning || got.AutoUpdateAt != nil {
		t.Errorf("Finish without a run changed the row: %+v", got)
	}
	if err := s.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx)
	if !got.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) || got.AutoUpdateRunCreated {
		t.Errorf("SetAutoUpdateRun: %+v", got)
	}
	if err := s.SetAutoUpdateRunCreated(ctx, sb.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx); !got.AutoUpdateRunCreated {
		t.Error("SetAutoUpdateRunCreated: not recorded")
	}
	if err := s.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx); got.AutoUpdateRunCreated {
		t.Error("a new run kept the created mark")
	}
	if err := s.FinishAutoUpdate(ctx, sb.ID, at); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(ctx)
	if got.AutoUpdateRunning || len(storedRunFrom(t, r)) != 0 || got.AutoUpdateRunCreated || got.AutoUpdateAt == nil ||
		!got.AutoUpdateAt.Equal(at) || !maps.Equal(got.AutoUpdateFrom, runFrom()) {
		t.Errorf("Finish: %+v", got)
	}
	if err := s.ClearAutoUpdateRun(ctx, sb.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx); got.AutoUpdateRunning || len(storedRunFrom(t, r)) != 0 ||
		got.AutoUpdateAt == nil {
		t.Errorf("Clear with a notice went on to the notice: %+v", got)
	}
	cleared, err := s.MarkAutoUpdateSeen(ctx, sb.ID, at)
	if err != nil || !cleared {
		t.Errorf("MarkAutoUpdateSeen = %t, %v", cleared, err)
	}
	if got, _ := s.Get(ctx); got.AutoUpdateAt != nil || len(got.AutoUpdateFrom) != 0 {
		t.Errorf("seen did not clear the notice: %+v", got)
	}
}

// A drop that fails keeps the old instance: the run is reset at once, so no warm on it can report an update.
func TestAutoUpdate_failedDropResetsTheRun(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	r.m.Runtime = failingDelete{Runtime: r.rt}
	if err := r.m.Rebuild(ctx); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Fatalf("rebuild with a delete that fails: %v", err)
	}
	after, _ := r.m.Store.Get(ctx)
	if after.AutoUpdateRunning || len(storedRunFrom(t, r)) != 0 {
		t.Errorf("run after a failed drop: %+v", after)
	}
	if d := r.m.Describe(ctx); d.AutoUpdate != nil {
		t.Errorf("notice after a failed drop: %+v", d.AutoUpdate)
	}
}

// A row that turns warm on a kept instance has no update to report: the run is reset without a notice.
func TestAutoUpdate_keptInstanceHasNoNotice(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	r.m.Forget()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if r.rt.Starts != starts {
		t.Error("the sandbox was started again")
	}
	after, _ := r.m.Store.Get(ctx)
	if after.AutoUpdateRunning || len(storedRunFrom(t, r)) != 0 {
		t.Errorf("run after a warm on the kept instance: %+v", after)
	}
	if d := r.m.Describe(ctx); d.AutoUpdate != nil {
		t.Errorf("notice without an update: %+v", d.AutoUpdate)
	}
}

// Seen clears the notice only at its own at: a wrong one changes nothing and is no error, the run under way is
// never touched, and a cleared one tells the change.
func TestAutoUpdate_seen(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.FinishAutoUpdate(ctx, sb.ID, at); err != nil {
		t.Fatal(err)
	}
	before := changes(r)
	if err := r.m.MarkAutoUpdateSeen(ctx, at.Add(time.Minute)); err != nil {
		t.Fatalf("a mismatch is no error: %v", err)
	}
	after, _ := r.m.Store.Get(ctx)
	if after.AutoUpdateAt == nil || !after.AutoUpdateAt.Equal(at) {
		t.Errorf("a wrong at cleared the notice: %+v", after.AutoUpdateAt)
	}
	if changes(r) != before {
		t.Error("a wrong at told a change")
	}
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	before = changes(r)
	if err := r.m.MarkAutoUpdateSeen(ctx, at); err != nil {
		t.Fatal(err)
	}
	after, _ = r.m.Store.Get(ctx)
	if after.AutoUpdateAt != nil || len(after.AutoUpdateFrom) != 0 {
		t.Errorf("notice after a matching seen: %+v", after)
	}
	if !after.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) {
		t.Errorf("the run was touched: %+v", after)
	}
	if changes(r) != before+1 {
		t.Errorf("changes = %d, want one more", changes(r)-before)
	}
}

// A Put of a row read before the owner marked the notice seen never brings it back, and never wipes a run: the
// upsert writes no run or notice column.
func TestAutoUpdate_stalePut(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.FinishAutoUpdate(ctx, sb.ID, at); err != nil {
		t.Fatal(err)
	}
	stale, _ := r.m.Store.Get(ctx) // read before the seen below
	if err := r.m.MarkAutoUpdateSeen(ctx, at); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.Put(ctx, stale); err != nil {
		t.Fatal(err)
	}
	after, _ := r.m.Store.Get(ctx)
	if after.AutoUpdateAt != nil {
		t.Errorf("a stale Put brought the notice back: %+v", after)
	}
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.Put(ctx, stale); err != nil {
		t.Fatal(err)
	}
	after, _ = r.m.Store.Get(ctx)
	if !after.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) {
		t.Errorf("a stale Put wiped the run: %+v", after)
	}
}

// At Flow's start a run left by an operation cut off is reset when its instance still stands; one whose instance
// is gone stays and reports the update from the next bring-up.
func TestAutoUpdate_reconcile(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := r.m.Store.Get(ctx)
	if after.AutoUpdateRunning {
		t.Error("a cut-off run whose instance stands was kept")
	}
	if err := r.rt.Stop(ctx, InstanceName, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.rt.Delete(ctx, InstanceName); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ = r.m.Store.Get(ctx)
	if !after.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) {
		t.Errorf("a run whose instance is gone was reset: %+v", after)
	}
}

// The seen route's body: bad JSON is 400, the matching at clears the notice.
func TestAutoUpdateSeenAPI(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	a := &API{Manager: r.m}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/sandbox/auto-update/seen", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.MarkSandboxUpdateSeen(w, req)
		return w
	}
	if w := post("{"); w.Code != 400 {
		t.Errorf("bad JSON: %d %s", w.Code, w.Body)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.FinishAutoUpdate(ctx, sb.ID, at); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(apitypes.SandboxUpdateSeen{At: at})
	if err != nil {
		t.Fatal(err)
	}
	w := post(string(body))
	var seen apitypes.Sandbox
	if err := json.Unmarshal(w.Body.Bytes(), &seen); w.Code != 200 || err != nil {
		t.Fatalf("seen: %d %s", w.Code, w.Body)
	}
	if seen.AutoUpdate != nil {
		t.Errorf("notice after a matching seen: %+v", seen.AutoUpdate)
	}
}

// autoWarm brings the rig's sandbox up and answers the starts so far.
func autoWarm(t *testing.T, r *rig) int {
	t.Helper()
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r.rt.Starts
}

// A pass rebuilds nothing unless the owner's switch is on, the sandbox is warm, the moment is good and its base
// image is stale: the instance stands as it is and no run is recorded.
func TestAutoUpdatePass_rebuildsOnlyWhenTheMomentIsGood(t *testing.T) {
	ctx := t.Context()
	nothing := func(t *testing.T, r *rig, starts int) {
		t.Helper()
		r.m.AutoUpdatePass(ctx)
		if r.rt.Starts != starts {
			t.Error("the sandbox was brought up again")
		}
		sb, err := r.m.Store.Get(ctx)
		if err != nil || sb.AutoUpdateRunning || sb.AutoUpdateAt != nil {
			t.Errorf("row %+v, %v", sb, err)
		}
	}
	t.Run("not stale", func(t *testing.T) {
		r := newRig(t)
		starts := autoWarm(t, r)
		switches(r, true, true)
		nothing(t, r, starts)
	})
	t.Run("switch off", func(t *testing.T) {
		r := newRig(t)
		starts := autoWarm(t, r)
		r.rt.SetImageStale(true, nil)
		switches(r, false, true)
		nothing(t, r, starts)
	})
	t.Run("not quiet", func(t *testing.T) {
		r := newRig(t)
		starts := autoWarm(t, r)
		r.rt.SetImageStale(true, nil)
		switches(r, true, false)
		nothing(t, r, starts)
	})
	t.Run("stopped", func(t *testing.T) {
		r := newRig(t)
		ctx := t.Context()
		if _, err := r.m.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		if err := r.m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		starts := r.rt.Starts
		r.rt.SetImageStale(true, nil)
		switches(r, true, true)
		nothing(t, r, starts)
		if in, _ := r.rt.Instance(InstanceName); in.Status != sandbox.StatusStopped {
			t.Error("the stopped sandbox was started")
		}
	})
}

// A pass rebuilds when the moment is good: the run is recorded with the harness versions before it and the warm
// bring-up leaves the notice. Quiet is asked under the sandbox's lock.
func TestAutoUpdatePass_rebuilds(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	sb.Harnesses = runFrom()
	if err := r.m.Store.Put(ctx, sb); err != nil {
		t.Fatal(err)
	}
	gated := newGatedCreate(r.rt, InstanceName)
	r.m.Runtime = gated
	r.rt.SetImageStale(true, nil)
	took := false
	r.m.AutoUpdateOn = func(context.Context) bool { return true }
	r.m.Quiet = func(context.Context) bool {
		if unlock, err := r.m.tryLock(); err == nil {
			unlock()
			took = true
		}
		return true
	}
	r.m.AutoUpdatePass(ctx)
	<-gated.started // the bring-up after the drop is in flight
	if took {
		t.Error("Quiet was asked without the sandbox's lock")
	}
	got, _ := r.m.Store.Get(ctx)
	if !got.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) {
		t.Fatalf("run after the pass: %+v", got)
	}
	close(gated.release)
	waitIdle(t, r.m)
	d, _ := r.m.Lookup(ctx)
	if d.State != apitypes.SandboxStateWarm || d.AutoUpdate == nil {
		t.Fatalf("after the rebuild: %+v", d)
	}
	if !slices.Equal(d.AutoUpdate.From, wantFrom()) {
		t.Errorf("from = %+v, want %+v", d.AutoUpdate.From, wantFrom())
	}
	got, _ = r.m.Store.Get(ctx)
	if got.AutoUpdateRunning || got.AutoUpdateAt == nil {
		t.Errorf("run not finished: %+v", got)
	}
}

// stoppingDelete is a runtime whose Delete of the sandbox's instance sees Flow's shutdown begin.
type stoppingDelete struct {
	*failingCreate
	stop context.CancelFunc
}

func (s stoppingDelete) Delete(ctx context.Context, name string) error {
	if name == InstanceName {
		s.stop()
	}
	return s.failingCreate.Delete(ctx, name)
}

// A rebuild whose drop ends during Flow's shutdown begins no bring-up: it would run on for minutes past the
// database's close.
func TestRebuild_noBringUpOnceFlowStops(t *testing.T) {
	r := newRig(t)
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	base, stop := context.WithCancel(t.Context())
	defer stop()
	r.m.Base = base
	rt := stoppingDelete{failingCreate: &failingCreate{Runtime: r.rt}, stop: stop}
	r.m.Runtime = rt
	if err := r.m.Rebuild(base); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if base.Err() == nil {
		t.Fatal("the rebuild deleted no instance")
	}
	if n := rt.attempts.Load(); n != 0 {
		t.Errorf("%d instances made after the shutdown began", n)
	}
}

// The replacement is made while the sandbox runs on with its lock free; a moment no longer good afterwards leaves it
// for a later pass, which takes it without a create of its own.
func TestAutoUpdatePass_replacementAhead(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	starts := autoWarm(t, r)
	gated := newGatedCreate(r.rt, NextInstanceName)
	counted := &failingCreate{Runtime: gated}
	r.m.Runtime = counted
	r.rt.SetImageStale(true, nil)
	var quiet atomic.Bool
	quiet.Store(true)
	r.m.AutoUpdateOn = func(context.Context) bool { return true }
	r.m.Quiet = func(context.Context) bool { return quiet.Load() }
	done := make(chan struct{})
	go func() { defer close(done); r.m.AutoUpdatePass(ctx) }()
	<-gated.started
	if _, err := r.m.Warm(ctx); err != nil {
		t.Errorf("the sandbox while its replacement is made: %v", err)
	}
	if r.m.Busy() {
		t.Error("busy while the replacement is made")
	}
	quiet.Store(false) // a turn began meanwhile
	close(gated.release)
	<-done
	if in, ok := r.rt.Instance(NextInstanceName); !ok || in.NIC.Address.IsValid() || in.Status != sandbox.StatusStopped {
		t.Fatalf("replacement %+v, %t", in, ok)
	}
	if got, _ := r.m.Store.Get(ctx); r.rt.Starts != starts || got.State != StateWarm || got.AutoUpdateRunning {
		t.Fatalf("dropped under a turn: starts %d, row %+v", r.rt.Starts, got)
	}
	quiet.Store(true)
	r.m.AutoUpdatePass(ctx)
	waitIdle(t, r.m)
	if n := counted.attempts.Load(); n != 1 {
		t.Errorf("%d creates, want the replacement's alone", n)
	}
	in, _ := r.rt.Instance(InstanceName)
	if in.Status != sandbox.StatusRunning || in.NIC.Address.Addr() != r.m.Address || in.Limits.MemoryBytes == 0 {
		t.Errorf("sandbox after the swap: %+v", in)
	}
	if _, ok := r.rt.Instance(NextInstanceName); ok {
		t.Error("the replacement is still there")
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm || d.AutoUpdate == nil {
		t.Errorf("after the update: %+v", d)
	}
}

// A replacement of an image that is no longer the current one is made again, never taken; one from before Flow's
// restart too, its create may have been cut off.
func TestAutoUpdatePass_replacementMadeAgain(t *testing.T) {
	for _, c := range []struct {
		name  string
		known nextState
		stale bool
	}{{"image moved on", nextReady, true}, {"from before a restart", nextUnknown, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			ctx := t.Context()
			autoWarm(t, r)
			old := sandbox.Spec{Name: NextInstanceName, Image: "old"}
			if !c.stale {
				r.rt.SetImageStale(true, nil)
			}
			if err := r.rt.Create(ctx, old); err != nil {
				t.Fatal(err)
			}
			if c.stale {
				r.rt.SetImageStale(true, nil)
			}
			r.m.setNext(c.known)
			switches(r, true, true)
			r.m.AutoUpdatePass(ctx)
			waitIdle(t, r.m)
			if in, _ := r.rt.Instance(InstanceName); in.Spec.Image != r.m.Image || in.Status != sandbox.StatusRunning {
				t.Errorf("sandbox %+v", in)
			}
		})
	}
}

// lateCreate is a runtime whose create of the replacement reports an error and ends well all the same.
type lateCreate struct{ sandbox.Runtime }

func (l lateCreate) Create(ctx context.Context, s sandbox.Spec) error {
	err := l.Runtime.Create(ctx, s)
	if s.Name == NextInstanceName {
		return errors.New("fake: connection lost")
	}
	return err
}

// A replacement whose create ended after it was given up is deleted by a later pass, also when an earlier update
// left none.
func TestAutoUpdatePass_replacementGivenUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	autoWarm(t, r)
	r.m.setNext(nextNone)
	r.m.Runtime = lateCreate{r.rt}
	r.rt.SetImageStale(true, nil)
	switches(r, true, true)
	r.m.AutoUpdatePass(ctx)
	waitIdle(t, r.m)
	if _, ok := r.rt.Instance(NextInstanceName); !ok {
		t.Fatal("no replacement left over to test with")
	}
	r.rt.SetImageStale(false, nil)
	r.m.AutoUpdatePass(ctx)
	if _, ok := r.rt.Instance(NextInstanceName); ok {
		t.Error("the given-up replacement stays")
	}
}

// Without a replacement the running sandbox stays as it is, no update recorded; a later pass that gets one updates it.
func TestAutoUpdatePass_noReplacementKeepsTheSandbox(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	autoWarm(t, r)
	fc := &failingCreate{Runtime: r.rt}
	fc.on.Store(true)
	r.m.Runtime = fc
	r.rt.SetImageStale(true, nil)
	switches(r, true, true)
	starts := r.rt.Starts
	r.m.AutoUpdatePass(ctx)
	waitIdle(t, r.m)
	in, ok := r.rt.Instance(InstanceName)
	sb, _ := r.m.Store.Get(ctx)
	if !ok || in.Status != sandbox.StatusRunning || sb.State != StateWarm || sb.AutoUpdateRunning {
		t.Fatalf("after %d refused creates: instance there %t, %+v", fc.attempts.Load(), ok, sb)
	}
	fc.on.Store(false)
	r.m.AutoUpdatePass(ctx)
	waitIdle(t, r.m)
	if sb, _ := r.m.Store.Get(ctx); sb.State != StateWarm || r.rt.Starts != starts+1 {
		t.Errorf("after a pass with a replacement: %d starts, want %d; %+v", r.rt.Starts, starts+1, sb)
	}
}

// A rebuild by hand takes no replacement whose image moved on, and a pass that finds the sandbox current deletes it.
func TestAutoUpdatePass_replacementLeftOver(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	autoWarm(t, r)
	if err := r.rt.Create(ctx, sandbox.Spec{Name: NextInstanceName, Image: "old"}); err != nil {
		t.Fatal(err)
	}
	r.m.setNext(nextReady)
	r.rt.SetImageStale(true, nil)
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	if in, _ := r.rt.Instance(InstanceName); in.Spec.Image != r.m.Image {
		t.Errorf("rebuild took the old replacement: %+v", in)
	}
	switches(r, true, true)
	starts := r.rt.Starts
	r.m.AutoUpdatePass(ctx)
	if _, ok := r.rt.Instance(NextInstanceName); ok || r.rt.Starts != starts {
		t.Errorf("left over %t, starts %d, want none and %d", ok, r.rt.Starts, starts)
	}
}

// A bring-up that fails after the drop keeps the run and the pass makes no second attempt (the row is failed): the
// notice comes with the next warm bring-up.
func TestAutoUpdatePass_failedBringUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	sb.Harnesses = runFrom()
	if err := r.m.Store.Put(ctx, sb); err != nil {
		t.Fatal(err)
	}
	fc := &failingCreate{Runtime: r.rt, only: InstanceName}
	fc.on.Store(true)
	r.m.Runtime = fc
	r.rt.SetImageStale(true, nil)
	switches(r, true, true)
	r.m.AutoUpdatePass(ctx)
	waitIdle(t, r.m)
	got, _ := r.m.Store.Get(ctx)
	if !got.AutoUpdateRunning || !maps.Equal(storedRunFrom(t, r), runFrom()) {
		t.Fatalf("run after a failed bring-up: %+v", got)
	}
	if d := r.m.Describe(ctx); d.AutoUpdate != nil {
		t.Errorf("notice without an update: %+v", d.AutoUpdate)
	}
	attempts := fc.attempts.Load()
	r.m.AutoUpdatePass(ctx)
	if fc.attempts.Load() != attempts {
		t.Error("a second attempt on a failed row")
	}
	fc.on.Store(false)
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if d := r.m.Describe(ctx); d.AutoUpdate == nil {
		t.Error("no notice after the update completed")
	}
	got, _ = r.m.Store.Get(ctx)
	if got.AutoUpdateRunning {
		t.Error("run not reset after the notice")
	}
}

// A second run while the notice is unseen keeps its from (the whole jump) and moves at: the notice is there
// throughout.
func TestAutoUpdatePass_unseenNoticeStays(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	at1 := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, map[string]string{harness.Claude: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.FinishAutoUpdate(ctx, sb.ID, at1); err != nil {
		t.Fatal(err)
	}
	sb.Harnesses = runFrom()
	if err := r.m.Store.Put(ctx, sb); err != nil {
		t.Fatal(err)
	}
	gated := newGatedCreate(r.rt, InstanceName)
	r.m.Runtime = gated
	r.rt.SetImageStale(true, nil)
	switches(r, true, true)
	r.m.AutoUpdatePass(ctx)
	<-gated.started
	if d := r.m.Describe(ctx); d.AutoUpdate == nil || !d.AutoUpdate.At.Equal(at1) {
		t.Fatalf("notice during the second run: %+v", d.AutoUpdate)
	}
	close(gated.release)
	waitIdle(t, r.m)
	d := r.m.Describe(ctx)
	if d.AutoUpdate == nil || !d.AutoUpdate.At.After(at1) {
		t.Fatalf("notice after the second run: %+v", d.AutoUpdate)
	}
	want := []apitypes.HarnessVersion{{ID: harness.Claude, Version: "1.0.0"}}
	if !slices.Equal(d.AutoUpdate.From, want) {
		t.Errorf("from = %+v, want %+v", d.AutoUpdate.From, want)
	}
}

// deadHello is flowd that never answers Hello right: a bring-up fails past the create.
type deadHello struct{ flowdproto.API }

func (deadHello) Hello(context.Context) (flowdproto.Hello, error) {
	return flowdproto.Hello{}, flowdproto.ErrProtocol
}

// deadDialer dials the flowd that never answers.
type deadDialer struct{ api flowdproto.API }

func (d deadDialer) Dial(flowdproto.Endpoint) flowdproto.API { return d.api }

// Only a base image comparison of this pass may trigger a rebuild: an answer kept from before would drop the
// instance under a runtime that is briefly unreachable, and the failed drop settles a healthy sandbox failed.
func TestAutoUpdatePass_failedComparison(t *testing.T) {
	for _, stale := range []bool{false, true} {
		r := newRig(t)
		ctx := t.Context()
		starts := autoWarm(t, r)
		// Stale, recorded by a comparison that read.
		r.rt.SetImageStale(true, nil)
		r.m.refreshImage(ctx, InstanceName, r.m.Log)
		switches(r, true, true)
		r.rt.SetImageStale(stale, errors.New("incus away"))
		r.m.AutoUpdatePass(ctx)
		got, _ := r.m.Store.Get(ctx)
		if got.State != StateWarm || got.AutoUpdateRunning || got.AutoUpdateAt != nil {
			t.Errorf("stale %t read with an error: row %+v", stale, got)
		}
		if r.rt.Starts != starts {
			t.Errorf("stale %t read with an error: the sandbox was brought up again", stale)
		}
	}
}

// An operation that begins while the pass waits for the sandbox's lock stops it: nothing is dropped under it (a
// project's setup holds no sandbox lock and is missed by the busy look before the wait).
func TestAutoUpdatePass_busyWhileItWaitsForTheLock(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	starts := autoWarm(t, r)
	r.rt.SetImageStale(true, nil)
	r.m.prepareNext(ctx) // ready, or the pass would make it first and look at the moment a second time
	// The pass waits for the lock the test holds; were it to give up, nothing would be rebuilt either.
	r.m.LockWait = waittest.HangGuard
	past := make(chan struct{})
	r.m.AutoUpdateOn = func(context.Context) bool {
		close(past) // past the pass's own busy look: it runs before this hook
		return true
	}
	r.m.Quiet = func(context.Context) bool { return true }
	held := r.m.lock()
	done := make(chan struct{})
	go func() { defer close(done); r.m.AutoUpdatePass(ctx) }()
	<-past
	op := r.m.beginOp() // a project's setup: busy, but it holds no sandbox lock
	held()
	<-done
	op.end()
	got, _ := r.m.Store.Get(ctx)
	if got.State != StateWarm || got.AutoUpdateRunning || r.rt.Starts != starts {
		t.Errorf("row %+v, starts %d, want no rebuild under the operation", got, r.rt.Starts)
	}
}

// A bring-up that fails past its create still reports the update at the next warm one: the row remembers the
// instance made for the run (auto_update_run_created), so the retry's warm end is the run's end.
func TestAutoUpdate_createdInstanceSurvivesAFailedBringUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	r.m.Dialer = deadDialer{api: deadHello{API: r.d.fake}}
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r.m)
	got, _ := r.m.Store.Get(ctx)
	if !got.AutoUpdateRunning || !got.AutoUpdateRunCreated {
		t.Fatalf("run after the failed bring-up: %+v", got)
	}
	if d := r.m.Describe(ctx); d.AutoUpdate != nil {
		t.Errorf("notice before the warm one: %+v", d.AutoUpdate)
	}
	r.m.Dialer = r.d
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	d := r.m.Describe(ctx)
	if d.AutoUpdate == nil || !slices.Equal(d.AutoUpdate.From, wantFrom()) {
		t.Errorf("notice at the warm bring-up: %+v", d.AutoUpdate)
	}
	got, _ = r.m.Store.Get(ctx)
	if got.AutoUpdateRunning || got.AutoUpdateRunCreated {
		t.Errorf("run not finished: %+v", got)
	}
}

// Reconcile keeps a cut-off run whose instance was made for it: the instance is the new image's and the next warm
// bring-up reports the update.
func TestAutoUpdate_reconcileKeepsACreatedRun(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if err := r.m.Store.SetAutoUpdateRun(ctx, sb.ID, runFrom()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Store.SetAutoUpdateRunCreated(ctx, sb.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := r.m.Store.Get(ctx)
	if !got.AutoUpdateRunning || !got.AutoUpdateRunCreated {
		t.Errorf("a created run was reset although its instance stands: %+v", got)
	}
}
