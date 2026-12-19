package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/mcpservers"
	"github.com/trick77/flow/internal/projects"
)

const mcpSecret = "ghp_sessionSpecSecret0123456789"

// fakeMCP answers Resolved from servers by project and ResolvedOne from servers by id; fail answers every call
// with it.
type fakeMCP struct {
	mu      sync.Mutex
	servers map[string][]mcpservers.ResolvedServer
	one     map[string]mcpservers.ResolvedServer
	fail    error
	asked   []string
}

func (f *fakeMCP) Resolved(_ context.Context, projectID string) ([]mcpservers.ResolvedServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, projectID)
	if f.fail != nil {
		return nil, f.fail
	}
	return f.servers[projectID], nil
}

func (f *fakeMCP) ResolvedOne(_ context.Context, id string) (mcpservers.ResolvedServer, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return mcpservers.ResolvedServer{}, false, f.fail
	}
	sv, ok := f.one[id]
	return sv, ok, nil
}

// A session no session started gets its project's central MCP servers by name, their headers named only; a build
// forked from its spec session the same; a started session, a review session and a session of another project none.
// A failed read starts the session without them.
func TestSpec_mcpServers(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Projects.(projects.SQL).Create(t.Context(),
		projects.Project{ID: "p2", Name: "other", Dir: "other-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	lead, specID := "lead", "spec"
	rows := map[string]Session{}
	for _, se := range []Session{
		{ID: lead, ProjectID: "p1", Name: "l", Provider: "claude", Model: "m", Mode: "auto", Role: "orchestrator"},
		{ID: specID, ProjectID: "p1", Name: "s", Provider: "opencode", Model: "m", Mode: "plan", Kind: "spec"},
		{ID: "fork", ProjectID: "p1", Name: "f", Provider: "claude", Model: "m", Mode: "auto", SpecID: &specID,
			WorksIn: &specID, FromSpec: true},
		{ID: "child", ProjectID: "p1", Name: "c", Provider: "claude", Model: "m", Mode: "auto", ParentID: &lead,
			WorksIn: &lead},
		{ID: "review", ProjectID: "p1", Name: "r", Provider: "claude", Model: "m", Mode: "plan", ParentID: &specID,
			WorksIn: &specID, ReviewRole: "plan-reviewer"},
		{ID: "elsewhere", ProjectID: "p2", Name: "e", Provider: "claude", Model: "m", Mode: "auto"},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
		rows[se.ID] = se
	}
	specOf := func(id string) flowdproto.SessionSpec {
		t.Helper()
		sp, err := r.svc.Spec(t.Context(), rows[id])
		if err != nil {
			t.Fatal(err)
		}
		return sp
	}
	if sp := specOf(lead); sp.MCPServers != nil {
		t.Errorf("no resolver: %+v", sp.MCPServers)
	}
	f := &fakeMCP{servers: map[string][]mcpservers.ResolvedServer{"p1": {
		{ID: "2", Name: "zeta", URL: "https://zeta.example.com/mcp"},
		{ID: "1", Name: "github", URL: "https://api.githubcopilot.com/mcp/", Headers: []mcpservers.ResolvedHeader{
			{Name: "Authorization", Value: "Bearer " + mcpSecret, Sensitive: true},
			{Name: "X-Toolsets", Value: "repos"}}},
		{ID: "3", Name: mcpservers.ReservedName, URL: "https://flow.example.com/mcp"},
	}}}
	r.svc.MCP = f
	want := []flowdproto.MCPServerRef{
		{Name: "github", URL: "https://api.githubcopilot.com/mcp/", HeaderNames: []string{"Authorization", "X-Toolsets"},
			SecretHeaders: []string{"Authorization"}},
		{Name: "zeta", URL: "https://zeta.example.com/mcp"},
	}
	for _, id := range []string{lead, specID, "fork"} {
		sp := specOf(id)
		if !reflect.DeepEqual(sp.MCPServers, want) {
			t.Errorf("%s: servers %+v, want %+v", id, sp.MCPServers, want)
		}
		b, err := json.Marshal(sp)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), mcpSecret) || strings.Contains(string(b), `"repos"`) {
			t.Errorf("%s: a header value in the spec: %s", id, b)
		}
	}
	for _, id := range []string{"child", "review", "elsewhere"} {
		if sp := specOf(id); len(sp.MCPServers) != 0 {
			t.Errorf("%s: servers %+v", id, sp.MCPServers)
		}
	}
	f.mu.Lock()
	f.fail = errors.New("db gone")
	f.mu.Unlock()
	if sp := specOf(lead); sp.MCPServers != nil {
		t.Errorf("failed read: %+v", sp.MCPServers)
	}
	// A started or review session is not even asked for.
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"p1", "p1", "p1", "p2", "p1"}; !reflect.DeepEqual(f.asked, want) {
		t.Errorf("asked %v, want %v", f.asked, want)
	}
}

// A signal session gets the server the signal settings chose beside its project's; a plain session of the same
// project gets the project's alone. One already among them is added once, and flow is never named.
func TestSignal_mcpServers(t *testing.T) {
	r := newRig(t)
	target := "t1"
	for _, se := range []Session{
		{ID: "signal", ProjectID: "p1", Name: "s", Provider: "claude", Model: "m", Mode: "auto",
			SignalTargetID: &target},
		{ID: "plain", ProjectID: "p1", Name: "p", Provider: "claude", Model: "m", Mode: "auto"},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeMCP{servers: map[string][]mcpservers.ResolvedServer{"p1": {
		{ID: "1", Name: "github", URL: "https://api.githubcopilot.com/mcp/"}}},
		one: map[string]mcpservers.ResolvedServer{
			"radar": {ID: "2", Name: "radar", URL: "https://radar.example.com/mcp"},
			"gh":    {ID: "3", Name: "github", URL: "https://api.githubcopilot.com/mcp/"},
			"flow":  {ID: "4", Name: mcpservers.ReservedName, URL: "https://flow.example.com/mcp"}}}
	r.svc.MCP = f
	specOf := func(id string) []flowdproto.MCPServerRef {
		t.Helper()
		se, err := r.svc.Store.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.Spec(t.Context(), se)
		if err != nil {
			t.Fatal(err)
		}
		return sp.MCPServers
	}
	github := flowdproto.MCPServerRef{Name: "github", URL: "https://api.githubcopilot.com/mcp/"}
	radar := flowdproto.MCPServerRef{Name: "radar", URL: "https://radar.example.com/mcp"}
	r.svc.SignalMCPServer = func(context.Context) string { return "radar" }
	if got := specOf("signal"); !reflect.DeepEqual(got, []flowdproto.MCPServerRef{github, radar}) {
		t.Errorf("signal: servers %+v", got)
	}
	if got := specOf("plain"); !reflect.DeepEqual(got, []flowdproto.MCPServerRef{github}) {
		t.Errorf("plain: servers %+v", got)
	}
	for _, id := range []string{"gh", "flow"} {
		r.svc.SignalMCPServer = func(context.Context) string { return id }
		if got := specOf("signal"); !reflect.DeepEqual(got, []flowdproto.MCPServerRef{github}) {
			t.Errorf("%s: servers %+v", id, got)
		}
	}
}
