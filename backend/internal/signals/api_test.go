package signals

import (
	"context"
	"encoding/json"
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

// apiRig is the signals API on a worker rig, behind the route table, its app events recorded.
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
		Areas: httpapi.Areas{Signals: r.api}})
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

// push is one call of Radar's hook, with its own bearer token and Idempotency-Key.
func (r *apiRig) hook(token, key, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest("POST", "/api/signals/radar", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Idempotency-Key", key)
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
func refusedWith(t *testing.T, what string, w *httptest.ResponseRecorder, status int, code apitypes.ErrorCode,
	field string) {
	t.Helper()
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || w.Code != status || e.Code != code || e.Field != field {
		t.Errorf("%s: %d %s, want %d %s (field %q)", what, w.Code, w.Body, status, code, field)
	}
}

// pushBody is one push of two findings, of two repositories in two projects.
const pushBody = `{"schema":1,"findings":[
	{"repo":"trick77/toolkit","image":"img1","product_id":"p1","vuln_id":"CVE-1","level":"now","triggers":["kev"],
		"ecosystem":"npm","package":"left-pad","version":"1.0.0","fixed_in":"1.0.1","running":"1.0.0",
		"url":"https://radar/CVE-1"},
	{"repo":"dev/alpha","image":"img2","product_id":"p2","vuln_id":"CVE-2","level":"soon","triggers":[],
		"ecosystem":"Go","package":"github.com/dev/alpha","version":"0.9.0","fixed_in":"0.9.1","running":"0.9.0",
		"url":"https://radar/CVE-2"}]}`

// A push with a valid token and findings of two repositories in two projects answers 202 and starts one session per
// repository; a wrong token is unauthenticated, a switched-off inbound forbidden, a known key answers 202 and
// changes nothing, and a broken push is invalid_request.
func TestAPI_radarPush(t *testing.T) {
	r := newAPIRig(t)
	// Nothing is taken without a token stored, whatever is presented.
	refusedWith(t, "no token", r.hook("flowsig_x", "k0", pushBody), http.StatusUnauthorized,
		apitypes.ErrorCodeUnauthenticated, "")
	tok := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	if !strings.HasPrefix(tok.Token, "flowsig_") || len(tok.TokenPrefix) != 12 ||
		!strings.HasPrefix(tok.Token, tok.TokenPrefix) {
		t.Errorf("token %+v", tok)
	}
	// The inbound is off until the owner switches it on.
	refusedWith(t, "switched off", r.hook(tok.Token, "k0", pushBody), http.StatusForbidden,
		apitypes.ErrorCodeForbidden, "")
	if w := r.do("PUT", "/api/signals/settings", `{"enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	refusedWith(t, "wrong token", r.hook("flowsig_wrong", "k0", pushBody), http.StatusUnauthorized,
		apitypes.ErrorCodeUnauthenticated, "")
	if w := r.hook(tok.Token, "k1", pushBody); w.Code != http.StatusAccepted || w.Body.Len() != 0 {
		t.Fatalf("push: %d %q", w.Code, w.Body)
	}
	events := r.took()
	if len(events) != 2 || events[0].Kind != apitypes.AppEventKindSignalUpdated ||
		events[1].Kind != apitypes.AppEventKindSignalUpdated {
		t.Errorf("events %+v, want one per target", events)
	}
	r.pass()
	byProject := map[string]string{}
	for _, in := range r.fs.starts {
		byProject[in.ProjectID] = in.RepoID
	}
	if len(r.fs.starts) != 2 || byProject["p1"] != "r1" || byProject["p2"] != "r3" {
		t.Errorf("sessions started %+v, want one per repository in its project", r.fs.starts)
	}
	// The same key again: answered 202, no new target and no new session.
	if w := r.hook(tok.Token, "k1", pushBody); w.Code != http.StatusAccepted {
		t.Fatalf("push again: %d %s", w.Code, w.Body)
	}
	r.pass()
	if list := r.signals(); len(list) != 2 || len(r.fs.starts) != 2 {
		t.Errorf("%d signals, %d sessions after the same key again", len(list), len(r.fs.starts))
	}
	// Broken pushes, each naming its field.
	oversize := strings.Repeat("x", MaxPush+1)
	refusedWith(t, "oversize", r.hook(tok.Token, "k2", oversize), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "")
	refusedWith(t, "not json", r.hook(tok.Token, "k2", "not json"), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "body")
	refusedWith(t, "schema", r.hook(tok.Token, "k2", `{"schema":2,"findings":[]}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "schema")
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/signals/radar", strings.NewReader(pushBody))
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	r.h.ServeHTTP(w, req)
	refusedWith(t, "no key", w, http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "Idempotency-Key")
	refusedWith(t, "empty key", r.hook(tok.Token, "  ", pushBody), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "Idempotency-Key")
	refusedWith(t, "long key", r.hook(tok.Token, strings.Repeat("k", 201), pushBody), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "Idempotency-Key")
	refusedWith(t, "no repo", r.hook(tok.Token, "k3", `{"schema":1,"findings":[{"repo":""}]}`), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "repo")
	// Nothing of the broken pushes was stored.
	if list := r.signals(); len(list) != 2 {
		t.Errorf("%d signals after the broken pushes", len(list))
	}
}

// A new token replaces the old one at once: the one before it is refused.
func TestAPI_tokenReplaced(t *testing.T) {
	r := newAPIRig(t)
	first := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	r.do("PUT", "/api/signals/settings", `{"enabled":true}`)
	if w := r.hook(first.Token, "k1", pushBody); w.Code != http.StatusAccepted {
		t.Fatalf("push with the first token: %d %s", w.Code, w.Body)
	}
	second := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	if second.Token == first.Token || second.TokenPrefix != second.Token[:12] {
		t.Fatalf("second token %+v, first %q", second, first.Token)
	}
	refusedWith(t, "the old token", r.hook(first.Token, "k2", pushBody), http.StatusUnauthorized,
		apitypes.ErrorCodeUnauthenticated, "")
	if w := r.hook(second.Token, "k2", pushBody); w.Code != http.StatusAccepted {
		t.Errorf("push with the new token: %d %s", w.Code, w.Body)
	}
}

// The list filters what runs or needs the owner from what is done, an unknown filter is refused, and acknowledge
// answers 204 (404 for one that does not exist).
func TestAPI_listFilterAndAcknowledge(t *testing.T) {
	r := newAPIRig(t)
	r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("dev/none", "CVE-2"))
	r.pass()
	r.took() // the pushes' and the starts' events, not what this test looks at
	open := into[apitypes.SignalList](t, r.do("GET", "/api/signals?filter=open", ""), http.StatusOK)
	all := into[apitypes.SignalList](t, r.do("GET", "/api/signals?filter=all", ""), http.StatusOK)
	done := into[apitypes.SignalList](t, r.do("GET", "/api/signals?filter=done", ""), http.StatusOK)
	if len(all.Items) != 2 || len(open.Items) != 2 || len(done.Items) != 0 {
		t.Fatalf("all %d, open %d, done %d", len(all.Items), len(open.Items), len(done.Items))
	}
	refusedWith(t, "unknown filter", r.do("GET", "/api/signals?filter=bogus", ""), http.StatusBadRequest,
		apitypes.ErrorCodeInvalidRequest, "filter")
	if w := r.do("POST", "/api/signals/"+open.Items[0].ID+"/acknowledge", ""); w.Code != http.StatusNoContent {
		t.Errorf("acknowledge: %d %s", w.Code, w.Body)
	}
	if events := r.took(); len(events) != 1 || events[0].Signal == nil || events[0].Signal.Attention {
		t.Errorf("events of the acknowledge %+v", events)
	}
	open = into[apitypes.SignalList](t, r.do("GET", "/api/signals?filter=open", ""), http.StatusOK)
	if len(open.Items) != 1 {
		t.Errorf("open after the acknowledge %+v", open.Items)
	}
	refusedWith(t, "no signal", r.do("POST", "/api/signals/nope/acknowledge", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
}

// The detail holds the signal with its findings and the pushes they came with, raw payload and all.
func TestAPI_detail(t *testing.T) {
	r := newAPIRig(t)
	tok := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	r.do("PUT", "/api/signals/settings", `{"enabled":true}`)
	if w := r.hook(tok.Token, "k1", pushBody); w.Code != http.StatusAccepted {
		t.Fatalf("push: %d %s", w.Code, w.Body)
	}
	list := into[apitypes.SignalList](t, r.do("GET", "/api/signals?filter=all", ""), http.StatusOK)
	id := list.Items[0].ID
	d := into[apitypes.SignalDetail](t, r.do("GET", "/api/signals/"+id, ""), http.StatusOK)
	if d.Signal.ID != id || len(d.Signal.Findings) != 1 || len(d.Deliveries) != 1 ||
		d.Deliveries[0].ID != "k1" || !strings.Contains(d.Deliveries[0].Payload, "CVE-") {
		t.Errorf("detail %+v", d)
	}
	refusedWith(t, "no signal", r.do("GET", "/api/signals/nope", ""), http.StatusNotFound,
		apitypes.ErrorCodeNotFound, "")
}

// The settings answer the switch, the token's state, the model and every non-scratch project with its switch; an
// update writes what it names and leaves the rest as it is.
func TestAPI_settings(t *testing.T) {
	r := newAPIRig(t)
	r.svc.MCPKnown = func(_ context.Context, id string) (bool, error) { return id == "m1", nil }
	st := into[apitypes.SignalSettings](t, r.do("GET", "/api/signals/settings", ""), http.StatusOK)
	if st.Enabled || st.HasToken || st.TokenPrefix != "" || st.MCPServerID != "" || st.LastDeliveryAt != nil ||
		st.Model != "claude-opus-5-5" || len(st.Projects) != 2 || st.Projects[0].ProjectID != "p1" ||
		st.Projects[0].Ship || st.Projects[1].ProjectID != "p2" {
		t.Errorf("settings %+v, want p1 and p2 without the scratch p3", st)
	}
	got := into[apitypes.SignalSettings](t,
		r.do("PUT", "/api/signals/settings", `{"projects":[{"projectId":"p1","ship":true}]}`), http.StatusOK)
	if !got.Projects[0].Ship || got.Enabled {
		t.Errorf("after the project's switch: %+v", got)
	}
	got = into[apitypes.SignalSettings](t, r.do("PUT", "/api/signals/settings", `{"enabled":true}`), http.StatusOK)
	if !got.Enabled || !got.Projects[0].Ship {
		t.Errorf("after the inbound's switch: %+v", got)
	}
	got = into[apitypes.SignalSettings](t, r.do("PUT", "/api/signals/settings", `{"mcpServerId":"m1"}`),
		http.StatusOK)
	if got.MCPServerID != "m1" || !got.Enabled {
		t.Errorf("after the MCP server: %+v", got)
	}
	got = into[apitypes.SignalSettings](t, r.do("PUT", "/api/signals/settings", `{"mcpServerId":""}`),
		http.StatusOK)
	if got.MCPServerID != "" {
		t.Errorf("after clearing the MCP server: %+v", got)
	}
	refusedWith(t, "unknown server", r.do("PUT", "/api/signals/settings", `{"mcpServerId":"nope"}`),
		http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "mcpServerId")
	refusedWith(t, "unknown project", r.do("PUT", "/api/signals/settings", `{"projects":[{"projectId":"nope"}]}`),
		http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "projects")
	// The token answers itself once, and the settings show only its prefix.
	tok := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	st = into[apitypes.SignalSettings](t, r.do("GET", "/api/signals/settings", ""), http.StatusOK)
	if !st.HasToken || st.TokenPrefix != tok.TokenPrefix || strings.Contains(r.do("GET", "/api/signals/settings", "").Body.String(), tok.Token) {
		t.Errorf("settings after the token: %+v", st)
	}
}

// Radar's explanation comes in a push of its own, after the findings: it makes no signal, publishes the one that names
// its vulnerability and shows in that one's detail. A text Flow would not show as it is refuses the push.
func TestAPI_texts(t *testing.T) {
	r := newAPIRig(t)
	tok := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	r.do("PUT", "/api/signals/settings", `{"enabled":true}`)
	if w := r.hook(tok.Token, "k1", pushBody); w.Code != http.StatusAccepted {
		t.Fatalf("push: %d %s", w.Code, w.Body)
	}
	r.took()
	texts := func(key, text string) *httptest.ResponseRecorder {
		return r.hook(tok.Token, key, `{"schema":1,"findings":[],"texts":[`+text+`]}`)
	}
	const at = `"written_at":"2026-12-20T10:00:00Z"`
	if w := texts("k2", `{"vuln_id":"CVE-1","plain":"The parser can be tricked.",`+at+`}`); w.Code !=
		http.StatusAccepted {
		t.Fatalf("texts: %d %s", w.Code, w.Body)
	}
	list := r.signals()
	if len(list) != 2 {
		t.Fatalf("%d signals after the texts, want the 2 of the findings", len(list))
	}
	events := r.took()
	if len(events) != 1 || events[0].Signal == nil || events[0].Signal.Findings[0].VulnID != "CVE-1" {
		t.Errorf("events %+v, want the signal that names CVE-1", events)
	}
	for _, s := range list {
		d := into[apitypes.SignalDetail](t, r.do("GET", "/api/signals/"+s.ID, ""), http.StatusOK)
		want := []apitypes.SignalText{}
		if d.Signal.Repo == "trick77/toolkit" {
			want = append(want, apitypes.SignalText{VulnID: "CVE-1", Plain: "The parser can be tricked."})
		}
		if !slices.Equal(d.Texts, want) || d.Texts == nil {
			t.Errorf("texts of %s: %+v, want %+v", d.Signal.Repo, d.Texts, want)
		}
	}
	for _, tc := range []struct{ name, text, field string }{
		{"no id", `{"plain":"x",` + at + `}`, "vuln_id"},
		{"no text", `{"vuln_id":"CVE-1",` + at + `}`, "plain"},
		{"a newline", `{"vuln_id":"CVE-1","plain":"a\nb",` + at + `}`, "plain"},
		{"too long", `{"vuln_id":"CVE-1","plain":"` + strings.Repeat("x", 1001) + `",` + at + `}`, "plain"},
		{"no time", `{"vuln_id":"CVE-1","plain":"x"}`, "written_at"},
		{"a broken time", `{"vuln_id":"CVE-1","plain":"x","written_at":"yesterday"}`, "body"},
	} {
		refusedWith(t, tc.name, texts(tc.name, tc.text), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest,
			tc.field)
	}
}

// A finding that would write into a session's prompt is refused at the push: a control character in any of its
// strings, a string past its limit, too many triggers, a repository that is not owner/name. Nothing is stored.
func TestAPI_findingRefused(t *testing.T) {
	r := newAPIRig(t)
	tok := into[apitypes.SignalToken](t, r.do("POST", "/api/signals/settings/token", ""), http.StatusOK)
	r.do("PUT", "/api/signals/settings", `{"enabled":true}`)
	push := func(key, finding string) *httptest.ResponseRecorder {
		return r.hook(tok.Token, key, `{"schema":1,"findings":[`+finding+`]}`)
	}
	many := `["t1","t2","t3","t4","t5","t6","t7","t8","t9","t10","t11","t12","t13","t14","t15","t16","t17","t18",
		"t19","t20","t21"]`
	for _, tc := range []struct {
		name, finding, field string
	}{
		{"a newline", `{"repo":"a/b","vuln_id":"x\ny"}`, "vuln_id"},
		{"a tab", `{"repo":"a/b","level":"now\tthen"}`, "level"},
		{"a control character", `{"repo":"a/b","image":"a\u0001b"}`, "image"},
		{"del", `{"repo":"a/b","product_id":"a\u007fb"}`, "product_id"},
		{"a string too long", `{"repo":"a/b","package":"` + strings.Repeat("x", 301) + `"}`, "package"},
		{"a url too long", `{"repo":"a/b","url":"` + strings.Repeat("y", 2001) + `"}`, "url"},
		{"too many triggers", `{"repo":"a/b","triggers":` + many + `}`, "triggers"},
		{"a trigger with a newline", `{"repo":"a/b","triggers":["a\nb"]}`, "triggers"},
		{"no repo", `{"repo":""}`, "repo"},
		{"a repo without an owner", `{"repo":"toolkit"}`, "repo"},
		{"a repo with a path", `{"repo":"a/b/c"}`, "repo"},
		{"a repo with a space", `{"repo":"a b/c"}`, "repo"},
	} {
		refusedWith(t, tc.name, push(tc.name, tc.finding), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest,
			tc.field)
	}
	// A finding at the limits is taken.
	body := `{"repo":"a/b","package":"` + strings.Repeat("x", 300) + `","url":"` + strings.Repeat("y", 2000) +
		`","triggers":["a","b"]}`
	if w := push("ok", body); w.Code != http.StatusAccepted {
		t.Errorf("at the limits: %d %s", w.Code, w.Body)
	}
	if list := r.signals(); len(list) != 1 {
		t.Errorf("%d signals after the pushes, want the one that was accepted", len(list))
	}
}

// An open Signals page learns of the run's steps: what it shows of a running target (the facts, whether its session
// waits) publishes when it moves and not before.
func TestAPI_progressPublished(t *testing.T) {
	r := newAPIRig(t)
	r.push("k1", finding("trick77/toolkit", "CVE-1"))
	r.pass()
	r.took() // the push's and the start's events, not what this test looks at
	r.pass()
	if events := r.took(); len(events) != 0 {
		t.Fatalf("%d events with nothing changed, want 0", len(events))
	}
	// The facts appear: one signal.updated carries them.
	plan := time.Now()
	r.fs.facts = sessions.SignalFacts{PlanCheckAt: &plan}
	r.pass()
	events := r.took()
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindSignalUpdated || events[0].Signal == nil ||
		events[0].Signal.Progress.PlanCheckAt == nil {
		t.Fatalf("events %+v, want one signal.updated with the plan check", events)
	}
	r.pass()
	if events := r.took(); len(events) != 0 {
		t.Fatalf("%d events with nothing changed, want 0", len(events))
	}
	// A session that begins to wait publishes that.
	one := r.only("trick77/toolkit")
	r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
	r.pass()
	if events := r.took(); len(events) != 1 || events[0].Signal == nil || !events[0].Signal.Waiting {
		t.Errorf("events %+v, want one with the session waiting", events)
	}
}

// signals is every signal of the store, newest first.
func (r *apiRig) signals() []apitypes.Signal {
	r.t.Helper()
	list := into[apitypes.SignalList](r.t, r.do("GET", "/api/signals?filter=all", ""), http.StatusOK)
	return list.Items
}
