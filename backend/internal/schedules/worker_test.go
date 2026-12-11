package schedules

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// fakeSessions stands in for the sessions area: a session is a row (the targets' foreign key) and a RunState the
// test sets.
type fakeSessions struct {
	st SQL

	mu     sync.Mutex
	states map[string]*sessions.RunState
	starts []sessions.ScheduleStart
	// createErr fails every create, creating runs at its start, created once the session is there and before the
	// create answers; stateErrs fails the next that many RunState calls, stateFails counting them.
	createErr  error
	creating   func()
	created    func(id string)
	stateErrs  int
	stateFails int
	// archiveErr, when set, is ArchiveUnlessLoss's answer, archiveErrOf that for one session; archiveCalls counts its
	// calls. archiving runs as an archive waits for the session's lock: what happens to the session between the
	// worker's read and the archive.
	archiving    func(id string)
	archiveErr   error
	archiveErrOf map[string]error
	archiveCalls int
	archived     []string
	// settleErr, when set, is SettleIf's answer instead of the settle; seenErr is MarkAllSeen's, which records the
	// session all the same.
	settleErr error
	seenErr   error
	seen      []string
	settled   []string
	// recovered are the sessions RecoverScheduled was asked for.
	recovered []string
	// settling runs as a settle reaches a session: what happens to it between the worker's read and the settle.
	settling func(id string)
	// retitled are the title changes of RetitleForSchedule, "session=title", under tmu.
	tmu      sync.Mutex
	retitled []string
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
	if f.creating != nil {
		f.creating()
	}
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
	if f.stateErrs > 0 {
		f.stateErrs--
		f.stateFails++
		return sessions.RunState{}, errors.New("database is locked")
	}
	st, ok := f.states[id]
	if !ok {
		return sessions.RunState{}, sessions.ErrNotFound
	}
	return *st, nil
}

func (f *fakeSessions) RecoverScheduled(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recovered = append(f.recovered, id)
}

func (f *fakeSessions) MarkAllSeen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, id)
	return f.seenErr
}

func (f *fakeSessions) SettleIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	if f.settling != nil {
		f.settling(id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settleErr != nil {
		return f.settleErr
	}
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

func (f *fakeSessions) ArchiveUnlessLoss(ctx context.Context, id string) error {
	return f.ArchiveUnlessLossIf(ctx, id, nil)
}

func (f *fakeSessions) ArchiveUnlessLossIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	if f.archiving != nil {
		f.archiving(id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveCalls++
	if may != nil && !may(*f.states[id]) {
		return sessions.ErrKept
	}
	if f.archiveErr != nil {
		return f.archiveErr
	}
	if err := f.archiveErrOf[id]; err != nil {
		return err
	}
	f.states[id].Archived = true
	f.archived = append(f.archived, id)
	return nil
}

// RetitleForSchedule is the sessions' own statement on the rows create made; retitled are the sessions it changed,
// in the order of the calls.
func (f *fakeSessions) RetitleForSchedule(ctx context.Context, scheduleID, name string) error {
	ids, err := sessions.SQL{DB: f.st.DB}.ScheduleTitle(ctx, scheduleID, name)
	slices.Sort(ids)
	// A lock of its own: a test has a name change land while a create holds mu.
	f.tmu.Lock()
	defer f.tmu.Unlock()
	for _, id := range ids {
		f.retitled = append(f.retitled, id+"="+name)
	}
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

	mu        sync.Mutex
	now       time.Time
	notes     []notify.Note
	published []string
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
		Publish: func(id string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.published = append(r.published, id)
		},
		Cost: func(context.Context, string) (*float64, error) { return ptr(0.25), nil }}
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
	r.advance(doneQuiet)
}

func (r *workerRig) report(tg Target, outcome, summary string) {
	r.t.Helper()
	if err := r.svc.Report(r.t.Context(), *tg.SessionID, outcome, summary); err != nil {
		r.t.Fatal(err)
	}
}

// After a downtime over five slots one run starts, and the next slot counts from now.
func TestPass_downtimeStartsOneRun(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.setNow(t0.Add(5*24*time.Hour + time.Hour))
	r.pass()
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
		in.Mode != "auto" || in.TargetID != runs[0].Targets[0].ID || !strings.Contains(in.Prompt, "`report_run`") {
		t.Errorf("session started as %+v", in)
	}
}

// A project whose target of an earlier run is still open is left out of the next slot's run; with no project free
// there is no run at all, and the slot still moves on.
func TestPass_openProjectsAreLeftOut(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.RunMax = 30 * 24 * time.Hour
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3")
	r.pass()
	first := r.runs("sc1")[0]
	if got := r.statuses(first); got != "p1:running p2:running p3:running" {
		t.Fatalf("first run: %s", got)
	}
	// The next slot, every project still at work.
	r.setNow(t0.Add(24 * time.Hour))
	r.pass()
	if runs := r.runs("sc1"); len(runs) != 1 {
		t.Fatalf("%d runs with no project free, want the first one only", len(runs))
	}
	if next := get(t, r.st, "sc1").NextRunAt; next == nil || !next.Equal(t0.Add(48*time.Hour)) {
		t.Errorf("next run %v, want the slot after the skipped one", next)
	}
	// Two projects finish; the slot after runs them, not the one still open.
	r.endQuiet(r.of(first, "p2"), "done")
	r.end(r.of(first, "p3"), "failed")
	r.pass()
	r.setNow(t0.Add(48 * time.Hour))
	r.pass()
	runs := r.runs("sc1")
	if len(runs) != 2 || r.statuses(runs[1]) != "p2:running p3:running" {
		t.Fatalf("second run: %+v", runs)
	}
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:unreported p3:failed" {
		t.Errorf("first run now: %s", got)
	}
}

// Parallel bounds the sessions running at once: the rest of a run waits pending and starts as targets end.
func TestPass_parallelCap(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel = 2
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3", "p4", "p5")
	r.pass()
	r.pass()
	run := func() Run { return r.runs("sc1")[0] }
	if got := r.statuses(run()); got != "p1:running p2:running p3:pending p4:pending p5:pending" {
		t.Fatalf("first pass: %s", got)
	}
	r.endQuiet(r.of(run(), "p1"), "done")
	r.pass()
	if got := r.statuses(run()); got != "p1:unreported p2:running p3:running p4:pending p5:pending" {
		t.Fatalf("one ended: %s", got)
	}
	r.end(r.of(run(), "p2"), "done")
	r.endQuiet(r.of(run(), "p3"), "done")
	r.pass()
	if got := r.statuses(run()); got != "p1:unreported p2:unreported p3:unreported p4:running p5:running" {
		t.Fatalf("two more ended: %s", got)
	}
	if run().FinishedAt != nil {
		t.Error("run finished with targets open")
	}
	r.end(r.of(run(), "p4"), "done")
	r.endQuiet(r.of(run(), "p5"), "done")
	r.pass()
	if got := run(); got.FinishedAt == nil || r.statuses(got) != strings.ReplaceAll("p1 p2 p3 p4 p5", " ", ":unreported ")+":unreported" {
		t.Errorf("at the end: %s, finished %v", r.statuses(got), got.FinishedAt)
	}
	if len(r.fs.starts) != 5 {
		t.Errorf("%d sessions started, want 5", len(r.fs.starts))
	}
}

// A session waiting for the owner holds no slot: the targets behind it start. Answered, it counts again; the
// targets then working beyond Parallel go on, and nothing new starts until fewer than Parallel work.
func TestPass_waitingHoldsNoSlot(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel = 2
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3", "p4", "p5")
	r.pass()
	run := func() Run { return r.runs("sc1")[0] }
	wait := func(project string, waiting bool) {
		status := "working"
		if waiting {
			status = "question"
		}
		r.fs.set(*r.of(run(), project).SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = status, waiting })
	}
	wait("p1", true)
	wait("p2", true)
	r.pass()
	if got := r.statuses(run()); got != "p1:running p2:running p3:running p4:running p5:pending" {
		t.Fatalf("two waiting: %s", got)
	}
	// Both are answered: four work, with two slots. Nothing is stopped and nothing starts.
	wait("p1", false)
	wait("p2", false)
	r.pass()
	if got := r.statuses(run()); got != "p1:running p2:running p3:running p4:running p5:pending" {
		t.Fatalf("both answered: %s", got)
	}
	for i, p := range []string{"p1", "p2", "p3"} {
		r.endQuiet(r.of(run(), p), "done")
		r.pass()
		if got := r.of(run(), "p5").Status; (got == StatusRunning) != (i == 2) {
			t.Fatalf("after %d of four ended, p5 is %s", i+1, got)
		}
	}
	if n := len(r.fs.starts); n != 5 {
		t.Errorf("%d sessions started, want 5", n)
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
	r.report(p1, OutcomeNothing, "first thought")
	r.report(p1, OutcomeChanged, "Bumped  two deps.") // the last report counts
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
	r.advance(doneQuiet)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:changed p2:nothing p3:unreported p4:failed" {
		t.Fatalf("after the quiet time: %s", got)
	}
	notes := r.sent()
	if len(notes) != 2 {
		t.Fatalf("%d notes, want one for changed and one for unreported: %+v", len(notes), notes)
	}
	sep := " · "
	if n := notes[0]; n.Kind != notify.KindTurnDone || n.Title != "Nightly sc1"+sep+"project p1" ||
		n.Body != "Bumped two deps." || n.URL != "/session/"+*p1.SessionID {
		t.Errorf("changed note %+v", n)
	}
	if n := notes[1]; n.Title != "Nightly sc1"+sep+"project p3" || n.Body != "The scheduled run ended without a report." {
		t.Errorf("unreported note %+v", n)
	}
	// The changed target's session is set aside and then marked seen; the nothing target's is archived and seen (in
	// that order of sessions); unreported and failed stay as their turn's end left them.
	if !slices.Equal(r.fs.archived, []string{*p2.SessionID}) ||
		!slices.Equal(r.fs.settled, []string{*p1.SessionID}) ||
		!slices.Contains(r.fs.seen, *p1.SessionID) || !slices.Contains(r.fs.seen, *p2.SessionID) ||
		slices.Contains(r.fs.settled, *p3.SessionID) || slices.Contains(r.fs.settled, *p4.SessionID) ||
		slices.Contains(r.fs.seen, *p3.SessionID) || slices.Contains(r.fs.seen, *p4.SessionID) {
		t.Errorf("archived %v, settled %v, seen %v; want %s settled and seen, %s archived and seen", r.fs.archived,
			r.fs.settled, r.fs.seen, *p1.SessionID, *p2.SessionID)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d, %v; want the changed run's set-aside session counted", v.Unacknowledged, err)
	}
	got := r.of(run, "p1")
	if got.DurationMs == nil || *got.DurationMs != (10*time.Minute+doneQuiet).Milliseconds() || got.CostUSD == nil ||
		*got.CostUSD != 0.25 || got.FinishedAt == nil {
		t.Errorf("changed target %+v", got)
	}
	if failed := r.of(run, "p4"); failed.Error != CodeSessionFailed || failed.Summary != "Half done." {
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

// A done session with background work or a timer of the agent's own goes on by itself: its target stays running.
func TestPass_backgroundWorkKeepsTheTargetRunning(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := r.runs("sc1")[0]
	p1, p2 := r.of(run, "p1"), r.of(run, "p2")
	r.end(p1, "done")
	r.end(p2, "done")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.BackgroundTasks = 1 })
	r.fs.set(*p2.SessionID, func(st *sessions.RunState) { st.Scheduled = true })
	r.advance(time.Hour)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running" {
		t.Fatalf("with background work: %s", got)
	}
	// The fast path goes by the same rule, and the note is still the schedule's.
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
		t.Error("the done note of a running target is not the schedule's")
	}
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running" {
		t.Fatalf("after the done note: %s", got)
	}
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.BackgroundTasks = 0 })
	r.fs.set(*p2.SessionID, func(st *sessions.RunState) { st.Scheduled = false })
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:unreported p2:unreported" {
		t.Errorf("background work over: %s", got)
	}
}

// Flow starts again while a done session has a timer of its agent's pending: until the timers are read back the
// session's row looks as over as any, and its target stays running, by the reconcile, which asks for the read, and
// by the done note alike. Read, the timer keeps it running as before; none found ends it.
func TestPass_timersUnknownAfterARestart(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := r.runs("sc1")[0]
	p1, p2 := r.of(run, "p1"), r.of(run, "p2")
	r.end(p1, "done")
	r.end(p2, "done")
	for _, tg := range []Target{p1, p2} {
		r.fs.set(*tg.SessionID, func(st *sessions.RunState) { st.ScheduledKnown = false })
	}
	r.advance(time.Hour)
	r.svc = r.service()
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running" {
		t.Fatalf("timers not read yet: %s", got)
	}
	if want := []string{*p1.SessionID, *p2.SessionID}; !slices.Equal(r.fs.recovered, want) {
		t.Errorf("timers asked to be read for %v, want %v", r.fs.recovered, want)
	}
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
		t.Error("the done note of a running target is not the schedule's")
	}
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running" {
		t.Fatalf("after the done note: %s", got)
	}
	// The read is through: p1's agent has a timer, p2's has none.
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.ScheduledKnown, st.Scheduled = true, true })
	r.fs.set(*p2.SessionID, func(st *sessions.RunState) { st.ScheduledKnown = true })
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:unreported" {
		t.Fatalf("timers read: %s", got)
	}
	if n := len(r.fs.recovered); n != 2 {
		t.Errorf("known timers asked to be read again: %d calls, want 2", n)
	}
}

// A session that starts other sessions ends its turn to wait for their reports: its run is not over while one of
// them works or its report is still to come, by the reconcile and by the done note alike, and a session that
// already reported nothing is not archived from under them.
func TestPass_startedSessionsKeepTheTargetRunning(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	status := func() string { return r.statuses(r.runs("sc1")[0]) }
	r.report(p1, OutcomeNothing, "Nothing so far.")
	r.end(p1, "done")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Children = 2 })
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
		t.Error("the done note of a session waiting for those it started is not the schedule's")
	}
	r.advance(time.Hour)
	r.pass()
	if got := status(); got != "p1:running" || r.fs.archiveCalls != 0 || len(r.sent()) != 0 {
		t.Fatalf("two started sessions work: %s, %d archive calls", got, r.fs.archiveCalls)
	}
	// Both finished; one report has not reached the session yet.
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Children, st.Reports = 0, 1 })
	r.pass()
	if got := status(); got != "p1:running" || r.fs.archiveCalls != 0 {
		t.Fatalf("a report still to come: %s, %d archive calls", got, r.fs.archiveCalls)
	}
	// The report's turn: the agent reports again, and the run ends as that says.
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Reports = 0 })
	r.report(p1, OutcomeChanged, "The two sessions opened a PR each.")
	r.endQuiet(p1, "done")
	r.pass()
	if got := status(); got != "p1:changed" || r.fs.archiveCalls != 0 {
		t.Errorf("after the reports: %s, %d archive calls", got, r.fs.archiveCalls)
	}
	if n := r.sent(); len(n) != 1 || n[0].Body != "The two sessions opened a PR each." {
		t.Errorf("notes %+v", n)
	}
}

func lost(reachable bool) error {
	return &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &apitypes.ArchiveCheck{Reachable: reachable}}
}

// A nothing target whose session holds work after all was reported wrong: it becomes changed and the owner is told;
// its session is set aside and seen, and the target counts on Schedules.
func TestPass_nothingWithWorkBecomesChanged(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeNothing, "Nothing to do.")
	r.fs.archiveErr = lost(true)
	r.endQuiet(p1, "done")
	r.pass()
	got := r.of(r.runs("sc1")[0], "p1")
	if got.Status != StatusChanged || got.ArchivePending || got.ArchiveTries != 0 {
		t.Fatalf("target %+v", got)
	}
	notes := r.sent()
	if len(notes) != 1 || notes[0].Body != "Nothing to do." || notes[0].URL != "/session/"+*p1.SessionID {
		t.Errorf("notes %+v", notes)
	}
	if !slices.Equal(r.fs.settled, []string{*p1.SessionID}) || !slices.Equal(r.fs.seen, []string{*p1.SessionID}) ||
		len(r.fs.archived) != 0 {
		t.Errorf("settled %v, seen %v, archived %v", r.fs.settled, r.fs.seen, r.fs.archived)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d, %v; want the flipped run counted", v.Unacknowledged, err)
	}
	r.pass()
	if n := r.sent(); len(n) != 0 || r.fs.archiveCalls != 1 {
		t.Errorf("a later pass: %d notes, %d archive calls", len(n), r.fs.archiveCalls)
	}
}

// A changed run whose session the owner took over is neither set aside nor marked seen, nor counted on Schedules: the
// target stays changed and the owner is still told of it.
func TestPass_changedRunOfATakenOverSessionStays(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*sessions.RunState)
	}{
		{"the owner wrote", func(st *sessions.RunState) { st.OwnerWrote = true }},
		{"pinned", func(st *sessions.RunState) { st.Pinned = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			p1 := r.of(r.runs("sc1")[0], "p1")
			r.report(p1, OutcomeChanged, "Opened a PR.")
			r.fs.set(*p1.SessionID, tc.set)
			r.endQuiet(p1, "done")
			r.pass()
			if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
				t.Fatalf("target %+v", got)
			}
			if n := r.sent(); len(n) != 1 || n[0].Body != "Opened a PR." {
				t.Errorf("notes %+v", n)
			}
			if len(r.fs.settled) != 0 || len(r.fs.seen) != 0 {
				t.Errorf("settled %v, seen %v; want the owner's session as it is", r.fs.settled, r.fs.seen)
			}
			if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 0 {
				t.Errorf("unacknowledged %d, %v; want the owner's session not counted", v.Unacknowledged, err)
			}
		})
	}
}

// A changed run whose session is gone before the settle stays changed: nothing is set aside, seen or counted.
func TestPass_changedRunWhoseSessionIsGone(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	r.fs.settling = func(id string) {
		r.fs.mu.Lock()
		delete(r.fs.states, id)
		r.fs.mu.Unlock()
	}
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
		t.Fatalf("target %+v", got)
	}
	if len(r.fs.settled) != 0 || len(r.fs.seen) != 0 {
		t.Errorf("settled %v, seen %v; want neither for a session gone before the settle", r.fs.settled, r.fs.seen)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 0 {
		t.Errorf("unacknowledged %d, %v; want none for a session gone before the settle", v.Unacknowledged, err)
	}
}

// A changed run whose session's timers Flow has not read since it started again is set aside all the same: a timer
// that wakes the session brings it back. The target counts until the schedule's page was opened.
func TestPass_changedRunWithUnreadTimers(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	// Flow started again between the row's read and the settle: the timers are unknown when the session is asked.
	r.fs.settling = func(id string) {
		r.fs.set(id, func(st *sessions.RunState) { st.ScheduledKnown, st.Scheduled = false, false })
	}
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
		t.Fatalf("target %+v", got)
	}
	if !slices.Equal(r.fs.settled, []string{*p1.SessionID}) || !slices.Equal(r.fs.seen, []string{*p1.SessionID}) {
		t.Errorf("settled %v, seen %v; want the changed run's session set aside and seen", r.fs.settled, r.fs.seen)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d, %v; want the set-aside run counted", v.Unacknowledged, err)
	}
}

// A settle that fails with an error the code does not expect leaves the session where it is: nothing is seen, the
// target stays changed and counts nothing, the note is the schedule's all the same, and the pass ends the run.
func TestPass_changedRunWhoseSettleFails(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	r.fs.settleErr = errors.New("database is locked")
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
		t.Fatalf("target %+v", got)
	}
	if len(r.fs.settled) != 0 || len(r.fs.seen) != 0 {
		t.Errorf("settled %v, seen %v; want the session as the failed settle left it", r.fs.settled, r.fs.seen)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 0 {
		t.Errorf("unacknowledged %d, %v; want none for a session not set aside", v.Unacknowledged, err)
	}
	if n := r.sent(); len(n) != 1 || n[0].Body != "Opened a PR." {
		t.Errorf("notes %+v; want the changed run's note all the same", n)
	}
	if run := r.runs("sc1")[0]; run.FinishedAt == nil {
		t.Errorf("the run did not finish: %s", r.statuses(run))
	}
}

// A settle stands when marking the session seen fails: the target counts until the schedule's page was opened.
func TestPass_changedRunWhoseSeenFails(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	r.fs.seenErr = errors.New("database is locked")
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
		t.Fatalf("target %+v", got)
	}
	if !slices.Equal(r.fs.settled, []string{*p1.SessionID}) || !slices.Equal(r.fs.seen, []string{*p1.SessionID}) {
		t.Errorf("settled %v, seen %v; want the session set aside and seen all the same", r.fs.settled, r.fs.seen)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d, %v; want the set-aside run counted", v.Unacknowledged, err)
	}
}

// A target the store cannot count leaves the session set aside and seen all the same: the count is what the
// schedule's page does without, not what the sidebar shows.
func TestSettle_markSetAsideFails(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Status, st.TurnOpen = "done", false })
	closed, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = SQL{DB: closed}
	r.svc.settle(t.Context(), p1)
	if !slices.Equal(r.fs.settled, []string{*p1.SessionID}) || !slices.Equal(r.fs.seen, []string{*p1.SessionID}) {
		t.Errorf("settled %v, seen %v; want the session set aside and seen despite the failed count", r.fs.settled,
			r.fs.seen)
	}
}

// An archive that cannot be done now is tried again pass by pass, with no note; once it works the session is
// archived. After five tries the target becomes changed and the owner is told once.
func TestPass_archiveRetries(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"sandbox stopped", lost(false)},
		{"sandbox unreachable", apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "dial")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1", "p2")
			r.pass()
			run := r.runs("sc1")[0]
			p1, p2 := r.of(run, "p1"), r.of(run, "p2")
			r.report(p1, OutcomeNothing, "Nothing to do.")
			r.fs.archiveErr = tc.err
			r.endQuiet(p1, "done")
			r.pass() // try 1 at the target's end
			r.pass() // try 2
			if got := r.of(run, "p1"); got.Status != StatusNothing || !got.ArchivePending || got.ArchiveTries != 2 {
				t.Fatalf("after two tries: %+v", got)
			}
			// The second project's session can be archived on its third try.
			r.report(p2, OutcomeNothing, "Nothing here either.")
			r.endQuiet(p2, "done")
			r.pass() // p1 try 3, p2 try 1
			r.pass() // p1 try 4, p2 try 2
			if n := r.sent(); len(n) != 0 {
				t.Fatalf("notes while the archive is retried: %+v", n)
			}
			r.fs.archiveErr = nil
			r.pass()
			if got := r.of(run, "p2"); got.Status != StatusNothing || got.ArchivePending {
				t.Errorf("archived on a later try: %+v", got)
			}
			if got := r.of(run, "p1"); got.Status != StatusNothing || got.ArchivePending {
				t.Errorf("archived on its fifth try: %+v", got)
			}
			if n := r.sent(); len(n) != 0 || len(r.fs.archived) != 2 {
				t.Errorf("%d notes, archived %v", len(n), r.fs.archived)
			}
		})
	}
	t.Run("gives up", func(t *testing.T) {
		r := newWorkerRig(t)
		addSchedule(t, r.st, "sc1", "p1")
		r.pass()
		p1 := r.of(r.runs("sc1")[0], "p1")
		r.report(p1, OutcomeNothing, "Nothing to do.")
		r.fs.archiveErr = lost(false)
		r.endQuiet(p1, "done")
		for range maxArchiveTries - 1 {
			r.pass()
		}
		if got := target(t, r.st, p1.ID); got.Status != StatusNothing || got.ArchiveTries != maxArchiveTries-1 || len(r.sent()) != 0 {
			t.Fatalf("before the last try: %+v", got)
		}
		r.pass()
		r.pass()
		if got := target(t, r.st, p1.ID); got.Status != StatusChanged || got.ArchivePending {
			t.Errorf("after the last try: %+v", got)
		}
		if n := r.sent(); len(n) != 1 || r.fs.archiveCalls != maxArchiveTries {
			t.Errorf("%d notes, %d archive calls", len(n), r.fs.archiveCalls)
		}
	})
}

// A session that waits for the owner keeps its target running, past RunMax too; one that just runs on is failed
// with timeout at RunMax, and left alone.
func TestPass_waitingAndStuck(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.RunMax = 2 * time.Hour
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := r.runs("sc1")[0]
	p1 := r.of(run, "p1")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
	r.advance(2*time.Hour - time.Second)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:running" {
		t.Fatalf("just before RunMax: %s", got)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || !v.Running || v.LastRun == nil ||
		!v.LastRun.Targets[0].Waiting || v.LastRun.Targets[1].Waiting {
		t.Errorf("view %+v, %v", v, err)
	}
	r.advance(time.Second)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:failed" {
		t.Fatalf("at RunMax: %s", got)
	}
	if got := r.of(run, "p2"); got.Error != CodeTimeout {
		t.Errorf("stuck target %+v", got)
	}
	notes := r.sent()
	if len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed || notes[0].Body != "The scheduled run failed: timeout" {
		t.Errorf("notes %+v", notes)
	}
	if r.fs.archiveCalls != 0 || len(r.fs.seen) != 0 {
		t.Error("the stuck session was touched")
	}
	// The owner answers a day later; the run goes on and ends as any other.
	r.advance(24 * time.Hour)
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:running p2:failed" {
		t.Fatalf("a day of waiting: %s", got)
	}
	r.report(p1, OutcomeChanged, "Done after your answer.")
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.runs("sc1")[0]; r.statuses(got) != "p1:changed p2:failed" || got.FinishedAt == nil {
		t.Errorf("after the answer: %s, finished %v", r.statuses(got), got.FinishedAt)
	}
}

// A session whose started session waits for the owner waits for the owner itself, whatever its own status: it holds
// no slot, shows as waiting, and is not given up at RunMax, which counts from the answer.
func TestPass_startedSessionWaitingForTheOwner(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel, r.svc.RunMax = 1, 2*time.Hour
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	run := func() Run { return r.runs("sc1")[0] }
	p1 := r.of(run(), "p1")
	if got := r.statuses(run()); got != "p1:running p2:pending" {
		t.Fatalf("one slot: %s", got)
	}
	// p1 ended its turn to wait for a session it started, and that one asks the owner.
	r.end(p1, "done")
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Children, st.ChildrenWaiting = 1, true })
	r.pass()
	if got := r.statuses(run()); got != "p1:running p2:running" {
		t.Fatalf("p1 waits through its started session: %s", got)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || !v.LastRun.Targets[0].Waiting || v.LastRun.Targets[1].Waiting {
		t.Errorf("view %+v, %v", v.LastRun, err)
	}
	r.endQuiet(r.of(run(), "p2"), "done")
	r.advance(3 * time.Hour)
	r.pass()
	if got := r.statuses(run()); got != "p1:running p2:unreported" {
		t.Fatalf("waiting past RunMax: %s", got)
	}
	r.sent()
	// Answered: the started session works on, and p1 has RunMax from here.
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.ChildrenWaiting = false })
	r.advance(2*time.Hour - time.Second)
	r.pass()
	if got := r.of(run(), "p1"); got.Status != StatusRunning || len(r.sent()) != 0 {
		t.Fatalf("just before RunMax after the answer: %+v", got)
	}
	r.advance(time.Second)
	r.pass()
	if got := r.of(run(), "p1"); got.Status != StatusFailed || got.Error != CodeTimeout {
		t.Errorf("stuck for RunMax after the answer: %+v", got)
	}
}

// Waiting for the owner is not running: a session that asks after five minutes and is answered seven hours later
// has RunMax to go on from the answer, also across a restart of Flow, and is given up when it then never ends.
func TestPass_runMaxCountsFromTheOwnersAnswer(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	status := func() string { return r.statuses(r.runs("sc1")[0]) }
	r.advance(5 * time.Minute)
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
	r.pass()
	r.advance(7 * time.Hour)
	r.pass()
	if got := status(); got != "p1:running" {
		t.Fatalf("waiting past RunMax: %s", got)
	}
	answered := r.clock()
	r.fs.set(*p1.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "working", false })
	r.advance(time.Minute)
	r.pass()
	if got := status(); got != "p1:running" || len(r.sent()) != 0 {
		t.Fatalf("right after the owner's answer: %s", got)
	}
	// Flow starts again: what it knows of the wait is on the target.
	r.svc = r.service()
	r.setNow(answered.Add(DefaultRunMax - time.Second))
	r.pass()
	if got := status(); got != "p1:running" {
		t.Fatalf("just before RunMax after the answer: %s", got)
	}
	r.advance(time.Second)
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusFailed || got.Error != CodeTimeout {
		t.Errorf("stuck for RunMax after the answer: %+v", got)
	}
	if n := r.sent(); len(n) != 1 || n[0].Kind != notify.KindTurnFailed {
		t.Errorf("notes %+v, want the one of the timeout", n)
	}
}

// The done note's fast path and the reconcile end a target once between them: one note, however they interleave.
func TestSessionEnded_withReconcileEndsOnce(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Opened a PR.")
	r.end(p1, "done")
	// The note waited its own quiet time: the fast path does not wait again.
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned {
		t.Fatal("the done note is not the schedule's")
	}
	if got := target(t, r.st, p1.ID); got.Status != StatusChanged {
		t.Fatalf("after the fast path: %+v", got)
	}
	r.advance(doneQuiet)
	r.pass()
	if n := r.sent(); len(n) != 1 {
		t.Fatalf("%d notes from the fast path and the reconcile, want 1", len(n))
	}
	if run := r.runs("sc1")[0]; run.FinishedAt == nil {
		t.Error("run not finished")
	}
	// The same note again (two followers' worth) is still the schedule's, and tells nothing.
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); !owned || len(r.sent()) != 0 {
		t.Errorf("a repeated note: owned %v", owned)
	}
	// The owner takes the session further: that turn's note is the session's own.
	r.advance(time.Hour)
	r.end(p1, "done")
	if owned := r.svc.SessionEnded(t.Context(), *p1.SessionID, false, ""); owned || len(r.sent()) != 0 {
		t.Errorf("a later turn's note: owned %v", owned)
	}
	if owned := r.svc.SessionEnded(t.Context(), "s-plain", false, ""); owned {
		t.Error("a session no schedule started is the schedule's")
	}
}

// A first turn that fails before the create has answered finds its target still pending, naming no session: the
// failed note is the schedule's all the same, and ends the target with the session and the turn's error code. One
// note, and the later start and reconcile add none.
func TestSessionEnded_beforeTheTargetIsStarted(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	owned := false
	r.fs.created = func(id string) {
		at := r.clock()
		r.fs.set(id, func(st *sessions.RunState) { st.Status, st.StatusAt, st.TurnOpen = "failed", at, false })
		owned = r.svc.SessionEnded(t.Context(), id, true, "overloaded")
	}
	r.pass()
	if !owned {
		t.Error("the failed note of a session whose target is still pending is not the schedule's")
	}
	run := r.runs("sc1")[0]
	got := r.of(run, "p1")
	if got.Status != StatusFailed || got.Error != "overloaded" || got.SessionID == nil || *got.SessionID != "s-"+got.ID ||
		got.StartedAt == nil || got.FinishedAt == nil {
		t.Fatalf("target %+v", got)
	}
	notes := r.sent()
	if len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed || notes[0].Body != "The scheduled run failed: overloaded" {
		t.Fatalf("notes %+v, want the schedule's one with the turn's code", notes)
	}
	r.advance(doneQuiet)
	r.pass()
	if n := r.sent(); len(n) != 0 {
		t.Errorf("a later pass told it again: %+v", n)
	}
	// A failure with a session: the owner finds it there, nothing to acknowledge on the schedule's page.
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 0 || v.Running ||
		v.LastRun == nil || v.LastRun.Run.FinishedAt == nil || v.Schedule.Failures != 1 {
		t.Errorf("view %+v, %v", v, err)
	}
	// The same note again is still the schedule's, and tells nothing.
	if !r.svc.SessionEnded(t.Context(), *got.SessionID, true, "overloaded") || len(r.sent()) != 0 {
		t.Error("a repeated failed note is not the schedule's, or told again")
	}
}

// An agent that reports before the create has answered finds its target still pending, naming no session: the
// report is taken all the same, survives the start, and is what the run ends as. So is one whose whole first turn
// ends before that: the done note ends the pending target as reported.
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
	if p1.Status != StatusRunning || p1.ReportedOutcome != OutcomeChanged || p1.Summary != "Opened a PR." {
		t.Fatalf("started target %+v", p1)
	}
	r.endQuiet(p1, "done")
	r.pass()
	if got := r.of(r.runs("sc1")[0], "p1"); got.Status != StatusChanged {
		t.Errorf("ended as %+v", got)
	}
	if n := r.sent(); len(n) != 1 || n[0].Body != "Opened a PR." {
		t.Errorf("notes %+v", n)
	}

	// The whole turn, report and end, before the create answers.
	r.fs.created = func(id string) {
		reportErr = r.svc.Report(t.Context(), id, OutcomeNothing, "All current.")
		at := r.clock()
		r.fs.set(id, func(st *sessions.RunState) { st.Status, st.StatusAt, st.TurnOpen = "done", at, false })
		r.svc.SessionEnded(t.Context(), id, false, "")
	}
	r.setNow(t0.Add(24 * time.Hour))
	r.pass()
	if reportErr != nil {
		t.Fatalf("a report before the target was started: %v", reportErr)
	}
	runs := r.runs("sc1")
	if got := r.of(runs[len(runs)-1], "p1"); got.Status != StatusNothing || got.Summary != "All current." {
		t.Errorf("a turn over before the start ended as %+v", got)
	}
	if n := r.sent(); len(n) != 0 {
		t.Errorf("nothing was told: %+v", n)
	}
}

// Many fast paths and passes at the same moment: still one end, one note.
func TestSessionEnded_concurrent(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.endQuiet(p1, "failed")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if i%2 == 0 {
				r.svc.SessionEnded(t.Context(), *p1.SessionID, true, "overloaded")
				return
			}
			if err := r.svc.pass(t.Context()); err != nil {
				t.Errorf("pass: %v", err)
			}
		})
	}
	wg.Wait()
	got := target(t, r.st, p1.ID)
	if got.Status != StatusFailed || (got.Error != "overloaded" && got.Error != CodeSessionFailed) {
		t.Errorf("target %+v", got)
	}
	if n := r.sent(); len(n) != 1 || n[0].Kind != notify.KindTurnFailed {
		t.Errorf("notes %+v, want one failed note", n)
	}
	if sch := get(t, r.st, "sc1"); sch.Failures != 1 {
		t.Errorf("failures %d, want the run counted once", sch.Failures)
	}
}

// The owner archives or deletes the session of a run that is not over: that is the owner's own doing and no result
// of the schedule's. The target ends unreported with session_removed, or as its agent had reported, nobody is told,
// and a run of nothing but such targets is no failed run: after two failed runs it does not disable the schedule.
func TestPass_sessionRemovedByTheOwner(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3")
	if err := r.st.SetFailures(t.Context(), "sc1", MaxFailures-1); err != nil {
		t.Fatal(err)
	}
	remove := func(tg Target, deleted bool) {
		t.Helper()
		if !deleted {
			r.fs.set(*tg.SessionID, func(st *sessions.RunState) { st.Archived = true })
			return
		}
		r.fs.mu.Lock()
		delete(r.fs.states, *tg.SessionID)
		r.fs.mu.Unlock()
		if _, err := r.st.DB.ExecContext(t.Context(), `DELETE FROM sessions WHERE id = ?`, *tg.SessionID); err != nil {
			t.Fatal(err)
		}
	}
	// A run in which every session is removed before it reported.
	r.pass()
	run := r.runs("sc1")[0]
	p1, p2, p3 := r.of(run, "p1"), r.of(run, "p2"), r.of(run, "p3")
	remove(p1, true)
	remove(p2, false)
	remove(p3, true)
	r.pass()
	if got := r.runs("sc1")[0]; r.statuses(got) != "p1:unreported p2:unreported p3:unreported" || got.FinishedAt == nil {
		t.Fatalf("every session removed: %s, finished %v", r.statuses(got), got.FinishedAt)
	}
	for _, tg := range []Target{p1, p2, p3} {
		if e := target(t, r.st, tg.ID); e.Error != CodeSessionRemoved || e.FinishedAt == nil {
			t.Errorf("removed target %+v", e)
		}
	}
	if sch := get(t, r.st, "sc1"); !sch.Enabled || sch.Failures != 0 {
		t.Errorf("removed sessions counted as a failed run: enabled %v, failures %d", sch.Enabled, sch.Failures)
	}
	if v, err := r.svc.Get(t.Context(), "sc1"); err != nil || v.Unacknowledged != 0 {
		t.Errorf("view %+v, %v", v, err)
	}
	if n := r.sent(); len(n) != 0 {
		t.Errorf("the owner was told of the owner's own doing: %+v", n)
	}
	// What the agent reported before stands, told to nobody either.
	r.setNow(t0.Add(24 * time.Hour))
	r.pass()
	run = r.runs("sc1")[1]
	p3 = r.of(run, "p3")
	r.report(p3, OutcomeChanged, "Opened a PR.")
	remove(r.of(run, "p1"), false)
	remove(r.of(run, "p2"), true)
	remove(p3, true)
	r.pass()
	if got := r.runs("sc1")[1]; r.statuses(got) != "p1:unreported p2:unreported p3:changed" || got.FinishedAt == nil {
		t.Fatalf("one had reported: %s, finished %v", r.statuses(got), got.FinishedAt)
	}
	if e := target(t, r.st, p3.ID); e.Error != "" || e.Summary != "Opened a PR." {
		t.Errorf("removed after its report: %+v", e)
	}
	if n := r.sent(); len(n) != 0 {
		t.Errorf("notes %+v", n)
	}
	// A session that failed is a failed run all the same, archived or not; only the note is spared.
	r.setNow(t0.Add(48 * time.Hour))
	r.pass()
	run = r.runs("sc1")[2]
	for _, p := range []string{"p1", "p2", "p3"} {
		tg := r.of(run, p)
		r.end(tg, "failed")
		remove(tg, false)
	}
	r.pass()
	if got := r.runs("sc1")[2]; r.statuses(got) != "p1:failed p2:failed p3:failed" {
		t.Fatalf("failed and archived: %s", r.statuses(got))
	}
	if sch := get(t, r.st, "sc1"); sch.Failures != 1 || len(r.sent()) != 0 {
		t.Errorf("failures %d, want 1 and no note", sch.Failures)
	}
}

// Flow starts again: a target whose session ended meanwhile is ended by the first pass, a pending one is started,
// and one whose session is gone ends without a word.
func TestPass_afterRestart(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.Parallel = 2
	addSchedule(t, r.st, "sc1", "p1", "p2", "p3")
	r.pass()
	run := r.runs("sc1")[0]
	if got := r.statuses(run); got != "p1:running p2:running p3:pending" {
		t.Fatalf("before the restart: %s", got)
	}
	p1, p2 := r.of(run, "p1"), r.of(run, "p2")
	r.report(p1, OutcomeChanged, "Released 1.2.")
	// Down for an hour: one session ended, the other's row went with its project's sessions.
	r.end(p1, "done")
	r.fs.mu.Lock()
	delete(r.fs.states, *p2.SessionID)
	r.fs.mu.Unlock()
	r.advance(time.Hour)
	r.svc = r.service()
	r.svc.Parallel = 2
	r.pass()
	if got := r.statuses(r.runs("sc1")[0]); got != "p1:changed p2:unreported p3:running" {
		t.Fatalf("after the restart: %s", got)
	}
	if got := r.of(run, "p2"); got.Error != CodeSessionRemoved {
		t.Errorf("target of the deleted session %+v", got)
	}
	if n := r.sent(); len(n) != 1 || n[0].Body != "Released 1.2." {
		t.Errorf("notes %+v, want the one of the changed target", n)
	}
}

// A create that fails fails its target with the error's code: no session, a note that opens the schedule, and a
// failure the owner has to acknowledge. A create cut off by shutdown leaves the target pending.
func TestPass_createError(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.fs.createErr = apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, "no key")
	r.pass()
	run := r.runs("sc1")[0]
	if got := r.statuses(run); got != "p1:failed p2:failed" || run.FinishedAt == nil {
		t.Fatalf("run %s, finished %v", got, run.FinishedAt)
	}
	if got := r.of(run, "p1"); got.Error != "provider_unavailable" || got.SessionID != nil || got.StartedAt != nil {
		t.Errorf("target %+v", got)
	}
	notes := r.sent()
	if len(notes) != 2 || notes[0].URL != "/schedules/sc1" || notes[0].Kind != notify.KindTurnFailed ||
		notes[0].Body != "The scheduled run failed: provider_unavailable" {
		t.Errorf("notes %+v", notes)
	}
	v, err := r.svc.Get(t.Context(), "sc1")
	if err != nil || v.Unacknowledged != 2 || v.Running || v.Schedule.Failures != 1 {
		t.Errorf("view %+v, %v", v, err)
	}
	if err := r.svc.Acknowledge(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.svc.Get(t.Context(), "sc1"); v.Unacknowledged != 0 {
		t.Errorf("unacknowledged %d after the acknowledge", v.Unacknowledged)
	}
	if err := r.svc.Acknowledge(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("acknowledge of no schedule: %v", err)
	}

	// Shutdown during a create: nothing is known of it, the target waits for the next start.
	if _, err := r.svc.RunNow(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.fs.createErr, r.fs.creating = context.Canceled, cancel
	if err := r.svc.startPending(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("start cut off by shutdown: %v", err)
	}
	if got := r.statuses(r.runs("sc1")[1]); got != "p1:pending p2:pending" || len(r.sent()) != 0 {
		t.Errorf("after a shutdown mid-create: %s", got)
	}
}

// A run ends when none of its targets is open. Three runs in a row that failed in every project disable the
// schedule; a run in which one project did not fail starts the count again.
func TestPass_failuresDisable(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	day := 0
	// run plays the next slot: both sessions end as given.
	run := func(first, second string) Run {
		t.Helper()
		r.setNow(t0.Add(time.Duration(day) * 24 * time.Hour))
		day++
		r.pass()
		runs := r.runs("sc1")
		cur := runs[len(runs)-1]
		r.end(r.of(cur, "p1"), first)
		r.pass()
		if got := r.runs("sc1")[len(runs)-1]; got.FinishedAt != nil {
			t.Fatalf("run finished with a target open: %s", r.statuses(got))
		}
		r.endQuiet(r.of(cur, "p2"), second)
		r.pass()
		got := r.runs("sc1")[len(runs)-1]
		if got.FinishedAt == nil {
			t.Fatalf("run not finished: %s", r.statuses(got))
		}
		return got
	}
	failures := func() int { return get(t, r.st, "sc1").Failures }
	run("failed", "failed")
	run("failed", "failed")
	if failures() != 2 {
		t.Fatalf("failures %d after two failed runs", failures())
	}
	run("failed", "done")
	if sch := get(t, r.st, "sc1"); sch.Failures != 0 || !sch.Enabled {
		t.Fatalf("after a run that did not fail everywhere: %+v", sch)
	}
	run("failed", "failed")
	run("failed", "failed")
	if sch := get(t, r.st, "sc1"); sch.Failures != 2 || !sch.Enabled {
		t.Fatalf("before the third failed run: %+v", sch)
	}
	run("failed", "failed")
	sch := get(t, r.st, "sc1")
	if sch.Enabled || sch.DisabledReason != ReasonFailures || sch.NextRunAt != nil || sch.Failures != MaxFailures {
		t.Fatalf("after three failed runs: %+v", sch)
	}
	if _, err := r.svc.Update(t.Context(), "sc1", Patch{Name: ptr("Renamed")}); err != nil {
		t.Fatal(err)
	}
	sch = get(t, r.st, "sc1")
	if sch.Enabled || sch.DisabledReason != ReasonFailures || sch.NextRunAt != nil || sch.Name != "Renamed" {
		t.Errorf("an edit re-enabled it: %+v", sch)
	}
	// No slot comes any more.
	r.advance(72 * time.Hour)
	r.pass()
	if n := len(r.runs("sc1")); n != 6 {
		t.Errorf("%d runs, a disabled schedule ran", n)
	}
	// Only the owner's switch brings it back, with a clean count and the next slot.
	v, err := r.svc.Update(t.Context(), "sc1", Patch{Enabled: ptr(true)})
	if err != nil || !v.Schedule.Enabled || v.Schedule.DisabledReason != "" || v.Schedule.Failures != 0 ||
		v.Schedule.NextRunAt == nil || !v.Schedule.NextRunAt.After(r.clock()) {
		t.Errorf("re-enabled: %+v, %v", v.Schedule, err)
	}
}

// A schedule whose last project is deleted is disabled, and old runs are pruned, by the pass.
func TestPass_projectlessAndPrune(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	addSchedule(t, r.st, "sc2", "p2")
	r.pass()
	for _, id := range []string{"sc1", "sc2"} {
		r.endQuiet(r.of(r.runs(id)[0], "p"+id[2:]), "done")
	}
	r.pass()
	if _, err := r.st.DB.ExecContext(t.Context(), `DELETE FROM sessions WHERE project_id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.DB.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Minute)
	r.pass()
	if sch := get(t, r.st, "sc1"); sch.Enabled || sch.DisabledReason != ReasonNoProjects {
		t.Errorf("schedule without a project: %+v", sch)
	}
	if sch := get(t, r.st, "sc2"); !sch.Enabled {
		t.Errorf("the other schedule: %+v", sch)
	}
	// Not within the day; then, past KeepFor, the old run goes.
	if n := len(r.runs("sc1")); n != 1 {
		t.Fatalf("%d runs of sc1", n)
	}
	if err := r.st.SetEnabled(t.Context(), "sc2", false, nil, r.clock()); err != nil {
		t.Fatal(err)
	}
	r.advance(KeepFor + time.Hour)
	r.pass()
	if n := len(r.runs("sc1")); n != 0 {
		t.Errorf("%d runs of sc1 after %v, want them pruned", n, KeepFor)
	}
}

// A pass that fails does not stop the loop: the next tick's pass does the work.
func TestRunSchedules_goesOnAfterAFailedPass(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.endQuiet(p1, "done")
	r.fs.mu.Lock()
	r.fs.stateErrs = 3
	r.fs.mu.Unlock()
	r.svc.Tick = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoSchedules(ctx)
	waittest.For(t, "the target ended by a pass after the failed ones", func() bool {
		tg, err := r.st.Target(t.Context(), p1.ID)
		return err == nil && tg.Status == StatusUnreported
	})
	r.fs.mu.Lock()
	fails := r.fs.stateFails
	r.fs.mu.Unlock()
	if fails != 3 {
		t.Errorf("%d passes failed before the one that worked, want 3", fails)
	}
	cancel()
	r.svc.WaitSchedules()
}

// RunNow wakes the loop: the manual run's session starts without waiting for the tick.
func TestRunNow_wakesTheLoop(t *testing.T) {
	r := newWorkerRig(t)
	sch := addSchedule(t, r.st, "sc1", "p1")
	addSchedule(t, r.st, "sc0", "p2")
	// Not due, and paused: a manual run takes it all the same and leaves the slot alone.
	if err := r.st.SetEnabled(t.Context(), sch.ID, false, nil, t0); err != nil {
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
	if _, err := r.svc.RunNow(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("run of no schedule: %v", err)
	}
	if got := get(t, r.st, "sc1"); got.Enabled || got.NextRunAt != nil {
		t.Errorf("a manual run changed the schedule: %+v", got)
	}
	cancel()
	r.svc.WaitSchedules()
	if n := len(r.runs("sc1")); n != 1 {
		t.Errorf("%d runs, want the manual one", n)
	}
}

// Every change the page shows is published with the schedule's id.
func TestPublish(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	count := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		n := len(r.published)
		for _, id := range r.published {
			if id != "sc1" {
				t.Errorf("published %q", id)
			}
		}
		r.published = nil
		return n
	}
	r.pass() // the claim, the start
	if n := count(); n < 2 {
		t.Errorf("claim and start published %d times", n)
	}
	r.pass()
	if n := count(); n != 0 {
		t.Errorf("a pass with nothing to do published %d times", n)
	}
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "x")
	if n := count(); n != 1 {
		t.Errorf("a report published %d times", n)
	}
	r.endQuiet(p1, "done")
	r.pass() // the end, the run's end
	if n := count(); n < 2 {
		t.Errorf("a target's end published %d times", n)
	}
	removed := ""
	r.svc.Removed = func(id string) { removed = id }
	if err := r.svc.Delete(t.Context(), "sc1"); err != nil || removed != "sc1" {
		t.Errorf("delete: %v, removed %q", err, removed)
	}
	if err := r.svc.Delete(t.Context(), "sc1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	// Its session stays, and a late note of it is nobody's.
	if _, err := r.fs.RunState(t.Context(), *p1.SessionID); err != nil {
		t.Errorf("the deleted schedule's session: %v", err)
	}
	if r.svc.SessionEnded(t.Context(), *p1.SessionID, false, "") {
		t.Error("a deleted schedule's session is still the schedule's")
	}
}
