package schedules

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// t0 is Thursday 10 Dec 2026, 09:00 in Zurich.
var t0 = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// newStore is a store on a fresh database with the projects p1, p2 and p3.
func newStore(t *testing.T) SQL {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"p1", "p2", "p3"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, id, "project "+id); err != nil {
			t.Fatal(err)
		}
	}
	return SQL{DB: db}
}

// addSchedule stores an enabled schedule due at t0 for the projects.
func addSchedule(t *testing.T, s SQL, id string, projectIDs ...string) Schedule {
	t.Helper()
	sch := Schedule{ID: id, Name: "Nightly " + id, Prompt: "check the deps", ProjectIDs: projectIDs, Provider: "claude",
		Model: "m", ClaudeAuth: "subscription_token", Mode: "auto", IntervalText: "every day", CronTemplate: "~ 7~22 * * *",
		Cron: "0 9 * * *", TimeZone: "Europe/Zurich", Enabled: true, NextRunAt: &t0, CreatedAt: t0.Add(-time.Hour)}
	if err := s.Create(t.Context(), sch); err != nil {
		t.Fatal(err)
	}
	return sch
}

func addSession(t *testing.T, s SQL, id, projectID string) {
	t.Helper()
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
		VALUES (?, ?, ?, 'claude', 'm', 'auto', 'b')`, id, projectID, id); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, s SQL, id string) Schedule {
	t.Helper()
	sch, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func target(t *testing.T, s SQL, id string) Target {
	t.Helper()
	tg, err := s.Target(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

// claim is a timed claim at now that must give a run.
func claim(t *testing.T, s SQL, id string, now time.Time) Run {
	t.Helper()
	next := now.Add(24 * time.Hour)
	run, err := s.Claim(t.Context(), id, now, &next, now, false)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// start makes the target running with a new session named after it.
func start(t *testing.T, s SQL, tg Target, at time.Time) string {
	t.Helper()
	sid := "se-" + tg.ID
	addSession(t, s, sid, *tg.ProjectID)
	if ok, err := s.StartTarget(t.Context(), tg.ID, sid, at); err != nil || !ok {
		t.Fatalf("StartTarget = %v, %v", ok, err)
	}
	return sid
}

func projectsOf(r Run) []string {
	var out []string
	for _, tg := range r.Targets {
		out = append(out, *tg.ProjectID)
	}
	return out
}

func TestCreateGetListCount(t *testing.T) {
	s := newStore(t)
	want := addSchedule(t, s, "a", "p2", "p1")
	addSchedule(t, s, "b", "p3")
	got := get(t, s, "a")
	if !slices.Equal(got.ProjectIDs, []string{"p2", "p1"}) {
		t.Errorf("projects = %v, want the order given", got.ProjectIDs)
	}
	if got.Name != want.Name || got.Prompt != want.Prompt || got.Model != "m" || got.Effort != "default" ||
		got.ClaudeAuth != "subscription_token" || got.Mode != "auto" || got.Cron != want.Cron ||
		got.CronTemplate != want.CronTemplate || got.IntervalText != want.IntervalText || got.TimeZone != "Europe/Zurich" ||
		!got.Enabled || got.DisabledReason != "" || got.DisabledAt != nil || got.Failures != 0 ||
		got.NextRunAt == nil || !got.NextRunAt.Equal(t0) || !got.CreatedAt.Equal(t0.Add(-time.Hour)) {
		t.Errorf("schedule = %+v", got)
	}
	list, err := s.List(t.Context())
	if err != nil || len(list) != 2 || list[0].ID != "a" || !slices.Equal(list[1].ProjectIDs, []string{"p3"}) {
		t.Errorf("List = %+v, %v", list, err)
	}
	if n, err := s.Count(t.Context()); err != nil || n != 2 {
		t.Errorf("Count = %d, %v", n, err)
	}
	if _, err := s.Get(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a missing schedule: %v", err)
	}
	if err := s.Delete(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
	}
}

func TestDue(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	addSchedule(t, s, "b", "p1")
	addSchedule(t, s, "c", "p1")
	later := t0.Add(time.Hour)
	if err := s.SetEnabled(t.Context(), "b", true, &later, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(t.Context(), "c", false, nil, t0); err != nil {
		t.Fatal(err)
	}
	ids := func(now time.Time) []string {
		due, err := s.Due(t.Context(), now, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, sch := range due {
			out = append(out, sch.ID)
		}
		return out
	}
	if got := ids(t0.Add(-time.Second)); len(got) != 0 {
		t.Errorf("due before the slot: %v", got)
	}
	if got := ids(t0); !slices.Equal(got, []string{"a"}) {
		t.Errorf("due at the slot: %v", got)
	}
	if got := ids(later); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("due later: %v, want earliest slot first and the paused one left out", got)
	}
}

func TestClaim_concurrentTimedClaimsOneWins(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	next := t0.Add(24 * time.Hour)
	const n = 8
	errs := make([]error, n)
	runs := make([]Run, n)
	var wg sync.WaitGroup
	begin := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-begin
			runs[i], errs[i] = s.Claim(t.Context(), "a", t0, &next, t0, false)
		})
	}
	close(begin)
	wg.Wait()
	won := 0
	for i, err := range errs {
		switch {
		case err == nil:
			won++
			if got := projectsOf(runs[i]); !slices.Equal(got, []string{"p1", "p2"}) {
				t.Errorf("winner's targets = %v", got)
			}
		case !errors.Is(err, ErrNotDue):
			t.Errorf("claim %d: %v, want ErrNotDue", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d claims won, want 1", won)
	}
	stored, err := s.Runs(t.Context(), "a", 10)
	if err != nil || len(stored) != 1 || len(stored[0].Targets) != 2 {
		t.Fatalf("runs = %+v, %v; want the one run with two targets", stored, err)
	}
	if got := get(t, s, "a"); got.NextRunAt == nil || !got.NextRunAt.Equal(next) {
		t.Errorf("next_run_at = %v, want %v", got.NextRunAt, next)
	}
}

func TestClaim_leavesOutProjectsWithAnOpenTarget(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	first := claim(t, s, "a", t0)
	if first.Manual || !first.SlotAt.Equal(t0) || !first.StartedAt.Equal(t0) || first.FinishedAt != nil {
		t.Errorf("run = %+v", first)
	}
	if tg := first.Targets[0]; tg.Status != StatusPending || tg.ProjectName != "project p1" || tg.SessionID != nil {
		t.Errorf("target = %+v", tg)
	}
	// p1 runs on, p2 ends: the next slot takes p2 only.
	start(t, s, first.Targets[0], t0)
	if ok, err := s.FailTarget(t.Context(), first.Targets[1].ID, "sandbox_unavailable", t0); err != nil || !ok {
		t.Fatalf("FailTarget = %v, %v", ok, err)
	}
	day2 := t0.Add(24 * time.Hour)
	second := claim(t, s, "a", day2)
	if got := projectsOf(second); !slices.Equal(got, []string{"p2"}) {
		t.Fatalf("second run's projects = %v, want p2 alone", got)
	}
	// Both open now: the slot starts nothing, and is taken all the same.
	day3, day4 := day2.Add(24*time.Hour), day2.Add(48*time.Hour)
	if _, err := s.Claim(t.Context(), "a", day3, &day4, day3, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("claim with every project open: %v, want ErrBusy", err)
	}
	if got := get(t, s, "a"); got.NextRunAt == nil || !got.NextRunAt.Equal(day4) {
		t.Errorf("next_run_at = %v, want it moved to %v", got.NextRunAt, day4)
	}
	if runs, err := s.Runs(t.Context(), "a", 10); err != nil || len(runs) != 2 {
		t.Errorf("%d runs, %v; want no run row for the busy slot", len(runs), err)
	}
	if n, err := s.OpenTargets(t.Context(), "a"); err != nil || n != 2 {
		t.Errorf("OpenTargets = %d, %v", n, err)
	}
	// Another schedule on the same projects is not held up.
	addSchedule(t, s, "b", "p1")
	if got := projectsOf(claim(t, s, "b", t0)); !slices.Equal(got, []string{"p1"}) {
		t.Errorf("other schedule's run = %v", got)
	}
}

func TestClaim_notDue(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	next := t0.Add(24 * time.Hour)
	if _, err := s.Claim(t.Context(), "a", t0.Add(-time.Minute), &next, t0, false); !errors.Is(err, ErrNotDue) {
		t.Errorf("claim before the slot: %v", err)
	}
	if err := s.SetEnabled(t.Context(), "a", false, nil, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(t.Context(), "a", t0, &next, t0, false); !errors.Is(err, ErrNotDue) {
		t.Errorf("claim of a paused schedule: %v", err)
	}
	if _, err := s.Claim(t.Context(), "nope", t0, &next, t0, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("claim of a missing schedule: %v", err)
	}
	if runs, err := s.Runs(t.Context(), "a", 10); err != nil || len(runs) != 0 {
		t.Errorf("runs = %+v, %v", runs, err)
	}
}

func TestClaim_manualLeavesNextRunAt(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	now := t0.Add(-3 * time.Hour)
	run, err := s.Claim(t.Context(), "a", now, nil, now, true)
	if err != nil {
		t.Fatal(err)
	}
	if !run.Manual || len(run.Targets) != 2 {
		t.Errorf("run = %+v", run)
	}
	if got := get(t, s, "a"); got.NextRunAt == nil || !got.NextRunAt.Equal(t0) {
		t.Errorf("next_run_at = %v, want it untouched at %v", got.NextRunAt, t0)
	}
	if _, err := s.Claim(t.Context(), "a", now, nil, now, true); !errors.Is(err, ErrBusy) {
		t.Errorf("second manual claim: %v, want ErrBusy", err)
	}
	if got := get(t, s, "a"); got.NextRunAt == nil || !got.NextRunAt.Equal(t0) {
		t.Errorf("next_run_at after the busy manual claim = %v", got.NextRunAt)
	}
	// The timed slot is still there to take, and finds the projects busy.
	next := t0.Add(24 * time.Hour)
	if _, err := s.Claim(t.Context(), "a", t0, &next, t0, false); !errors.Is(err, ErrBusy) {
		t.Errorf("timed claim: %v", err)
	}
}

func TestDisable_survivesAStaleEdit(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	stale := get(t, s, "a")
	if err := s.SetFailures(t.Context(), "a", 3); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(time.Minute)
	if ok, err := s.Disable(t.Context(), "a", ReasonFailures, at); err != nil || !ok {
		t.Fatalf("Disable = %v, %v", ok, err)
	}
	if ok, err := s.Disable(t.Context(), "a", ReasonNoProjects, at.Add(time.Minute)); err != nil || ok {
		t.Fatalf("Disable of a disabled schedule = %v, %v", ok, err)
	}
	// The edit read the schedule while it was enabled and brings a next slot along.
	stale.Name, stale.Cron, stale.ProjectIDs = "Renamed", "30 10 * * *", []string{"p2", "p3"}
	stale.NextRunAt, stale.UpdatedAt = ptr(t0.Add(26*time.Hour)), at.Add(time.Hour)
	if err := s.SaveEdit(t.Context(), stale, true, true); err != nil {
		t.Fatal(err)
	}
	got := get(t, s, "a")
	if got.Name != "Renamed" || got.Cron != "30 10 * * *" || !slices.Equal(got.ProjectIDs, []string{"p2", "p3"}) ||
		!got.UpdatedAt.Equal(at.Add(time.Hour)) {
		t.Errorf("edit not stored: %+v", got)
	}
	if got.Enabled || got.DisabledReason != ReasonFailures || got.DisabledAt == nil || !got.DisabledAt.Equal(at) ||
		got.NextRunAt != nil || got.Failures != 3 {
		t.Errorf("the edit wrote over the disable: %+v", got)
	}
	// Projects left alone by an edit that names none.
	got.Name, got.ProjectIDs = "Again", nil
	if err := s.SaveEdit(t.Context(), got, true, false); err != nil {
		t.Fatal(err)
	}
	if got = get(t, s, "a"); got.Name != "Again" || len(got.ProjectIDs) != 2 {
		t.Errorf("after an edit without projects: %+v", got)
	}
	// The name and who wrote it are the row's unless the edit changes them: the copy's may be older than the helper's.
	got.Name, got.NameSource, got.Effort = "Read before", SourcePrompt, "high"
	if err := s.SaveEdit(t.Context(), got, false, false); err != nil {
		t.Fatal(err)
	}
	if got = get(t, s, "a"); got.Name != "Again" || got.NameSource == SourcePrompt || got.Effort != "high" {
		t.Errorf("after an edit that does not change the name: %+v", got)
	}
	// Enabling clears what the disable left.
	next := t0.Add(48 * time.Hour)
	if err := s.SetEnabled(t.Context(), "a", true, &next, t0); err != nil {
		t.Fatal(err)
	}
	got = get(t, s, "a")
	if !got.Enabled || got.DisabledReason != "" || got.DisabledAt != nil || got.Failures != 0 ||
		got.NextRunAt == nil || !got.NextRunAt.Equal(next) {
		t.Errorf("after enabling: %+v", got)
	}
	// A new interval of an enabled schedule moves the slot to its cron's.
	got.NextRunAt = ptr(t0.Add(72 * time.Hour))
	if err := s.SaveEdit(t.Context(), got, true, true); err != nil {
		t.Fatal(err)
	}
	if got = get(t, s, "a"); got.NextRunAt == nil || !got.NextRunAt.Equal(t0.Add(72*time.Hour)) {
		t.Errorf("next_run_at after an edit while enabled = %v", got.NextRunAt)
	}
	if err := s.SaveEdit(t.Context(), Schedule{ID: "nope"}, true, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("SaveEdit of a missing schedule: %v", err)
	}
	if err := s.SetEnabled(t.Context(), "nope", true, nil, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetEnabled of a missing schedule: %v", err)
	}
}

// What Flow changes of a schedule's row by itself and the API shows (a disable, a claimed slot) moves updated_at on,
// past what it was even when the statement's own time is not: the page drops an answer older than what the stream
// showed, and an edit read just before must lose to the change made after it.
func TestFlowsOwnChangesMoveUpdatedAt(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"claimed", "failing", "projectless", "ahead"} {
		addSchedule(t, s, id, "p1")
	}
	created := get(t, s, "claimed").UpdatedAt
	at := t0.Add(time.Minute)
	moved := func(what, id string, want time.Time) {
		t.Helper()
		if got := get(t, s, id).UpdatedAt; !got.Equal(want) {
			t.Errorf("%s: updated_at %v, want %v", what, got, want)
		}
	}
	if _, err := s.Claim(t.Context(), "claimed", at, ptr(t0.Add(24*time.Hour)), t0, false); err != nil {
		t.Fatal(err)
	}
	moved("a timed claim", "claimed", at)
	// A manual run leaves the row as it is, and so does the failure count, which the API does not show.
	if _, err := s.Claim(t.Context(), "failing", at, nil, at, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFailures(t.Context(), "failing", 2); err != nil {
		t.Fatal(err)
	}
	moved("a manual claim and a failure count", "failing", created)
	if ok, err := s.Disable(t.Context(), "failing", ReasonFailures, at); err != nil || !ok {
		t.Fatalf("Disable = %v, %v", ok, err)
	}
	moved("a disable", "failing", at)
	if _, err := s.DB.ExecContext(t.Context(), `DELETE FROM schedule_projects WHERE schedule_id = 'projectless'`); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.DisableProjectless(t.Context(), at); err != nil || !slices.Equal(ids, []string{"projectless"}) {
		t.Fatalf("DisableProjectless = %v, %v", ids, err)
	}
	moved("a disable for no projects", "projectless", at)

	// An edit took its time after the worker took its own, and wrote first.
	edit := get(t, s, "ahead")
	edit.UpdatedAt = at.Add(time.Second)
	if err := s.SaveEdit(t.Context(), edit, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(t.Context(), "ahead", at, ptr(t0.Add(24*time.Hour)), t0, false); err != nil {
		t.Fatal(err)
	}
	moved("a claim behind an edit", "ahead", edit.UpdatedAt.Add(time.Millisecond))
	if ok, err := s.Disable(t.Context(), "ahead", ReasonFailures, at); err != nil || !ok {
		t.Fatalf("Disable = %v, %v", ok, err)
	}
	moved("a disable behind an edit", "ahead", edit.UpdatedAt.Add(2*time.Millisecond))
}

// The helper's name lands only on a row that still waits for it: its name the prompt's first line, its prompt the
// one the name was written for. It moves updated_at on as Flow's other changes do.
func TestHelperName(t *testing.T) {
	s := newStore(t)
	at := t0.Add(time.Minute)
	for id, source := range map[string]string{"waiting": SourcePrompt, "edited": SourcePrompt, "owner": SourceOwner,
		"helper": SourceHelper, "old": ""} {
		sch := addSchedule(t, s, id, "p1")
		sch.NameSource = source
		if err := s.SaveEdit(t.Context(), sch, true, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		id, prompt string
		want       bool
	}{
		{"waiting", "check the deps", true},
		{"waiting", "check the deps", false}, // named already: a second answer for the same prompt renames nothing
		{"edited", "another prompt", false},
		{"owner", "check the deps", false},
		{"helper", "check the deps", false},
		{"old", "check the deps", false},
		{"nope", "check the deps", false},
	} {
		before := Schedule{}
		if tc.id != "nope" {
			before = get(t, s, tc.id)
		}
		ok, err := s.HelperName(t.Context(), tc.id, "Bump deps", tc.prompt, at)
		if err != nil || ok != tc.want {
			t.Errorf("%s for %q: %v, %v, want %v", tc.id, tc.prompt, ok, err, tc.want)
		}
		if tc.id == "nope" {
			continue
		}
		got := get(t, s, tc.id)
		if tc.want {
			if got.Name != "Bump deps" || got.NameSource != SourceHelper || !got.UpdatedAt.After(before.UpdatedAt) ||
				got.Prompt != before.Prompt || !got.Enabled || got.NextRunAt == nil || !got.NextRunAt.Equal(t0) {
				t.Errorf("%s: %+v", tc.id, got)
			}
		} else if got.Name != before.Name || got.NameSource != before.NameSource || !got.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("%s: a refused rename changed %+v", tc.id, got)
		}
	}
}

// An edit that read the schedule before the worker claimed its slot writes the edit and not the slot it read: the
// claimed slot would come due again.
func TestSaveEdit_keepsAClaimedSlot(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	read := get(t, s, "a")
	claim(t, s, "a", t0)
	claimed := t0.Add(24 * time.Hour)
	read.Name, read.UpdatedAt = "Renamed", t0.Add(time.Minute)
	if err := s.SaveEdit(t.Context(), read, true, false); err != nil {
		t.Fatal(err)
	}
	got := get(t, s, "a")
	if got.Name != "Renamed" || got.NextRunAt == nil || !got.NextRunAt.Equal(claimed) {
		t.Errorf("after the edit: name %q, next_run_at %v, want the claimed %v", got.Name, got.NextRunAt, claimed)
	}
	if due, err := s.Due(t.Context(), t0.Add(time.Minute), 10); err != nil || len(due) != 0 {
		t.Errorf("due after the edit: %+v, %v", due, err)
	}
}

func TestSetEnabled_pauseKeepsFlowsReason(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	if _, err := s.Disable(t.Context(), "a", ReasonFailures, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(t.Context(), "a", false, nil, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, "a"); got.DisabledReason != ReasonFailures || !got.DisabledAt.Equal(t0) {
		t.Errorf("pausing a disabled schedule: %+v", got)
	}
}

func TestTargetLifecycle(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2", "p3")
	run := claim(t, s, "a", t0)
	pending, err := s.PendingTargets(t.Context(), 2)
	if err != nil || len(pending) != 2 || pending[0].ID != run.Targets[0].ID || pending[1].ID != run.Targets[1].ID {
		t.Fatalf("PendingTargets = %+v, %v; want the first two in project order", pending, err)
	}
	// A report can come before the target names its session: kept, and still there once it runs.
	if err := s.Report(t.Context(), run.Targets[0].ID, OutcomeChanged, "Early."); err != nil {
		t.Errorf("Report before the start: %v", err)
	}
	sid := start(t, s, run.Targets[0], t0.Add(time.Second))
	if got := target(t, s, run.Targets[0].ID); got.ReportedOutcome != OutcomeChanged || got.Summary != "Early." {
		t.Errorf("the early report after the start: %+v", got)
	}
	if ok, err := s.StartTarget(t.Context(), run.Targets[0].ID, sid, t0); err != nil || ok {
		t.Errorf("second StartTarget = %v, %v", ok, err)
	}
	if ok, err := s.FailTarget(t.Context(), run.Targets[0].ID, "x", t0); err != nil || ok {
		t.Errorf("FailTarget of a running target = %v, %v", ok, err)
	}
	if list, err := s.RunningTargets(t.Context()); err != nil || len(list) != 1 {
		t.Errorf("RunningTargets = %+v, %v", list, err)
	}
	running, err := s.RunningTargets(t.Context())
	if err != nil || len(running) != 1 || running[0].SessionID == nil || *running[0].SessionID != sid ||
		running[0].StartedAt == nil || !running[0].StartedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("RunningTargets = %+v, %v", running, err)
	}
	// The last report wins.
	if err := s.Report(t.Context(), run.Targets[0].ID, OutcomeChanged, "Opened a pull request."); err != nil {
		t.Fatal(err)
	}
	if err := s.Report(t.Context(), run.Targets[0].ID, OutcomeNothing, "All dependencies are current."); err != nil {
		t.Fatal(err)
	}
	if err := s.Report(t.Context(), "other", OutcomeNothing, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Report on no target: %v", err)
	}
	byS, err := s.TargetBySession(t.Context(), sid)
	if err != nil || byS.ID != run.Targets[0].ID || byS.ReportedOutcome != OutcomeNothing ||
		byS.Summary != "All dependencies are current." {
		t.Fatalf("TargetBySession = %+v, %v", byS, err)
	}
	if _, err := s.TargetBySession(t.Context(), "other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("TargetBySession of a session without one: %v", err)
	}

	// Finalize ends it once.
	end := t0.Add(time.Minute)
	fin := Final{Status: StatusNothing, At: end, DurationMs: 59000, CostUSD: ptr(0.25)}
	if ok, err := s.Finalize(t.Context(), byS.ID, fin); err != nil || !ok {
		t.Fatalf("Finalize = %v, %v", ok, err)
	}
	again := Final{Status: StatusFailed, Error: "timeout", At: end.Add(time.Hour), DurationMs: 1}
	if ok, err := s.Finalize(t.Context(), byS.ID, again); err != nil || ok {
		t.Fatalf("second Finalize = %v, %v; want no change", ok, err)
	}
	got := target(t, s, byS.ID)
	if got.Status != StatusNothing || got.Error != "" || got.FinishedAt == nil || !got.FinishedAt.Equal(end) ||
		got.DurationMs == nil || *got.DurationMs != 59000 || got.CostUSD == nil || *got.CostUSD != 0.25 || !got.ArchivePending {
		t.Errorf("finalized target = %+v", got)
	}
	if ok, err := s.Finalize(t.Context(), run.Targets[1].ID, fin); err != nil || ok {
		t.Errorf("Finalize of a pending target = %v, %v", ok, err)
	}
	if _, err := s.Finalize(t.Context(), byS.ID, Final{Status: StatusRunning}); err == nil {
		t.Error("Finalize took a status that is not final")
	}
	// A report after the end is refused.
	if err := s.Report(t.Context(), byS.ID, OutcomeChanged, "late"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Report after the end: %v", err)
	}
	if list, _ := s.RunningTargets(t.Context()); len(list) != 0 {
		t.Errorf("RunningTargets after the end = %+v", list)
	}
}

func TestNothingToArchive(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2", "p3")
	run := claim(t, s, "a", t0)
	for i, status := range []string{StatusNothing, StatusNothing, StatusChanged} {
		start(t, s, run.Targets[i], t0)
		if _, err := s.Finalize(t.Context(), run.Targets[i].ID, Final{Status: status, At: t0}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func() []string {
		list, err := s.NothingToArchive(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tg := range list {
			out = append(out, tg.ID)
		}
		return out
	}
	a, b := run.Targets[0].ID, run.Targets[1].ID
	if got := ids(); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("NothingToArchive = %v, want the two nothing targets", got)
	}
	// A failed attempt keeps the target on the list.
	for want := 1; want <= 2; want++ {
		if n, err := s.IncArchiveTries(t.Context(), a); err != nil || n != want {
			t.Fatalf("IncArchiveTries = %d, %v; want %d", n, err, want)
		}
	}
	if got := ids(); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("after failed attempts: %v", got)
	}
	// Archived: off the list for good, also when the owner brings the session back (archived_at NULL as before).
	if err := s.ArchiveDone(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if got := ids(); !slices.Equal(got, []string{a}) {
		t.Fatalf("after ArchiveDone: %v", got)
	}
	if ok, err := s.FlipChanged(t.Context(), a); err != nil || !ok {
		t.Fatalf("FlipChanged = %v, %v", ok, err)
	}
	if got := ids(); len(got) != 0 {
		t.Fatalf("after FlipChanged: %v", got)
	}
	if tg := target(t, s, a); tg.Status != StatusChanged || tg.ArchivePending || tg.ArchiveTries != 2 {
		t.Errorf("flipped target = %+v", tg)
	}
	if ok, err := s.FlipChanged(t.Context(), run.Targets[2].ID); err != nil || ok {
		t.Errorf("FlipChanged of a changed target = %v, %v", ok, err)
	}
	if _, err := s.IncArchiveTries(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("IncArchiveTries of a missing target: %v", err)
	}
}

func TestAcknowledge(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	run := claim(t, s, "a", t0)
	// p1 fails without a session; p2's session fails, which the sidebar shows.
	if _, err := s.FailTarget(t.Context(), run.Targets[0].ID, "sandbox_unavailable", t0); err != nil {
		t.Fatal(err)
	}
	sid := start(t, s, run.Targets[1], t0)
	if _, err := s.Finalize(t.Context(), run.Targets[1].ID, Final{Status: StatusFailed, Error: "timeout", At: t0}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Unacknowledged(t.Context(), "a"); err != nil || n != 1 {
		t.Fatalf("Unacknowledged = %d, %v; want 1", n, err)
	}
	// The session's deletion does not make its target one that never had a session.
	if _, err := s.DB.ExecContext(t.Context(), `DELETE FROM sessions WHERE id = ?`, sid); err != nil {
		t.Fatal(err)
	}
	if tg := target(t, s, run.Targets[1].ID); tg.SessionID != nil || tg.Status != StatusFailed || tg.Error != "timeout" {
		t.Errorf("target after its session's deletion = %+v", tg)
	}
	if n, _ := s.Unacknowledged(t.Context(), "a"); n != 1 {
		t.Fatalf("Unacknowledged after a session's deletion = %d, want 1", n)
	}
	at := t0.Add(time.Hour)
	if err := s.Acknowledge(t.Context(), "a", at); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Unacknowledged(t.Context(), "a"); n != 0 {
		t.Errorf("Unacknowledged after Acknowledge = %d", n)
	}
	if tg := target(t, s, run.Targets[0].ID); tg.AcknowledgedAt == nil || !tg.AcknowledgedAt.Equal(at) || tg.Error != "sandbox_unavailable" {
		t.Errorf("acknowledged target = %+v", tg)
	}
	if tg := target(t, s, run.Targets[1].ID); tg.AcknowledgedAt != nil {
		t.Errorf("a target that had a session was acknowledged: %+v", tg)
	}
	// A changed target whose session Flow set aside counts as unacknowledged until the owner acknowledges it; one
	// whose session stayed in the main list does not.
	next := t0.Add(24 * time.Hour)
	run2 := claim(t, s, "a", next)
	for _, tg := range run2.Targets {
		start(t, s, tg, next)
		if _, err := s.Finalize(t.Context(), tg.ID, Final{Status: StatusChanged, At: next}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MarkSetAside(t.Context(), run2.Targets[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Unacknowledged(t.Context(), "a"); err != nil || n != 1 {
		t.Fatalf("Unacknowledged with a set-aside changed target = %d, %v; want 1", n, err)
	}
	if err := s.Acknowledge(t.Context(), "a", next.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Unacknowledged(t.Context(), "a"); n != 0 {
		t.Errorf("Unacknowledged after the set-aside target was acknowledged = %d", n)
	}
	if tg := target(t, s, run2.Targets[0].ID); tg.AcknowledgedAt == nil || !tg.SetAside {
		t.Errorf("set-aside target not acknowledged: %+v", tg)
	}
	if tg := target(t, s, run2.Targets[1].ID); tg.AcknowledgedAt != nil || tg.SetAside {
		t.Errorf("a changed target that was not set aside was counted: %+v", tg)
	}
}

func TestFinishRun(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	run := claim(t, s, "a", t0)
	if _, err := s.FailTarget(t.Context(), run.Targets[0].ID, "x", t0); err != nil {
		t.Fatal(err)
	}
	if fin, _, err := s.FinishRun(t.Context(), run.ID, t0); err != nil || fin {
		t.Fatalf("FinishRun with an open target = %v, %v", fin, err)
	}
	open, err := s.UnfinishedRuns(t.Context())
	if err != nil || len(open) != 1 || open[0].ID != run.ID {
		t.Fatalf("UnfinishedRuns = %+v, %v", open, err)
	}
	if _, err := s.FailTarget(t.Context(), run.Targets[1].ID, "x", t0); err != nil {
		t.Fatal(err)
	}
	end := t0.Add(time.Minute)
	if fin, all, err := s.FinishRun(t.Context(), run.ID, end); err != nil || !fin || !all {
		t.Fatalf("FinishRun = %v, %v, %v; want finished with every target failed", fin, all, err)
	}
	if fin, _, err := s.FinishRun(t.Context(), run.ID, end.Add(time.Hour)); err != nil || fin {
		t.Fatalf("second FinishRun = %v, %v", fin, err)
	}
	last, err := s.LastRun(t.Context(), "a")
	if err != nil || last == nil || last.FinishedAt == nil || !last.FinishedAt.Equal(end) || len(last.Targets) != 2 {
		t.Fatalf("LastRun = %+v, %v", last, err)
	}
	if open, _ := s.UnfinishedRuns(t.Context()); len(open) != 0 {
		t.Errorf("UnfinishedRuns after the end = %+v", open)
	}

	// One target of two failed: not a failed run.
	day2 := t0.Add(24 * time.Hour)
	run = claim(t, s, "a", day2)
	if _, err := s.FailTarget(t.Context(), run.Targets[0].ID, "x", day2); err != nil {
		t.Fatal(err)
	}
	start(t, s, run.Targets[1], day2)
	if _, err := s.Finalize(t.Context(), run.Targets[1].ID, Final{Status: StatusUnreported, At: day2}); err != nil {
		t.Fatal(err)
	}
	if fin, all, err := s.FinishRun(t.Context(), run.ID, day2); err != nil || !fin || all {
		t.Fatalf("FinishRun = %v, %v, %v; want finished, not every target failed", fin, all, err)
	}
	runs, err := s.Runs(t.Context(), "a", 10)
	if err != nil || len(runs) != 2 || runs[0].ID != run.ID || len(runs[0].Targets) != 2 || len(runs[1].Targets) != 2 {
		t.Fatalf("Runs = %+v, %v; want newest first with their targets", runs, err)
	}
	if runs, _ := s.Runs(t.Context(), "a", 1); len(runs) != 1 || runs[0].ID != run.ID || len(runs[0].Targets) != 2 {
		t.Errorf("Runs with limit 1 = %+v", runs)
	}
	if last, err := s.LastRun(t.Context(), "nope"); err != nil || last != nil {
		t.Errorf("LastRun of a schedule without runs = %+v, %v", last, err)
	}
}

func TestProjectDeletion(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	addSchedule(t, s, "b", "p2")
	run := claim(t, s, "a", t0)
	for _, tg := range run.Targets {
		if _, err := s.FailTarget(t.Context(), tg.ID, "x", t0); err != nil {
			t.Fatal(err)
		}
	}
	ps := projects.SQL{DB: s.DB}
	if err := ps.Delete(t.Context(), "p1"); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, "a"); !slices.Equal(got.ProjectIDs, []string{"p2"}) {
		t.Errorf("projects after p1's deletion = %v", got.ProjectIDs)
	}
	if tg := target(t, s, run.Targets[0].ID); tg.ProjectID != nil || tg.ProjectName != "project p1" {
		t.Errorf("target of the deleted project = %+v, want it kept by name", tg)
	}
	if ids, err := s.DisableProjectless(t.Context(), t0); err != nil || len(ids) != 0 {
		t.Fatalf("DisableProjectless with a project left = %v, %v", ids, err)
	}
	if err := ps.Delete(t.Context(), "p2"); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(time.Hour)
	ids, err := s.DisableProjectless(t.Context(), at)
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("DisableProjectless = %v, %v", ids, err)
	}
	got := get(t, s, "a")
	if got.Enabled || got.DisabledReason != ReasonNoProjects || got.DisabledAt == nil || !got.DisabledAt.Equal(at) ||
		got.NextRunAt != nil || len(got.ProjectIDs) != 0 {
		t.Errorf("schedule without projects = %+v", got)
	}
	if ids, err := s.DisableProjectless(t.Context(), at); err != nil || len(ids) != 0 {
		t.Errorf("second DisableProjectless = %v, %v", ids, err)
	}
	if due, err := s.Due(t.Context(), t0.Add(48*time.Hour), 10); err != nil || len(due) != 0 {
		t.Errorf("due after the disable: %+v, %v", due, err)
	}
}

func TestDelete_leavesSessions(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	run := claim(t, s, "a", t0)
	sid := start(t, s, run.Targets[0], t0)
	if err := s.Delete(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM sessions WHERE id = ?`, sid).Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions left = %d, %v; want the schedule's session kept", n, err)
	}
	if err := s.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM schedule_projects) +
		(SELECT count(*) FROM schedule_runs) + (SELECT count(*) FROM schedule_run_targets)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows of the schedule left = %d, %v", n, err)
	}
}

func TestPrune(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	addSchedule(t, s, "b", "p1")
	now := t0.Add(200 * 24 * time.Hour)
	// add stores a run of one failed target that started age before now.
	add := func(schedule string, age time.Duration, finished bool) string {
		t.Helper()
		at := now.Add(-age)
		run, err := s.Claim(t.Context(), schedule, at, nil, at, true)
		if err != nil {
			t.Fatal(err)
		}
		if !finished {
			return run.ID
		}
		if _, err := s.FailTarget(t.Context(), run.Targets[0].ID, "x", at); err != nil {
			t.Fatal(err)
		}
		if fin, _, err := s.FinishRun(t.Context(), run.ID, at); err != nil || !fin {
			t.Fatalf("FinishRun = %v, %v", fin, err)
		}
		return run.ID
	}
	old := add("a", KeepFor+time.Hour, true)
	edge := add("a", KeepFor-time.Hour, true)
	var recent []string
	for i := range KeepRuns + 5 {
		recent = append(recent, add("b", time.Duration(KeepRuns+5-i)*time.Minute, true))
	}
	// Never an unfinished run: neither an old one, nor one beyond the newest KeepRuns.
	stuck := add("a", KeepFor+2*time.Hour, false)

	n, err := s.Prune(t.Context(), now)
	if err != nil || n != 6 {
		t.Fatalf("Prune = %d, %v; want 6 (one too old, five beyond the newest %d)", n, err, KeepRuns)
	}
	ids := func(schedule string) []string {
		runs, err := s.Runs(t.Context(), schedule, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range runs {
			if len(r.Targets) != 1 {
				t.Errorf("run %s has %d targets", r.ID, len(r.Targets))
			}
			out = append(out, r.ID)
		}
		return out
	}
	if got := ids("a"); !slices.Equal(got, []string{edge, stuck}) {
		t.Errorf("a's runs = %v, want %v (not %s)", got, []string{edge, stuck}, old)
	}
	want := slices.Clone(recent[5:])
	slices.Reverse(want)
	if got := ids("b"); !slices.Equal(got, want) {
		t.Errorf("b keeps %d runs, want the newest %d: %s", len(got), KeepRuns, fmt.Sprint(got[:min(3, len(got))]))
	}
	var targets int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM schedule_run_targets`).Scan(&targets); err != nil ||
		targets != KeepRuns+2 {
		t.Errorf("targets left = %d, %v; want %d", targets, err, KeepRuns+2)
	}
	if n, err := s.Prune(t.Context(), now); err != nil || n != 0 {
		t.Errorf("second Prune = %d, %v", n, err)
	}
}
