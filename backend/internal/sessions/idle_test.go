package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/store"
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

// A create still running after createPendingKeep (a long setup script) holds up no other session's idle stop, and is not
// taken for one cut off.
func TestIdle_runningCreate(t *testing.T) {
	r, now := idleRig(t)
	quiet := newSession(t, r)
	idlePass(t, r) // its clock starts
	entered, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	r.svc.ProjectReady = func(context.Context, flowdproto.API, string, bool) error {
		close(entered)
		<-proceed
		return nil
	}
	created := make(chan int, 1)
	go func() {
		created <- create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
			"message":{"clientId":"c1","text":"go"}}`).Code
	}()
	waittest.Done(t, "the create's setup", entered)
	*now = now.Add(2 * time.Hour)
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		r.svc.dropHalfMade(t.Context())
		if _, err := r.svc.IdleStop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	waittest.Done(t, "the idle pass", passed)
	if u := hostUnit(t, r, quiet); u != flowdproto.UnitInactive {
		t.Errorf("the quiet session's host is %s", u)
	}
	release()
	if code := waittest.Recv(t, "the create", created); code != 201 {
		t.Errorf("create: %d", code)
	}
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

// A turn at work keeps its host however long it logs nothing (a long tool call); a turn waiting on the owner does
// not.
func TestIdleStop_openTurn(t *testing.T) {
	r, now := idleRig(t)
	working, approval := newSession(t, r), newSession(t, r)
	for id, status := range map[string]string{working: "working", approval: "approval"} {
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status, TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
	}
	idlePass(t, r) // first sight
	*now = now.Add(75 * time.Minute)
	if n := idlePass(t, r); n != 1 {
		t.Errorf("stopped %d, want 1", n)
	}
	if u := hostUnit(t, r, working); u != flowdproto.UnitActive {
		t.Errorf("working turn's host %s", u)
	}
	if u := hostUnit(t, r, approval); u == flowdproto.UnitActive {
		t.Error("waiting session still runs")
	}
}

// A turn a sandbox stop cut off, whose close at the bring-up failed, is tried again every deadHostAfter, not every
// pass, until its host logged it lost.
func TestIdleStop_lostTurnTriedAgain(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	r.sb.api.Script = func(string) []event.EventDraft { return []event.EventDraft{flowdfake.Hold()} }
	c, err := event.NewCommand("m1", id, event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go",
		Origin: event.MessageOriginUser})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.sb.api.Command(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: st.LastSeq, Status: "working",
		TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	r.svc.turnCutOff(t.Context(), row(t, r, id))
	r.sb.api.KillUnit(id)
	api := breakAPI(r, flowdproto.ErrUnavailable, "EnsureSession")
	r.svc.CloseLostTurns(t.Context(), api)
	idlePass(t, r) // first sight
	*now = now.Add(deadHostAfter)
	for range 3 { // the one that tries, first sight again, one too early
		idlePass(t, r)
		*now = now.Add(time.Minute)
	}
	if n := api.calls["EnsureSession"]; n != 2 {
		t.Errorf("tried %d times, want at the bring-up and once since", n)
	}
	delete(api.fail, "EnsureSession")
	*now = now.Add(deadHostAfter)
	idlePass(t, r)
	lost := 0
	for _, e := range logOf(t, r, id) {
		var end event.TurnEnded
		if e.Kind == event.KindTurnEnded && json.Unmarshal(e.Data, &end) == nil && end.Outcome == event.TurnOutcomeLost {
			lost++
		}
	}
	if lost != 1 || hostUnit(t, r, id) == flowdproto.UnitActive {
		t.Errorf("turn logged lost %d times, host %s", lost, hostUnit(t, r, id))
	}
}

// A turn that started after the pass read the row keeps its host: the stop asks the row again under the session's lock.
func TestIdleStop_turnStartedSinceThePass(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	idlePass(t, r) // first sight
	*now = now.Add(75 * time.Minute)
	for _, step := range []struct {
		status string
		stops  bool
	}{{"working", false}, {"approval", true}} {
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: step.status, TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
		stopped, err := r.svc.stopper().idleStopOne(t.Context(), r.sb.api, id)
		if err != nil || stopped != step.stops {
			t.Fatalf("%s: stopped %v, %v, want %v", step.status, stopped, err, step.stops)
		}
		if u := hostUnit(t, r, id); (u != flowdproto.UnitActive) != step.stops {
			t.Errorf("%s: host %s", step.status, u)
		}
	}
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
	log []event.Event
}

func (b readBack) Events(ctx context.Context, id string, _ int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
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

// Session says the log goes on to where the test's rows are.
func (b readBack) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	st, err := b.API.Session(ctx, id)
	st.LastSeq = 100
	return st, err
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
	r.svc.state = nil // a restart: nothing in memory
	r.svc.mu.Unlock()
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if sum, ok := nextUpdate(t, updates, kept, waittest.HangGuard); !ok || !sum.Scheduled {
		t.Fatalf("recovered: published %v, %+v", ok, sum)
	}
	// The stopped host's follower may reach the sandbox after the kept one's recovery ended.
	waittest.For(t, "a stopped host recorded as having nothing scheduled", func() bool {
		_, known := r.svc.schedule(stopped)
		return known
	})
	if got := listScheduled(t, r); !got[kept] || got[stopped] {
		t.Errorf("list after the recovery: %v", got)
	}
	cancel()
	r.svc.recovering.Wait()
}

// A recovery read that fails keeps the host (its schedule stays unknown) and is tried again only after a backoff
// that doubles up to its bound.
func TestIdleStop_failedRecoveryBacksOff(t *testing.T) {
	r, now := idleRig(t)
	id := newSession(t, r)
	r.svc.mu.Lock()
	r.svc.state = nil
	r.svc.mu.Unlock()
	*now = now.Add(2 * time.Hour)
	reads := 0
	api := failingLog{API: r.sb.api, reads: &reads}
	pass := func() bool {
		t.Helper()
		stopped, err := r.svc.stopper().idleStopOne(t.Context(), api, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.recovering.Wait()
		return stopped
	}
	for i, step := range []struct {
		advance time.Duration
		reads   int
	}{{0, 1}, {0, 1}, {recoverRetryFirst, 2}, {recoverRetryFirst, 2}} {
		*now = now.Add(step.advance)
		if pass() || reads != step.reads {
			t.Fatalf("pass %d: reads %d, want %d", i, reads, step.reads)
		}
	}
	for range 10 {
		*now = now.Add(recoverRetryMax)
		pass()
	}
	r.svc.mu.Lock()
	wait := r.svc.state[id].recoverRetry.wait
	r.svc.mu.Unlock()
	if wait != recoverRetryMax || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Errorf("backoff %v, want bounded at %v; unit %s", wait, recoverRetryMax, hostUnit(t, r, id))
	}
}

// A create cut off before its first message, which nobody retries, is removed once createPendingKeep passed, with all
// Flow keeps of it in memory. One a pending target will retry stays, and so does one whose message did go out or whose
// owner ran a shell command in it.
func TestIdle_removesHalfMadeCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newBubbleRig(t)
		r.svc.Retry = time.Minute // flowd knows no log of two of them: their followers dial for the whole time
		scheduleRows(t, r, "sc1", "t1")
		db := r.svc.Store.(SQL).DB
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec(`UPDATE schedule_run_targets SET status = 'pending' WHERE id = 't1'`)
		exec(`INSERT INTO signal_targets (id, repo, project_id, status, created_at)
			VALUES ('g1', 'trick77/toolkit', 'p1', 'pending', ?)`, store.Format(time.Now()))
		target := "t1"
		cutOffCreate(t, r, "half", "c-1", nil)
		cutOffCreate(t, r, "waits", ScheduleClientID(target), &target)
		cutOffCreate(t, r, "signal", SignalClientID("g1"), nil)
		exec(`UPDATE sessions SET signal_target_id = 'g1' WHERE id = 'signal'`)
		cutOffCreate(t, r, "shell", "c-3", nil)
		sent := cutOffCreate(t, r, "sent", "c-2", nil)
		// The database stamps the wall clock, not the bubble's.
		exec(`UPDATE sessions SET created_at = ?`, store.Format(time.Now()))
		spec, err := r.svc.Spec(t.Context(), sent)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.sb.api.EnsureSession(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		// From the session that handed it over: a first message is not always the owner's.
		c, err := event.NewCommand("c-2", "sent", event.CmdMessageSend, event.MessageSend{MessageID: "c-2", Text: "go",
			Origin: event.MessageOriginHandoff, FromSession: "other"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.sb.api.Command(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			cancel()
			r.svc.WaitIdle()
			r.svc.WaitFollowers()
		}()
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		r.svc.GoIdle(ctx)
		there := func() map[string]bool {
			t.Helper()
			synctest.Wait()
			list, err := r.svc.Store.List(t.Context(), ListFilter{})
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]bool{}
			for _, se := range list {
				out[se.ID] = true
			}
			return out
		}
		if _, err := r.svc.Command(t.Context(), "shell", "sh-1", event.CmdShellRun,
			event.ShellRun{RunID: "sh-1", Command: "touch notes"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(createPendingKeep - time.Second)
		if got := there(); len(got) != 5 {
			t.Fatalf("before the time is up: %v", got)
		}
		time.Sleep(DefaultIdleTick)
		if got := there(); got["half"] || !got["waits"] || !got["signal"] || !got["sent"] || !got["shell"] {
			t.Fatalf("after it: %v, want waits, signal, sent and shell", got)
		}
		if row(t, r, "sent").CreatePending {
			t.Error("the mirrored first message left the create pending")
		}
		r.svc.mu.Lock()
		_, clock := r.svc.stopper().activeAt("half")
		sched, seq := r.svc.state["half"] != nil, r.svc.peekState("half").stoppedSeq
		if clock || sched || seq != 0 || r.svc.follows["half"] != nil || r.svc.worktreesUnsure["half"] {
			t.Errorf("left in memory: clock %v, scheduled %v, stoppedSeq %v, follower %v", clock, sched, seq,
				r.svc.follows["half"] != nil)
		}
		r.svc.mu.Unlock()
		exec(`UPDATE schedule_run_targets SET status = 'failed' WHERE id = 't1'`)
		exec(`UPDATE signal_targets SET status = 'failed' WHERE id = 'g1'`)
		time.Sleep(DefaultIdleTick)
		if got := there(); got["waits"] || got["signal"] {
			t.Errorf("one whose target is over stays: %v", got)
		}
	})
}

// What the row does not show yet keeps a half-made session: its first message in the log but not mirrored, or on its
// way to the host. One with neither goes.
func TestIdle_halfMadeKeptByUnmirroredMessage(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	cutOffCreate(t, r, "ahead", "c-1", nil)
	cutOffCreate(t, r, "sending", "c-2", nil)
	cutOffCreate(t, r, "half", "c-3", nil)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET created_at = ?`,
		store.Format(time.Now().Add(-createPendingKeep))); err != nil {
		t.Fatal(err)
	}
	e, err := event.New("ahead", event.KindMessageUser, time.Now(), event.UserMessage{MessageID: "c-1", Text: "go",
		Origin: event.MessageOriginUser})
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = 1
	r.sb.api.Seed("ahead", []event.Event{e}, 1)
	done := r.svc.markSending("sending")
	defer done()
	left := func() []string {
		t.Helper()
		r.svc.dropHalfMade(ctx)
		list, err := r.svc.Store.List(ctx, ListFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, se := range list {
			ids = append(ids, se.ID)
		}
		slices.Sort(ids)
		return ids
	}
	if got := left(); !slices.Equal(got, []string{"ahead", "sending"}) {
		t.Errorf("left %v, want ahead and sending", got)
	}
	done()
	if got := left(); !slices.Equal(got, []string{"ahead"}) {
		t.Errorf("left %v once nothing is on its way, want ahead", got)
	}
}

// RunIdle ends with ctx, the rule on or off (off it still sweeps); GoIdle is held for WaitIdle.
func TestRunIdle_endsWithCtx(t *testing.T) {
	r, _ := idleRig(t)
	r.svc.IdleTick = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoIdle(ctx)
	cancel()
	r.svc.WaitIdle()
	r.svc.IdleStopAfter = 0
	r.svc.RunIdle(ctx)
}
