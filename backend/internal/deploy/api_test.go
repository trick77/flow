package deploy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

func call(t *testing.T, h http.HandlerFunc, method, body, serverID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/deploy/servers", strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if serverID != "" {
		req.SetPathValue("serverId", serverID)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	if strings.Contains(rec.Body.String(), testToken) {
		t.Errorf("%s answered with the token: %s", method, rec.Body)
	}
	return rec
}

func decodeAs[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return v
}

func TestAPI_listEmpty(t *testing.T) {
	s, _ := newTestService(t)
	a := &API{Service: s}
	rec := call(t, a.ListDeployServers, http.MethodGet, "", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"servers":[]}` {
		t.Errorf("empty list = %d %s", rec.Code, rec.Body)
	}
}

func TestAPI_list(t *testing.T) {
	s, _ := newTestService(t)
	a := &API{Service: s}
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ended := started.Add(time.Minute)
	up := target("web", "app", "ghcr.io/trick77/flow:1.2.3")
	up.StartedAt, up.Version = started, "1.2.3"
	up.LastDeploy = &LastDeploy{ID: "run-9", State: StateDone, EndedAt: &ended}
	ag := newAgent(t, up)
	if _, err := s.Add(t.Context(), "alpha", ag.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	down := httptest.NewTLSServer(http.NotFoundHandler())
	down.Close()
	if _, err := s.Add(t.Context(), "beta", down.URL, testToken); err != nil {
		t.Fatal(err)
	}

	rec := call(t, a.ListDeployServers, http.MethodGet, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"targets":[]`) {
		t.Errorf("a failed server's targets must be [] not null: %s", rec.Body)
	}
	got := decodeAs[apitypes.DeployServers](t, rec)
	if len(got.Servers) != 2 {
		t.Fatalf("servers %+v", got.Servers)
	}
	byName := map[string]apitypes.DeployServerView{}
	for _, v := range got.Servers {
		byName[v.Server.Name] = v
	}
	al, be := byName["alpha"], byName["beta"]
	if al.Error != "" || al.Host != "h" || al.Server.URL != ag.srv.URL+DefaultPath || al.Server.ID == "" || len(al.Targets) != 1 {
		t.Fatalf("alpha %+v", al)
	}
	want := apitypes.DeployTarget{Project: "web", Service: "app", Image: "ghcr.io/trick77/flow:1.2.3", State: "running",
		Deployable: true, Version: "1.2.3", StartedAt: started,
		LastDeploy: &apitypes.DeployLast{ID: "run-9", State: StateDone, EndedAt: &ended}}
	tg := al.Targets[0]
	if tg.LastDeploy == nil || !tg.LastDeploy.EndedAt.Equal(ended) || !tg.StartedAt.Equal(started) {
		t.Fatalf("target %+v", tg)
	}
	if tg.Project != want.Project || tg.Service != want.Service || tg.Image != want.Image || tg.State != want.State ||
		tg.Deployable != want.Deployable || tg.Version != want.Version || tg.LastDeploy.ID != want.LastDeploy.ID ||
		tg.LastDeploy.State != want.LastDeploy.State {
		t.Errorf("target %+v, want %+v", tg, want)
	}
	if be.Error != "unreachable" || be.Targets == nil || len(be.Targets) != 0 || be.Host != "" {
		t.Errorf("beta %+v", be)
	}
}

func TestAPI_create(t *testing.T) {
	s, _ := newTestService(t)
	a := &API{Service: s}
	body := func(name, url, token string) string {
		b, _ := json.Marshal(apitypes.DeployServerCreate{Name: name, URL: url, Token: token})
		return string(b)
	}
	ok := "https://deploy.example.com"

	rec := call(t, a.CreateDeployServer, http.MethodPost, body("Box", ok, testToken), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"token"`) {
		t.Errorf("create answered a token field: %s", rec.Body)
	}
	got := decodeAs[apitypes.DeployServer](t, rec)
	if got.Name != "box" || got.URL != ok+DefaultPath || got.ID == "" || got.CreatedAt.IsZero() {
		t.Errorf("created %+v", got)
	}

	for _, c := range []struct {
		name, body string
		status     int
		code       apitypes.ErrorCode
		field      string
		reason     string
	}{
		{"invalid name", body("-box", ok, testToken), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "name", "name_format"},
		{"http url", body("box2", "http://deploy.example.com", testToken), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "url", "url_https"},
		{"url with a query", body("box2", ok+"/?a=1", testToken), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "url", "url_plain"},
		{"url without host", body("box2", "https://", testToken), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "url", "url_host"},
		{"short token", body("box2", ok, "short"), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "token", "token_length"},
		{"token with a space", body("box2", ok, testToken[:20]+" "+testToken[20:]), http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "token", "token_chars"},
		{"name taken", body("box", ok, testToken), http.StatusConflict, apitypes.ErrorCodeConflict, "", ""},
		{"unknown field", `{"name":"box2","url":"` + ok + `","token":"` + testToken + `","x":1}`, http.StatusBadRequest, apitypes.ErrorCodeInvalidRequest, "", ""},
	} {
		rec := call(t, a.CreateDeployServer, http.MethodPost, c.body, "")
		e := decodeAs[apitypes.Error](t, rec)
		if rec.Code != c.status || e.Code != c.code || e.Field != c.field {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		// A field's refusal is the rule's code, never prose: the UI words it.
		if c.field != "" && e.Detail != c.reason {
			t.Errorf("%s: detail %q, want %q", c.name, e.Detail, c.reason)
		}
		// The token's halves: a token split by a space must not come back either.
		if strings.Contains(rec.Body.String(), testToken[:20]) {
			t.Errorf("%s: token in %s", c.name, rec.Body)
		}
	}
	if list, err := s.Store.List(t.Context()); err != nil || len(list) != 1 {
		t.Errorf("stored %d servers, %v; want only the first", len(list), err)
	}
}

func TestAPI_delete(t *testing.T) {
	s, _ := newTestService(t)
	a := &API{Service: s}
	sv, err := s.Add(t.Context(), "box", "https://deploy.example.com", testToken)
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(t, a.DeleteDeployServer, http.MethodDelete, "", sv.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if _, found, err := s.Store.Get(t.Context(), sv.ID); err != nil || found {
		t.Errorf("still stored: %v %v", found, err)
	}
	rec := call(t, a.DeleteDeployServer, http.MethodDelete, "", sv.ID)
	if e := decodeAs[apitypes.Error](t, rec); rec.Code != http.StatusNotFound || e.Code != apitypes.ErrorCodeNotFound {
		t.Errorf("delete unknown = %d %s", rec.Code, rec.Body)
	}
}
