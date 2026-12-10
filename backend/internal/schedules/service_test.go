package schedules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/toolkit/cron"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/projects"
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
		sch.IntervalText != "every day at nine" || sch.CronTemplate != "~ 7~22 * * *" || sch.Cron != "0 9 * * *" ||
		sch.TimeZone != "Europe/Zurich" || !sch.Enabled || sch.DisabledReason != "" {
		t.Errorf("schedule %+v", sch)
	}
	// Created at 09:00 sharp: the first slot is tomorrow's.
	if sch.NextRunAt == nil || !sch.NextRunAt.Equal(t0.Add(24*time.Hour)) || !sch.CreatedAt.Equal(t0) {
		t.Errorf("next %v, created %v", sch.NextRunAt, sch.CreatedAt)
	}
	if v.Summary != "Daily at 09:00" || v.Running || v.LastRun != nil || v.Unacknowledged != 0 {
		t.Errorf("view %+v", v)
	}
	r.mu.Lock()
	published := slices.Clone(r.published)
	r.mu.Unlock()
	if !slices.Equal(published, []string{sch.ID}) {
		t.Errorf("published %v", published)
	}
	list, err := r.svc.List(t.Context())
	if err != nil || len(list) != 1 || list[0].Schedule.ID != sch.ID {
		t.Errorf("list %+v, %v", list, err)
	}
	if _, err := r.svc.Get(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get of no schedule: %v", err)
	}
}

// A name taken from the prompt is never refused for what the prompt may hold and a name may not: tabs, control and
// invisible characters are taken out of it, and the prompt stays as typed.
func TestCreate_derivedNameIsCleaned(t *testing.T) {
	// Written as code points: none of them shows in a source line.
	zwsp, bom, rlo, wj, zwj := string(rune(0x200b)), string(rune(0xfeff)), string(rune(0x202e)), string(rune(0x2060)),
		string(rune(0x200d))
	for _, tc := range []struct{ prompt, want string }{
		{"Check\tthe  deps\r\nand bump them", "Check the deps"},
		{zwsp + bom + "\n\t\nBump\x07 " + rlo + "deps" + wj + " now\n", "Bump deps now"},
		{"- [ ]\ttask\x00one", "- [ ] taskone"},
		{strings.Repeat("ab\t", 40), strings.TrimSpace(strings.Repeat("ab ", 27))[:MaxNameLength]},
		{"family" + zwj + " check", "family" + zwj + " check"}, // a joiner stays: emoji and some scripts need it
	} {
		r := newWorkerRig(t)
		in := input()
		in.Name, in.Prompt = "", tc.prompt
		v, err := r.svc.Create(t.Context(), in)
		if err != nil {
			t.Errorf("prompt %q: %v", tc.prompt, err)
			continue
		}
		if got := v.Schedule; got.Name != tc.want || !apitypes.Clean(got.Name) || got.Prompt != strings.TrimSpace(tc.prompt) {
			t.Errorf("prompt %q: name %q, want %q; prompt stored %q", tc.prompt, got.Name, tc.want, got.Prompt)
		}
	}
	// A name the owner typed is still the owner's to fix.
	r := newWorkerRig(t)
	in := input()
	in.Name = "Nightly\tdeps"
	if _, err := r.svc.Create(t.Context(), in); !invalid(err, "name") {
		t.Errorf("a typed name with a tab: %v", err)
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
	if sch.IntervalText != "every weekday morning" || sch.CronTemplate != "~ 6~10 * * 1-5" || sch.TimeZone != "Europe/Zurich" {
		t.Errorf("schedule %+v", sch)
	}
	if _, err := CheckDrawn(sch.CronTemplate, sch.Cron, sch.TimeZone, t0); err != nil {
		t.Errorf("the stored cron %q is no draw of its template: %v", sch.Cron, err)
	}
	if sch.NextRunAt == nil || !sch.NextRunAt.After(t0) || v.Summary == "" {
		t.Errorf("next %v, summary %q", sch.NextRunAt, v.Summary)
	}
	// What the gate does not understand, or reads as too often, is the owner's to rephrase.
	r.svc.Gate = func(context.Context, string) (string, bool, error) { return "", false, nil }
	if _, err := r.svc.Create(t.Context(), in); !errors.Is(err, ErrNotUnderstood) {
		t.Errorf("not understood: %v", err)
	}
	r.svc.Gate = reads("*/5 * * * *", &calls)
	if _, err := r.svc.Create(t.Context(), in); !errors.Is(err, cron.ErrTooOften) {
		t.Errorf("every five minutes: %v", err)
	}
	if n, _ := r.st.Count(t.Context()); n != 1 {
		t.Errorf("%d schedules, the refused ones were stored", n)
	}
}

// No helper model: text cannot be read, for a preview or a save; a preview's template and cron still save.
func TestPreview(t *testing.T) {
	r := newWorkerRig(t)
	if _, err := r.svc.Preview(t.Context(), "once a day"); !errors.Is(err, ErrNoGate) {
		t.Errorf("preview without a helper: %v", err)
	}
	in := input()
	in.Template, in.Cron = "", ""
	if _, err := r.svc.Create(t.Context(), in); !errors.Is(err, ErrNoGate) {
		t.Errorf("create from text without a helper: %v", err)
	}
	if _, err := r.svc.Create(t.Context(), input()); err != nil {
		t.Errorf("create from a preview without a helper: %v", err)
	}
	calls := 0
	r.svc.Gate = reads("~ 7~22 * * *", &calls)
	p, err := r.svc.Preview(t.Context(), " once a day ")
	if err != nil || p.Interval != "once a day" || p.Template != "~ 7~22 * * *" || p.TimeZone != "Europe/Zurich" ||
		p.Summary == "" || len(p.NextRuns) != 3 || !p.NextRuns[0].After(t0) {
		t.Fatalf("preview %+v, %v", p, err)
	}
	// The preview handed back saves the slot the owner saw.
	in = input()
	in.Interval, in.Template, in.Cron = p.Interval, p.Template, p.Cron
	v, err := r.svc.Create(t.Context(), in)
	if err != nil || v.Schedule.Cron != p.Cron || v.Schedule.NextRunAt == nil || !v.Schedule.NextRunAt.Equal(p.NextRuns[0]) {
		t.Errorf("created %+v, %v; previewed %+v", v.Schedule, err, p)
	}
	if calls != 1 {
		t.Errorf("%d gate calls, the save asked again", calls)
	}
	r.svc.Zone = func(context.Context) (string, error) { return "Mars/Olympus", nil }
	if _, err := r.svc.Preview(t.Context(), "once a day"); !errors.Is(err, ErrZone) {
		t.Errorf("unknown zone: %v", err)
	}
}

func TestCreate_validation(t *testing.T) {
	r := newWorkerRig(t)
	many := make([]string, MaxProjects+1)
	for i := range many {
		many[i] = fmt.Sprintf("x%d", i)
	}
	for _, tc := range []struct {
		name  string
		edit  func(*Input)
		field string
		is    error
	}{
		{"no prompt", func(in *Input) { in.Prompt = " \n " }, "prompt", nil},
		{"long prompt", func(in *Input) { in.Prompt = strings.Repeat("ä", MaxPromptLength+1) }, "prompt", nil},
		{"longest prompt", func(in *Input) { in.Prompt = strings.Repeat("ä", MaxPromptLength) }, "", nil},
		{"long name", func(in *Input) { in.Name = strings.Repeat("ä", MaxNameLength+1) }, "name", nil},
		{"longest name", func(in *Input) { in.Name = strings.Repeat("ä", MaxNameLength) }, "", nil},
		{"name of two lines", func(in *Input) { in.Name = "a\nb" }, "name", nil},
		{"derived name is cut", func(in *Input) { in.Name, in.Prompt = "", strings.Repeat("a", 200) }, "", nil},
		{"no projects", func(in *Input) { in.ProjectIDs = nil }, "projectIds", nil},
		{"too many projects", func(in *Input) { in.ProjectIDs = many }, "projectIds", nil},
		{"unknown project", func(in *Input) { in.ProjectIDs = []string{"p1", "nope"} }, "projectIds", nil},
		{"a project twice", func(in *Input) { in.ProjectIDs = []string{"p1", "p1"} }, "projectIds", nil},
		{"composition", func(in *Input) { in.Model = apitypes.Orchestrated }, "model", nil},
		{"no model", func(in *Input) { in.Model = "" }, "model", nil},
		{"unknown provider", func(in *Input) { in.Provider = "nope" }, "provider", nil},
		{"unknown effort", func(in *Input) { in.Effort = "nope" }, "effort", nil},
		{"unknown auth", func(in *Input) { in.ClaudeAuth = "nope" }, "claudeAuth", nil},
		{"plan", func(in *Input) { in.Mode = "plan" }, "mode", nil},
		{"unknown mode", func(in *Input) { in.Mode = "nope" }, "mode", nil},
		{"auto", func(in *Input) { in.Mode = "auto" }, "", nil},
		{"no interval text", func(in *Input) { in.Interval = " " }, "interval", nil},
		{"template without cron", func(in *Input) { in.Cron = "" }, "cron", nil},
		{"cron without template", func(in *Input) { in.Template = "" }, "template", nil},
		{"cron is no draw", func(in *Input) { in.Cron = "0 3 * * *" }, "cron", nil},
		{"cron is none", func(in *Input) { in.Cron = "soon" }, "cron", nil},
		{"too often", func(in *Input) { in.Template, in.Cron = "*/5 * * * *", "*/5 * * * *" }, "", cron.ErrTooOften},
		{"never", func(in *Input) { in.Template, in.Cron = "0 9 31 2 *", "0 9 31 2 *" }, "", cron.ErrNeverRuns},
	} {
		in := input()
		tc.edit(&in)
		v, err := r.svc.Create(t.Context(), in)
		switch {
		case tc.is != nil:
			if !errors.Is(err, tc.is) {
				t.Errorf("%s: %v, want %v", tc.name, err, tc.is)
			}
		case tc.field != "":
			if !invalid(err, tc.field) {
				t.Errorf("%s: %v, want invalid %s", tc.name, err, tc.field)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		default:
			if n := len([]rune(v.Schedule.Name)); n < 1 || n > MaxNameLength {
				t.Errorf("%s: name of %d characters", tc.name, n)
			}
			if err := r.svc.Delete(t.Context(), v.Schedule.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n, _ := r.st.Count(t.Context()); n != 0 {
		t.Errorf("%d schedules left, a refused one was stored", n)
	}
	// Another provider has no Claude credential mode, and an effort its model does not take is the default.
	in := input()
	in.Provider, in.Model, in.ClaudeAuth, in.Effort = "opencode", "deepseek/deepseek-flash", "api_key", "xhigh"
	if v, err := r.svc.Create(t.Context(), in); err != nil || v.Schedule.ClaudeAuth != "" || v.Schedule.Effort != "default" {
		t.Errorf("opencode schedule %+v, %v", v.Schedule, err)
	}
}

func TestCreate_tooMany(t *testing.T) {
	r := newWorkerRig(t)
	for i := range MaxSchedules {
		in := input()
		in.Name = fmt.Sprintf("Schedule %d", i)
		if _, err := r.svc.Create(t.Context(), in); err != nil {
			t.Fatalf("schedule %d: %v", i, err)
		}
	}
	if _, err := r.svc.Create(t.Context(), input()); !errors.Is(err, ErrTooMany) {
		t.Errorf("schedule %d: %v, want ErrTooMany", MaxSchedules+1, err)
	}
}

// An update changes the fields given and no other; the slot moves only with the interval.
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
	got := v.Schedule
	if got.Name != "Weekly deps" || got.Effort != "high" || got.Mode != "auto" || got.Prompt != before.Prompt ||
		got.Cron != before.Cron || !slices.Equal(got.ProjectIDs, before.ProjectIDs) || !got.NextRunAt.Equal(*before.NextRunAt) ||
		!got.UpdatedAt.Equal(t0.Add(time.Hour)) || !got.Enabled {
		t.Errorf("after a rename: %+v", got)
	}
	v, err = r.svc.Update(t.Context(), id, Patch{ProjectIDs: []string{"p3"}, Interval: ptr("at ten"),
		Template: ptr("0 10 * * *"), Cron: ptr("0 10 * * *")})
	if err != nil {
		t.Fatal(err)
	}
	// 10:00 in Zurich is in an hour's time... the clock stands at 10:00: tomorrow's.
	if got := v.Schedule; !slices.Equal(got.ProjectIDs, []string{"p3"}) || got.Cron != "0 10 * * *" ||
		got.IntervalText != "at ten" || !got.NextRunAt.Equal(t0.Add(25*time.Hour)) || got.Name != "Weekly deps" {
		t.Errorf("after a new interval: %+v", got)
	}
	// The owner's switch: off drops the slot, on takes the next one.
	v, err = r.svc.Update(t.Context(), id, Patch{Enabled: ptr(false)})
	if err != nil || v.Schedule.Enabled || v.Schedule.NextRunAt != nil || v.Schedule.DisabledReason != "" {
		t.Errorf("paused: %+v, %v", v.Schedule, err)
	}
	r.advance(48 * time.Hour)
	v, err = r.svc.Update(t.Context(), id, Patch{Enabled: ptr(true), Prompt: ptr("Check again")})
	if err != nil || !v.Schedule.Enabled || v.Schedule.NextRunAt == nil ||
		!v.Schedule.NextRunAt.Equal(t0.Add(73*time.Hour)) || v.Schedule.Prompt != "Check again" {
		t.Errorf("resumed: %+v, %v", v.Schedule, err)
	}
	for _, tc := range []struct {
		name  string
		p     Patch
		field string
	}{
		{"plan", Patch{Mode: ptr("plan")}, "mode"},
		{"composition", Patch{Model: ptr(apitypes.OrchestratedOpencode)}, "model"},
		{"no projects", Patch{ProjectIDs: []string{}}, "projectIds"},
		{"blank prompt", Patch{Prompt: ptr(" ")}, "prompt"},
		{"cron of another template", Patch{Template: ptr("0 10 * * *"), Cron: ptr("0 11 * * *")}, "cron"},
	} {
		if _, err := r.svc.Update(t.Context(), id, tc.p); !invalid(err, tc.field) {
			t.Errorf("%s: %v, want invalid %s", tc.name, err, tc.field)
		}
	}
	if _, err := r.svc.Update(t.Context(), id, Patch{Interval: ptr("every hour")}); !errors.Is(err, ErrNoGate) {
		t.Errorf("new text without a helper: %v", err)
	}
	if _, err := r.svc.Update(t.Context(), "nope", Patch{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of no schedule: %v", err)
	}
	if got := get(t, r.st, id); got.Prompt != "Check again" || got.Cron != "0 10 * * *" {
		t.Errorf("a refused update changed the schedule: %+v", got)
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

// An update made from a copy older than Flow's disable leaves the schedule disabled, with no slot; an update of an
// enabled schedule keeps a slot that is due, so the edit does not skip its run.
func TestUpdate_staleCopyDoesNotEnable(t *testing.T) {
	r := newWorkerRig(t)
	sch := addSchedule(t, r.st, "sc1", "p1")
	r.advance(time.Minute)
	if v, err := r.svc.Update(t.Context(), "sc1", Patch{Name: ptr("Renamed")}); err != nil || v.Schedule.NextRunAt == nil ||
		!v.Schedule.NextRunAt.Equal(*sch.NextRunAt) {
		t.Fatalf("an edit moved the due slot: %+v, %v", v.Schedule, err)
	}
	r.svc.Projects = disablingProjects{SQL: projects.SQL{DB: r.st.DB}, st: r.st, id: "sc1", at: r.clock()}
	v, err := r.svc.Update(t.Context(), "sc1", Patch{ProjectIDs: []string{"p2"}, Prompt: ptr("Look again")})
	if err != nil {
		t.Fatal(err)
	}
	got := v.Schedule
	if got.Enabled || got.DisabledReason != ReasonFailures || got.NextRunAt != nil {
		t.Errorf("the stale edit enabled it: %+v", got)
	}
	if got.Prompt != "Look again" || !slices.Equal(got.ProjectIDs, []string{"p2"}) {
		t.Errorf("the edit itself is lost: %+v", got)
	}
	r.pass()
	if n := len(r.runs("sc1")); n != 0 {
		t.Errorf("%d runs of a disabled schedule", n)
	}
}

// claimingProjects has the worker claim a schedule's slot while an update checks its projects: between the update's
// read and its write.
type claimingProjects struct {
	projects.SQL
	claim func(ctx context.Context) error
}

func (p claimingProjects) Get(ctx context.Context, id string) (projects.Project, error) {
	if err := p.claim(ctx); err != nil {
		return projects.Project{}, err
	}
	return p.SQL.Get(ctx, id)
}

// An update that overlaps the worker's claim of the slot keeps the slot the claim moved on to, for an edit as for a
// pause and resume: the slot runs once.
func TestUpdate_overlappingClaimRunsTheSlotOnce(t *testing.T) {
	r := newWorkerRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	claimed := false
	r.svc.Projects = claimingProjects{SQL: projects.SQL{DB: r.st.DB}, claim: func(ctx context.Context) error {
		if claimed {
			return nil
		}
		claimed = true
		return r.svc.claimDue(ctx)
	}}
	v, err := r.svc.Update(t.Context(), "sc1", Patch{ProjectIDs: []string{"p1"}, Name: ptr("Renamed")})
	if err != nil {
		t.Fatal(err)
	}
	tomorrow := t0.Add(24 * time.Hour)
	if got := v.Schedule; got.Name != "Renamed" || got.NextRunAt == nil || !got.NextRunAt.Equal(tomorrow) {
		t.Fatalf("after the edit: %q, next run %v, want %v", got.Name, got.NextRunAt, tomorrow)
	}
	r.pass()
	if n := len(r.runs("sc1")); n != 1 {
		t.Errorf("%d runs of one slot", n)
	}
}

// Runs lists the newest first, with what the targets' sessions say; Report takes the two outcomes of a running
// target's session only.
func TestRunsAndReport(t *testing.T) {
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
		len([]rune(got.Summary)) != MaxSummaryLength {
		t.Errorf("summary of %d characters: %q", len([]rune(got.Summary)), got.Summary)
	}
	r.endQuiet(first, "done")
	r.pass()
	if err := r.svc.Report(t.Context(), *first.SessionID, OutcomeChanged, "late"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a report after the run: %v", err)
	}
	r.setNow(t0.Add(24 * time.Hour))
	r.pass()
	runs, err := r.svc.Runs(t.Context(), "sc1", 0)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	if newest := runs[0]; newest.Run.Targets != nil || len(newest.Targets) != 1 || newest.Targets[0].Status != StatusRunning ||
		newest.Targets[0].SessionArchived || newest.Run.FinishedAt != nil {
		t.Errorf("newest run %+v", newest)
	}
	if oldest := runs[1]; oldest.Targets[0].Status != StatusNothing || !oldest.Targets[0].SessionArchived ||
		oldest.Targets[0].Waiting || oldest.Run.FinishedAt == nil {
		t.Errorf("oldest run %+v", oldest)
	}
	if one, err := r.svc.Runs(t.Context(), "sc1", 1); err != nil || len(one) != 1 || one[0].Run.ID != runs[0].Run.ID {
		t.Errorf("limit 1: %+v, %v", one, err)
	}
	if _, err := r.svc.Runs(t.Context(), "nope", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("runs of no schedule: %v", err)
	}
}
