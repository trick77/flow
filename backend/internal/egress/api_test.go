package egress

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	if len(o.Merge) != 0 {
		t.Errorf("merge %+v", o.Merge)
	}
	// Two sibling rules are offered as one glob; the count is every rule it replaces (res. too); once it is stored
	// they are gone and nothing is offered.
	for _, p := range []string{"res2.blob.example.net", "res31.blob.example.net", "res.blob.example.net"} {
		if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: p, Verdict: Allow}); err != nil {
			t.Fatal(err)
		}
	}
	o = decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	if len(o.Merge) != 1 || o.Merge[0] != (apitypes.EgressMerge{Pattern: "res*.blob.example.net",
		Verdict: apitypes.EgressVerdictAllow, Count: 3}) {
		t.Fatalf("merge %+v", o.Merge)
	}
	rec = call(t, a.CreateEgressRule, "POST", "/api/egress/rules",
		`{"pattern":"res*.blob.example.net","verdict":"allow"}`, nil)
	if rec.Code != 201 {
		t.Fatalf("create glob %d", rec.Code)
	}
	o = decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	if len(o.Merge) != 0 || o.Allowed != 2 {
		t.Errorf("after the merge %+v", o)
	}
	// A glob blocked already is never offered to allowing rules: storing it would turn the block.
	for _, row := range []RuleRow{{Pattern: "web*.example.net", Verdict: Deny},
		{Pattern: "web2.example.net", Verdict: Allow}, {Pattern: "web3.example.net", Verdict: Allow}} {
		if _, err := r.svc.Put(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	o = decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	if len(o.Merge) != 0 {
		t.Errorf("merge over a block %+v", o.Merge)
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

// An allowance settles the open question, is listed while it runs, and is refused where it could never hold: a host a
// deny rule covers (a pattern too), one no rule can name.
func TestAPI_allowances(t *testing.T) {
	a, r := newAPI(t)
	for _, d := range []RuleRow{{Pattern: "deny.example", Verdict: Deny}, {Pattern: "*.corp.example", Verdict: Deny},
		{Pattern: "port.example", Port: 8443, Verdict: Deny}} {
		if _, err := r.svc.Put(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	for body, field := range map[string]string{
		`{"host":"deny.example","port":443}`:  "host",
		`{"host":"a.corp.example"}`:           "host",
		`{"host":"port.example","port":8443}`: "host",
		`{"host":"*.free.example"}`:           "host",
		`{"host":"build*.free.example"}`:      "host",
		`{"host":"203.0.113.5"}`:              "host",
		`{"host":"intranet"}`:                 "host",
		`{"host":"a.example","port":70000}`:   "port",
	} {
		rec := call(t, a.CreateEgressAllowance, "POST", "/", body, nil)
		if e := decodeBody[apitypes.Error](t, rec); rec.Code != 400 || e.Field != field {
			t.Errorf("%s: %d %+v, want field %s", body, rec.Code, e, field)
		}
	}
	list := func() []apitypes.EgressAllowance {
		t.Helper()
		return decodeBody[[]apitypes.EgressAllowance](t, call(t, a.ListEgressAllowances, "GET", "/", "", nil))
	}
	if got := list(); got == nil || len(got) != 0 {
		t.Fatalf("refused, yet listed: %+v", got)
	}
	held := r.hold(t.Context(), "new.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	rec := call(t, a.CreateEgressAllowance, "POST", "/", `{"host":"New.Example","port":443}`, nil)
	al := decodeBody[apitypes.EgressAllowance](t, rec)
	if rec.Code != 201 || al.Host != "new.example" || al.Port != 0 || !al.Since.Equal(r.clock()) ||
		!al.Until.Equal(r.clock().Add(HourAllow)) {
		t.Fatalf("create %d %+v", rec.Code, al)
	}
	if v := waittest.Recv(t, "verdict", held); v != Allow {
		t.Errorf("verdict %s", v)
	}
	if got := list(); len(got) != 1 || got[0] != al {
		t.Errorf("list %+v, want %+v", got, al)
	}
	for _, want := range []int{204, 404} {
		rec := call(t, a.EndEgressAllowance, "DELETE", "/", "", map[string]string{"allowanceId": al.ID})
		if rec.Code != want {
			t.Errorf("end %d, want %d", rec.Code, want)
		}
	}
	if got := list(); len(got) != 0 {
		t.Errorf("ended, yet listed: %+v", got)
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

// A removed rule takes its hosts' log along, whether it blocked them (unblocked) or allowed hosts refused before it;
// so does a project's delete. A host refused without a rule afterwards shows refused again.
func TestAPI_recentForgetsRemovedRules(t *testing.T) {
	r := newSvc(t, ModeAsk)
	rec := &Recorder{Store: SQL{DB: r.db}, Log: slog.New(slog.DiscardHandler)}
	r.svc.Forget = func(ctx context.Context, match func(string, int) bool, at time.Time) {
		if err := rec.Forget(ctx, match, at); err != nil {
			t.Error(err)
		}
	}
	a := &API{Service: r.svc, Now: r.clock, Pending: rec.Pending}
	t0 := r.clock()
	put := func(pattern string, v Verdict, project string) string {
		t.Helper()
		rule, err := r.svc.Put(t.Context(), RuleRow{Pattern: pattern, Verdict: v, ProjectID: project})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(rule.ID, 10)
	}
	results := func() map[string]apitypes.EgressResult {
		t.Helper()
		out := map[string]apitypes.EgressResult{}
		for _, e := range decodeBody[[]apitypes.EgressLogEntry](t, call(t, a.ListEgressLog, "GET", "/", "", nil)) {
			out[e.Host] = e.Result
		}
		return out
	}
	blocked := put("blocked.example", Deny, "")
	rec.Record(Entry{Host: "blocked.example", Port: 443, Verdict: Deny, At: t0})
	// Refused while unanswered, then allowed with no connection since.
	rec.Record(Entry{Host: "later.example", Port: 443, Verdict: Deny, At: t0})
	if err := rec.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	allowed := put("later.example", Allow, "")
	put("gone.example", Deny, "p2")
	rec.Record(Entry{Host: "gone.example", Port: 443, Verdict: Deny, At: t0}) // pending at the delete
	rec.Record(Entry{Host: "other.example", Port: 443, Verdict: Deny, At: t0})
	// A host another rule still decides keeps its log.
	wild := put("*.wild.example", Deny, "")
	put("api.wild.example", Deny, "")
	rec.Record(Entry{Host: "api.wild.example", Port: 443, Verdict: Deny, At: t0})
	if got := results(); got["blocked.example"] != apitypes.EgressResultBlocked ||
		got["later.example"] != apitypes.EgressResultAllowed || got["gone.example"] != apitypes.EgressResultBlocked {
		t.Fatalf("before %v", got)
	}
	for _, id := range []string{blocked, allowed, wild} {
		if c := call(t, a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": id}); c.Code != 204 {
			t.Fatalf("delete %d", c.Code)
		}
	}
	if _, err := r.db.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p2'`); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := results()
	if want := map[string]apitypes.EgressResult{"other.example": apitypes.EgressResultRefused,
		"api.wild.example": apitypes.EgressResultBlocked}; !maps.Equal(got, want) {
		t.Errorf("after %v, want %v", got, want)
	}
	// Refused again without a rule: refused it is.
	rec.Record(Entry{Host: "blocked.example", Port: 443, Verdict: Deny, At: t0.Add(time.Minute)})
	if got := results(); got["blocked.example"] != apitypes.EgressResultRefused {
		t.Errorf("refused again %v", got)
	}
}

// The lists carry the stored descriptions and want the hosts not described yet: a rule put, the rules, the recent
// log, the built-ins, the questions. An address rule has none and is never asked about.
func TestAPI_descriptions(t *testing.T) {
	a, r := newAPI(t)
	store := SQL{DB: r.db}
	if err := store.PutHosts(t.Context(), []HostRow{{Host: "github.com", Description: "GitHub", AskedAt: r.clock()},
		{Host: "rule.example", Description: "R", AskedAt: r.clock()}}); err != nil {
		t.Fatal(err)
	}
	d := newDescriber(t, store, 100, false)
	r.svc.Hosts = d.d
	for _, p := range []string{"rule.example", "missing.example", "10.0.0.0/8"} {
		if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: p, Verdict: Deny}); err != nil {
			t.Fatal(err)
		}
	}
	d.d.SetDescribe(d.fake)
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "Put.Example", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	d.next(t, "put.example").answer(map[string]string{"put.example": "P"}, true)
	d.described(t)

	rules := decodeBody[[]apitypes.EgressRule](t, call(t, a.ListEgressRules, "GET", "/api/egress/rules", "", nil))
	got := map[string]string{}
	for _, rule := range rules {
		got[rule.Pattern] = rule.Description
	}
	if len(got) != 4 || got["rule.example"] != "R" || got["put.example"] != "P" || got["missing.example"] != "" ||
		got["10.0.0.0/8"] != "" {
		t.Errorf("rules %v", got)
	}
	d.next(t, "missing.example").answer(map[string]string{}, true)

	entries := decodeBody[[]apitypes.EgressLogEntry](t, call(t, a.ListEgressLog, "GET", "/api/egress/log", "", nil))
	for _, e := range entries {
		if want := map[string]string{"github.com": "GitHub"}[e.Host]; e.Description != want {
			t.Errorf("entry %s: %q, want %q", e.Host, e.Description, want)
		}
	}
	d.next(t, "old.example").answer(map[string]string{"old.example": ""}, true)

	o := decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	var wantBuiltin []string
	for _, b := range o.Builtin {
		if want := map[string]string{"github.com": "GitHub"}[b.Pattern]; b.Description != want {
			t.Errorf("built-in %s: %q, want %q", b.Pattern, b.Description, want)
		}
		if b.Pattern != "github.com" {
			wantBuiltin = append(wantBuiltin, b.Pattern)
		}
	}
	d.next(t, wantBuiltin...).answer(map[string]string{"api.anthropic.com": "Claude API"}, true)
	d.described(t)

	held := r.hold(t.Context(), "api.anthropic.com", 8443, Origin{}, time.Hour)
	if q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk; q.Description != "Claude API" {
		t.Errorf("asked %+v", q)
	}
	asks := decodeBody[[]apitypes.EgressAsk](t, call(t, a.ListEgressAsks, "GET", "/api/egress/asks", "", nil))
	if len(asks) != 1 || asks[0].Description != "Claude API" {
		t.Errorf("asks %+v", asks)
	}
	// Nothing new was wanted on the way: the next call is the sentinel's alone.
	if n := d.settle(t, "z.example"); n != 0 {
		t.Errorf("%d events pending", n)
	}
	r.svc.Close()
	waittest.Recv(t, "verdict", held)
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

// A block stays per host: the merge's *.domain pattern is offered for allowing rules only.
func TestAPI_mergesTheDomainOnlyToAllow(t *testing.T) {
	a, r := newAPI(t)
	for i := range 2 {
		if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: genHost(i, "gvt1.com"), Verdict: Deny}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: genHost(i, "ipverse.net"), Verdict: Allow}); err != nil {
			t.Fatal(err)
		}
	}
	o := decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	if len(o.Merge) != 1 || o.Merge[0] != (apitypes.EgressMerge{Pattern: "*.ipverse.net",
		Verdict: apitypes.EgressVerdictAllow, Count: 2}) {
		t.Errorf("merge %+v, want the *.ipverse.net allow alone", o.Merge)
	}
}
