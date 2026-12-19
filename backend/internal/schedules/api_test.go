package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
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

// A create answers the schedule as the page shows it and tells schedule.updated; the list and the single read
// answer it too.
func TestAPI_createListGet(t *testing.T) {
	r := newAPIRig(t)
	if w := r.do("GET", "/api/schedules", ""); strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Errorf("empty list %s", w.Body)
	}
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", createBody), http.StatusCreated)
	if sch.ID == "" || sch.Name != "Nightly deps" || sch.Cron != "0 9 * * *" || sch.Summary != "Daily at 09:00" ||
		!sch.Enabled || sch.NameSource != apitypes.ScheduleNameSourceOwner || sch.NextRunAt == nil {
		t.Errorf("schedule %+v", sch)
	}
	if events := r.took(); len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleUpdated ||
		events[0].ScheduleID != sch.ID || events[0].Schedule == nil {
		t.Errorf("events %+v", events)
	}
	if list := into[apitypes.ScheduleList](t, r.do("GET", "/api/schedules", ""), http.StatusOK); len(list.Items) != 1 {
		t.Errorf("list %+v", list)
	}
	if one := into[apitypes.Schedule](t, r.do("GET", "/api/schedules/"+sch.ID, ""), http.StatusOK); one.ID != sch.ID {
		t.Errorf("get %+v", one)
	}
	refusedWith(t, "get of none", r.do("GET", "/api/schedules/nope", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
}

// A token reader gets the prompt, and the name taken from it, with its secrets masked; the browser as written.
func TestAPI_promptRedactedForATokenReader(t *testing.T) {
	r := newAPIRig(t)
	secret := "ghp_" + strings.Repeat("a", 36)
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", strings.NewReplacer("Check the deps",
		"Check the deps with "+secret, "Nightly deps", "").Replace(createBody)), http.StatusCreated)
	for _, path := range []string{"/api/schedules", "/api/schedules/" + sch.ID} {
		if body := r.do("GET", path, "").Body.String(); !strings.Contains(body, `"prompt":"Check the deps with `+secret) {
			t.Errorf("%s for the browser: %s", path, body)
		}
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, req.WithContext(httpapi.WithToken(req.Context())))
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, secret) ||
			!strings.Contains(body, `"prompt":"Check the deps with `) {
			t.Errorf("%s for a token: %d %s", path, w.Code, body)
		}
	}
}

// What an agent reported of a run may hold a secret too: masked for a token reader in the schedule and in its runs.
func TestAPI_reportRedactedForATokenReader(t *testing.T) {
	r := newAPIRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	secret := "ghp_" + strings.Repeat("a", 36)
	if err := r.svc.Report(t.Context(), *r.of(r.runs("sc1")[0], "p1").SessionID, OutcomeNothing, "Cloned with "+secret); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/schedules", "/api/schedules/sc1", "/api/schedules/sc1/runs"} {
		if body := r.do("GET", path, "").Body.String(); !strings.Contains(body, `"summary":"Cloned with `+secret) {
			t.Errorf("%s for the browser: %s", path, body)
		}
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, req.WithContext(httpapi.WithToken(req.Context())))
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, secret) ||
			!strings.Contains(body, `"summary":"Cloned with `) {
			t.Errorf("%s for a token: %d %s", path, w.Code, body)
		}
	}
}

// The parse route previews an interval through the helper model and saves nothing.
func TestAPI_parse(t *testing.T) {
	r := newAPIRig(t)
	r.svc.Gate = reads("~ 6~10 * * 1-5", nil)
	p := into[apitypes.SchedulePreview](t, r.do("POST", "/api/schedules/parse", `{"interval":"every weekday morning"}`),
		http.StatusOK)
	if p.Template != "~ 6~10 * * 1-5" || len(p.NextRuns) != 3 {
		t.Errorf("preview %+v", p)
	}
	if n, _ := r.st.Count(t.Context()); n != 0 || len(r.took()) != 0 {
		t.Errorf("a preview stored %d schedules or published", n)
	}
}

// What the service refuses reaches the client as its code, status and field; a helper model's error text is not
// sent.
func TestAPI_errors(t *testing.T) {
	r := newAPIRig(t)
	r.svc.Gate = func(context.Context, string) (string, bool, error) {
		return "", false, errors.New("llm: 503 with a secret")
	}
	w := r.do("POST", "/api/schedules/parse", `{"interval":"when it rains"}`)
	refusedWith(t, "the helper model fails", w, http.StatusBadGateway, apitypes.ErrorCodeUpstream, "")
	if strings.Contains(w.Body.String(), "secret") {
		t.Errorf("the gate's error is sent: %s", w.Body)
	}
	body := strings.TrimSuffix(createBody, `}`) + `,"mode":"plan"}`
	refusedWith(t, "plan", r.do("POST", "/api/schedules", body), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "mode")
	for i := range MaxSchedules {
		addSchedule(t, r.st, fmt.Sprintf("sc%d", i), "p1")
	}
	refusedWith(t, "too many", r.do("POST", "/api/schedules", createBody), http.StatusConflict,
		apitypes.ErrorCodeTooManySchedules, "")
}

// A patch changes what it names, an empty name hands it back to Flow, enabled false pauses; each change is one
// schedule.updated.
func TestAPI_patch(t *testing.T) {
	r := newAPIRig(t)
	sch := into[apitypes.Schedule](t, r.do("POST", "/api/schedules", createBody), http.StatusCreated)
	r.took()
	path := "/api/schedules/" + sch.ID
	got := into[apitypes.Schedule](t, r.do("PATCH", path, `{"enabled":false,"name":""}`), http.StatusOK)
	if got.Enabled || got.NextRunAt != nil || got.Name != "Check the deps" ||
		got.NameSource != apitypes.ScheduleNameSourcePrompt {
		t.Errorf("patched %+v", got)
	}
	if events := r.took(); len(events) != 1 || events[0].Schedule == nil || events[0].Schedule.Enabled {
		t.Errorf("events of the patch %+v", events)
	}
	refusedWith(t, "no schedule", r.do("PATCH", "/api/schedules/nope", `{"name":"x"}`), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
}

// Run now answers 202 with the run, its targets pending, and 409 schedule_busy while every project still runs; the
// runs list shows it.
func TestAPI_runNowAndRuns(t *testing.T) {
	r := newAPIRig(t)
	addSchedule(t, r.st, "sc1", "p1", "p2")
	run := into[apitypes.ScheduleRun](t, r.do("POST", "/api/schedules/sc1/run", ""), http.StatusAccepted)
	if run.ID == "" || !run.Manual || len(run.Targets) != 2 ||
		run.Targets[0].Status != apitypes.ScheduleTargetStatusPending {
		t.Errorf("run %+v", run)
	}
	refusedWith(t, "busy", r.do("POST", "/api/schedules/sc1/run", ""), http.StatusConflict,
		apitypes.ErrorCodeScheduleBusy, "")
	r.pass()
	p1 := r.of(r.runs("sc1")[0], "p1")
	r.report(p1, OutcomeChanged, "Bumped two deps.")
	r.endQuiet(p1, "done")
	r.pass()
	list := into[apitypes.ScheduleRunList](t, r.do("GET", "/api/schedules/sc1/runs", ""), http.StatusOK)
	if len(list.Items) != 1 || len(list.Items[0].Targets) != 2 {
		t.Fatalf("runs %+v", list)
	}
	if a := list.Items[0].Targets[0]; a.Status != apitypes.ScheduleTargetStatusChanged || a.Summary != "Bumped two deps." ||
		a.SessionID != *p1.SessionID || a.CostUSD == nil {
		t.Errorf("the changed target %+v", a)
	}
}

// Acknowledge answers 204 and publishes the count; a delete answers 204 and tells schedule.removed, and nothing of
// the schedule is published after it.
func TestAPI_acknowledgeAndDelete(t *testing.T) {
	r := newAPIRig(t)
	addSchedule(t, r.st, "sc1", "p1")
	r.fs.createErr = apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, "no key")
	r.pass()
	r.took()
	if w := r.do("POST", "/api/schedules/sc1/acknowledge", ""); w.Code != http.StatusNoContent {
		t.Errorf("acknowledge: %d %s", w.Code, w.Body)
	}
	if events := r.took(); len(events) != 1 || events[0].Schedule == nil || events[0].Schedule.Unacknowledged != 0 {
		t.Errorf("events of the acknowledge %+v", events)
	}
	if w := r.do("DELETE", "/api/schedules/sc1", ""); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
	if events := r.took(); len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleRemoved ||
		events[0].ScheduleID != "sc1" {
		t.Errorf("events of the delete %+v", events)
	}
	r.api.PublishUpdated("sc1")
	if events := r.took(); len(events) != 0 {
		t.Errorf("events after the delete %+v", events)
	}
}
