package sessions

import (
	"testing"
)

func TestSQL_scheduleTargetID(t *testing.T) {
	r := newRig(t)
	st := r.svc.Store.(SQL)
	target := "t1"
	for _, se := range []Session{
		{ID: "s-plain", Name: "plain"},
		{ID: "s-run", Name: "run", ScheduleTargetID: &target},
	} {
		se.ProjectID, se.Provider, se.Model, se.Mode, se.Branch = "p1", "claude", "m", "auto", "flow/"+se.Name
		if err := st.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.Get(t.Context(), "s-plain"); err != nil || got.ScheduleTargetID != nil {
		t.Errorf("plain session's target = %v, %v; want none", got.ScheduleTargetID, err)
	}
	// No target row behind the id: the column is no foreign key.
	if got, err := st.Get(t.Context(), "s-run"); err != nil || got.ScheduleTargetID == nil || *got.ScheduleTargetID != "t1" {
		t.Errorf("schedule session's target = %v, %v; want t1", got.ScheduleTargetID, err)
	}
}

// A session's row is read with the schedule of its target, in a list too, and its summary carries it; with the
// schedule gone (its targets with it) the session reads as one no schedule started.
func TestSQL_scheduleID(t *testing.T) {
	r := newRig(t)
	st := r.svc.Store.(SQL)
	scheduleOf := func(id string) string {
		t.Helper()
		se, err := st.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := r.svc.Summary(t.Context(), se)
		if err != nil || sum.ScheduleID != se.ScheduleID {
			t.Errorf("%s: summary's schedule %q, row's %q, %v", id, sum.ScheduleID, se.ScheduleID, err)
		}
		return se.ScheduleID
	}
	target := "t1"
	for _, se := range []Session{
		{ID: "s-plain", Name: "plain"},
		{ID: "s-run", Name: "run", ScheduleTargetID: &target},
	} {
		se.ProjectID, se.Provider, se.Model, se.Mode, se.Branch = "p1", "claude", "m", "auto", "flow/"+se.Name
		if err := st.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := scheduleOf("s-run"); got != "" {
		t.Errorf("no target row: schedule %q", got)
	}
	for _, q := range []string{
		`INSERT INTO schedules (id, name, prompt, provider, model, interval_text, cron_template, cron, time_zone)
			VALUES ('sc1', 'Nightly', 'p', 'claude', 'm', 'daily', '0 9 * * *', '0 9 * * *', 'UTC')`,
		`INSERT INTO schedule_runs (id, schedule_id, slot_at, started_at)
			VALUES ('r1', 'sc1', '2026-12-10T08:00:00.000Z', '2026-12-10T08:00:00.000Z')`,
		`INSERT INTO schedule_run_targets (id, run_id, schedule_id, project_id, project_name, session_id, status)
			VALUES ('t1', 'r1', 'sc1', 'p1', 'demo', 's-run', 'running')`,
	} {
		if _, err := st.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if got := scheduleOf("s-run"); got != "sc1" {
		t.Errorf("schedule %q, want sc1", got)
	}
	if got := scheduleOf("s-plain"); got != "" {
		t.Errorf("plain session's schedule %q", got)
	}
	list, err := st.List(t.Context(), ListFilter{})
	if err != nil || len(list) != 2 {
		t.Fatalf("list %+v, %v", list, err)
	}
	for _, se := range list {
		if want := map[string]string{"s-run": "sc1", "s-plain": ""}[se.ID]; se.ScheduleID != want {
			t.Errorf("listed %s: schedule %q, want %q", se.ID, se.ScheduleID, want)
		}
	}
	if _, err := st.DB.ExecContext(t.Context(), `DELETE FROM schedules WHERE id = 'sc1'`); err != nil {
		t.Fatal(err)
	}
	if got := scheduleOf("s-run"); got != "" {
		t.Errorf("schedule deleted: still %q", got)
	}
}

func TestSQL_GetByShortID(t *testing.T) {
	r := newRig(t)
	st := r.svc.Store.(SQL)
	mk := func(id, name string) {
		t.Helper()
		if err := st.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: name, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "flow/" + name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mk("0190a1b2-c3d4-7e5f-8a9b-0123456789ab", "one")
	mk("0190a1b2-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "two")
	mk("0190ffff-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "three")
	for _, tc := range []struct {
		short string
		want  int
	}{
		{"0123456789ab", 1},
		{"aaaaaaaaaaaa", 2},
		{"bbbbbbbbbbbb", 0},
		{"%", 0},
		{"0123456789AB", 0},
		{"456789ab", 0},
	} {
		got, err := st.GetByShortID(t.Context(), tc.short)
		if err != nil || len(got) != tc.want {
			t.Errorf("GetByShortID(%q) = %d sessions, %v; want %d", tc.short, len(got), err, tc.want)
		}
	}
	if got, _ := st.GetByShortID(t.Context(), "0123456789ab"); len(got) == 1 && got[0].Name != "one" {
		t.Errorf("matched %q", got[0].Name)
	}
}
