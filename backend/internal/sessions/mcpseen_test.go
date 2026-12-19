package sessions

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// The follower hands each central server of an mcp.status to MCPSeen with the event's time; flow and the agent's own
// servers stay out.
func TestMirror_mcpStatusToMCPSeen(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	type seen struct {
		session string
		at      time.Time
		st      event.McpServerState
	}
	var got []seen
	r.svc.MCPSeen = func(sessionID string, at time.Time, st event.McpServerState) {
		got = append(got, seen{sessionID, at, st})
	}
	gh := event.McpServerState{Name: "github", Status: event.McpServerStatusNeedsAuth, Central: true, Error: "Unauthorized"}
	b, err := json.Marshal(event.McpStatus{Servers: []event.McpServerState{
		{Name: "flow", Status: event.McpServerStatusConnected}, gh,
		{Name: "own", Status: event.McpServerStatusFailed}}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	se, err := r.svc.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{{V: 1, Seq: 1, TS: at, Kind: event.KindMCPStatus,
		Data: b}}}, se, map[string]bool{}, map[string]toolInfo{})
	if want := []seen{{id, at, gh}}; !slices.Equal(got, want) {
		t.Errorf("MCPSeen got %+v, want %+v", got, want)
	}
	if !slices.Contains(noActivity, event.KindMCPStatus) {
		t.Error("an MCP status refreshes the idle clock")
	}
}
