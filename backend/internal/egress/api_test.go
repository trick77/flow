package egress

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

func call(t *testing.T, h http.HandlerFunc, method, path, body string, values map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range values {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return v
}

func newAPI(t *testing.T) (*API, *svcRig) {
	t.Helper()
	r := newSvc(t, ModeAsk)
	w := &Watch{On: true, Now: r.clock, Log: slog.New(slog.DiscardHandler)}
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectRefused)})
	t0 := r.clock()
	day := t0.UTC().Format(time.DateOnly)
	if err := (SQL{DB: r.db}).Add(t.Context(), []LogRow{
		{Day: day, Host: "github.com", Port: 443, Verdict: Allow, ProjectID: "p1", Count: 10, FirstSeen: t0, LastSeen: t0},
		{Day: day, Host: "old.example", Port: 443, Verdict: Deny, Count: 2, FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatal(err)
	}
	pending := []LogRow{{Day: day, Host: "old.example", Port: 443, Verdict: Deny, ProjectID: "p1", Count: 1,
		FirstSeen: t0.Add(time.Minute), LastSeen: t0.Add(time.Minute)}}
	return &API{Service: r.svc, Watch: w, Now: r.clock, Pending: func() []LogRow { return pending }}, r
}

func TestAPI_overviewAndMode(t *testing.T) {
	a, r := newAPI(t)
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "a.example", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	rec := call(t, a.GetEgress, "GET", "/api/egress", "", nil)
	o := decodeBody[apitypes.EgressOverview](t, rec)
	if rec.Code != 200 || !o.Enabled || o.Mode != apitypes.EgressModeAsk || o.State != apitypes.EgressStateLocked ||
		o.Allowed != 1 || len(o.Builtin) != len(Builtin) {
		t.Errorf("overview %+v", o)
	}
	// Today: the stored rows and what the recorder holds.
	if o.Today.Connections != 13 || o.Today.Blocked != 3 {
		t.Errorf("today %+v", o.Today)
	}
	rec = call(t, a.SetEgressMode, "PUT", "/api/egress/mode", `{"mode":"strict"}`, nil)
	if o := decodeBody[apitypes.EgressOverview](t, rec); rec.Code != 200 || o.Mode != apitypes.EgressModeStrict {
		t.Errorf("set mode %d %+v", rec.Code, o)
	}
}

func TestAPI_rules(t *testing.T) {
	a, _ := newAPI(t)
	rec := call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"github.com","verdict":"allow",
		"projectId":"p1"}`, nil)
	created := decodeBody[apitypes.EgressRule](t, rec)
	if rec.Code != 201 || created.ID == "" || created.ProjectID != "p1" {
		t.Fatalf("create %d %+v", rec.Code, created)
	}
	rec = call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"1.2.3.4","verdict":"allow"}`, nil)
	if e := decodeBody[apitypes.Error](t, rec); rec.Code != 400 || e.Field != "verdict" {
		t.Errorf("allowing address: %d %+v", rec.Code, e)
	}
	// github.com's last use is the newest allowing row of it.
	rules := decodeBody[[]apitypes.EgressRule](t, call(t, a.ListEgressRules, "GET", "/api/egress/rules", "", nil))
	if len(rules) != 1 || rules[0].LastUsed == nil || !rules[0].LastUsed.Equal(a.now()) {
		t.Fatalf("rules %+v", rules)
	}
	if rec := call(t, a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": created.ID}); rec.Code != 204 {
		t.Errorf("delete %d", rec.Code)
	}
	if rec := call(t, a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": created.ID}); rec.Code != 404 {
		t.Errorf("delete again %d", rec.Code)
	}
}

func TestAPI_recentAndQuestions(t *testing.T) {
	a, r := newAPI(t)
	held := r.hold(t.Context(), "new.example", 443, Origin{ProjectID: "p2", SessionID: "s"}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	entries := decodeBody[[]apitypes.EgressLogEntry](t, call(t, a.ListEgressLog, "GET", "/api/egress/log", "", nil))
	want := []struct {
		host   string
		result apitypes.EgressResult
		count  int64
	}{
		{"new.example", apitypes.EgressResultWaiting, 0},
		{"old.example", apitypes.EgressResultRefused, 3},
		{"github.com", apitypes.EgressResultBuiltin, 10},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries %+v", entries)
	}
	for i, w := range want {
		if e := entries[i]; e.Host != w.host || e.Result != w.result || e.Count != w.count {
			t.Errorf("entry %d %+v, want %+v", i, e, w)
		}
	}
	if asks := decodeBody[[]apitypes.EgressAsk](t, call(t, a.ListEgressAsks, "GET", "/api/egress/asks", "", nil)); len(asks) != 1 ||
		asks[0].ID != q.ID {
		t.Errorf("asks %+v", asks)
	}
	if rec := call(t, a.AnswerEgressAsk, "POST", "/", `{"answer":"hour"}`, map[string]string{"askId": q.ID}); rec.Code != 204 {
		t.Errorf("answer %d %s", rec.Code, rec.Body)
	}
	if v := waittest.Recv(t, "verdict", held); v != Allow {
		t.Errorf("verdict %s", v)
	}
}

func TestAPI_checkNow(t *testing.T) {
	a, _ := newAPI(t)
	a.Watch.Warm = func(context.Context) (StatusAPI, error) {
		return &fakeStatus{st: withDirect(flowdproto.DirectReached)}, nil
	}
	rec := call(t, a.CheckEgress, "POST", "/api/egress/check", "", nil)
	if o := decodeBody[apitypes.EgressOverview](t, rec); rec.Code != 200 || o.State != apitypes.EgressStateNotLocked {
		t.Errorf("check %d %+v", rec.Code, o)
	}
}
