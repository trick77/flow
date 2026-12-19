package opencode_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// mcpStatuses are the mcp.status payloads of the log, in order.
func mcpStatuses(t *testing.T, evs []event.Event) []event.McpStatus {
	t.Helper()
	var out []event.McpStatus
	for _, e := range evs {
		if e.Kind != event.KindMCPStatus {
			continue
		}
		var s event.McpStatus
		if err := json.Unmarshal(e.Data, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// The status is read once the central servers are registered and after each turn, and goes out only when it changed:
// every server serve lists, central or not, needs_auth as needs-auth, and a central one serve does not list as unknown.
// Remote servers only, so the registration asks once and the reads come in a known order.
func TestMCPStatus_afterRegistrationAndOnChange(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.assistantID = func(n int) string { return []string{fixtureMessage, "msg_second"}[n] }
	first := `[{"name":"github","status":{"status":"needs_auth","error":"Unauthorized"},"integrationID":"mcp_1"},` +
		`{"name":"own","status":{"status":"connected"}},{"name":"flow","status":{"status":"connected"}}]`
	f.mcpList = func(n int) (int, string) {
		if n < 2 {
			return http.StatusOK, first
		}
		return http.StatusOK, `[{"name":"github","status":{"status":"connected"}},` +
			`{"name":"docs","status":{"status":"weird"}},{"name":"own","status":{"status":"failed","error":"exit 1"}}]`
	}
	r := newRig(t, opts{serve: f, remoteMCP: centralMCP})
	got := mcpStatuses(t, r.waitKind(event.KindMCPStatus, 1))[0].Servers
	want := []event.McpServerState{
		{Name: "docs", Status: event.McpServerStatusUnknown, Central: true},
		{Name: "flow", Status: event.McpServerStatusConnected},
		{Name: "github", Status: event.McpServerStatusNeedsAuth, Central: true, Error: "Unauthorized"},
		{Name: "own", Status: event.McpServerStatusConnected},
	}
	if !slices.Equal(got, want) {
		t.Errorf("first status %+v, want %+v", got, want)
	}

	// The read after the first turn finds the same list: nothing goes out.
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	f.mcpListed(2)
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	evs := r.waitKind(event.KindMCPStatus, 2)
	all := mcpStatuses(t, evs)
	if len(all) != 2 {
		t.Fatalf("%d mcp.status, want 2: the unchanged read sent one", len(all))
	}
	want = []event.McpServerState{
		{Name: "docs", Status: event.McpServerStatusUnknown, Central: true},
		{Name: "github", Status: event.McpServerStatusConnected, Central: true},
		{Name: "own", Status: event.McpServerStatusFailed, Error: "exit 1"},
	}
	if !slices.Equal(all[1].Servers, want) {
		t.Errorf("second status %+v, want %+v", all[1].Servers, want)
	}
}

// A read that fails sends nothing and holds up no turn; the next turn's end reads again.
func TestMCPStatus_readFailsQuietly(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpList = func(n int) (int, string) {
		if n == 0 {
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, `[{"name":"flow","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, remoteMCP: centralMCP[2:]})
	f.mcpListed(1)
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	all := mcpStatuses(t, r.waitKind(event.KindMCPStatus, 1))
	want := []event.McpServerState{
		{Name: "docs", Status: event.McpServerStatusUnknown, Central: true},
		{Name: "flow", Status: event.McpServerStatusConnected},
	}
	if len(all) != 1 || !slices.Equal(all[0].Servers, want) {
		t.Errorf("mcp.status %+v, want one with %+v", all, want)
	}
}
