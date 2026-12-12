package schedules

import (
	"slices"
	"testing"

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

// finish ends the target's session with the report outcome and has a pass end the target: the target as it ended.
func (r *workerRig) finish(tg Target, outcome string) Target {
	r.t.Helper()
	r.report(tg, outcome, "Said in a sentence.")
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

// A run that ends with a session the owner is shown archives the session the run before left in that project, and
// marks it seen; nobody is told of that. The newest session stays.
func TestReplace_aKeptRunArchivesTheOneBefore(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	if got := r.archivedSessions(); len(got) != 0 {
		t.Fatalf("a first run archived %v", got)
	}
	r.sent()
	two := r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) || !slices.Contains(r.fs.seen, *one.SessionID) {
		t.Fatalf("archived %v, seen %v, want %s replaced", got, r.fs.seen, *one.SessionID)
	}
	if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone || got.Status != StatusChanged {
		t.Errorf("replaced target %+v", got)
	}
	if n := r.sent(); len(n) != 1 || n[0].URL != "/session/"+*two.SessionID {
		t.Errorf("notes %+v, want the second run's only", n)
	}
}

// A nothing run has nothing to show: it leaves the session of the run before, whose result may be unread.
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
}

// A session that is the owner's by now stays: it is not asked to be archived, and no later run tries again.
func TestReplace_theOwnersSessionStays(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	one := r.first("sc1")
	r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.OwnerWrote = true })
	r.finish(r.of(r.again("sc1"), "p1"), OutcomeChanged)
	if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone {
		t.Fatalf("replacement %q, want it settled", got.Replacement)
	}
	if r.fs.archiveCalls != 0 {
		t.Errorf("%d archive calls", r.fs.archiveCalls)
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
	if got := target(t, r.st, one.ID); got.Replacement != ReplacePending {
		t.Fatalf("after the end alone: %+v", got)
	}
	r.end(two, "done")
	r.svc = r.service()
	r.pass()
	if got := r.archivedSessions(); !slices.Equal(got, []string{*one.SessionID}) {
		t.Errorf("archived %v, want %s", got, *one.SessionID)
	}
}
