package schedules

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store/storetest"
)

// t0 is Thursday 10 Dec 2026, 09:00 in Zurich.
var t0 = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// newStore is a store on a fresh database with the projects p1, p2 and p3.
func newStore(t *testing.T) SQL {
	t.Helper()
	db := storetest.Open(t)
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
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
		VALUES (?, ?, ?, 'claude', 'm', 'auto', 'b')`, sid, *tg.ProjectID, sid); err != nil {
		t.Fatal(err)
	}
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

// Claims racing for one slot: one run.
func TestClaim_concurrentTimedClaimsOneWins(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	next := t0.Add(24 * time.Hour)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = s.Claim(t.Context(), "a", t0, &next, t0, false) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrNotDue) {
			t.Errorf("claim: %v, want ErrNotDue", err)
		}
	}
	if stored, err := s.Runs(t.Context(), "a", 10); won != 1 || err != nil || len(stored) != 1 {
		t.Fatalf("%d claims won, runs %+v, %v", won, stored, err)
	}
}

func TestClaim_leavesOutProjectsWithAnOpenTarget(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	first := claim(t, s, "a", t0)
	// p1 runs on, p2 ends: the next slot takes p2 only.
	start(t, s, first.Targets[0], t0)
	if ok, err := s.FailTarget(t.Context(), first.Targets[1].ID, "sandbox_unavailable", t0); err != nil || !ok {
		t.Fatalf("FailTarget = %v, %v", ok, err)
	}
	day2 := t0.Add(24 * time.Hour)
	if got := projectsOf(claim(t, s, "a", day2)); !slices.Equal(got, []string{"p2"}) {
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
}

// The helper's name lands only on a row that still waits for it: its name the prompt's first line, its prompt the
// one the name was written for.
func TestHelperName(t *testing.T) {
	s := newStore(t)
	for id, source := range map[string]string{"waiting": SourcePrompt, "edited": SourcePrompt, "owner": SourceOwner} {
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
		{"edited", "another prompt", false},
		{"owner", "check the deps", false},
	} {
		ok, err := s.HelperName(t.Context(), tc.id, "Bump deps", tc.prompt, t0.Add(time.Minute))
		if err != nil || ok != tc.want {
			t.Errorf("%s: %v, %v, want %v", tc.id, ok, err, tc.want)
		}
		if got := get(t, s, tc.id); (got.Name == "Bump deps") != tc.want {
			t.Errorf("%s: name %q", tc.id, got.Name)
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
	read.Name, read.UpdatedAt = "Renamed", t0.Add(time.Minute)
	if err := s.SaveEdit(t.Context(), read, true, false); err != nil {
		t.Fatal(err)
	}
	if due, err := s.Due(t.Context(), t0.Add(time.Minute), 10); err != nil || len(due) != 0 {
		t.Errorf("due after the edit: %+v, %v", due, err)
	}
}

// A deleted project leaves the schedule and keeps its targets by name; the last one disables the schedule.
func TestProjectDeletion(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1", "p2")
	run := claim(t, s, "a", t0)
	for _, tg := range run.Targets {
		if _, err := s.FailTarget(t.Context(), tg.ID, "x", t0); err != nil {
			t.Fatal(err)
		}
	}
	ps := projects.SQL{DB: s.DB}
	for _, p := range []string{"p1", "p2"} {
		if err := ps.Delete(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	if tg := target(t, s, run.Targets[0].ID); tg.ProjectID != nil || tg.ProjectName != "project p1" {
		t.Errorf("target of the deleted project = %+v, want it kept by name", tg)
	}
	if ids, err := s.DisableProjectless(t.Context(), t0); err != nil || !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("DisableProjectless = %v, %v", ids, err)
	}
	if got := get(t, s, "a"); got.Enabled || got.DisabledReason != ReasonNoProjects || got.NextRunAt != nil {
		t.Errorf("schedule without projects = %+v", got)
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
	if err := s.Delete(t.Context(), "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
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

// A run's end that is cut off before its failures are counted, or before they disable the schedule, is made whole by
// the next pass.
func TestFinishRun_cutOffCountsLater(t *testing.T) {
	for name, tc := range map[string]struct {
		session, column string
		before, want    int
		enabled         bool
	}{
		"a failure":             {"failed", "failures", 0, 1, true},
		"a run that went well":  {"done", "failures", 2, 0, true},
		"the one that disables": {"failed", "failures", MaxFailures - 1, MaxFailures, false},
		"counted, not disabled": {"failed", "enabled", MaxFailures - 1, MaxFailures, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t)
			addSchedule(t, r.st, "sc1", "p1")
			r.pass()
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := r.st.DB.ExecContext(t.Context(), q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`UPDATE schedules SET failures = ?`, tc.before)
			exec(`CREATE TRIGGER stop BEFORE UPDATE OF ` + tc.column + ` ON schedules
				BEGIN SELECT RAISE(ABORT, 'Flow stops here'); END`)
			r.endQuiet(r.of(r.runs("sc1")[0], "p1"), tc.session)
			if err := r.svc.pass(t.Context()); err == nil {
				t.Fatal("the run's end was not cut off")
			}
			exec(`DROP TRIGGER stop`)
			r.pass()
			if got := get(t, r.st, "sc1"); got.Failures != tc.want || got.Enabled != tc.enabled {
				t.Errorf("failures %d, enabled %t; want %d, %t", got.Failures, got.Enabled, tc.want, tc.enabled)
			}
			if run := r.runs("sc1")[0]; run.FinishedAt == nil {
				t.Error("the run has no end")
			}
		})
	}
}

// A nothing run whose session was deleted before its archive could be done is pruned like any other.
func TestPrune_sessionDeletedBeforeItsArchive(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeNothing, "All deps are current.")
	r.fs.archiveErr = lost(false)
	r.endQuiet(p1, "done")
	r.pass()
	if got := target(t, r.st, p1.ID); !got.ArchivePending {
		t.Fatalf("the archive is not pending: %+v", got)
	}
	if _, err := r.st.DB.ExecContext(t.Context(), `DELETE FROM sessions WHERE id = ?`, *p1.SessionID); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if n, err := r.st.Prune(t.Context(), r.clock().Add(KeepFor+time.Hour)); err != nil || n != 1 {
		t.Errorf("Prune = %d, %v; want the run gone", n, err)
	}
}

// Prune drops finished runs past KeepFor and beyond the newest KeepRuns, never an unfinished one.
func TestPrune(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "a", "p1")
	addSchedule(t, s, "b", "p1")
	now := t0.Add(200 * 24 * time.Hour)
	add := func(schedule string, age time.Duration, finished bool) {
		t.Helper()
		at := now.Add(-age)
		run, err := s.Claim(t.Context(), schedule, at, nil, at, true)
		if err != nil {
			t.Fatal(err)
		}
		if !finished {
			return
		}
		if _, err := s.FailTarget(t.Context(), run.Targets[0].ID, "x", at); err != nil {
			t.Fatal(err)
		}
		if fin, _, err := s.FinishRun(t.Context(), run.ID, at); err != nil || !fin {
			t.Fatalf("FinishRun = %v, %v", fin, err)
		}
	}
	add("a", KeepFor+time.Hour, true)
	add("a", KeepFor-time.Hour, true)
	for i := range KeepRuns + 5 {
		add("b", time.Duration(KeepRuns+5-i)*time.Minute, true)
	}
	// Two old finished runs whose targets' sessions are still to be archived.
	for i, set := range []string{"archive_pending = 1", "replacement = 'pending'"} {
		add("a", KeepFor+time.Duration(3+i)*time.Hour, true)
		if _, err := s.DB.ExecContext(t.Context(), `UPDATE schedule_run_targets SET `+set+` WHERE run_id =
			(SELECT id FROM schedule_runs WHERE schedule_id = 'a' ORDER BY rowid DESC LIMIT 1)`); err != nil {
			t.Fatal(err)
		}
	}
	add("a", KeepFor+2*time.Hour, false)
	// The oldest of b's runs beyond the newest started a spec session: kept. So did a's run that is too old: not kept.
	for _, id := range []string{"a", "b"} {
		if _, err := s.DB.ExecContext(t.Context(), `UPDATE schedule_run_targets SET spec_request = 'r-' || schedule_id
			WHERE run_id = (SELECT id FROM schedule_runs WHERE schedule_id = ? ORDER BY rowid LIMIT 1)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Prune(t.Context(), now); err != nil || n != 5 {
		t.Fatalf("Prune = %d, %v; want 5 (one too old, four of five beyond the newest %d)", n, err, KeepRuns)
	}
	var n int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM schedule_run_targets
		WHERE archive_pending = 1 OR replacement = 'pending'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("targets still to be archived left = %d, %v; want 2", n, err)
	}
}
