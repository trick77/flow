package sessions

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

func scheduleStart(target string) ScheduleStart {
	return ScheduleStart{TargetID: target, ProjectID: "p1", Title: "Nightly deps", Prompt: "Check the deps",
		Provider: "claude", Model: "m", Mode: "auto"}
}

// A schedule's session is the owner's create with every repository of the project, the schedule's name as its title
// and the target on its row; a second call for the target answers the same session and runs the prompt once. The
// sandbox is brought up for it (Ensure), as for any create.
func TestCreateForSchedule(t *testing.T) {
	r := newRig(t)
	// Nobody is there to start a stopped sandbox: the create must not go by the no-start path.
	r.sb.warmErr = sandboxes.ErrNotWarm
	// The title is the schedule's: the helper model is not asked for another.
	titles := &fakeTitler{title: "Helper title", ok: true}
	r.svc.Titles = titles
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	r.svc.titling.Wait()
	if n := titles.count(); n != 0 {
		t.Errorf("the helper model was asked for a title %d times", n)
	}
	if n := r.sb.ensures.Load(); n < 1 {
		t.Errorf("sandbox ensured %d times, want at least once", n)
	}
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	wts, _ := r.svc.Store.Worktrees(t.Context(), id)
	if se.Title != "Nightly deps" || se.TitleSource != "parent" || se.TitlePending || se.ScheduleTargetID == nil ||
		*se.ScheduleTargetID != "t1" || se.ClientID != "sched-t1" || se.Mode != "auto" || se.ParentID != nil ||
		len(wts) != 2 {
		t.Errorf("session %+v, %d worktrees", se, len(wts))
	}
	again, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil || again != id {
		t.Errorf("second create for the target = %q, %v; want %q", again, err, id)
	}
	n := 0
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindMessageUser {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the prompt ran %d times", n)
	}
	other, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t2"))
	if err != nil || other == id {
		t.Errorf("another target's session = %q, %v", other, err)
	}
}

// A create that fails leaves no session, and its error carries the code the target is failed with.
func TestCreateForSchedule_failure(t *testing.T) {
	r := newRig(t)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &failingEnsure{failingCommand: failingCommand{Fake: r.sb.api}}}
	_, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	failsWith(t, "failing host", err, apitypes.ErrorCodeSandboxUnavailable)
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("failed create left %d sessions", len(list))
	}
	in := scheduleStart("t2")
	in.Model = apitypes.Orchestrated
	_, err = r.svc.CreateForSchedule(t.Context(), in)
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Field != "model" {
		t.Errorf("a composition: %v, want invalid model", err)
	}
}

// CheckSettings refuses what a create refuses, and a composition; the effort is the one the session would run at.
func TestCheckSettings(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct{ provider, auth, model, effort, mode, field, want string }{
		{"claude", "", "opus", "", "auto", "", "default"},
		{"claude", "subscription_token", "opus", "high", "auto", "", "high"},
		{"opencode", "", "deepseek/deepseek-flash", "xhigh", "auto", "", "default"},
		{"nope", "", "opus", "", "auto", "provider", ""},
		{"claude", "nope", "opus", "", "auto", "claudeAuth", ""},
		{"claude", "", "", "", "auto", "model", ""},
		{"claude", "", apitypes.Orchestrated, "", "auto", "model", ""},
		{"claude", "", "opus", "nope", "auto", "effort", ""},
		{"claude", "", "opus", "", "nope", "mode", ""},
	} {
		effort, err := r.svc.CheckSettings(tc.provider, tc.auth, tc.model, tc.effort, tc.mode)
		var ae *apitypes.Error
		switch {
		case tc.field == "" && (err != nil || effort != tc.want):
			t.Errorf("%+v: %q, %v", tc, effort, err)
		case tc.field != "" && (!errors.As(err, &ae) || ae.Field != tc.field):
			t.Errorf("%+v: %v, want invalid %s", tc, err, tc.field)
		}
	}
}

// A run.report of a session a schedule started reaches ReportRun with the outcome and the sentence; its refusals
// come back as a code and a sentence for the agent. Any other session's is refused without asking, and so is an
// outcome that is neither of the two.
func TestControl_runReport(t *testing.T) {
	type report struct{ session, outcome, summary string }
	var mu sync.Mutex
	var got []report
	var answer error
	r, par := childRig(t, parentAuto, func(s *Service) {
		s.ReportRun = func(_ context.Context, sessionID, outcome, summary string) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, report{sessionID, outcome, summary})
			return answer
		}
	})
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	if sp, err := r.svc.Spec(t.Context(), row(t, r, id)); err != nil || !sp.ScheduleRun {
		t.Errorf("spec of a schedule's session: ScheduleRun %v, %v", sp.ScheduleRun, err)
	}
	if sp, err := r.svc.Spec(t.Context(), row(t, r, par)); err != nil || sp.ScheduleRun {
		t.Errorf("spec of the owner's session: ScheduleRun %v, %v", sp.ScheduleRun, err)
	}

	rep := ask(t, r, "r1", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "Bumped two deps."})
	if rep.Error != "" || string(rep.Data) != "{}" {
		t.Errorf("reply %+v %s", rep, rep.Data)
	}
	mu.Lock()
	if want := []report{{id, "changed", "Bumped two deps."}}; !slices.Equal(got, want) {
		t.Errorf("reported %+v, want %+v", got, want)
	}
	answer = ErrNoScheduleRun
	mu.Unlock()
	refused(t, ask(t, r, "r2", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeNothing, Summary: "x"}), apitypes.ErrorCodeConflict)
	mu.Lock()
	answer = errors.New("store down")
	mu.Unlock()
	refused(t, ask(t, r, "r3", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeNothing, Summary: "x"}), apitypes.ErrorCodeInternal)

	mu.Lock()
	calls := len(got)
	mu.Unlock()
	refused(t, ask(t, r, "r4", id, flowdproto.ControlRunReport, flowdproto.RunReport{Outcome: "done", Summary: "x"}),
		apitypes.ErrorCodeInvalidRequest)
	refused(t, ask(t, r, "r5", par, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "x"}), apitypes.ErrorCodeForbidden)
	refused(t, ask(t, r, "r6", "nope", flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "x"}), apitypes.ErrorCodeNotFound)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != calls {
		t.Errorf("a refused report reached ReportRun: %+v", got[calls:])
	}
}

// RunState tells of the sessions a session started what will start another turn of it: the ones not finished, and
// the finished ones whose report it has not had a turn for, sent or not.
func TestRunState_startedSessions(t *testing.T) {
	r, par := reportRows(t, "c1", "cut")
	st := r.svc.Store
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	mirror := func(id string, m Mirror) {
		t.Helper()
		if err := st.ApplyMirror(t.Context(), id, m); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, children, reports int) {
		t.Helper()
		got, err := r.svc.RunState(t.Context(), par)
		if err != nil || got.Children != children || got.Reports != reports {
			t.Fatalf("%s: %d children, %d reports, %v; want %d and %d", when, got.Children, got.Reports, err, children, reports)
		}
	}
	// A review session reports nothing, and a turn cut off by a sandbox stop is not reported by itself.
	if err := st.Create(t.Context(), Session{ID: "rev", ProjectID: "p1", ParentID: &par, Name: "rev", Provider: "claude",
		Model: "m", Mode: "auto", Branch: "b-rev", ReviewRole: "reviewer", Status: "working"}, nil); err != nil {
		t.Fatal(err)
	}
	mirror("rev", Mirror{LastSeq: 4, At: at.Add(time.Minute), Status: "done"})
	mirror("cut", Mirror{At: at.Add(time.Minute), Status: "failed"})
	// The parent ends its turn to wait for c1.
	mirror(par, Mirror{LastSeq: 5, At: at, Status: "done"})
	want("c1 works", 1, 0)
	mirror("c1", Mirror{LastSeq: 9, At: at.Add(time.Minute), Status: "done"})
	want("c1 done, not reported", 0, 1)
	if err := st.MarkReported(t.Context(), "c1", 9); err != nil {
		t.Fatal(err)
	}
	want("reported, the report's turn not mirrored yet", 0, 1)
	mirror(par, Mirror{LastSeq: 6, At: at.Add(2 * time.Minute), Status: "working"})
	mirror(par, Mirror{LastSeq: 8, At: at.Add(3 * time.Minute), Status: "done"})
	want("after the report's turn", 0, 0)
	// The parent messages c1 again: it works, and will report.
	mirror("c1", Mirror{LastSeq: 12, At: at.Add(4 * time.Minute), Status: "working"})
	want("c1 works again", 1, 0)
	// c1 asks the owner: the session waits for the owner through it, its own status says nothing of that.
	waiting := func(when string, want bool) {
		t.Helper()
		got, err := r.svc.RunState(t.Context(), par)
		if err != nil || got.ChildrenWaiting != want || got.Waiting {
			t.Fatalf("%s: children waiting %v, waiting %v, %v; want %v and false", when, got.ChildrenWaiting, got.Waiting, err, want)
		}
	}
	waiting("c1 works", false)
	mirror("c1", Mirror{LastSeq: 13, At: at.Add(5 * time.Minute), Status: "approval"})
	waiting("c1 asks", true)
	mirror("c1", Mirror{LastSeq: 14, At: at.Add(6 * time.Minute), Status: "working"})
	waiting("c1 answered", false)
	// A review session's request is its orchestrator's matter, as it is no started session by the count.
	mirror("rev", Mirror{LastSeq: 5, At: at.Add(7 * time.Minute), Status: "question"})
	waiting("a review session asks", false)
}

// After a restart of Flow nothing is known of a session's timers: RunState says so instead of "none", and
// RecoverScheduled has them read back from the log, or records none for a sandbox that does not run.
func TestRunState_timersUnknownUntilRecovered(t *testing.T) {
	r := newRig(t)
	timer, stopped := newSession(t, r), newSession(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		r.svc.recovering.Wait()
	}()
	for _, id := range []string{timer, stopped} {
		if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 100, Status: "done"}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id string) RunState {
		t.Helper()
		st, err := r.svc.RunState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := state(timer); !st.ScheduledKnown || st.Scheduled {
		t.Fatalf("a new session's timers: %+v", st)
	}
	r.svc.mu.Lock()
	r.svc.scheduled = nil // a restart: nothing in memory
	r.svc.mu.Unlock()
	if st := state(timer); st.ScheduledKnown || st.Scheduled {
		t.Fatalf("after the restart: known %v, scheduled %v", st.ScheduledKnown, st.Scheduled)
	}
	own := r.svc.Sandboxes
	r.svc.Sandboxes = &fakeSandboxesAPI{api: readBack{API: r.sb.api, log: []event.Event{scheduleEvent(t, 9, 2)}}}
	r.svc.RecoverScheduled(ctx, timer)
	waittest.For(t, "the timers read back", func() bool { return state(timer).ScheduledKnown })
	if st := state(timer); !st.Scheduled {
		t.Errorf("read back: %+v, want a timer pending", st)
	}
	// A sandbox that does not run has no host: known at once, with no read.
	r.svc.Sandboxes, r.sb.warmErr = own, sandboxes.ErrNotWarm
	r.svc.RecoverScheduled(ctx, stopped)
	if st := state(stopped); !st.ScheduledKnown || st.Scheduled {
		t.Errorf("stopped sandbox: %+v", st)
	}
	// An archived session's run is over whatever its agent scheduled.
	r.svc.mu.Lock()
	r.svc.scheduled = nil
	r.svc.mu.Unlock()
	if err := r.svc.Store.Archive(ctx, timer, false); err != nil {
		t.Fatal(err)
	}
	if st := state(timer); !st.Archived || !st.ScheduledKnown {
		t.Errorf("archived: %+v", st)
	}
}

// RunState is the row as mirrored, and MarkAllSeen clears unseen up to the log's end.
func TestRunStateAndMarkAllSeen(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the session done", func() bool {
		st, err := r.svc.RunState(t.Context(), id)
		return err == nil && st.Status == string(event.SessionStatusDone) && !st.TurnOpen
	})
	st, _ := r.svc.RunState(t.Context(), id)
	if st.Waiting || st.Archived || st.BackgroundTasks != 0 || st.StatusAt.IsZero() {
		t.Errorf("state %+v", st)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); !se.Unseen {
		t.Fatal("a finished turn left the session seen: nothing to mark")
	}
	if err := r.svc.MarkAllSeen(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.Unseen {
		t.Error("still unseen after MarkAllSeen")
	}
	if _, err := r.svc.RunState(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no session: %v", err)
	}
}

// A schedule's worker reads whether the session is the owner's by now: a message the owner sent after the schedule's
// prompt, steered or not, or a pin. The prompt itself and another session's message are no writing of the owner's.
func TestRunState_ownerWroteAndPinned(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	turnEnded := func(after int64) Session {
		t.Helper()
		waitRow(t, r, id, func(se Session) bool {
			return se.TurnEndSeq > after && se.TurnStartedAt == nil && se.Status == string(event.SessionStatusDone)
		})
		se, err := r.svc.Store.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return se
	}
	send := func(cmd string, origin event.MessageOrigin, from string) {
		t.Helper()
		if _, err := r.svc.Command(t.Context(), id, cmd, event.CmdMessageSend, event.MessageSend{MessageID: cmd,
			Text: "go on", Origin: origin, FromSession: from}); err != nil {
			t.Fatal(err)
		}
	}
	se := turnEnded(0)
	if st, _ := r.svc.RunState(t.Context(), id); st.OwnerWrote || st.Pinned {
		t.Fatalf("after the schedule's prompt alone: %+v", st)
	}
	send("peer-1", event.MessageOriginPeerSession, "other")
	se = turnEnded(se.TurnEndSeq)
	if st, _ := r.svc.RunState(t.Context(), id); st.OwnerWrote {
		t.Fatal("another session's message counts as the owner's")
	}
	send("m2", event.MessageOriginUser, "")
	turnEnded(se.TurnEndSeq)
	if st, _ := r.svc.RunState(t.Context(), id); !st.OwnerWrote || st.Pinned {
		t.Errorf("after the owner's message: %+v", st)
	}
	pinned := true
	if _, err := r.svc.Update(t.Context(), id, apitypes.SessionUpdate{}, Flags{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.svc.RunState(t.Context(), id); !st.Pinned {
		t.Error("a pinned session reads as not pinned")
	}
}

// wroteAtCommand is a flowd that notes, for every command it is sent, whether the session's row says by then that
// the owner wrote.
type wroteAtCommand struct {
	*flowdfake.Fake
	store Store

	mu    sync.Mutex
	wrote map[string]bool
}

func (f *wroteAtCommand) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	se, err := f.store.Get(ctx, c.Session)
	if err != nil {
		return flowdproto.CommandResult{}, err
	}
	f.mu.Lock()
	f.wrote[c.ID] = se.OwnerWrote
	f.mu.Unlock()
	return f.Fake.Command(ctx, c)
}

func (f *wroteAtCommand) at(cmd string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wrote[cmd]
}

// The owner's message is on the row before the host has it, not only once the follower mirrored it: an archive that
// takes the session's lock after the send sees it (ArchiveUnlessLossIf). The message the session was created with
// and another session's are none.
func TestCommand_ownerWroteBeforeTheHostHasTheMessage(t *testing.T) {
	r := newRig(t)
	api := &wroteAtCommand{Fake: r.sb.api, store: r.svc.Store, wrote: map[string]bool{}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	send := func(cmd string, origin event.MessageOrigin, from string) {
		t.Helper()
		if _, err := r.svc.Command(t.Context(), id, cmd, event.CmdMessageSend, event.MessageSend{MessageID: cmd,
			Text: "go on", Origin: origin, FromSession: from}); err != nil {
			t.Fatal(err)
		}
	}
	send("peer-1", event.MessageOriginPeerSession, "other")
	if api.at(ScheduleClientID("t1")) || api.at("peer-1") || row(t, r, id).OwnerWrote {
		t.Fatalf("the schedule's prompt or another session's message counts as the owner's: %+v", api.wrote)
	}
	send("m2", event.MessageOriginUser, "")
	if !api.at("m2") {
		t.Error("the host had the owner's message before the row said that the owner wrote")
	}
}

// doneScheduleSession is a schedule's session whose first turn ended.
func doneScheduleSession(t *testing.T, r *rig) string {
	t.Helper()
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool {
		return se.TurnStartedAt == nil && se.Status == string(event.SessionStatusDone)
	})
	return id
}

// lockWaited waits until someone waits for the session's lock, which the test holds.
func lockWaited(t *testing.T, r *rig, id string) {
	t.Helper()
	waittest.For(t, "the session's lock is waited for", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.locks[id].users == 2
	})
}

// ArchiveUnlessLossIf asks its caller with the session's lock held, of the session as it is then: what happened
// while the archive waited for the lock (a host start for the owner's message holds it) decides. A no leaves the
// session as it is, its host running; a yes archives it.
func TestArchiveUnlessLossIf_asksUnderTheLock(t *testing.T) {
	r := newRig(t)
	id := doneScheduleSession(t, r)
	unpinned := func(st RunState) bool { return !st.Pinned && !st.OwnerWrote }
	unlock := r.svc.Lock(id)
	done := make(chan error, 1)
	go func() { done <- r.svc.ArchiveUnlessLossIf(t.Context(), id, unpinned) }()
	lockWaited(t, r, id)
	pinned := true
	if err := r.svc.Store.Update(t.Context(), id, Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := waittest.Recv(t, "the archive's answer", done); !errors.Is(err, ErrKept) {
		t.Fatalf("archive of a session pinned while it waited: %v, want ErrKept", err)
	}
	if row(t, r, id).ArchivedAt != nil || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Errorf("a kept session: archived %v, host %s", row(t, r, id).ArchivedAt, hostUnit(t, r, id))
	}
	pinned = false
	if err := r.svc.Store.Update(t.Context(), id, Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.ArchiveUnlessLossIf(t.Context(), id, unpinned); err != nil || row(t, r, id).ArchivedAt == nil {
		t.Errorf("archive of a session nothing keeps: %v, archived %v", err, row(t, r, id).ArchivedAt)
	}
	if err := r.svc.ArchiveUnlessLossIf(t.Context(), id, func(RunState) bool { return false }); err != nil {
		t.Errorf("archive of an archived session: %v", err)
	}
	failsWith(t, "no session", r.svc.ArchiveUnlessLossIf(t.Context(), "nope", unpinned), apitypes.ErrorCodeNotFound)
}

// The pin of a schedule's session waits for an archive under way, and then answers that the session is archived:
// a pin never lands on a session a later run is putting away.
func TestUpdate_pinOfAScheduleSessionWaitsForItsLock(t *testing.T) {
	r := newRig(t)
	id := doneScheduleSession(t, r)
	unlock := r.svc.Lock(id)
	done := make(chan error, 1)
	go func() {
		pinned := true
		_, err := r.svc.Update(t.Context(), id, apitypes.SessionUpdate{}, Flags{Pinned: &pinned})
		done <- err
	}()
	lockWaited(t, r, id)
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	unlock()
	failsWith(t, "pin", waittest.Recv(t, "the pin's answer", done), apitypes.ErrorCodeSessionArchived)
	if row(t, r, id).Pinned {
		t.Error("an archived session was pinned")
	}
}

// errStoreDown is a store error that is none of the store's own answers.
var errStoreDown = errors.New("store down")

// faultStore is the store with a chosen call failing or the row changing under the caller, as a busy database or an
// earlier write of another request does between a read and the write that follows it.
type faultStore struct {
	Store
	// getErr fails the Get with that number of the wrapper's calls (0: every one).
	getErr error
	getAt  int
	// updateErr is Update's answer instead of the row's write.
	updateErr error
	// onGet runs before the Get with that number of the wrapper's calls.
	onGet func(call int)

	mu    sync.Mutex
	gets  int
	wrote int
}

func (f *faultStore) Get(ctx context.Context, id string) (Session, error) {
	f.mu.Lock()
	f.gets++
	call := f.gets
	f.mu.Unlock()
	if f.onGet != nil {
		f.onGet(call)
	}
	if f.getErr != nil && (f.getAt == 0 || f.getAt == call) {
		return Session{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func (f *faultStore) Update(ctx context.Context, id string, p Patch) error {
	f.mu.Lock()
	f.wrote++
	f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	return f.Store.Update(ctx, id, p)
}

// SettleIf asks may with the session's lock held: a yes sets it aside and announces it, a no keeps it as it is. A
// busy session is refused as Update refuses it, whatever may says; a pinned one may says no to stays pinned.
func TestSettleIf(t *testing.T) {
	r := newRig(t)
	t.Run("yes", func(t *testing.T) {
		id := newSession(t, r)
		updates, unsub, _ := r.hub.Subscribe("")
		defer unsub()
		asked := false
		if err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true }); err != nil {
			t.Fatal(err)
		}
		if !asked || !settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v", asked, settledRow(t, r, id))
		}
		if got := updatesOf(updates, id); len(got) != 1 || !got[0].Settled {
			t.Errorf("session.updated %+v", got)
		}
	})
	t.Run("no", func(t *testing.T) {
		id := newSession(t, r)
		updates, unsub, _ := r.hub.Subscribe("")
		defer unsub()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return false })
		if !errors.Is(err, ErrKept) || !asked || settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v, err %v; want ErrKept and the row untouched", asked,
				settledRow(t, r, id), err)
		}
		if got := updatesOf(updates, id); len(got) != 0 {
			t.Errorf("a kept session was announced: %+v", got)
		}
	})
	t.Run("busy", func(t *testing.T) {
		id := newSession(t, r)
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "working"}); err != nil {
			t.Fatal(err)
		}
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { return true })
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeConflict || ae.Field != "settled" {
			t.Errorf("busy session: %v, want conflict (field settled)", err)
		}
		if settledRow(t, r, id) {
			t.Error("a busy session was set aside")
		}
	})
	t.Run("pinned", func(t *testing.T) {
		id := newSession(t, r)
		pinned := true
		if err := r.svc.Store.Update(t.Context(), id, Patch{Pinned: &pinned}); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.SettleIf(t.Context(), id, func(st RunState) bool { return !st.Pinned }); !errors.Is(err, ErrKept) {
			t.Errorf("pinned session: %v, want ErrKept", err)
		}
		if se := row(t, r, id); !se.Pinned || se.SettledAt != nil {
			t.Errorf("pinned session %+v, want it pinned and not set aside", se)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		asked := false
		err := r.svc.SettleIf(t.Context(), "nope", func(RunState) bool { asked = true; return true })
		failsWith(t, "no session", err, apitypes.ErrorCodeNotFound)
		if asked {
			t.Error("may was asked about a session that is not there")
		}
	})
	t.Run("archived", func(t *testing.T) {
		id := newSession(t, r)
		if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
			t.Fatal(err)
		}
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		failsWith(t, "archived session", err, apitypes.ErrorCodeSessionArchived)
		if asked || settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v; want an archived session left as it is", asked, settledRow(t, r, id))
		}
	})
	t.Run("child", func(t *testing.T) {
		parent := newSession(t, r)
		child := parent + "-child"
		if err := r.svc.Store.Create(t.Context(), Session{ID: child, ProjectID: "p1", ParentID: &parent, Name: child,
			Provider: "claude", Model: "m", Mode: "auto", Branch: "b-" + child}, nil); err != nil {
			t.Fatal(err)
		}
		asked := false
		err := r.svc.SettleIf(t.Context(), child, func(RunState) bool { asked = true; return true })
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeConflict || ae.Field != "settled" {
			t.Errorf("a started session: %v, want conflict (field settled)", err)
		}
		if asked || settledRow(t, r, child) {
			t.Errorf("may asked %v, settled %v; want a started session left as it is", asked, settledRow(t, r, child))
		}
	})
	t.Run("read fails", func(t *testing.T) {
		id := newSession(t, r)
		store := &faultStore{Store: r.svc.Store, getErr: errStoreDown, getAt: 1}
		r.svc.Store = store
		defer func() { r.svc.Store = store.Store }()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		if !errors.Is(err, errStoreDown) || asked {
			t.Errorf("a failed read: %v, may asked %v; want the store's error and no question", err, asked)
		}
		if settledRow(t, r, id) {
			t.Error("a session whose read failed was set aside")
		}
	})
	t.Run("write fails", func(t *testing.T) {
		id := newSession(t, r)
		store := &faultStore{Store: r.svc.Store, updateErr: errStoreDown}
		r.svc.Store = store
		defer func() { r.svc.Store = store.Store }()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		if !errors.Is(err, errStoreDown) || !asked || store.wrote != 1 {
			t.Errorf("a failed write: %v, may asked %v, %d writes; want the store's error", err, asked, store.wrote)
		}
		if settledRow(t, r, id) {
			t.Error("a session whose write failed was set aside")
		}
	})
	// A settle looks at the session twice: once for the owner's reading, once under the lock. A row that is gone or
	// archived in between is answered as the first read would have answered it.
	t.Run("gone before the lock", func(t *testing.T) {
		id := newSession(t, r)
		store := &faultStore{Store: r.svc.Store}
		store.onGet = func(call int) {
			if call == 2 {
				if err := store.Delete(t.Context(), id); err != nil {
					t.Error(err)
				}
			}
		}
		r.svc.Store = store
		defer func() { r.svc.Store = store.Store }()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		failsWith(t, "gone before the lock", err, apitypes.ErrorCodeNotFound)
		if asked {
			t.Error("may was asked about a session gone before the lock")
		}
	})
	t.Run("archived before the lock", func(t *testing.T) {
		id := newSession(t, r)
		store := &faultStore{Store: r.svc.Store}
		store.onGet = func(call int) {
			if call == 2 {
				if err := store.Archive(t.Context(), id, false); err != nil {
					t.Error(err)
				}
			}
		}
		r.svc.Store = store
		defer func() { r.svc.Store = store.Store }()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		failsWith(t, "archived before the lock", err, apitypes.ErrorCodeSessionArchived)
		if asked || settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v; want an archived session left as it is", asked, settledRow(t, r, id))
		}
	})
	t.Run("read under the lock fails", func(t *testing.T) {
		id := newSession(t, r)
		store := &faultStore{Store: r.svc.Store, getErr: errStoreDown, getAt: 2}
		r.svc.Store = store
		defer func() { r.svc.Store = store.Store }()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true })
		if !errors.Is(err, errStoreDown) || asked {
			t.Errorf("a failed read under the lock: %v, may asked %v", err, asked)
		}
		if settledRow(t, r, id) {
			t.Error("a session whose second read failed was set aside")
		}
	})
	t.Run("gone at the write", func(t *testing.T) {
		id := newSession(t, r)
		store := r.svc.Store
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool {
			asked = true
			if err := store.Delete(t.Context(), id); err != nil {
				t.Error(err)
			}
			return true
		})
		failsWith(t, "gone at the write", err, apitypes.ErrorCodeNotFound)
		if !asked {
			t.Error("may was not asked")
		}
		if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrNotFound) {
			t.Errorf("the session gone at the write is there: %v", err)
		}
	})
}

// A schedule's session set aside at its turn's end stays set aside once that end is marked seen: the mirror brings a
// set-aside session back only for an unseen turn end the owner has not seen.
func TestSettleIf_seenTurnEndKeepsItSetAside(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, Status: "done", TurnEnded: true,
		Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if !settledRow(t, r, id) {
		t.Fatal("not set aside")
	}
	if err := r.svc.MarkAllSeen(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	// The same turn end mirrored again, as a follower reads the log again: seen already, it leaves the session aside.
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, TurnEnded: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, id); se.SettledAt == nil || se.Unseen {
		t.Errorf("after the seen turn end mirrored again: settled %v, unseen %v", se.SettledAt, se.Unseen)
	}
}
