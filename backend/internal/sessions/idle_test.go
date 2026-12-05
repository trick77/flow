package sessions

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"testing"
	"time"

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
// an approval is stopped. Any other event pushes the clock.
func TestIdleStop_waitingIsNotActivity(t *testing.T) {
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

// RunIdle returns at once while the rule is off, and on ctx's end otherwise; GoIdle is held for WaitIdle.
func TestRunIdle_endsWithCtx(t *testing.T) {
	r, _ := idleRig(t)
	r.svc.IdleTick = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoIdle(ctx)
	time.Sleep(5 * time.Millisecond)
	cancel()
	r.svc.WaitIdle()
	r.svc.IdleStopAfter = 0
	r.svc.RunIdle(t.Context())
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
	r.svc.mu.Lock()
	pending := r.svc.scheduled[id]
	r.svc.mu.Unlock()
	if pending {
		t.Error("a stopped host still counts as scheduled")
	}
}

// After a Flow restart (nothing in memory) the last snapshot is read back from the log once; a host started after
// it has nothing scheduled.
func TestIdleStop_scheduleRecoveredFromLog(t *testing.T) {
	r, now := idleRig(t)
	kept, restarted := newSession(t, r), newSession(t, r)
	idlePass(t, r) // first sight
	r.svc.scheduled = nil
	// A restart: nothing in memory.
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
		t.Fatalf("recovered schedule: stopped %v, %v, unit %s", stopped, err, hostUnit(t, r, kept))
	}
	if _, err := r.svc.idleStopOne(ctx, keptAPI, kept); err != nil || reads != 1 {
		t.Errorf("log read %d times, want once (%v)", reads, err)
	}
	stopped, err = r.svc.idleStopOne(ctx, readBack{API: r.sb.api, log: []event.Event{scheduleEvent(t, 3, 1), resumed}},
		restarted)
	if err != nil || !stopped {
		t.Errorf("schedule before a host start: stopped %v, %v", stopped, err)
	}
}
