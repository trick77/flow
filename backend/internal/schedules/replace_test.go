package schedules

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sessions"
)

// again starts another run of the schedule, by hand, and answers it with its sessions started.
func (r *workerRig) again(scheduleID string) Run {
	r.t.Helper()
	if _, err := r.svc.RunNow(r.t.Context(), scheduleID); err != nil {
		r.t.Fatal(err)
	}
	r.pass()
	runs := r.runs(scheduleID)
	return runs[len(runs)-1]
}

// finish ends the target's session with the report outcome ("": none) and has a pass end the target: the target as
// it ended.
func (r *workerRig) finish(tg Target, outcome string) Target {
	r.t.Helper()
	if outcome != "" {
		r.report(tg, outcome, "Said in a sentence.")
	}
	r.endQuiet(tg, "done")
	r.pass()
	return target(r.t, r.st, tg.ID)
}

// first is the schedule's first run, started by a pass at its slot, and its target of p1 ended as changed.
func (r *workerRig) first(scheduleID string) Target {
	r.t.Helper()
	r.pass()
	return r.finish(r.of(r.runs(scheduleID)[0], "p1"), OutcomeChanged)
}

func (r *workerRig) archivedSessions() []string {
	r.fs.mu.Lock()
	defer r.fs.mu.Unlock()
	return slices.Clone(r.fs.archived)
}

func (r *workerRig) archiveCalls() int {
	r.fs.mu.Lock()
	defer r.fs.mu.Unlock()
	return r.fs.archiveCalls
}

// A run that ends with a session the owner is shown archives the session the run before left in that project, and
// marks it seen; nobody is told of that. The run history keeps the old target, its session archived. The newest
// session stays, whatever it ended as, until a later run replaces it in turn.
func TestReplace_aKeptRunArchivesTheOneBefore(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	if got := r.archivedSessions(); len(got) != 0 || one.Replacement != "" {
		t.Fatalf("a first run archived %v, replacement %q", got, one.Replacement)
	}
	r.sent()
	two := r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) || !slices.Contains(r.fs.seen, *one.SessionID) {
		t.Fatalf("archived %v, seen %v, want %s replaced", got, r.fs.seen, *one.SessionID)
	}
	if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone || got.Status != StatusChanged {
		t.Errorf("replaced target %+v", got)
	}
	if two.Replacement != "" {
		t.Errorf("the newest target's replacement is %q", two.Replacement)
	}
	if n := r.sent(); len(n) != 1 || n[0].URL != "/session/"+*two.SessionID {
		t.Errorf("notes %+v, want the second run's only", n)
	}
	runs, err := r.svc.Runs(t.Context(), "sc1", 0)
	if err != nil || len(runs) != 2 || !runs[1].Targets[0].SessionArchived || runs[0].Targets[0].SessionArchived {
		t.Errorf("run history %+v, %v: want the first run's session archived, the second's not", runs, err)
	}
	// An unreported and a failed run are shown too: each replaces the one before it, once.
	three := r.finish(r.of(r.again("sc1"), "p1"), "")
	if three.Status != StatusUnreported || !slices.Equal(r.archivedSessions(), []string{*one.SessionID, *two.SessionID}) {
		t.Fatalf("after an unreported run: %s, archived %v", three.Status, r.archivedSessions())
	}
	four := r.of(r.again("sc1"), "p1")
	r.end(four, "failed")
	r.pass()
	want := []string{*one.SessionID, *two.SessionID, *three.SessionID}
	if got := r.archivedSessions(); !slices.Equal(got, want) || r.archiveCalls() != 3 {
		t.Errorf("after a failed run: archived %v in %d calls, want %v in 3", got, r.archiveCalls(), want)
	}
	r.pass()
	if r.archiveCalls() != 3 {
		t.Errorf("a later pass archived again: %d calls", r.archiveCalls())
	}
}

// The session's end as the sessions tell it (the fast path) replaces as the reconcile does, without a pass.
func TestReplace_atTheSessionsEnd(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	two := r.of(r.again("sc1"), "p1")
	r.end(two, "done")
	if owned := r.svc.SessionEnded(t.Context(), *two.SessionID, false, ""); !owned {
		t.Fatal("the done note is not the schedule's")
	}
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) {
		t.Errorf("archived %v, want %s", got, *one.SessionID)
	}
}

// A nothing run has nothing to show: it leaves the session of the run before, whose result may be unread. The next
// run that is shown replaces it then.
func TestReplace_nothingReplacesNothing(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	two := r.finish(r.of(r.again("sc1"), "p1"), OutcomeNothing)
	if got := r.archivedSessions(); !slices.Equal(got, []string{*two.SessionID}) {
		t.Fatalf("archived %v, want the nothing run's own session only", got)
	}
	if got := target(t, r.st, one.ID); got.Replacement != "" {
		t.Errorf("replacement %q after a nothing run", got.Replacement)
	}
	r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	if got := r.archivedSessions(); !slices.Equal(got, []string{*two.SessionID, *one.SessionID}) {
		t.Errorf("archived %v, want the first run's session after the third run", got)
	}
}

// A session that is the owner's by now stays: one the owner wrote in or pinned, one that works or waits again, one
// whose started sessions are at work. It is not asked to be archived, and no later run tries again.
func TestReplace_theOwnersSessionStays(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*sessions.RunState)
	}{
		{"the owner wrote", func(st *sessions.RunState) { st.OwnerWrote = true }},
		{"pinned", func(st *sessions.RunState) { st.Pinned = true }},
		{"a turn runs", func(st *sessions.RunState) { st.Status, st.TurnOpen = "working", true }},
		{"a message waits for its turn", func(st *sessions.RunState) { st.Status = "queued" }},
		{"waits for the owner", func(st *sessions.RunState) { st.Status, st.Waiting = "question", true }},
		{"started sessions at work", func(st *sessions.RunState) { st.Children = 1 }},
		{"a background task runs", func(st *sessions.RunState) { st.BackgroundTasks = 1 }},
		{"a timer of the agent's is pending", func(st *sessions.RunState) { st.Scheduled = true }},
		{"a started session's report is to come", func(st *sessions.RunState) { st.Reports = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			one := r.first("sc1")
			r.fs.set(*one.SessionID, tc.set)
			r.fs.seen = nil // the second run's own session is settled and seen; its replacement is not
			r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
			if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone {
				t.Fatalf("replacement %q, want it settled", got.Replacement)
			}
			if r.archiveCalls() != 0 || slices.Contains(r.fs.seen, *one.SessionID) {
				t.Errorf("%d archive calls, seen %v", r.archiveCalls(), r.fs.seen)
			}
			// The owner's reason is gone by the next run: that one replaces the second run's session only.
			r.fs.set(*one.SessionID, func(st *sessions.RunState) {
				*st = sessions.RunState{Status: "done", ScheduledKnown: true, ScheduleTargetID: st.ScheduleTargetID}
			})
			two := r.of(r.runs("sc1")[1], "p1")
			r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
			if got := r.archivedSessions(); !slices.Equal(got, []string{*two.SessionID}) {
				t.Errorf("archived %v, want %s only", got, *two.SessionID)
			}
		})
	}
}

// The worker's read of a session and its archive are apart: the archive waits for the session's lock, which a host
// start for the owner's message holds. What the session has become by then decides, so a message sent or a pin set
// just as the next run ends keeps the session.
func TestReplace_decidedAsTheArchiveHasTheLock(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*sessions.RunState)
		want string
	}{
		{"the owner wrote", func(st *sessions.RunState) { st.OwnerWrote = true }, ReplaceDone},
		{"pinned", func(st *sessions.RunState) { st.Pinned = true }, ReplaceDone},
		{"timers not known any more", func(st *sessions.RunState) { st.ScheduledKnown = false }, ReplacePending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			one := r.first("sc1")
			r.fs.seen = nil // the second run's own session is settled and seen; its replacement is not
			r.fs.archiving = func(id string) {
				if id == *one.SessionID {
					r.fs.set(id, tc.set)
				}
			}
			r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
			if got := r.archivedSessions(); len(got) != 0 || slices.Contains(r.fs.seen, *one.SessionID) {
				t.Errorf("archived %v, seen %v, want the session kept", got, r.fs.seen)
			}
			if got := target(t, r.st, one.ID); got.Replacement != tc.want || got.ArchiveTries != 0 || r.archiveCalls() != 1 {
				t.Errorf("target %+v after %d archive calls, want replacement %q and no try counted", got,
					r.archiveCalls(), tc.want)
			}
		})
	}
}

// After a start of Flow the agent's timers are not known until they were read back: the session is not archived
// while one may be pending, the read is asked for, and the pass after it decides.
func TestReplace_waitsForTheTimersToBeKnown(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.ScheduledKnown = false })
	r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	r.pass()
	if got := target(t, r.st, one.ID); got.Replacement != ReplacePending || got.ArchiveTries != 0 || r.archiveCalls() != 0 {
		t.Fatalf("timers unknown: %+v, %d archive calls", got, r.archiveCalls())
	}
	if !slices.Contains(r.fs.recovered, *one.SessionID) {
		t.Errorf("recovered %v, want the timers of %s read", r.fs.recovered, *one.SessionID)
	}
	r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.ScheduledKnown = true })
	r.pass()
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) {
		t.Errorf("archived %v, want %s once its timers are known", got, *one.SessionID)
	}
}

// Work that would be lost keeps the session, unseen as it was; one try, no note.
func TestReplace_workWouldBeLost(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	r.sent()
	r.fs.seen = nil // the second run's own session is settled and seen; its replacement is not
	r.fs.archiveErrOf = map[string]error{*one.SessionID: lost(true)}
	r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	r.pass()
	if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone || got.Status != StatusChanged || got.ArchiveTries != 0 {
		t.Errorf("target %+v", got)
	}
	if r.archiveCalls() != 1 || len(r.archivedSessions()) != 0 || slices.Contains(r.fs.seen, *one.SessionID) {
		t.Errorf("%d archive calls, archived %v, seen %v", r.archiveCalls(), r.archivedSessions(), r.fs.seen)
	}
	if n := r.sent(); len(n) != 1 {
		t.Errorf("%d notes, want the second run's only", len(n))
	}
}

// A sandbox that cannot be asked now: the archive is tried again pass by pass, and works once it can. After
// maxArchiveTries the session stays, quietly: the target keeps its status and nobody is told.
func TestReplace_retries(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"sandbox stopped", lost(false)},
		{"sandbox unreachable", apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "dial")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			one := r.first("sc1")
			r.sent()
			r.fs.archiveErrOf = map[string]error{*one.SessionID: tc.err}
			r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged) // try 1 at the target's end
			r.pass()                                             // try 2
			if got := target(t, r.st, one.ID); got.Replacement != ReplacePending || got.ArchiveTries != 2 {
				t.Fatalf("after two tries: %+v", got)
			}
			r.fs.archiveErrOf = nil
			r.pass()
			if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone {
				t.Errorf("after the try that worked: %+v", got)
			}
			if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) || r.archiveCalls() != 3 {
				t.Errorf("archived %v in %d calls", got, r.archiveCalls())
			}
			if n := r.sent(); len(n) != 1 {
				t.Errorf("%d notes, want the second run's only", len(n))
			}
		})
	}
	t.Run("gives up", func(t *testing.T) {
		r := newWorkerRig(t)
		addSchedule(t, r.st, "sc1", "p1")
		one := r.first("sc1")
		r.sent()
		r.fs.archiveErrOf = map[string]error{*one.SessionID: lost(false)}
		r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
		for range maxArchiveTries - 2 {
			r.pass()
		}
		if got := target(t, r.st, one.ID); got.Replacement != ReplacePending || got.ArchiveTries != maxArchiveTries-1 {
			t.Fatalf("before the last try: %+v", got)
		}
		r.pass()
		r.pass()
		if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone || got.Status != StatusChanged {
			t.Errorf("after the last try: %+v", got)
		}
		if r.archiveCalls() != maxArchiveTries || len(r.archivedSessions()) != 0 {
			t.Errorf("%d archive calls, archived %v", r.archiveCalls(), r.archivedSessions())
		}
		if n := r.sent(); len(n) != 1 {
			t.Errorf("%d notes, want the second run's only", len(n))
		}
	})
}

// A run replaces project by project, as its targets end, and within its schedule: the sessions of its other
// projects, of another schedule in the same project and of a target still open are left alone.
func TestReplace_perProjectAndSchedule(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel = 10
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3")
	addSchedule(t, r.st, "sc2", "p1")
	r.pass()
	run := r.runs("sc1")[0]
	p1 := r.finish(r.of(run, "p1"), OutcomeChanged)
	p2 := r.finish(r.of(run, "p2"), OutcomeChanged)
	// The third project's session asks the owner something: its target stays open, and the next run leaves p3 out.
	p3 := r.of(run, "p3")
	r.fs.set(*p3.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting, st.TurnOpen = "question", true, false })
	other := r.finish(r.of(r.runs("sc2")[0], "p1"), OutcomeChanged)
	if got := r.archivedSessions(); len(got) != 0 {
		t.Fatalf("first runs archived %v", got)
	}
	next := r.again("sc1")
	if got := r.statuses(next); got != "p1:running p2:running" {
		t.Fatalf("second run: %s", got)
	}
	r.finish(r.of(next, "p1"), OutcomeChanged)
	if got := r.archivedSessions(); !slices.Equal(got, []string{*p1.SessionID}) {
		t.Fatalf("after p1 ended: archived %v, want %s", got, *p1.SessionID)
	}
	r.finish(r.of(next, "p2"), "")
	if got := r.archivedSessions(); !slices.Equal(got, []string{*p1.SessionID, *p2.SessionID}) {
		t.Errorf("after p2 ended: archived %v", got)
	}
	if got := target(t, r.st, p3.ID); got.Status != StatusRunning || got.Replacement != "" {
		t.Errorf("the waiting target %+v", got)
	}
	if got := target(t, r.st, other.ID); got.Replacement != "" {
		t.Errorf("the other schedule's target: replacement %q", got.Replacement)
	}
}

// Flow stops between a target's end and the archive of the session it replaces: the end's own transaction marked
// that session, and the first pass after the start archives it.
func TestReplace_afterRestart(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	two := r.of(r.again("sc1"), "p1")
	if ok, err := r.st.Finalize(t.Context(), two.ID, Final{Status: StatusChanged, At: r.clock(), Replaces: true}); err != nil || !ok {
		t.Fatalf("Finalize = %v, %v", ok, err)
	}
	if got := target(t, r.st, one.ID); got.Replacement != ReplacePending || r.archiveCalls() != 0 {
		t.Fatalf("after the end alone: %+v, %d archive calls", got, r.archiveCalls())
	}
	r.end(two, "done")
	r.svc = r.service()
	r.pass()
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) {
		t.Errorf("archived %v, want %s", got, *one.SessionID)
	}
	if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone {
		t.Errorf("replacement %q", got.Replacement)
	}
}

// A nothing target whose session holds work becomes changed and its session stays: it replaces the one before it
// then. One that becomes changed only after a later run ended leaves that run's session alone.
func TestReplace_nothingThatBecomesChanged(t *testing.T) {
	t.Run("replaces the earlier", func(t *testing.T) {
		r := newWorkerRig(t)
		addSchedule(t, r.st, "sc1", "p1")
		one := r.first("sc1")
		two := r.of(r.again("sc1"), "p1")
		r.fs.archiveErrOf = map[string]error{*two.SessionID: lost(true)}
		if got := r.finish(two, OutcomeNothing); got.Status != StatusChanged {
			t.Fatalf("target %+v", got)
		}
		if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) {
			t.Errorf("archived %v, want %s", got, *one.SessionID)
		}
	})
	t.Run("not the later", func(t *testing.T) {
		r := newWorkerRig(t)
		addSchedule(t, r.st, "sc1", "p1")
		r.pass()
		one := r.of(r.runs("sc1")[0], "p1")
		r.fs.archiveErrOf = map[string]error{*one.SessionID: lost(false)}
		r.finish(one, OutcomeNothing) // its archive's first try
		two := r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
		for range maxArchiveTries {
			r.pass()
		}
		if got := target(t, r.st, one.ID); got.Status != StatusChanged {
			t.Fatalf("the first target %+v, want it changed after its tries", got)
		}
		if got := target(t, r.st, two.ID); got.Replacement != "" || len(r.archivedSessions()) != 0 {
			t.Errorf("the later target's replacement %q, archived %v", got.Replacement, r.archivedSessions())
		}
	})
}

// A session the owner archived while its run was open shows nothing: its target's end replaces none.
func TestReplace_removedSessionReplacesNothing(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	two := r.of(r.again("sc1"), "p1")
	r.fs.set(*two.SessionID, func(st *sessions.RunState) { st.Archived = true })
	r.pass()
	if got := target(t, r.st, two.ID); got.Status != StatusUnreported || got.Error != CodeSessionRemoved {
		t.Fatalf("target %+v", got)
	}
	if got := target(t, r.st, one.ID); got.Replacement != "" || r.archiveCalls() != 0 {
		t.Errorf("replacement %q, %d archive calls", got.Replacement, r.archiveCalls())
	}
}
