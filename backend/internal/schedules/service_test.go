package schedules

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/runs"
)

// input is a schedule the service takes, its interval a preview's: no gate is asked.
func input() Input {
	return Input{Name: "Nightly deps", Prompt: "Check the deps", ProjectIDs: []string{"p1", "p2"}, Provider: "claude",
		Model: "opus", Interval: "every day at nine", Template: "~ 7~22 * * *", Cron: "0 9 * * *"}
}

// invalid reports whether err is invalid_request for the field.
func invalid(err error, field string) bool {
	var ae *apitypes.Error
	return errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeInvalidRequest && ae.Field == field
}

func TestCreate(t *testing.T) {
	r := newWorkerRig(t)
	in := input()
	in.Name, in.Effort = "  ", "high"
	in.Prompt = "  Check the deps\nand bump what is behind.  "
	v, err := r.svc.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	sch := v.Schedule
	if sch.ID == "" || sch.Name != "Check the deps" || sch.Prompt != "Check the deps\nand bump what is behind." ||
		!slices.Equal(sch.ProjectIDs, []string{"p1", "p2"}) || sch.Mode != "auto" || sch.Effort != "high" ||
		sch.Cron != "0 9 * * *" || sch.TimeZone != "Europe/Zurich" || !sch.Enabled {
		t.Errorf("schedule %+v", sch)
	}
	// Created at 09:00 sharp: the first slot is tomorrow's.
	if sch.NextRunAt == nil || !sch.NextRunAt.Equal(t0.Add(24*time.Hour)) || v.Summary != "Daily at 09:00" {
		t.Errorf("next %v, summary %q", sch.NextRunAt, v.Summary)
	}
}

// A name taken from the prompt is never refused for what the prompt may hold and a name may not: control and
// invisible characters are taken out of it.
func TestCreate_derivedNameIsCleaned(t *testing.T) {
	r := newWorkerRig(t)
	in := input()
	in.Name, in.Prompt = "", string(rune(0x200b))+"\n\t\nBump\x07 "+string(rune(0x202e))+"deps now\n"
	v, err := r.svc.Create(t.Context(), in)
	if err != nil || v.Schedule.Name != "Bump deps now" {
		t.Errorf("name %q, %v", v.Schedule.Name, err)
	}
}

// Without a template the interval text is read by the gate and a slot drawn on the owner's wall clock.
func TestCreate_readsTheInterval(t *testing.T) {
	r := newWorkerRig(t)
	calls := 0
	r.svc.Gate = reads("~ 6~10 * * 1-5", &calls)
	in := input()
	in.Interval, in.Template, in.Cron = " every weekday morning ", "", ""
	v, err := r.svc.Create(t.Context(), in)
	if err != nil || calls != 1 {
		t.Fatalf("create: %v, %d gate calls", err, calls)
	}
	sch := v.Schedule
	if sch.IntervalText != "every weekday morning" || sch.CronTemplate != "~ 6~10 * * 1-5" {
		t.Errorf("schedule %+v", sch)
	}
	if _, err := CheckDrawn(sch.CronTemplate, sch.Cron, sch.TimeZone, t0); err != nil {
		t.Errorf("the stored cron %q is no draw of its template: %v", sch.Cron, err)
	}
	// Without a helper model text cannot be read.
	r.svc.Gate = nil
	if _, err := r.svc.Create(t.Context(), in); !errors.Is(err, ErrNoGate) {
		t.Errorf("create from text without a helper: %v", err)
	}
}

// The preview handed back saves the slot the owner saw, without asking the gate again.
func TestPreview(t *testing.T) {
	r := newWorkerRig(t)
	calls := 0
	r.svc.Gate = reads("~ 7~22 * * *", &calls)
	p, err := r.svc.Preview(t.Context(), " once a day ")
	if err != nil || p.Interval != "once a day" || p.Template != "~ 7~22 * * *" || len(p.NextRuns) != 3 {
		t.Fatalf("preview %+v, %v", p, err)
	}
	in := input()
	in.Interval, in.Template, in.Cron = p.Interval, p.Template, p.Cron
	v, err := r.svc.Create(t.Context(), in)
	if err != nil || v.Schedule.Cron != p.Cron || v.Schedule.NextRunAt == nil || !v.Schedule.NextRunAt.Equal(p.NextRuns[0]) {
		t.Errorf("created %+v, %v; previewed %+v", v.Schedule, err, p)
	}
	if calls != 1 {
		t.Errorf("%d gate calls, the save asked again", calls)
	}
}

func TestCreate_validation(t *testing.T) {
	r := newWorkerRig(t)
	for _, tc := range []struct {
		name  string
		edit  func(*Input)
		field string
	}{
		{"no prompt", func(in *Input) { in.Prompt = " \n " }, "prompt"},
		{"long name", func(in *Input) { in.Name = strings.Repeat("ä", MaxNameLength+1) }, "name"},
		{"unknown project", func(in *Input) { in.ProjectIDs = []string{"p1", "nope"} }, "projectIds"},
		{"composition", func(in *Input) { in.Model = apitypes.Orchestrated }, "model"},
		{"plan", func(in *Input) { in.Mode = "plan" }, "mode"},
		{"cron is no draw", func(in *Input) { in.Cron = "0 3 * * *" }, "cron"},
	} {
		in := input()
		tc.edit(&in)
		if _, err := r.svc.Create(t.Context(), in); !invalid(err, tc.field) {
			t.Errorf("%s: %v, want invalid %s", tc.name, err, tc.field)
		}
	}
	if n, _ := r.st.Count(t.Context()); n != 0 {
		t.Errorf("%d schedules left, a refused one was stored", n)
	}
}

// An update changes the fields given and no other; the slot moves only with the interval, and the owner's switch
// drops it or takes the next one.
func TestUpdate(t *testing.T) {
	r := newWorkerRig(t)
	v, err := r.svc.Create(t.Context(), input())
	if err != nil {
		t.Fatal(err)
	}
	id, before := v.Schedule.ID, v.Schedule
	r.advance(time.Hour)
	v, err = r.svc.Update(t.Context(), id, Patch{Name: ptr("Weekly deps"), Effort: ptr("high")})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Schedule; got.Name != "Weekly deps" || got.Effort != "high" || got.Prompt != before.Prompt ||
		got.Cron != before.Cron || !got.NextRunAt.Equal(*before.NextRunAt) {
		t.Errorf("after a rename: %+v", got)
	}
	v, err = r.svc.Update(t.Context(), id, Patch{Interval: ptr("at ten"), Template: ptr("0 10 * * *"), Cron: ptr("0 10 * * *")})
	// The clock stands at 10:00: tomorrow's.
	if err != nil || v.Schedule.Cron != "0 10 * * *" || !v.Schedule.NextRunAt.Equal(t0.Add(25*time.Hour)) {
		t.Errorf("after a new interval: %+v, %v", v.Schedule, err)
	}
	v, err = r.svc.Update(t.Context(), id, Patch{Enabled: ptr(false)})
	if err != nil || v.Schedule.Enabled || v.Schedule.NextRunAt != nil {
		t.Errorf("paused: %+v, %v", v.Schedule, err)
	}
	if _, err := r.svc.Update(t.Context(), id, Patch{Mode: ptr("plan")}); !invalid(err, "mode") {
		t.Errorf("plan: %v", err)
	}
	if _, err := r.svc.Update(t.Context(), "nope", Patch{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of no schedule: %v", err)
	}
}

// disablingProjects disables a schedule while an update checks its projects: between the update's read and its
// write.
type disablingProjects struct {
	projects.SQL
	st SQL
	id string
	at time.Time
}

func (p disablingProjects) Get(ctx context.Context, id string) (projects.Project, error) {
	if _, err := p.st.Disable(ctx, p.id, ReasonFailures, p.at); err != nil {
		return projects.Project{}, err
	}
	return p.SQL.Get(ctx, id)
}

// An update made from a copy older than Flow's disable leaves the schedule disabled, with no slot.
func TestUpdate_staleCopyDoesNotEnable(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.advance(time.Minute)
	r.svc.Projects = disablingProjects{SQL: projects.SQL{DB: r.st.DB}, st: r.st, id: "sc1", at: r.clock()}
	v, err := r.svc.Update(t.Context(), "sc1", Patch{ProjectIDs: []string{"p2"}, Prompt: ptr("Look again")})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Schedule; got.Enabled || got.DisabledReason != ReasonFailures || got.NextRunAt != nil ||
		got.Prompt != "Look again" {
		t.Errorf("after the stale edit: %+v", got)
	}
}

// An edit saved while another one's interval is being read by the gate keeps its fields, and the other its interval.
func TestUpdate_keepsAnEditSavedMeanwhile(t *testing.T) {
	r := newWorkerRig(t)
	v, err := r.svc.Create(t.Context(), input())
	if err != nil {
		t.Fatal(err)
	}
	id := v.Schedule.ID
	r.svc.Gate = func(context.Context, string) (string, bool, error) {
		_, err := r.svc.Update(t.Context(), id, Patch{Name: ptr("Second"), Prompt: ptr("The second edit"),
			Model: ptr("sonnet"), Effort: ptr("high")})
		return "~ 6~10 * * 1-5", true, err
	}
	v, err = r.svc.Update(t.Context(), id, Patch{Interval: ptr("every weekday morning"), Effort: ptr("low")})
	if err != nil {
		t.Fatal(err)
	}
	got := v.Schedule
	if got.Name != "Second" || got.Prompt != "The second edit" || got.Model != "sonnet" {
		t.Errorf("the edit saved meanwhile is gone: %+v", got)
	}
	if got.IntervalText != "every weekday morning" || got.CronTemplate != "~ 6~10 * * 1-5" || got.Effort != "low" {
		t.Errorf("the edit saved last is not stored: %+v", got)
	}
}

// Report takes the outcomes of a running target's session only, its summary cut to runs.MaxSummaryLength.
func TestReport(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	first := r.of(r.runs("sc1")[0], "p1")
	if err := r.svc.Report(t.Context(), *first.SessionID, "done", "x"); !invalid(err, "outcome") {
		t.Errorf("an unknown outcome: %v", err)
	}
	if err := r.svc.Report(t.Context(), "s-plain", OutcomeNothing, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a session without a target: %v", err)
	}
	if err := r.svc.Report(t.Context(), *first.SessionID, OutcomeNothing, " All\ncurrent. "+strings.Repeat("x", 600)); err != nil {
		t.Fatal(err)
	}
	if got := target(t, r.st, first.ID); !strings.HasPrefix(got.Summary, "All current. x") ||
		len([]rune(got.Summary)) != runs.MaxSummaryLength {
		t.Errorf("summary of %d characters: %q", len([]rune(got.Summary)), got.Summary)
	}
}
