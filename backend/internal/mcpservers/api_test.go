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
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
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

// Every answer marks the server the signal settings name and no other; without one the list is whole and unmarked.
func TestAPI_signalServer(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	gh, err := f.svc.Add(ctx, github())
	if err != nil {
		t.Fatal(err)
	}
	// The hook names the server called radar, so it knows the one create makes.
	a := &API{Service: f.svc, SignalServer: func(ctx context.Context) string {
		list, err := f.svc.List(ctx)
		if err != nil {
			t.Error(err)
		}
		for _, v := range list {
			if v.Name == "radar" {
				return v.ID
			}
		}
		return ""
	}}
	create := func(name string) apitypes.McpServer {
		rec := call(t, a.CreateMcpServer, http.MethodPost,
			`{"name":"`+name+`","url":"https://`+name+`.example.com/mcp","headers":[]}`, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, rec.Code, rec.Body)
		}
		return decodeAs[apitypes.McpServer](t, rec)
	}
	radar := create("radar")
	if !radar.SignalServer {
		t.Error("the created signal server is not marked")
	}
	if create("docs").SignalServer {
		t.Error("another created server is marked")
	}
	for id, want := range map[string]bool{radar.ID: true, gh.ID: false} {
		rec := call(t, a.UpdateMcpServer, http.MethodPatch, `{"url":"https://new.example.com/mcp"}`,
			map[string]string{"mcpServerId": id})
		if got := decodeAs[apitypes.McpServer](t, rec); rec.Code != http.StatusOK || got.SignalServer != want {
			t.Errorf("update = %d %s, want signalServer %v", rec.Code, rec.Body, want)
		}
	}

	for name, tc := range map[string]struct {
		hook func(context.Context) string
		want []string
	}{
		"chosen":  {a.SignalServer, []string{"radar"}},
		"none":    {func(context.Context) string { return "" }, nil},
		"no hook": {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b := &API{Service: f.svc, SignalServer: tc.hook}
			rec := call(t, b.ListMcpServers, http.MethodGet, "", nil)
			list := decodeAs[apitypes.McpServers](t, rec).Servers
			if rec.Code != http.StatusOK || len(list) != 3 {
				t.Fatalf("list = %d %s, want all 3 servers", rec.Code, rec.Body)
			}
			var marked []string
			for _, sv := range list {
				if sv.SignalServer {
					marked = append(marked, sv.Name)
				}
			}
			if !slices.Equal(marked, tc.want) {
				t.Errorf("marked %v, want %v", marked, tc.want)
			}
			// Absent, not false, on every other server.
			if n := strings.Count(rec.Body.String(), "signalServer"); n != len(tc.want) {
				t.Errorf("signalServer stands %d times in %s", n, rec.Body)
			}
		})
	}
}

// The list carries the newest status a session reported per server name; a rename or a delete drops it.
func TestAPI_lastSeen(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	ctx := t.Context()
	gh, err := f.svc.Add(ctx, github())
	if err != nil {
		t.Fatal(err)
	}
	docs, err := f.svc.Add(ctx, Input{Name: "docs", URL: "https://docs.example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.svc.Seen("s1", t0, event.McpServerState{Name: "github", Status: event.McpServerStatusNeedsAuth, Central: true,
		Error: "Unauthorized"})
	// An older report of another session's follower comes late: the newer one stands.
	f.svc.Seen("s2", t0.Add(-time.Minute), event.McpServerState{Name: "github", Status: event.McpServerStatusConnected})
	f.svc.Seen("s2", t0, event.McpServerState{Name: "docs", Status: event.McpServerStatusConnected, Central: true})
	byName := func() map[string]apitypes.McpServer {
		rec := call(t, a.ListMcpServers, http.MethodGet, "", nil)
		out := map[string]apitypes.McpServer{}
		for _, sv := range decodeAs[apitypes.McpServers](t, rec).Servers {
			out[sv.Name] = sv
		}
		return out
	}
	want := apitypes.McpServerLastSeen{Status: apitypes.McpConnectionStatusNeedsAuth, Error: "Unauthorized",
		SessionID: "s1", At: t0}
	if ls := byName()["github"].LastSeen; ls == nil || *ls != want {
		t.Errorf("github lastSeen %+v, want %+v", ls, want)
	}
	if ls := byName()["docs"].LastSeen; ls == nil || ls.Status != apitypes.McpConnectionStatusConnected {
		t.Errorf("docs lastSeen %+v", ls)
	}

	name := "gh"
	if _, err := f.svc.Update(ctx, gh.ID, Patch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Delete(ctx, docs.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Add(ctx, Input{Name: "github", URL: "https://api.githubcopilot.com/mcp/"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Add(ctx, Input{Name: "docs", URL: "https://docs.example.com/mcp"}); err != nil {
		t.Fatal(err)
	}
	for n, sv := range byName() {
		if sv.LastSeen != nil {
			t.Errorf("%s lastSeen %+v after the rename and the delete", n, sv.LastSeen)
		}
	}
}
