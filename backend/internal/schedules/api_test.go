package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sessions"
)

// pass admits every request: the handlers behind the Guard.
type pass struct{}

func (pass) Require(next http.Handler, _ bool) http.Handler { return next }

// apiRig is the schedules API on a worker rig, behind the route table, its app events recorded.
type apiRig struct {
	*workerRig
	api *API
	h   http.Handler

	emu    sync.Mutex
	events []apitypes.AppEvent
}

func newAPIRig(t *testing.T) *apiRig {
	t.Helper()
	r := &apiRig{workerRig: newWorkerRig(t)}
	r.api = &API{Service: r.svc, Publish: func(e apitypes.AppEvent) {
		r.emu.Lock()
		defer r.emu.Unlock()
		r.events = append(r.events, e)
	}}
	r.svc.Publish, r.svc.Removed = r.api.PublishUpdated, r.api.PublishRemoved
	r.h = httpapi.New(httpapi.Options{Guard: pass{}, Static: http.NotFoundHandler(),
		Areas: httpapi.Areas{Schedules: r.api}})
	return r
}

// took takes the app events published since the last call.
func (r *apiRig) took() []apitypes.AppEvent {
	r.emu.Lock()
	defer r.emu.Unlock()
	out := r.events
	r.events = nil
	return out
}

func (r *apiRig) do(method, path, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	return w
}

// into decodes an answer of the wanted status into v.
func into[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var v T
	if w.Code != status {
		t.Fatalf("status %d %s, want %d", w.Code, w.Body, status)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %s: %v", w.Body, err)
	}
	return v
}

// refusedWith checks an error answer: its status, code and field.
func refusedWith(t *testing.T, what string, w *httptest.ResponseRecorder, status int, code apitypes.ErrorCode, field string) {
	t.Helper()
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || w.Code != status || e.Code != code || e.Field != field {
		t.Errorf("%s: %d %s, want %d %s (field %q)", what, w.Code, w.Body, status, code, field)
	}
}

const createBody = `{"name":"Nightly deps","prompt":"Check the deps","projectIds":["p1","p2"],"provider":"claude",
	"model":"opus","interval":"every day at nine","template":"~ 7~22 * * *","cron":"0 9 * * *"}`

// A create with a preview's template and cron saves that slot and answers the schedule as the page shows it; the
// change reaches the owner as schedule.updated with the same schedule. The list and the single read answer it too.
func TestAPI_createWithPreview(t *testing.T) {
	r := newAPIRig(t)
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", createBody), http.StatusCreated)
	if sch.ID == "" || sch.Name != "Nightly deps" || sch.Prompt != "Check the deps" ||
		!slices.Equal(sch.ProjectIds, []string{"p1", "p2"}) || sch.Provider != apitypes.ProviderClaude ||
		sch.Model != "opus" || sch.Effort != apitypes.EffortDefault || sch.Mode != apitypes.PermissionModeAuto ||
		sch.Interval != "every day at nine" || sch.Template != "~ 7~22 * * *" || sch.Cron != "0 9 * * *" ||
		sch.TimeZone != "Europe/Zurich" || sch.Summary != "Daily at 09:00" || !sch.Enabled || sch.DisabledReason != "" ||
		sch.Running || sch.LastRun != nil || sch.Unacknowledged != 0 {
		t.Errorf("schedule %+v", sch)
	}
	if sch.NextRunAt == nil || !sch.NextRunAt.Equal(t0.Add(24*time.Hour)) || !sch.CreatedAt.Equal(t0) {
		t.Errorf("next %v, created %v", sch.NextRunAt, sch.CreatedAt)
	}
	events := r.took()
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleUpdated || events[0].ScheduleID != sch.ID ||
		events[0].Schedule == nil || events[0].Schedule.Name != "Nightly deps" || events[0].Schedule.NextRunAt == nil {
		t.Errorf("events %+v", events)
	}
	if sch.NameSource != apitypes.ScheduleNameSourceOwner || events[0].Schedule.NameSource != sch.NameSource {
		t.Errorf("a typed name's source %q, in the event %q", sch.NameSource, events[0].Schedule.NameSource)
	}
	list := into[apitypes.ScheduleList](t, r.do("GET", "/api/schedules", ""), http.StatusOK)
	if len(list.Items) != 1 || list.Items[0].ID != sch.ID {
		t.Errorf("list %+v", list)
	}
	one := into[apitypes.Schedule](t, r.do("GET", "/api/schedules/"+sch.ID, ""), http.StatusOK)
	if one.ID != sch.ID || one.Cron != sch.Cron {
		t.Errorf("get %+v", one)
	}
	refusedWith(t, "get of none", r.do("GET", "/api/schedules/nope", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
	// No schedules: the list is an empty array, never null.
	if w := newAPIRig(t).do("GET", "/api/schedules", ""); strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Errorf("empty list %s", w.Body)
	}
}

// The answer says who wrote the name; a schedule from before that was recorded says nothing. An empty name in a
// patch hands the name back to Flow.
func TestAPI_nameSource(t *testing.T) {
	r := newAPIRig(t)
	body := strings.Replace(createBody, `"name":"Nightly deps",`, ``, 1)
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", body), http.StatusCreated)
	if sch.Name != "Check the deps" || sch.NameSource != apitypes.ScheduleNameSourcePrompt {
		t.Errorf("created without a name: %q by %q", sch.Name, sch.NameSource)
	}
	path := "/api/schedules/" + sch.ID
	got := into[apitypes.Schedule](t, r.do("PATCH", path, `{"name":"Deps"}`), http.StatusOK)
	if got.Name != "Deps" || got.NameSource != apitypes.ScheduleNameSourceOwner {
		t.Errorf("named: %q by %q", got.Name, got.NameSource)
	}
	got = into[apitypes.Schedule](t, r.do("PATCH", path, `{"name":""}`), http.StatusOK)
	if got.Name != "Check the deps" || got.NameSource != apitypes.ScheduleNameSourcePrompt {
		t.Errorf("handed back: %q by %q", got.Name, got.NameSource)
	}
	if ok, err := r.st.HelperName(t.Context(), sch.ID, "Bump deps", "Check the deps", t0); err != nil || !ok {
		t.Fatalf("HelperName = %v, %v", ok, err)
	}
	got = into[apitypes.Schedule](t, r.do("GET", path, ""), http.StatusOK)
	if got.Name != "Bump deps" || got.NameSource != apitypes.ScheduleNameSourceHelper {
		t.Errorf("named by the helper: %q by %q", got.Name, got.NameSource)
	}
	addSchedule(t, r.st, "old", "p1")
	if w := r.do("GET", "/api/schedules/old", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "nameSource") {
		t.Errorf("a schedule of unknown source: %d %s", w.Code, w.Body)
	}
}

// With the interval only the helper model reads it, for a create as for a preview; the preview saves nothing and
// lists the next three runs.
func TestAPI_intervalOnly(t *testing.T) {
	r := newAPIRig(t)
	calls := 0
	r.svc.Gate = reads("~ 6~10 * * 1-5", &calls)
	p := into[apitypes.SchedulePreview](t, r.do("POST", "/api/schedules/parse", `{"interval":" every weekday morning "}`),
		http.StatusOK)
	if p.Interval != "every weekday morning" || p.Template != "~ 6~10 * * 1-5" || p.TimeZone != "Europe/Zurich" ||
		p.Summary == "" || len(p.NextRuns) != 3 || !p.NextRuns[0].After(t0) {
		t.Errorf("preview %+v", p)
	}
	if _, err := CheckDrawn(p.Template, p.Cron, p.TimeZone, t0); err != nil {
		t.Errorf("the previewed cron %q is no draw of its template: %v", p.Cron, err)
	}
	if n, _ := r.st.Count(t.Context()); n != 0 || len(r.took()) != 0 {
		t.Errorf("a preview stored %d schedules or published", n)
	}
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", `{"prompt":"Check the deps\nand bump them",
		"projectIds":["p1"],"provider":"claude","model":"opus","effort":"high","interval":"every weekday morning"}`),
		http.StatusCreated)
	if calls != 2 || sch.Name != "Check the deps" || sch.Template != "~ 6~10 * * 1-5" || sch.Effort != apitypes.EffortHigh ||
		sch.NextRunAt == nil {
		t.Errorf("%d gate calls, schedule %+v", calls, sch)
	}
}

// What the service refuses reaches the client as its code, status and field.
func TestAPI_errors(t *testing.T) {
	r := newAPIRig(t)
	text := `{"prompt":"x","projectIds":["p1"],"provider":"claude","model":"opus","interval":"when it rains"}`
	refusedWith(t, "no helper model", r.do("POST", "/api/schedules", text), http.StatusConflict,
		apitypes.ErrorCodeProviderUnavailable, "interval")
	refusedWith(t, "preview without a helper model", r.do("POST", "/api/schedules/parse", `{"interval":"daily"}`),
		http.StatusConflict, apitypes.ErrorCodeProviderUnavailable, "interval")
	calls := 0
	for _, c := range []struct {
		what   string
		gate   Gate
		status int
		code   apitypes.ErrorCode
		field  string
	}{
		{"not understood", func(context.Context, string) (string, bool, error) { return "", false, nil },
			http.StatusBadRequest, apitypes.ErrorCodeScheduleNotUnderstood, "interval"},
		{"too often", reads("*/5 * * * *", &calls), http.StatusBadRequest, apitypes.ErrorCodeScheduleTooOften, "interval"},
		{"never runs", reads("0 0 31 2 *", &calls), http.StatusBadRequest, apitypes.ErrorCodeScheduleNeverRuns, "interval"},
		{"the helper model fails", func(context.Context, string) (string, bool, error) {
			return "", false, errors.New("llm: 503 with a secret")
		}, http.StatusBadGateway, apitypes.ErrorCodeUpstream, ""},
	} {
		r.svc.Gate = c.gate
		refusedWith(t, c.what+" (create)", r.do("POST", "/api/schedules", text), c.status, c.code, c.field)
		w := r.do("POST", "/api/schedules/parse", `{"interval":"when it rains"}`)
		refusedWith(t, c.what+" (parse)", w, c.status, c.code, c.field)
		if strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: the gate's error is sent: %s", c.what, w.Body)
		}
	}
	r.svc.Gate = reads("~ 7~22 * * *", &calls)
	r.svc.Zone = func(context.Context) (string, error) { return "Mars/Olympus", nil }
	refusedWith(t, "unknown zone", r.do("POST", "/api/schedules/parse", `{"interval":"daily"}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "timeZone")
	r.svc.Zone = func(context.Context) (string, error) { return "Europe/Zurich", nil }

	for field, edit := range map[string]string{
		"prompt":     `"prompt":""`,
		"projectIds": `"projectIds":["p1","nope"]`,
		"mode":       `"mode":"plan"`,
		"model":      `"model":"` + apitypes.Orchestrated + `"`,
		"provider":   `"provider":"nope"`,
		"cron":       `"cron":"0 3 * * *"`,
	} {
		// The later of two keys wins in the decoder: the edit replaces the field of the body that would pass.
		body := strings.TrimSuffix(createBody, `}`) + `,` + edit + `}`
		refusedWith(t, field, r.do("POST", "/api/schedules", body), http.StatusBadRequest,
			apitypes.ErrorCodeInvalidRequest, field)
	}
	refusedWith(t, "an unknown field", r.do("POST", "/api/schedules", `{"prompt":"x","nope":1}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "")
	if n, _ := r.st.Count(t.Context()); n != 0 || len(r.took()) != 0 {
		t.Errorf("refused creates stored %d schedules or published", n)
	}
	for i := range MaxSchedules {
		addSchedule(t, r.st, fmt.Sprintf("sc%d", i), "p1")
	}
	refusedWith(t, "too many", r.do("POST", "/api/schedules", createBody), http.StatusConflict,
		apitypes.ErrorCodeTooManySchedules, "")
}

// A patch changes what it names; enabled false pauses the schedule, true takes the next slot again. Each change is
// one schedule.updated with the schedule as it is afterwards.
func TestAPI_patch(t *testing.T) {
	r := newAPIRig(t)
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", createBody), http.StatusCreated)
	r.took()
	path := "/api/schedules/" + sch.ID
	got := into[apitypes.Schedule](t, r.do("PATCH", path, `{"enabled":false}`), http.StatusOK)
	if got.Enabled || got.NextRunAt != nil || got.DisabledReason != "" || got.Name != sch.Name ||
		!slices.Equal(got.ProjectIds, sch.ProjectIds) {
		t.Errorf("paused %+v", got)
	}
	events := r.took()
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleUpdated || events[0].Schedule == nil ||
		events[0].Schedule.Enabled || events[0].ScheduleID != sch.ID {
		t.Errorf("events of the pause %+v", events)
	}
	got = into[apitypes.Schedule](t, r.do("PATCH", path, `{"name":"Deps","projectIds":["p2"]}`), http.StatusOK)
	if got.Enabled || got.Name != "Deps" || !slices.Equal(got.ProjectIds, []string{"p2"}) || got.Prompt != sch.Prompt {
		t.Errorf("renamed %+v", got)
	}
	got = into[apitypes.Schedule](t, r.do("PATCH", path, `{"enabled":true}`), http.StatusOK)
	if !got.Enabled || got.NextRunAt == nil || !got.NextRunAt.Equal(*sch.NextRunAt) {
		t.Errorf("enabled again %+v", got)
	}
	if n := len(r.took()); n != 2 {
		t.Errorf("%d events for two patches", n)
	}
	refusedWith(t, "plan", r.do("PATCH", path, `{"mode":"plan"}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "mode")
	refusedWith(t, "no projects", r.do("PATCH", path, `{"projectIds":[]}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "projectIds")
	refusedWith(t, "no schedule", r.do("PATCH", "/api/schedules/nope", `{"name":"x"}`), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
	if n := len(r.took()); n != 0 {
		t.Errorf("%d events for refused patches", n)
	}
}

// Run now answers 202 with the run, its targets pending, and 409 schedule_busy while every project still runs. The
// runs list is newest first, with what each target's session says now; a limit is clamped, one that is no number
// refused.
func TestAPI_runNowAndRuns(t *testing.T) {
	r := newAPIRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	run := into[apitypes.ScheduleRun](t, r.do("POST", "/api/schedules/sc1/run", ""), http.StatusAccepted)
	if run.ID == "" || run.ScheduleID != "sc1" || !run.Manual || run.FinishedAt != nil || len(run.Targets) != 2 ||
		run.Targets[0].ProjectID != "p1" || run.Targets[0].ProjectName != "project p1" ||
		run.Targets[0].Status != apitypes.ScheduleTargetStatusPending || run.Targets[0].SessionID != "" ||
		run.Targets[0].StartedAt != nil {
		t.Errorf("run %+v", run)
	}
	events := r.took()
	if len(events) != 1 || events[0].Schedule == nil || !events[0].Schedule.Running ||
		events[0].Schedule.LastRun == nil || events[0].Schedule.LastRun.ID != run.ID {
		t.Errorf("events of the run %+v", events)
	}
	refusedWith(t, "busy", r.do("POST", "/api/schedules/sc1/run", ""), http.StatusConflict,
		apitypes.ErrorCodeScheduleBusy, "")
	refusedWith(t, "run of none", r.do("POST", "/api/schedules/nope/run", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")

	r.pass() // the manual run's sessions start; the slot due at t0 finds no project free
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Bumped two deps.")
	r.endQuiet(p1, "done")
	r.fs.set(*r.of(r.runs("sc1")[0], "p2").SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "approval", true })
	r.pass()
	// The changed run's session went to Done: the schedule counts it until its page is opened, and the event says so.
	if sch := into[apitypes.Schedule](t, r.do("GET", "/api/schedules/sc1", ""), http.StatusOK); sch.Unacknowledged != 1 {
		t.Errorf("unacknowledged %d after a changed run, want its set-aside session counted", sch.Unacknowledged)
	}
	found := false
	for _, e := range r.took() {
		if e.Schedule != nil && e.Schedule.Unacknowledged == 1 {
			found = true
		}
	}
	if !found {
		t.Error("no schedule.updated carried the changed run's count")
	}
	list := into[apitypes.ScheduleRunList](t, r.do("GET", "/api/schedules/sc1/runs", ""), http.StatusOK)
	if len(list.Items) != 1 || len(list.Items[0].Targets) != 2 {
		t.Fatalf("runs %+v", list)
	}
	a, b := list.Items[0].Targets[0], list.Items[0].Targets[1]
	if a.Status != apitypes.ScheduleTargetStatusChanged || a.Summary != "Bumped two deps." || a.SessionID != *p1.SessionID ||
		a.Waiting || a.SessionArchived || a.FinishedAt == nil || a.CostUSD == nil || *a.CostUSD != 0.25 || a.Error != "" {
		t.Errorf("the changed target %+v", a)
	}
	if b.Status != apitypes.ScheduleTargetStatusRunning || !b.Waiting || b.FinishedAt != nil || b.CostUSD != nil {
		t.Errorf("the waiting target %+v", b)
	}
	// A second run: newest first, and the limit cuts the list.
	r.endQuiet(r.of(r.runs("sc1")[0], "p2"), "done")
	r.pass()
	second := into[apitypes.ScheduleRun](t, r.do("POST", "/api/schedules/sc1/run", ""), http.StatusAccepted)
	list = into[apitypes.ScheduleRunList](t, r.do("GET", "/api/schedules/sc1/runs", ""), http.StatusOK)
	if len(list.Items) != 2 || list.Items[0].ID != second.ID || list.Items[1].ID != run.ID {
		t.Errorf("two runs %+v", list)
	}
	for _, limit := range []string{"1", "0", "-3"} {
		one := into[apitypes.ScheduleRunList](t, r.do("GET", "/api/schedules/sc1/runs?limit="+limit, ""), http.StatusOK)
		if len(one.Items) != 1 || one.Items[0].ID != second.ID {
			t.Errorf("limit %s: %+v", limit, one)
		}
	}
	if all := into[apitypes.ScheduleRunList](t, r.do("GET", "/api/schedules/sc1/runs?limit=5000", ""), http.StatusOK); len(all.Items) != 2 {
		t.Errorf("limit 5000: %+v", all)
	}
	refusedWith(t, "limit", r.do("GET", "/api/schedules/sc1/runs?limit=x", ""), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "limit")
	refusedWith(t, "runs of none", r.do("GET", "/api/schedules/nope/runs", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
}

// Targets that failed before they had a session count as unacknowledged until the owner acknowledges them; a delete
// answers 204 and tells schedule.removed, and nothing of the schedule is published after it.
func TestAPI_acknowledgeAndDelete(t *testing.T) {
	r := newAPIRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.fs.createErr = apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, "no key")
	r.pass()
	sch := into[apitypes.Schedule](t, r.do("GET", "/api/schedules/sc1", ""), http.StatusOK)
	if sch.Unacknowledged != 2 || sch.Running || sch.LastRun == nil || sch.LastRun.FinishedAt == nil ||
		sch.LastRun.Targets[0].Status != apitypes.ScheduleTargetStatusFailed ||
		sch.LastRun.Targets[0].Error != "provider_unavailable" || sch.LastRun.Targets[0].SessionID != "" {
		t.Errorf("schedule after a failed run %+v", sch)
	}
	r.took()
	if w := r.do("POST", "/api/schedules/sc1/acknowledge", ""); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("acknowledge: %d %s", w.Code, w.Body)
	}
	events := r.took()
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleUpdated || events[0].Schedule == nil ||
		events[0].Schedule.Unacknowledged != 0 {
		t.Errorf("events of the acknowledge %+v", events)
	}
	refusedWith(t, "acknowledge of none", r.do("POST", "/api/schedules/nope/acknowledge", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")

	if w := r.do("DELETE", "/api/schedules/sc1", ""); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
	events = r.took()
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleRemoved || events[0].ScheduleID != "sc1" ||
		events[0].Schedule != nil {
		t.Errorf("events of the delete %+v", events)
	}
	refusedWith(t, "second delete", r.do("DELETE", "/api/schedules/sc1", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
	// A change told late, of a schedule that is gone, shows nothing.
	r.api.PublishUpdated("sc1")
	if events := r.took(); len(events) != 0 {
		t.Errorf("events after the delete %+v", events)
	}
}
