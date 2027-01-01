package schedules

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/sessions"
)

// fakeSessions stands in for the sessions area: a session is a row (the targets' foreign key) and a RunState the
// test sets.
type fakeSessions struct {
	st SQL

	mu     sync.Mutex
	states map[string]*sessions.RunState
	starts []sessions.ScheduleStart
	// createErr fails every create; created runs once the session is there and before the create answers.
	createErr error
	created   func(id string)
	// archiveErr, when set, is ArchiveUnlessLossIf's answer; archiveCalls counts its calls.
	archiveErr   error
	archiveCalls int
	archived     []string
	seen         []string
	settled      []string
}

func (f *fakeSessions) CheckSettings(provider, claudeAuth, model, effort, mode string) (string, error) {
	return (*sessions.Service)(nil).CheckSettings(provider, claudeAuth, model, effort, mode)
}

func (f *fakeSessions) CreateForSchedule(ctx context.Context, in sessions.ScheduleStart) (string, error) {
	id, err := f.create(ctx, in)
	// As the real create: the session's follower runs before the create has answered.
	if err == nil && f.created != nil {
		f.created(id)
	}
	return id, err
}

func (f *fakeSessions) create(ctx context.Context, in sessions.ScheduleStart) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return "", f.createErr
	}
	id := "s-" + in.TargetID
	if _, ok := f.states[id]; ok {
		return id, nil // idempotent by the target
	}
	if _, err := f.st.DB.ExecContext(ctx, `INSERT INTO sessions (id, project_id, name, title, title_source, provider,
		model, mode, branch, schedule_target_id) VALUES (?, ?, ?, ?, 'parent', 'claude', 'm', 'auto', 'b', ?)`, id,
		in.ProjectID, id, in.Title, in.TargetID); err != nil {
		return "", err
	}
	f.states[id] = &sessions.RunState{Status: "working", TurnOpen: true, ScheduledKnown: true,
		ScheduleTargetID: &in.TargetID}
	f.starts = append(f.starts, in)
	return id, nil
}

func (f *fakeSessions) RunState(_ context.Context, id string) (sessions.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[id]
	if !ok {
		return sessions.RunState{}, sessions.ErrNotFound
	}
	return *st, nil
}

func (f *fakeSessions) RecoverScheduled(context.Context, string) {}

func (f *fakeSessions) MarkAllSeen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, id)
	return nil
}

func (f *fakeSessions) SettleIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[id]
	if !ok {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if !may(*st) {
		return sessions.ErrKept
	}
	f.settled = append(f.settled, id)
	return nil
}

func (f *fakeSessions) ArchiveUnlessLossIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveCalls++
	if !may(*f.states[id]) {
		return sessions.ErrKept
	}
	if f.archiveErr != nil {
		return f.archiveErr
	}
	f.states[id].Archived = true
	f.archived = append(f.archived, id)
	return nil
}

// RetitleForSchedule is the sessions' own statement on the rows create made.
func (f *fakeSessions) RetitleForSchedule(ctx context.Context, scheduleID, name string) error {
	_, err := sessions.SQL{DB: f.st.DB}.ScheduleTitle(ctx, scheduleID, name)
	return err
}

// set changes a session's state.
func (f *fakeSessions) set(id string, fn func(*sessions.RunState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.states[id])
}

type workerRig struct {
	t   *testing.T
	st  SQL
	fs  *fakeSessions
	svc *Service

	mu    sync.Mutex
	now   time.Time
	notes []notify.Note
}

// newWorkerRig is a service on a fresh database with the projects p1 to p5, its clock at t0.
func newWorkerRig(t *testing.T) *workerRig {
	t.Helper()
	st := newStore(t)
	for _, id := range []string{"p4", "p5"} {
		if _, err := st.DB.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, id, "project "+id); err != nil {
			t.Fatal(err)
		}
	}
	r := &workerRig{t: t, st: st, fs: &fakeSessions{st: st, states: map[string]*sessions.RunState{}}, now: t0}
	r.svc = r.service()
	return r
}

// service is a new service on the rig's database and fakes: Flow started again.
func (r *workerRig) service() *Service {
	return &Service{Store: r.st, Sessions: r.fs, Projects: projects.SQL{DB: r.st.DB},
		Zone: func(context.Context) (string, error) { return "Europe/Zurich", nil },
		Now:  r.clock, Rand: seeded(), Log: slog.New(slog.DiscardHandler),
		Notify: func(n notify.Note) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notes = append(r.notes, n)
		},
		Publish: func(string) {},
		Cost:    func(context.Context, string) (*float64, error) { return ptr(0.25), nil }}
}

func (r *workerRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *workerRig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

func (r *workerRig) setNow(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = at
}

func (r *workerRig) pass() {
	r.t.Helper()
	if err := r.svc.pass(r.t.Context()); err != nil {
		r.t.Fatalf("pass: %v", err)
	}
}

// sent takes the notes sent since the last call.
func (r *workerRig) sent() []notify.Note {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.notes
	r.notes = nil
	return out
}

// runs are the schedule's runs, oldest first.
func (r *workerRig) runs(scheduleID string) []Run {
	r.t.Helper()
	runs, err := r.st.Runs(r.t.Context(), scheduleID, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Reverse(runs)
	return runs
}

// of is the target of the run's project.
func (r *workerRig) of(run Run, projectID string) Target {
	r.t.Helper()
	for _, tg := range run.Targets {
		if tg.ProjectID != nil && *tg.ProjectID == projectID {
			return target(r.t, r.st, tg.ID)
		}
	}
	r.t.Fatalf("run %s has no target for %s", run.ID, projectID)
	return Target{}
}

// statuses reads "p1:running p2:pending" off a run.
func (r *workerRig) statuses(run Run) string {
	var out []string
	for _, tg := range run.Targets {
		out = append(out, *tg.ProjectID+":"+tg.Status)
	}
	return strings.Join(out, " ")
}

// end has the session of a target finish its turn at the rig's time, as status.
func (r *workerRig) end(tg Target, status string) {
	r.t.Helper()
	if tg.SessionID == nil {
		r.t.Fatalf("target %s has no session", tg.ID)
	}
	at := r.clock()
	r.fs.set(*tg.SessionID, func(st *sessions.RunState) {
		st.Status, st.StatusAt, st.TurnOpen, st.Waiting = status, at, false, false
	})
}

// endQuiet is end with the done wait over.
func (r *workerRig) endQuiet(tg Target, status string) {
	r.t.Helper()
	r.end(tg, status)
	r.advance(runs.DoneQuiet)
}

func (r *workerRig) report(tg Target, outcome, summary string) {
	r.t.Helper()
	if err := r.svc.Report(r.t.Context(), *tg.SessionID, outcome, summary); err != nil {
		r.t.Fatal(err)
	}
}

// After a downtime over five slots the first pass starts one run of every due schedule, and the next slot counts from
// now.
func TestPass_downtimeStartsOneRun(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	addSchedule(t, r.st, "sc2", "p2")
	r.setNow(t0.Add(5*24*time.Hour + time.Hour))
	r.pass()
	if one, two := len(r.runs("sc1")), len(r.runs("sc2")); one != 1 || two != 1 {
		t.Fatalf("first pass: %d and %d runs, want one of each schedule", one, two)
	}
	r.pass()
	runs := r.runs("sc1")
	if len(runs) != 1 || r.statuses(runs[0]) != "p1:running" || !runs[0].SlotAt.Equal(t0) || runs[0].Manual {
		t.Fatalf("runs %+v", runs)
	}
	if next := get(t, r.st, "sc1").NextRunAt; next == nil || !next.Equal(t0.Add(6*24*time.Hour)) {
		t.Errorf("next run %v, want the next 09:00", next)
	}
	// The session is the schedule's: its name as title, the prompt with the run's suffix, its settings.
	in := r.fs.starts[0]
	if in.Title != "Nightly sc1" || in.Prompt != "check the deps"+runSuffix || in.ProjectID != "p1" || in.Model != "m" ||
		in.TargetID != runs[0].Targets[0].ID {
		t.Errorf("session started as %+v", in)
	}
}

// Parallel bounds the sessions running at once: the rest of a run waits pending and starts as targets end.
func TestPass_parallelCap(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel = 2
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3")
	r.pass()
	run := func() Run { return r.runs("sc1")[0] }
	if got := r.statuses(run()); got != "p1:running p2:running p3:pending" {
		t.Fatalf("first pass: %s", got)
	}
	r.endQuiet(r.of(run(), "p1"), "done")
	r.pass()
	if got := r.statuses(run()); got != "p1:unreported p2:running p3:running" {
		t.Fatalf("one ended: %s", got)
	}
}

// What a target ends as: failed for a failed session, else what the agent reported, unreported for nothing said.
// Changed, unreported and failed tell the owner; nothing does not, and its session is archived and marked seen.
func TestPass_outcomes(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3", "p4")
	r.svc.Parallel = 4
	r.pass()
	run := r.runs("sc1")[0]
	p1, p2, p3, p4 := r.of(run, "p1"), r.of(run, "p2"), r.of(run, "p3"), r.of(run, "p4")
	r.report(p1, OutcomeChanged, "Bumped  two deps.")
	r.report(p2, OutcomeNothing, "All deps are current.")
	r.report(p4, OutcomeChanged, "Half done.")
	r.advance(10 * time.Minute)
	r.end(p1, "done")
	r.end(p2, "done")
	r.end(p3, "done")
	r.end(p4, "failed")
	// Done a moment ago is a pause between two turns as far as the row tells: only the failed one is over.
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running p3:running p4:failed" {
		t.Fatalf("right after the turns' ends: %s", got)
	}
	r.sent()
	r.advance(runs.DoneQuiet)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:changed p2:nothing p3:unreported p4:failed" {
		t.Fatalf("after the quiet time: %s", got)
	}
	notes := r.sent()
	if len(notes) != 2 || notes[0].Kind != notify.KindTurnDone || notes[0].Body != "Bumped two deps." ||
		notes[0].URL != "/session/"+*p1.SessionID {
		t.Fatalf("notes %+v, want one for changed and one for unreported", notes)
	}
	// The changed target's session is set aside and seen; the nothing target's is archived and seen.
	if !slices.Equal(r.fs.archived, []string{*p2.SessionID}) || !slices.Equal(r.fs.settled, []string{*p1.SessionID}) ||
		!slices.Contains(r.fs.seen, *p1.SessionID) || !slices.Contains(r.fs.seen, *p2.SessionID) {
		t.Errorf("archived %v, settled %v, seen %v", r.fs.archived, r.fs.settled, r.fs.seen)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d, %v; want the changed run's set-aside session counted", v.Unacknowledged, err)
	}
	got := r.of(run, "p1")
	if got.DurationMs == nil || *got.DurationMs != (10*time.Minute+runs.DoneQuiet).Milliseconds() || got.CostUSD == nil {
		t.Errorf("changed target %+v", got)
	}
	if failed := r.of(run, "p4"); failed.Error != CodeSessionFailed {
		t.Errorf("failed target %+v", failed)
	}
	if run := r.runs("sc1")[0]; run.FinishedAt == nil {
		t.Error("run not finished with every target ended")
	}
	// Nothing left to do: a later pass archives and tells nothing again.
	r.pass()
	if n := r.sent(); len(n) != 0 || r.fs.archiveCalls != 1 {
		t.Errorf("a later pass sent %d notes, archive calls %d", len(n), r.fs.archiveCalls)
	}
}

// A done session with background work, a timer of the agent's own or sessions it started goes on: its target stays
// running.
func TestPass_ongoingWorkKeepsTheTargetRunning(t *testing.T) {
	for name, set := range map[string]func(*sessions.RunState, int){
		"background task": func(st *sessions.RunState, n int) { st.BackgroundTasks = n },
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			p1 := r.of(r.runs("sc1")[0], "p1")
			r.end(p1, "done")
			r.fs.set(*p1.SessionID, func(st *sessions.RunState) { set(st, 1) })
			r.advance(time.Hour)
			r.pass()
			if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
				t.Error("the done note of a running target is not the schedule's")
			}
			if got := r.statuses(r.runs("sc1")[0]); got != "p1:running" {
				t.Fatalf("with work going on: %s", got)
			}
			r.fs.set(*p1.SessionID, func(st *sessions.RunState) { set(st, 0) })
			r.pass()
			if got := r.statuses(r.runs("sc1")[0]); got != "p1:unreported" {
				t.Errorf("work over: %s", got)
			}
		})
	}
}

func lost(reachable bool) error {
	return &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &apitypes.ArchiveCheck{Reachable: reachable}}
}

// A nothing target whose session holds work after all was reported wrong: it becomes changed and the owner is told;
// its session is set aside and seen.
func TestPass_nothingWithWorkBecomesChanged(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeNothing, "Nothing to do.")
	r.fs.archiveErr = lost(true)
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged || got.ArchivePending {
		t.Fatalf("target %+v", got)
	}
	if notes := r.sent(); len(notes) != 1 || notes[0].Body != "Nothing to do." {
		t.Errorf("notes %+v", notes)
	}
	if !slices.Equal(r.fs.settled, []string{*p1.SessionID}) || len(r.fs.archived) != 0 {
		t.Errorf("settled %v, archived %v", r.fs.settled, r.fs.archived)
	}
}

// An archive that cannot be done now is tried again pass by pass, with no note; after runs.MaxArchiveTries the target
// becomes changed and the owner is told once.
func TestPass_archiveRetries(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeNothing, "Nothing to do.")
	r.fs.archiveErr = lost(false)
	r.endQuiet(p1, "done")
	for range runs.MaxArchiveTries - 1 {
		r.pass()
	}
	if got := target(t, r.st, p1.ID); got.Status != StatusNothing || got.ArchiveTries != runs.MaxArchiveTries-1 || len(r.sent()) != 0 {
		t.Fatalf("before the last try: %+v", got)
	}
	r.pass()
	r.pass()
	if got := target(t, r.st, p1.ID); got.Status != StatusChanged || got.ArchivePending {
		t.Errorf("after the last try: %+v", got)
	}
	if n := r.sent(); len(n) != 1 || r.fs.archiveCalls != runs.MaxArchiveTries {
		t.Errorf("%d notes, %d archive calls", len(n), r.fs.archiveCalls)
	}
}

// The session of a nothing target that is the owner's by the time it would be archived stays as it is, for good: the
// target stays nothing and nobody is told. Timers not read yet decide nothing: the archive waits for them.
func TestPass_nothingTakenOverStays(t *testing.T) {
	type state = sessions.RunState
	for name, tc := range map[string]struct {
		before, between func(*state) // before the first try; before the second one, the first undecided
		archived        bool
	}{
		"pinned before the first try": {before: func(st *state) { st.Pinned = true }},
		"owner's turn after an undecided try": {between: func(st *state) {
			st.OwnerWrote, st.Status, st.TurnOpen = true, "working", true
		}},
		"timers read late": {between: func(st *state) { st.ScheduledKnown = false }, archived: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			p1 := r.of(r.runs("sc1")[0], "p1")
			r.report(p1, OutcomeNothing, "Nothing to do.")
			r.endQuiet(p1, "done")
			if tc.before != nil {
				r.fs.set(*p1.SessionID, tc.before)
			} else {
				r.fs.archiveErr = lost(false)
			}
			r.pass()
			r.fs.archiveErr = nil
			if tc.between != nil {
				r.fs.set(*p1.SessionID, tc.between)
			}
			r.pass()
			if len(r.fs.archived) != 0 || len(r.fs.seen) != 0 {
				t.Fatalf("archived %v, seen %v", r.fs.archived, r.fs.seen)
			}
			if got := target(t, r.st, p1.ID); got.Status != StatusNothing || got.ArchivePending != tc.archived {
				t.Errorf("target %+v", got)
			}
			// What held it is over: only an archive that waited still comes.
			r.fs.set(*p1.SessionID, func(st *state) {
				st.Status, st.TurnOpen, st.ScheduledKnown, st.OwnerWrote, st.Pinned = "done", false, true, false, false
			})
			r.pass()
			if got := target(t, r.st, p1.ID); (len(r.fs.archived) == 1) != tc.archived || got.ArchivePending ||
				got.Status != StatusNothing || len(r.sent()) != 0 {
				t.Errorf("a later pass: archived %v, target %+v", r.fs.archived, got)
			}
		})
	}
}

// A session that waits for the owner keeps its target running, past RunMax too; one that just runs on is failed
// with timeout at RunMax, and left alone.
func TestPass_waitingAndStuck(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.RunMax = 2 * time.Hour
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := r.runs("sc1")[0]
	r.fs.set(*r.of(run, "p1").SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
	r.advance(2 * time.Hour)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:failed" {
		t.Fatalf("at RunMax: %s", got)
	}
	if got := r.of(run, "p2"); got.Error != CodeTimeout {
		t.Errorf("stuck target %+v", got)
	}
	if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed {
		t.Errorf("notes %+v", notes)
	}
	if r.fs.archiveCalls != 0 || len(r.fs.seen) != 0 {
		t.Error("the stuck session was touched")
	}
}

// After a downtime past RunMax no run is given up before Flow knows how its session stands: one that ended
// meanwhile ends as reported. One whose state never gets known, or that still works, times out all the same.
func TestPass_downtimePastRunMax(t *testing.T) {
	const downtime = DefaultRunMax + time.Hour
	for name, tc := range map[string]struct {
		// back is the session as Flow's first pass finds it, learned how a pass later than that finds it.
		back, learned func(*sessions.RunState)
		later         time.Duration
		want, code    string
	}{
		"timers not read yet": {
			back:    func(st *sessions.RunState) { st.Status, st.TurnOpen, st.ScheduledKnown = "done", false, false },
			learned: func(st *sessions.RunState) { st.ScheduledKnown = true },
			later:   time.Hour, want: StatusChanged},
		"end not mirrored yet": {
			back:    func(*sessions.RunState) {},
			learned: func(st *sessions.RunState) { st.Status, st.TurnOpen = "done", false },
			later:   DefaultTick, want: StatusChanged},
		"timers never read": {
			back:    func(st *sessions.RunState) { st.Status, st.TurnOpen, st.ScheduledKnown = "done", false, false },
			learned: func(*sessions.RunState) {},
			later:   DefaultRunMax, want: StatusFailed, code: CodeTimeout},
		"still working": {
			back:    func(*sessions.RunState) {},
			learned: func(*sessions.RunState) {},
			later:   time.Hour, want: StatusFailed, code: CodeTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			p1 := r.of(r.runs("sc1")[0], "p1")
			r.report(p1, OutcomeChanged, "Bumped two deps.")
			r.advance(downtime)
			r.fs.set(*p1.SessionID, tc.back)
			r.svc = r.service()
			r.pass()
			if got := target(t, r.st, p1.ID); got.Status != StatusRunning {
				t.Fatalf("the first pass ended it %s %q", got.Status, got.Error)
			}
			r.advance(tc.later / 2)
			r.pass()
			r.fs.set(*p1.SessionID, tc.learned)
			r.advance(tc.later / 2)
			r.pass()
			if got := target(t, r.st, p1.ID); got.Status != tc.want || got.Error != tc.code {
				t.Errorf("ended as %s %q, want %s %q", got.Status, got.Error, tc.want, tc.code)
			}
		})
	}
}

// A session that proposes a plan keeps its target running while its turn waits. Once Flow stopped its host (idle)
// the plan stays open with no turn, and nobody may ever answer: the target ends, unreported and no failure, the
// owner is told, the session is left as it is, and the schedule's next run starts and does not put it away.
func TestPass_planNobodyAnswers(t *testing.T) {
	for name, tc := range map[string]struct{ reported, want string }{
		"no report":        {"", StatusUnreported},
		"reported nothing": {OutcomeNothing, StatusUnreported}, // not archived: it asks the owner something
		"reported changed": {OutcomeChanged, StatusChanged},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t)
			r.svc.RunMax = 2 * time.Hour
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			one := r.of(r.runs("sc1")[0], "p1")
			if tc.reported != "" {
				r.report(one, tc.reported, "Said in a sentence.")
			}
			r.fs.set(*one.SessionID, func(st *sessions.RunState) {
				st.Status, st.Waiting, st.TurnOpen = "plan", true, true
			})
			r.advance(3 * time.Hour)
			r.pass()
			if got := target(t, r.st, one.ID); got.Status != StatusRunning || got.WaitedAt == nil {
				t.Fatalf("while the turn waits on the plan: %+v", got)
			}
			// The idle stop: the turn ended, the plan stays.
			r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.TurnOpen = false })
			r.pass()
			got := target(t, r.st, one.ID)
			if got.Status != tc.want || got.Error != "" || got.FinishedAt == nil {
				t.Fatalf("after the stop: %+v, want %s", got, tc.want)
			}
			if notes := r.sent(); len(notes) != 1 || notes[0].Kind == notify.KindTurnFailed {
				t.Errorf("notes %+v, want the run told once, not as failed", notes)
			}
			if run := r.runs("sc1")[0]; run.FinishedAt == nil {
				t.Errorf("the run is not over: %+v", run)
			}
			two := r.of(r.again("sc1"), "p1")
			if two.ID == one.ID || two.Status != StatusRunning {
				t.Fatalf("the next run: %+v", two)
			}
			r.finish(two, OutcomeChanged)
			if r.fs.archiveCalls != 0 || len(r.fs.archived) != 0 || len(r.fs.settled) != 1 ||
				r.fs.settled[0] != *two.SessionID {
				t.Errorf("%d archive calls, archived %v, settled %v: the waiting session was touched",
					r.fs.archiveCalls, r.fs.archived, r.fs.settled)
			}
			if got := target(t, r.st, one.ID); got.Replacement != ReplaceDone {
				t.Errorf("replacement %q, want the waiting session left for good", got.Replacement)
			}
		})
	}
}

// The done note's fast path and the reconcile end a target once between them: one note. A later turn of the owner's
// is the session's own.
func TestSessionEnded_withReconcileEndsOnce(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	r.end(p1, "done")
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
		t.Fatal("the done note is not the schedule's")
	}
	if got := target(t, r.st, p1.ID); got.Status != StatusChanged {
		t.Fatalf("after the fast path: %+v", got)
	}
	r.advance(runs.DoneQuiet)
	r.pass()
	if n := r.sent(); len(n) != 1 {
		t.Fatalf("%d notes from the fast path and the reconcile, want 1", len(n))
	}
	r.advance(time.Hour)
	r.end(p1, "done")
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); owned || len(r.sent()) != 0 {
		t.Errorf("a later turn's note: owned %v", owned)
	}
}

// An agent that reports before the create has answered finds its target still pending, naming no session: the
// report is taken all the same, survives the start, and is what the run ends as.
func TestReport_beforeTheTargetIsStarted(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	var reportErr error
	r.fs.created = func(id string) {
		reportErr = r.svc.Report(t.Context(), id, OutcomeChanged, "Opened a PR.")
	}
	r.pass()
	if reportErr != nil {
		t.Fatalf("a report before the target was started: %v", reportErr)
	}
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged || got.Summary != "Opened a PR." {
		t.Errorf("ended as %+v", got)
	}
}

// The owner archives or deletes the session of a run that is not over: the target ends unreported with
// session_removed, nobody is told, and the run is no failed run.
func TestPass_sessionRemovedByTheOwner(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := r.runs("sc1")[0]
	p1, p2 := r.of(run, "p1"), r.of(run, "p2")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Archived = true })
	r.fs.mu.Lock()
	delete(r.fs.states, *p2.SessionID)
	r.fs.mu.Unlock()
	r.pass()
	if got := r.runs("sc1")[0]; r.statuses(got) != "p1:unreported p2:unreported" || got.FinishedAt == nil {
		t.Fatalf("every session removed: %s, finished %v", r.statuses(got), got.FinishedAt)
	}
	if e := target(t, r.st, p1.ID); e.Error != CodeSessionRemoved {
		t.Errorf("removed target %+v", e)
	}
	if sch := get(t, r.st, "sc1"); sch.Failures != 0 || len(r.sent()) != 0 {
		t.Errorf("removed sessions counted or told: failures %d", sch.Failures)
	}
}

// A create that fails fails its target with the error's code: no session, a note that opens the schedule, and a
// failure the owner has to acknowledge.
func TestPass_createError(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.fs.createErr = apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, "no key")
	r.pass()
	run := r.runs("sc1")[0]
	if got := r.of(run, "p1"); got.Status != StatusFailed || got.Error != "provider_unavailable" || got.SessionID != nil {
		t.Errorf("target %+v", got)
	}
	if notes := r.sent(); len(notes) != 1 || notes[0].URL != "/schedules/sc1" || notes[0].Kind != notify.KindTurnFailed {
		t.Errorf("notes %+v", notes)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("view %+v, %v", v, err)
	}
	if err := r.svc.Acknowledge(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.svc.Get(t.Context(), "sc1"); v.Unacknowledged != 0 {
		t.Errorf("unacknowledged %d after the acknowledge", v.Unacknowledged)
	}
}

// Three runs in a row that failed in every project disable the schedule; an edit does not bring it back, the owner's
// switch does.
func TestPass_failuresDisable(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	for day := range MaxFailures {
		r.setNow(t0.Add(time.Duration(day) * 24 * time.Hour))
		r.pass()
		runs := r.runs("sc1")
		r.endQuiet(r.of(runs[len(runs)-1], "p1"), "failed")
		r.pass()
	}
	sch := get(t, r.st, "sc1")
	if sch.Enabled || sch.DisabledReason != ReasonFailures || sch.NextRunAt != nil || sch.Failures != MaxFailures {
		t.Fatalf("after three failed runs: %+v", sch)
	}
	if _, err := r.svc.Update(t.Context(), "sc1", Patch{Name: ptr("Renamed")}); err != nil {
		t.Fatal(err)
	}
	if sch = get(t, r.st, "sc1"); sch.Enabled {
		t.Errorf("an edit re-enabled it: %+v", sch)
	}
	v, err := r.svc.Update(t.Context(), "sc1", Patch{Enabled: ptr(true)})
	if err != nil || !v.Schedule.Enabled || v.Schedule.Failures != 0 || v.Schedule.NextRunAt == nil {
		t.Errorf("re-enabled: %+v, %v", v.Schedule, err)
	}
}

// RunNow wakes the loop: the manual run's session starts without waiting for the tick, and leaves the slot alone.
func TestRunNow_wakesTheLoop(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	addSchedule(t, r.st, "sc0", "p2")
	if err := r.st.SetEnabled(t.Context(), "sc1", false, nil, t0); err != nil {
		t.Fatal(err)
	}
	r.svc.Tick = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.svc.GoSchedules(ctx)
	// The loop's first pass is over once the due schedule's session runs: from here only a wake brings a pass.
	waittest.For(t, "the first pass", func() bool {
		list, err := r.st.RunningTargets(t.Context())
		return err == nil && len(list) >= 1
	})
	run, err := r.svc.RunNow(t.Context(), "sc1")
	if err != nil || !run.Run.Manual || len(run.Targets) != 1 {
		t.Fatalf("run now: %+v, %v", run, err)
	}
	waittest.For(t, "the manual run's session", func() bool {
		tg, err := r.st.Target(t.Context(), run.Targets[0].ID)
		return err == nil && tg.Status == StatusRunning
	})
	if _, err := r.svc.RunNow(t.Context(), "sc1"); !errors.Is(err, ErrBusy) {
		t.Errorf("a second run with the project open: %v, want ErrBusy", err)
	}
	if got := get(t, r.st, "sc1"); got.Enabled || got.NextRunAt != nil {
		t.Errorf("a manual run changed the schedule: %+v", got)
	}
	cancel()
	r.svc.WaitSchedules()
}

// Active tells Flow's auto-update whether a schedule works now: a target waiting for its session or holding its
// slot says yes, one whose session waits on the owner and an idle schedule say no.
func TestActive(t *testing.T) {
	r := newWorkerRig(t)
	ctx := t.Context()
	active := func(want bool) {
		t.Helper()
		got, err := r.svc.Active(ctx)
		if err != nil || got != want {
			t.Errorf("Active = %t, %v; want %t", got, err, want)
		}
	}
	active(false)
	addSchedule(t, r.st, "sc1", "p1")
	if err := r.svc.claimDue(ctx); err != nil {
		t.Fatal(err)
	}
	active(true) // a pending target waits for its session
	r.pass()
	active(true) // its session runs and holds the slot
	tg := r.of(r.runs("sc1")[0], "p1")
	if tg.SessionID == nil {
		t.Fatal("the target has no session")
	}
	r.fs.set(*tg.SessionID, func(st *sessions.RunState) { st.Waiting = true })
	active(false) // the session waits for the owner, its slot free
}
