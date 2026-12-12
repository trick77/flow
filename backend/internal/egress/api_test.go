package egress

import (
	"context"
	"encoding/json"
	"errors"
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
		{Day: day, Host: "free.example", Port: 443, Verdict: Unlisted, ProjectID: "p2", Count: 3, FirstSeen: t0,
			LastSeen: t0.Add(-time.Hour)},
		{Day: "2026-11-01", Host: "ancient.example", Port: 443, Verdict: Unlisted, Count: 1, FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatal(err)
	}
	pending := []LogRow{{Day: day, Host: "old.example", Port: 443, Verdict: Deny, ProjectID: "p1", Count: 1,
		FirstSeen: t0.Add(time.Minute), LastSeen: t0.Add(time.Minute)},
		{Day: "2026-11-01", Host: "ancient.example", Port: 443, Verdict: Deny, Count: 1, FirstSeen: t0, LastSeen: t0}}
	return &API{Service: r.svc, Watch: w, Now: r.clock, Pending: func() []LogRow { return pending }}, r
}

func TestAPI_overviewAndMode(t *testing.T) {
	a, r := newAPI(t)
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "a.example", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "b.example", Verdict: Deny}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "c.example", Verdict: Deny}); err != nil {
		t.Fatal(err)
	}
	r.svc.Hold(t.Context(), "w.example", 443, Origin{}, time.Nanosecond)
	rec := call(t, a.GetEgress, "GET", "/api/egress", "", nil)
	o := decodeBody[apitypes.EgressOverview](t, rec)
	if rec.Code != 200 || !o.Enabled || o.Mode != apitypes.EgressModeAsk || o.State != apitypes.EgressStateLocked ||
		o.CheckedAt == nil || o.Allowed != 1 || o.Blocked != 2 || len(o.Builtin) != len(Builtin) ||
		o.Builtin[0].Why == "" {
		t.Errorf("overview %+v", o)
	}
	// Today: the stored rows and what the recorder holds; not November's.
	if o.Today.Connections != 16 || o.Today.Blocked != 3 || o.Today.Waiting != 1 {
		t.Errorf("today %+v", o.Today)
	}
	rec = call(t, a.SetEgressMode, "PUT", "/api/egress/mode", `{"mode":"strict"}`, nil)
	if o := decodeBody[apitypes.EgressOverview](t, rec); rec.Code != 200 || o.Mode != apitypes.EgressModeStrict ||
		o.Today.Waiting != 0 {
		t.Errorf("set mode %d %+v", rec.Code, o)
	}
	for _, body := range []string{`{"mode":"loud"}`, `{"mode":`, `{"other":1}`} {
		if rec := call(t, a.SetEgressMode, "PUT", "/api/egress/mode", body, nil); rec.Code != 400 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	// Without a watch (no switch): off.
	b := &API{Service: r.svc}
	if o := decodeBody[apitypes.EgressOverview](t, call(t, b.GetEgress, "GET", "/", "", nil)); o.Enabled ||
		o.State != apitypes.EgressStateOff {
		t.Errorf("no watch %+v", o)
	}
}

func TestAPI_rules(t *testing.T) {
	a, _ := newAPI(t)
	rec := call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"github.com","verdict":"allow",
		"projectId":"p1"}`, nil)
	created := decodeBody[apitypes.EgressRule](t, rec)
	if rec.Code != 201 || created.ID == "" || created.ProjectID != "p1" || created.Port != 0 {
		t.Fatalf("create %d %+v", rec.Code, created)
	}
	rec = call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"*.x.example","port":8443,
		"verdict":"deny"}`, nil)
	if rec.Code != 201 {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	for body, field := range map[string]string{
		`{"pattern":"1.2.3.4","verdict":"allow"}`:                    "verdict",
		`{"pattern":"2001:db8::1","verdict":"deny"}`:                 "pattern",
		`{"pattern":"a.example","verdict":"allow","port":0x}`:        "",
		`{"pattern":"a.example","verdict":"allow","projectId":"no"}`: "projectId",
		`{"pattern":"a.example","verdict":"maybe"}`:                  "verdict",
	} {
		rec := call(t, a.CreateEgressRule, "POST", "/api/egress/rules", body, nil)
		e := decodeBody[apitypes.Error](t, rec)
		if rec.Code != 400 || (field != "" && e.Field != field) {
			t.Errorf("%s: %d %+v", body, rec.Code, e)
		}
	}
	rec = call(t, a.ListEgressRules, "GET", "/api/egress/rules", "", nil)
	rules := decodeBody[[]apitypes.EgressRule](t, rec)
	if len(rules) != 2 {
		t.Fatalf("rules %+v", rules)
	}
	// github.com's last use is the newest allowing row of it; the deny rule on 8443 saw nothing.
	for _, r := range rules {
		switch r.Pattern {
		case "github.com":
			if r.LastUsed == nil || !r.LastUsed.Equal(a.now()) {
				t.Errorf("github.com last used %v", r.LastUsed)
			}
		case "*.x.example":
			if r.LastUsed != nil || r.Port != 8443 || r.Verdict != apitypes.EgressVerdictDeny {
				t.Errorf("*.x.example %+v", r)
			}
		}
	}
	if rec := call(t, a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": created.ID}); rec.Code != 204 {
		t.Errorf("delete %d", rec.Code)
	}
	for _, id := range []string{created.ID, "x"} {
		if rec := call(t, a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": id}); rec.Code != 404 {
			t.Errorf("delete %s again %d", id, rec.Code)
		}
	}
}

func TestAPI_recentAndQuestions(t *testing.T) {
	a, r := newAPI(t)
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "free.example", Verdict: Deny}); err != nil {
		t.Fatal(err)
	}
	held := r.hold(t.Context(), "new.example", 443, Origin{ProjectID: "p2", SessionID: "s"}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	rec := call(t, a.ListEgressLog, "GET", "/api/egress/log", "", nil)
	entries := decodeBody[[]apitypes.EgressLogEntry](t, rec)
	want := []struct {
		host     string
		result   apitypes.EgressResult
		count    int64
		projects string
	}{
		{"new.example", apitypes.EgressResultWaiting, 0, "p2"},
		{"old.example", apitypes.EgressResultRefused, 3, "p1"},
		{"github.com", apitypes.EgressResultBuiltin, 10, "p1"},
		{"free.example", apitypes.EgressResultBlocked, 3, "p2"},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries %+v", entries)
	}
	for i, w := range want {
		e := entries[i]
		if e.Host != w.host || e.Result != w.result || e.Count != w.count || strings.Join(e.ProjectIds, ",") != w.projects ||
			!e.Ruleable {
			t.Errorf("entry %d %+v, want %+v", i, e, w)
		}
	}
	rec = call(t, a.ListEgressAsks, "GET", "/api/egress/asks", "", nil)
	if asks := decodeBody[[]apitypes.EgressAsk](t, rec); len(asks) != 1 || asks[0].ID != q.ID ||
		asks[0].ProjectName != "name-p2" {
		t.Errorf("asks %+v", asks)
	}
	if rec := call(t, a.AnswerEgressAsk, "POST", "/", `{"answer":"later"}`, map[string]string{"askId": q.ID}); rec.Code != 400 {
		t.Errorf("bad answer %d", rec.Code)
	}
	if rec := call(t, a.AnswerEgressAsk, "POST", "/", `{"answer":"hour"}`, map[string]string{"askId": "x"}); rec.Code != 404 {
		t.Errorf("unknown question %d", rec.Code)
	}
	if rec := call(t, a.AnswerEgressAsk, "POST", "/", `{`, map[string]string{"askId": q.ID}); rec.Code != 400 {
		t.Errorf("bad body %d", rec.Code)
	}
	if rec := call(t, a.AnswerEgressAsk, "POST", "/", `{"answer":"hour"}`, map[string]string{"askId": q.ID}); rec.Code != 204 {
		t.Errorf("answer %d %s", rec.Code, rec.Body)
	}
	if v := waittest.Recv(t, "verdict", held); v != Allow {
		t.Errorf("verdict %s", v)
	}
	// The hour's allowance shows as allowed (the proxy logs the connection; here a row stands for it).
	if got := result(hostPort{"new.example", 443}, Deny, false, r.svc.Policy()); got != apitypes.EgressResultAllowed {
		t.Errorf("after the answer %s", got)
	}
	if rec := call(t, a.CreateEgressRule, "POST", "/", `{`, nil); rec.Code != 400 {
		t.Errorf("bad body %d", rec.Code)
	}
	// A rule since removed: the newest logged verdict says what happened.
	if got := result(hostPort{"gone.example", 443}, Allow, false, Policy{}); got != apitypes.EgressResultUnlisted {
		t.Errorf("result %s", got)
	}
	// A broken store fails the reads.
	_ = r.db.Close()
	for name, h := range map[string]http.HandlerFunc{"overview": a.GetEgress, "rules": a.ListEgressRules,
		"log": a.ListEgressLog} {
		if rec := call(t, h, "GET", "/", "", nil); rec.Code != 500 {
			t.Errorf("%s on a closed database: %d", name, rec.Code)
		}
	}
}

func TestAPI_checkNow(t *testing.T) {
	a, _ := newAPI(t)
	a.Watch.Warm = func(context.Context) (StatusAPI, error) {
		return &fakeStatus{st: withDirect(flowdproto.DirectReached)}, nil
	}
	rec := call(t, a.CheckEgress, "POST", "/api/egress/check", "", nil)
	if o := decodeBody[apitypes.EgressOverview](t, rec); rec.Code != 200 ||
		o.State != apitypes.EgressStateNotLocked || o.CheckedAt == nil {
		t.Errorf("check %d %+v", rec.Code, o)
	}
	// No answer to be had: sandbox_unavailable, the last state stands.
	a.Watch.Warm = func(context.Context) (StatusAPI, error) { return nil, errors.New("being brought up") }
	a.Watch.NotWarm = func(error) bool { return false }
	rec = call(t, a.CheckEgress, "POST", "/api/egress/check", "", nil)
	if e := decodeBody[apitypes.Error](t, rec); rec.Code != 503 || e.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("busy %d %+v", rec.Code, e)
	}
	if o := decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/", "", nil)); o.State !=
		apitypes.EgressStateNotLocked {
		t.Errorf("after busy %+v", o)
	}
}
