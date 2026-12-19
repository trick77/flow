package mcpservers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
)

// call runs h and fails the test when any answer carries the secret.
func call(t *testing.T, h http.HandlerFunc, method, body string, path map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/mcp/servers", strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	if strings.Contains(rec.Body.String(), secret) {
		t.Errorf("%s answered with the secret: %s", method, rec.Body)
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

func TestAPI_neverAnswersTheSecret(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var changed []string
	a := &API{Service: f.svc, ProjectChanged: func(_ context.Context, id string) {
		mu.Lock()
		defer mu.Unlock()
		changed = append(changed, id)
	}}
	if rec := call(t, a.ListMcpServers, http.MethodGet, "", nil); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"servers":[]}` {
		t.Errorf("empty list = %d %s", rec.Code, rec.Body)
	}
	body := `{"name":"github","url":"https://api.githubcopilot.com/mcp/","headers":[` +
		`{"name":"Authorization","value":"Bearer ` + secret + `","sensitive":true},{"name":"X-Toolsets","value":"repos","sensitive":false}]}`
	rec := call(t, a.CreateMcpServer, http.MethodPost, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	sv := decodeAs[apitypes.McpServer](t, rec)
	if len(sv.Headers) != 2 || !sv.Headers[0].ValueRedacted || sv.Headers[0].Value != "" ||
		sv.Headers[1].Value != "repos" || sv.ProjectIds == nil {
		t.Errorf("created = %+v", sv)
	}
	if rec := call(t, a.CreateMcpServer, http.MethodPost, body, nil); rec.Code != http.StatusConflict {
		t.Errorf("same name = %d %s", rec.Code, rec.Body)
	}
	bad := strings.Replace(body, `"github"`, `"flow"`, 1)
	rec = call(t, a.CreateMcpServer, http.MethodPost, bad, nil)
	if e := decodeAs[apitypes.Error](t, rec); rec.Code != http.StatusBadRequest || e.Field != "name" ||
		e.Detail != ReasonNameReserved {
		t.Errorf("name flow = %d %s", rec.Code, rec.Body)
	}

	id := map[string]string{"mcpServerId": sv.ID}
	rec = call(t, a.UpdateMcpServer, http.MethodPatch,
		`{"headers":[{"name":"Authorization","sensitive":true}]}`, id)
	if got := decodeAs[apitypes.McpServer](t, rec); rec.Code != http.StatusOK || len(got.Headers) != 1 {
		t.Errorf("update = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, a.UpdateMcpServer, http.MethodPatch, `{"name":"x"}`,
		map[string]string{"mcpServerId": "nope"}); rec.Code != http.StatusNotFound {
		t.Errorf("update unknown = %d %s", rec.Code, rec.Body)
	}

	pid := map[string]string{"projectId": "p1", "mcpServerId": sv.ID}
	if rec := call(t, a.ActivateProjectMcpServer, http.MethodPut, "", pid); rec.Code != http.StatusNoContent {
		t.Errorf("activate = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, a.ActivateProjectMcpServer, http.MethodPut, "",
		map[string]string{"projectId": "nope", "mcpServerId": sv.ID}); rec.Code != http.StatusNotFound {
		t.Errorf("activate in an unknown project = %d %s", rec.Code, rec.Body)
	}
	rec = call(t, a.ListMcpServers, http.MethodGet, "", nil)
	list := decodeAs[apitypes.McpServers](t, rec)
	if len(list.Servers) != 1 || !slices.Equal(list.Servers[0].ProjectIds, []string{"p1"}) {
		t.Errorf("list = %s", rec.Body)
	}
	if rec := call(t, a.DeactivateProjectMcpServer, http.MethodDelete, "", pid); rec.Code != http.StatusNoContent {
		t.Errorf("deactivate = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, a.ActivateProjectMcpServer, http.MethodPut, "", pid); rec.Code != http.StatusNoContent {
		t.Errorf("activate again = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, a.DeleteMcpServer, http.MethodDelete, "", id); rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, a.DeleteMcpServer, http.MethodDelete, "", id); rec.Code != http.StatusNotFound {
		t.Errorf("delete again = %d %s", rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(changed, []string{"p1", "p1", "p1", "p1"}) {
		t.Errorf("changed = %v, want p1 at activate, deactivate, activate and delete", changed)
	}
}
