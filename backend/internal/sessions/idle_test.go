package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// idleRig is a rig whose clock the test moves, with the idle stop on at an hour.
func idleRig(t *testing.T) (*rig, *time.Time) {
	t.Helper()
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	r.svc.IdleStopAfter = time.Hour
	return r, &now
}

func hostUnit(t *testing.T, r *rig, id string) flowdproto.UnitState {
	t.Helper()
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return st.Unit
}

func idlePass(t *testing.T, r *rig) int {
	t.Helper()
	n, err := r.svc.IdleStop(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A quiet session's host is stopped one period after it was first seen; one touched meanwhile keeps running.
func TestIdleStop_quietStoppedTouchedKept(t *testing.T) {
	r, now := idleRig(t)
	quiet, touched := newSession(t, r), newSession(t, r)
	if n := idlePass(t, r); n != 0 {
		t.Fatalf("first sight stopped %d", n)
	}
	*now = now.Add(40 * time.Minute)
	r.svc.Touch(touched)
	*now = now.Add(30 * time.Minute)
	if n := idlePass(t, r); n != 1 {
		t.Fatalf("stopped %d, want 1", n)
	}
	if u := hostUnit(t, r, quiet); u == flowdproto.UnitActive {
		t.Error("quiet host still runs")
	}
	if u := hostUnit(t, r, touched); u != flowdproto.UnitActive {
		t.Errorf("touched host %s", u)
	}
	// The next message resumes the stopped one.
	if _, err := r.svc.Command(t.Context(), quiet, "c1", event.CmdMessageSend, event.MessageSend{Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	if u := hostUnit(t, r, quiet); u != flowdproto.UnitActive {
		t.Errorf("resumed host %s", u)
	}
	*now = now.Add(59 * time.Minute)
	idlePass(t, r) // stops touched, quiet 89 min by now
	if u := hostUnit(t, r, quiet); u != flowdproto.UnitActive {
		t.Errorf("a host messaged 59 min ago stopped: %s", u)
	}
	if u := hostUnit(t, r, touched); u == flowdproto.UnitActive {
		t.Error("touched host still runs 89 min after its touch")
	}
}

// scripted streams a fixed list of events for every session, then ends.
type scripted struct {
	flowdproto.API
	evs []event.Event
}

func (s scripted) Events(context.Context, string, int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		for _, e := range s.evs {
			if !yield(e, nil) {
				return
			}
		}
	}
}

// Waiting on the owner (requests, their resolutions, status changes) is no activity: a session whose host waits for
// an approval is stopped. Neither is a schedule snapshot or a context window value. Any other event pushes the clock.
func TestIdleStop_waitingIsNotActivity(t *testing.T) {
	for _, k := range []event.EventKind{event.KindScheduleUpdated, event.KindContextUpdated} {
		if !slices.Contains(noActivity, k) {
			t.Errorf("%s counts as activity", k)
		}
	}
	r, now := idleRig(t)
	waiting, working := newSession(t, r), newSession(t, r)
	idlePass(t, r) // first sight
	*now = now.Add(time.Hour)
	ctx := t.Context()
	var waits []event.Event
	for i, k := range noActivity {
		waits = append(waits, event.Event{V: 1, Seq: int64(1000 + i), TS: *now, Kind: k})
	}
	for _, id := range []string{waiting, working} {
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		evs := slices.Clone(waits)
		if id == working {
			// No turn opened: the clock alone keeps it, not the open-turn rule.
			evs = append(evs, event.Event{V: 1, Seq: 2000, TS: *now, Kind: event.KindTurnEnded})
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: evs}, se, map[string]bool{}, map[string]toolInfo{})
	}
	if n := idlePass(t, r); n != 1 {
		t.Fatalf("stopped %d, want 1", n)
	}
	if hostUnit(t, r, waiting) == flowdproto.UnitActive || hostUnit(t, r, working) != flowdproto.UnitActive {
		t.Errorf("waiting %s, working %s", hostUnit(t, r, waiting), hostUnit(t, r, working))
	}
}

// A turn at work keeps its host however long it logs nothing (a long tool call); a turn waiting on the owner does
// not.
func TestIdleStop_openTurn(t *testing.T) {
	r, now := idleRig(t)
	working, approval, question, plan := newSession(t, r), newSession(t, r), newSession(t, r), newSession(t, r)
	for id, status := range map[string]string{working: "working", approval: "approval", question: "question",
		plan: "plan"} {
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status, TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
	}
	idlePass(t, r) // first sight
	*now = now.Add(75 * time.Minute)
	if n := idlePass(t, r); n != 3 {
		t.Errorf("stopped %d, want 3", n)
	}
	if u := hostUnit(t, r, working); u != flowdproto.UnitActive {
		t.Errorf("working turn's host %s", u)
	}
	for _, id := range []string{approval, question, plan} {
		if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
			t.Errorf("waiting session %s still runs", id)
		}
	}
}

// An archived session is left alone; a stopped sandbox is never started for the rule; 0 turns it off.
func TestIdleStop_skips(t *testing.T) {
	r, now := idleRig(t)
	archived := newSession(t, r)
	idlePass(t, r)
	if err := r.svc.Store.Archive(t.Context(), archived, true); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Hour)
	if n := idlePass(t, r); n != 0 || hostUnit(t, r, archived) != flowdproto.UnitActive {
		t.Errorf("archived: stopped %d, unit %s", n, hostUnit(t, r, archived))
	}

	r, now = idleRig(t)
	id := newSession(t, r)
	idlePass(t, r)
	*now = now.Add(2 * time.Hour)
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	if n := idlePass(t, r); n != 0 || r.sb.ensures.Load() != ensures {
		t.Errorf("cold sandbox: stopped %d, ensures %d -> %d", n, ensures, r.sb.ensures.Load())
	}
	// Being brought up (or not warm while it may run): no failure every pass, the next one looks again.
	r.sb.warmErr = fmt.Errorf("%w (being brought up)", sandboxes.ErrMayRun)
	if n, err := r.svc.IdleStop(t.Context()); n != 0 || err != nil {
		t.Errorf("sandbox being brought up: stopped %d, %v", n, err)
	}
	r.sb.warmErr = nil

	r.svc.IdleStopAfter = 0
	if n := idlePass(t, r); n != 0 || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Errorf("off: stopped %d, unit %s", n, hostUnit(t, r, id))
	}
	r.svc.IdleStopAfter = time.Hour
	if n := idlePass(t, r); n != 1 {
		t.Errorf("on again: stopped %d", n)
	}
}

// RunIdle ends with ctx, the rule on or off (off it still sweeps); GoIdle is held for WaitIdle.
func TestRunIdle_endsWithCtx(t *testing.T) {
	r, _ := idleRig(t)
	r.svc.IdleTick = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoIdle(ctx)
	time.Sleep(5 * time.Millisecond)
	cancel()
	r.svc.WaitIdle()
	r.svc.IdleStopAfter = 0
	r.svc.RunIdle(ctx)
}

// scheduleEvent is a schedule.updated with n items.
func scheduleEvent(t *testing.T, seq int64, n int) event.Event {
	t.Helper()
	items := []event.ScheduleItem{}
	for i := range n {
		items = append(items, event.ScheduleItem{ID: fmt.Sprint("c", i), Schedule: "*/5 * * * *", Prompt: "check",
			Recurring: true})
	}
	e, err := event.New("s", event.KindScheduleUpdated, time.Now(), event.ScheduleUpdated{Items: items})
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = seq
	return e
}

// readBack streams a fixed log, then stream.caught_up, then nothing until ctx ends: flowd's read-back.
type readBack struct {
	flowdproto.API
	log   []event.Event
	reads *int
}

func (b readBack) Events(ctx context.Context, id string, _ int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		if b.reads != nil {
			*b.reads++
		}
		for _, e := range b.log {
			if !yield(e, nil) {
				return
			}
		}
		e, _ := event.New(id, event.KindStreamCaughtUp, time.Now(), event.StreamCaughtUp{})
		if !yield(e, nil) {
			return
		}
		<-ctx.Done()
	}
}

// Work the agent scheduled keeps the host past the idle deadline; once the schedule is emptied the clock stops it.
// The snapshot itself does not push the clock.
func TestIdleStop_scheduledWorkKeepsHost(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	idlePass(t, r) // first sight
	ctx := t.Context()
	se, err := r.svc.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{scheduleEvent(t, 1000, 1)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	*now = now.Add(3 * time.Hour)
	if n := idlePass(t, r); n != 0 || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Fatalf("scheduled: stopped %d, unit %s", n, hostUnit(t, r, id))
	}
	se, _ = r.svc.Store.Get(ctx, id)
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{scheduleEvent(t, 1001, 0)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	if n := idlePass(t, r); n != 1 || hostUnit(t, r, id) == flowdproto.UnitActive {
		t.Errorf("emptied: stopped %d, unit %s", n, hostUnit(t, r, id))
	}
	// The stop ended the schedules with the host: nothing is held any more.
	if r.svc.isScheduled(id) {
		t.Error("a stopped host still counts as scheduled")
	}
}

// Running background tasks keep an active host while the session is quiet, up to backgroundKeep. The count dropping
// to 0 is activity: the session gets its own period from then on. A count never brought back to 0 keeps the host
// no longer than backgroundKeep.
func TestIdleStop_backgroundTasksKeepHost(t *testing.T) {
	r, now := idleRig(t)
	kept, stuck := newSession(t, r), newSession(t, r)
	idlePass(t, r) // first sight
	ctx := t.Context()
	mirrorCount := func(id string, seq int64, n int) {
		t.Helper()
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{backgroundEvent(t, seq, n)}}, se,
			map[string]bool{}, map[string]toolInfo{})
	}
	mirrorCount(kept, 1, 1)
	mirrorCount(stuck, 1, 1)
	*now = now.Add(3 * time.Hour)
	if n := idlePass(t, r); n != 0 || hostUnit(t, r, kept) != flowdproto.UnitActive ||
		hostUnit(t, r, stuck) != flowdproto.UnitActive {
		t.Fatalf("background tasks: stopped %d", n)
	}
	mirrorCount(kept, 2, 0)
	if n := idlePass(t, r); n != 0 || hostUnit(t, r, kept) != flowdproto.UnitActive {
		t.Fatalf("count just dropped: stopped %d, unit %s", n, hostUnit(t, r, kept))
	}
	*now = now.Add(r.svc.IdleStopAfter)
	if n := idlePass(t, r); n != 1 || hostUnit(t, r, kept) == flowdproto.UnitActive {
		t.Fatalf("none left: stopped %d, unit %s", n, hostUnit(t, r, kept))
	}
	*now = now.Add(backgroundKeep)
	if n := idlePass(t, r); n != 1 || hostUnit(t, r, stuck) == flowdproto.UnitActive {
		t.Errorf("past backgroundKeep: stopped %d, unit %s", n, hostUnit(t, r, stuck))
	}
}

// The count may rise between the pass's List and the re-read under the lock: idleStopOne keeps the host on the row it
// reads there, not on the list the pass skipped by.
func TestIdleStop_backgroundTasksRecheckedUnderLock(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	idlePass(t, r) // first sight
	ctx := t.Context()
	if _, known := r.svc.schedule(id); !known {
		t.Fatal("schedule not known: idleStopOne would leave before the re-check")
	}
	one := 1
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{Background: &one}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(3 * time.Hour)
	stopped, err := r.svc.idleStopOne(ctx, r.sb.api, id)
	if err != nil || stopped || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Errorf("rising count: stopped %v, %v, unit %s", stopped, err, hostUnit(t, r, id))
	}
}

// After a Flow restart (nothing in memory) the last snapshot is read back from the log once, beside the idle pass:
// the pass that finds it unknown leaves the host alone and never reads under the session's lock. A host started
// after the snapshot has nothing scheduled.
func TestIdleStop_scheduleRecoveredFromLog(t *testing.T) {
	r, now := idleRig(t)
	kept, restarted := newSession(t, r), newSession(t, r)
	idlePass(t, r) // first sight
	r.svc.mu.Lock()
	r.svc.scheduled = nil // a restart: nothing in memory
	r.svc.mu.Unlock()
	*now = now.Add(2 * time.Hour)
	ctx := t.Context()
	resumed, err := event.New(restarted, event.KindSessionResumed, *now,
		event.SessionResumed{Reason: event.ResumeReasonHostRestart})
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	keptAPI := readBack{API: r.sb.api, log: []event.Event{scheduleEvent(t, 5, 0), scheduleEvent(t, 9, 2)}, reads: &reads}
	stopped, err := r.svc.idleStopOne(ctx, keptAPI, kept)
	if err != nil || stopped || hostUnit(t, r, kept) != flowdproto.UnitActive {
		t.Fatalf("unknown schedule: stopped %v, %v, unit %s", stopped, err, hostUnit(t, r, kept))
	}
	r.svc.recovering.Wait()
	if reads != 1 {
		t.Fatalf("log read %d times, want once", reads)
	}
	stopped, err = r.svc.idleStopOne(ctx, keptAPI, kept)
	if err != nil || stopped || hostUnit(t, r, kept) != flowdproto.UnitActive {
		t.Fatalf("recovered schedule: stopped %v, %v, unit %s", stopped, err, hostUnit(t, r, kept))
	}
	r.svc.recovering.Wait()
	if reads != 1 {
		t.Errorf("log read %d times, want once", reads)
	}
	restartedAPI := readBack{API: r.sb.api, log: []event.Event{scheduleEvent(t, 3, 1), resumed}}
	if stopped, err := r.svc.idleStopOne(ctx, restartedAPI, restarted); err != nil || stopped {
		t.Fatalf("unknown schedule: stopped %v, %v", stopped, err)
	}
	r.svc.recovering.Wait()
	stopped, err = r.svc.idleStopOne(ctx, restartedAPI, restarted)
	if err != nil || !stopped {
		t.Errorf("schedule before a host start: stopped %v, %v", stopped, err)
	}
}

// failingLog fails every read of the log.
type failingLog struct {
	flowdproto.API
	reads *int
}

func (f failingLog) Events(context.Context, string, int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		*f.reads++
		yield(event.Event{}, fmt.Errorf("log unreadable"))
	}
}

// A recovery read that fails keeps the host (its schedule stays unknown) and is tried again only after a backoff
// that doubles up to its bound.
func TestIdleStop_failedRecoveryBacksOff(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	r.svc.mu.Lock()
	r.svc.scheduled = nil
	r.svc.mu.Unlock()
	*now = now.Add(2 * time.Hour)
	reads := 0
	api := failingLog{API: r.sb.api, reads: &reads}
	pass := func() bool {
		t.Helper()
		stopped, err := r.svc.idleStopOne(t.Context(), api, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.recovering.Wait()
		return stopped
	}
	if pass() || reads != 1 {
		t.Fatalf("first pass: reads %d", reads)
	}
	if pass() || reads != 1 {
		t.Fatalf("within the backoff: reads %d, want 1", reads)
	}
	*now = now.Add(recoverRetryFirst)
	if pass() || reads != 2 {
		t.Fatalf("after the backoff: reads %d, want 2", reads)
	}
	*now = now.Add(recoverRetryFirst)
	if pass() || reads != 2 {
		t.Fatalf("the backoff doubled: reads %d, want 2", reads)
	}
	for range 10 {
		*now = now.Add(recoverRetryMax)
		pass()
	}
	r.svc.mu.Lock()
	wait := r.svc.recoverRetry[id].wait
	r.svc.mu.Unlock()
	if wait != recoverRetryMax {
		t.Errorf("backoff %v, want bounded at %v", wait, recoverRetryMax)
	}
	if hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Error("a host with an unknown schedule was stopped")
	}
}

// A snapshot with items the mirror reads only after Flow stopped the host (it lags) is stale: the host and its
// schedules are gone. A new host's snapshot counts again.
func TestScheduled_staleSnapshotAfterStop(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	idlePass(t, r) // first sight
	ctx := t.Context()
	mirror := func(evs ...event.Event) {
		t.Helper()
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: evs}, se, map[string]bool{}, map[string]toolInfo{})
	}
	st, err := r.sb.api.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The host wrote a snapshot with items; Flow stops it before the mirror read it.
	written := scheduleEvent(t, st.LastSeq, 1)
	*now = now.Add(2 * time.Hour)
	if n := idlePass(t, r); n != 1 {
		t.Fatalf("stopped %d, want 1", n)
	}
	mirror(written)
	if se, err := r.svc.Store.Get(ctx, id); err != nil || se.LastSeq != written.Seq || written.Seq == 0 {
		t.Fatalf("the snapshot was not mirrored: row at %d, snapshot %d (%v)", se.LastSeq, written.Seq, err)
	}
	if r.svc.isScheduled(id) {
		t.Fatal("a snapshot of the stopped host counts as scheduled")
	}
	// The next host's snapshot counts.
	mirror(scheduleEvent(t, st.LastSeq+10, 1))
	if !r.svc.isScheduled(id) {
		t.Error("a new host's snapshot does not count")
	}
}

// A snapshot with items older than Claude's 30-day expiry counts as empty for the idle stop.
func TestIdleStop_expiredSnapshot(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	idlePass(t, r) // first sight
	ctx := t.Context()
	se, err := r.svc.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	snap := scheduleEvent(t, 1000, 1)
	snap.TS = *now
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{snap}}, se, map[string]bool{}, map[string]toolInfo{})
	*now = now.Add(scheduleExpiry - time.Minute)
	if n := idlePass(t, r); n != 0 {
		t.Fatalf("a snapshot within the expiry: stopped %d", n)
	}
	*now = now.Add(time.Minute)
	if n := idlePass(t, r); n != 1 {
		t.Errorf("an expired snapshot: stopped %d, want 1", n)
	}
}

// listScheduled is, per session id, the scheduled flag of the session list.
func listScheduled(t *testing.T, r *rig) map[string]bool {
	t.Helper()
	w := httptest.NewRecorder()
	(&API{Service: r.svc}).ListSessions(w, httptest.NewRequest("GET", "/api/sessions", nil))
	var list apitypes.SessionList
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, it := range list.Items {
		out[it.ID] = it.Scheduled
	}
	return out
}

// nextUpdate is the next session.updated of id on the app stream; ok false when none came within.
func nextUpdate(t *testing.T, updates <-chan apitypes.AppEvent, id string,
	within time.Duration) (apitypes.SessionSummary, bool) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case e := <-updates:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.SessionID == id && e.Session != nil {
				return *e.Session, true
			}
		case <-deadline:
			return apitypes.SessionSummary{}, false
		}
	}
}

// The session list carries the clock: a snapshot with items sets it, an empty one clears it, and each flip is
// published to the sidebar; a snapshot that changes nothing it shows publishes nothing.
func TestScheduled_listAndPublish(t *testing.T) {
	r := newRig(t)
	id, other := newSession(t, r), newSession(t, r)
	ctx := t.Context()
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	apply := func(e event.Event) {
		t.Helper()
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{e}}, se, map[string]bool{}, map[string]toolInfo{})
	}
	if got := listScheduled(t, r); got[id] || got[other] {
		t.Fatalf("before any snapshot: %v", got)
	}
	apply(scheduleEvent(t, 1000, 2))
	if sum, ok := nextUpdate(t, updates, id, time.Second); !ok || !sum.Scheduled {
		t.Fatalf("snapshot with items: published %v, %+v", ok, sum)
	}
	if got := listScheduled(t, r); !got[id] || got[other] {
		t.Errorf("list after a snapshot with items: %v", got)
	}
	apply(scheduleEvent(t, 1001, 1))
	if _, ok := nextUpdate(t, updates, id, 100*time.Millisecond); ok {
		t.Error("a snapshot that kept the clock published")
	}
	apply(scheduleEvent(t, 1002, 0))
	if sum, ok := nextUpdate(t, updates, id, time.Second); !ok || sum.Scheduled {
		t.Fatalf("empty snapshot: published %v, %+v", ok, sum)
	}
	if got := listScheduled(t, r); got[id] {
		t.Errorf("list after an empty snapshot: %v", got)
	}
}

// After a Flow restart the followers read every session's last snapshot back from the log once the sandbox runs,
// also one the row's last seq has passed (the mirror reads on from there), and publish the clock; a host that does
// not run has nothing scheduled.
func TestScheduled_recoveredAtStart(t *testing.T) {
	r := newRig(t)
	kept, stopped := newSession(t, r), newSession(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, id := range []string{kept, stopped} {
		if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 100}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.sb.api.StopSession(ctx, stopped, false); err != nil {
		t.Fatal(err)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: readBack{API: r.sb.api,
		log: []event.Event{scheduleEvent(t, 5, 0), scheduleEvent(t, 9, 2)}}}
	r.svc.mu.Lock()
	r.svc.scheduled = nil // a restart: nothing in memory
	r.svc.mu.Unlock()
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if sum, ok := nextUpdate(t, updates, kept, 5*time.Second); !ok || !sum.Scheduled {
		t.Fatalf("recovered: published %v, %+v", ok, sum)
	}
	// The stopped host's follower may reach the sandbox after the kept one's recovery ended.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, known := r.svc.schedule(stopped)
		if known {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a stopped host was not recorded as having nothing scheduled")
		}
		time.Sleep(time.Millisecond)
	}
	if got := listScheduled(t, r); !got[kept] || got[stopped] {
		t.Errorf("list after the recovery: %v", got)
	}
	cancel()
	r.svc.recovering.Wait()
}
