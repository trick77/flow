package opencode_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/opencode"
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

// Serve connects behind its registration's answer: the first read finds the server pending, and its
// mcp.status.changed for the session's directory reads again before any turn, so the chip does not wait for one.
func TestMCPStatus_readAgainOnChange(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpList = func(n int) (int, string) {
		if n == 0 {
			return http.StatusOK, `[{"name":"docs","status":{"status":"pending"}}]`
		}
		return http.StatusOK, `[{"name":"docs","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, remoteMCP: centralMCP[2:]})
	first := mcpStatuses(t, r.waitKind(event.KindMCPStatus, 1))[0].Servers
	if len(first) != 1 || first[0].Status != event.McpServerStatusPending {
		t.Fatalf("first status %+v, want docs pending", first)
	}
	dir := filepath.Dir(r.logPath)
	b, _ := json.Marshal(map[string]any{"type": "mcp.status.changed", "location": map[string]any{"directory": dir},
		"data": map[string]any{"server": "docs"}})
	f.push(string(b))
	all := mcpStatuses(t, r.waitKind(event.KindMCPStatus, 2))
	want := []event.McpServerState{{Name: "docs", Status: event.McpServerStatusConnected, Central: true}}
	if !slices.Equal(all[1].Servers, want) {
		t.Errorf("status after the change %+v, want %+v", all[1].Servers, want)
	}
}

// A first message waits for the connect's central registration before anything is posted: serve builds the turn's
// tools from what is registered when the prompt arrives.
func TestRemoteMCP_firstPromptWaitsForTheRegistration(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpHold, f.mcpHeld = make(chan struct{}), make(chan struct{})
	r := newRig(t, opts{serve: f, remoteMCP: centralMCP[2:]})
	waittest.Done(t, "the held registration", f.mcpHeld)
	r.send("m1", "one")
	// The plan entry's removal is the session's last setup call before the wait.
	waittest.For(t, "the session set up", func() bool { return slices.Contains(f.instructionDeleteKeys(), "flow-plan") })
	if n, got := f.promptCount(), f.requests(); n != 0 || slices.Contains(got, "interrupt") {
		t.Errorf("posted while the registration was in flight: %d prompts, requests %v", n, got)
	}
	close(f.mcpHold)
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts, want 1", n)
	}
}

// An implementer works in its parent's directory, where serve holds the parent's MCP servers: its rules deny every
// one serve lists there but flow, from the first rules it sends on; a name with a wildcard of its own keeps it, so its
// rule denies more, never less. The first read finds the list empty (serve had not loaded the directory) and is read
// again before the session is created.
func TestImplementer_deniesTheDirectorysMCPServers(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpList = func(n int) (int, string) {
		if n == 0 {
			return http.StatusOK, `[]`
		}
		return http.StatusOK, `[{"name":"github","status":{"status":"connected"}},` +
			`{"name":"flow","status":{"status":"connected"}},{"name":"my-docs","status":{"status":"failed"}},` +
			`{"name":"we*ird","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, implementer: true})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	want := []opencode.Rule{{Action: "github_*", Resource: "*", Effect: "deny"},
		{Action: "my-docs_*", Resource: "*", Effect: "deny"}, {Action: "we*ird_*", Resource: "*", Effect: "deny"}}
	bodies := f.createdBodies()
	if len(bodies) != 1 || bodies[0].Permissions == nil {
		t.Fatalf("creates %+v", bodies)
	}
	lists := append([][]opencode.Rule{*bodies[0].Permissions}, f.ruleLists()...)
	for _, got := range lists {
		if tail := got[max(0, len(got)-len(want)):]; !slices.Equal(tail, want) {
			t.Errorf("rules end %+v, want %+v", tail, want)
		}
		if slices.ContainsFunc(got, func(r opencode.Rule) bool { return r.Action == "flow_*" }) {
			t.Errorf("rules %+v deny flow", got)
		}
	}
}

// Without a status read that succeeds the implementer does not run: no session, no prompt, the turn ends as an error
// (fail closed). The next message reads again and runs once serve answers.
func TestImplementer_unreadMCPServersRefuseThePrompt(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	var answer atomic.Bool
	f.mcpList = func(int) (int, string) {
		if !answer.Load() {
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, `[{"name":"github","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, implementer: true})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError {
		t.Errorf("turn.ended %+v, want an error", te)
	}
	if n, bodies := f.promptCount(), f.createdBodies(); n != 0 || len(bodies) != 0 {
		t.Fatalf("%d prompts, creates %+v, want none", n, bodies)
	}
	answer.Store(true)
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	bodies := f.createdBodies()
	if len(bodies) != 1 || bodies[0].Permissions == nil || !slices.Contains(*bodies[0].Permissions,
		opencode.Rule{Action: "github_*", Resource: "*", Effect: "deny"}) {
		t.Errorf("creates %+v, want one denying github", bodies)
	}
}

// A server that turns up in the directory after the session was created (the parent registered it, or serve loaded
// it late) is denied on serve's mcp.status.changed, without waiting for a turn.
func TestImplementer_deniesALateMCPServer(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	var late atomic.Bool
	f.mcpList = func(int) (int, string) {
		if late.Load() {
			return http.StatusOK, `[{"name":"flow","status":{"status":"connected"}},` +
				`{"name":"github","status":{"status":"pending"}}]`
		}
		return http.StatusOK, `[{"name":"flow","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, implementer: true})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	before := len(f.ruleLists())
	late.Store(true)
	b, _ := json.Marshal(map[string]any{"type": "mcp.status.changed",
		"location": map[string]any{"directory": filepath.Dir(r.logPath)}, "data": map[string]any{"server": "github"}})
	f.push(string(b))
	waittest.For(t, "the rules sent again", func() bool { return len(f.ruleLists()) > before })
	got := f.ruleLists()[before]
	if !slices.Contains(got, opencode.Rule{Action: "github_*", Resource: "*", Effect: "deny"}) {
		t.Errorf("rules %+v, want github denied", got)
	}
}

// A late server's deny has to reach the session's subagents too: while one did not take it, no prompt goes out, and
// the next message sends the rules again. A subagent the server no longer has holds nothing back.
func TestImplementer_lateMCPServerDeniedForSubagents(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	deny := opencode.Rule{Action: "github_*", Resource: "*", Effect: "deny"}
	for _, tc := range []struct {
		name   string
		status int
		taken  bool
	}{
		{"the subagent takes them later", 0, true},
		{"the subagent is gone", http.StatusNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.assistantID = func(n int) string { return []string{fixtureMessage, "msg_second"}[n] }
			f.childRulesStatus = map[string]int{child: http.StatusInternalServerError}
			var late atomic.Bool
			f.mcpList = func(int) (int, string) {
				if late.Load() {
					return http.StatusOK, `[{"name":"github","status":{"status":"connected"}}]`
				}
				return http.StatusOK, `[{"name":"flow","status":{"status":"connected"}}]`
			}
			r := newRig(t, opts{serve: f, implementer: true})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			// The ensure's read and the one behind the turn's end: the next one is the change's, behind the child's frame.
			f.mcpListed(2)
			f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
			late.Store(true)
			b, _ := json.Marshal(map[string]any{"type": "mcp.status.changed",
				"location": map[string]any{"directory": filepath.Dir(r.logPath)}, "data": map[string]any{"server": "github"}})
			f.push(string(b))
			waittest.For(t, "the subagent's refused rules", func() bool {
				return slices.Contains(f.requests(), "permissions "+child)
			})
			r.send("m2", "two")
			if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeError {
				t.Errorf("turn.ended %+v, want an error while the subagent's rules leave github open", te)
			}
			if n := f.promptCount(); n != 1 {
				t.Errorf("%d prompts, want the first alone", n)
			}
			f.mu.Lock()
			f.childRulesStatus = map[string]int{child: tc.status}
			f.mu.Unlock()
			r.send("m3", "three")
			if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("turn.ended %+v, want the message run", te)
			}
			got := f.childRuleLists(child)
			if taken := len(got) == 1 && slices.Contains(got[0], deny); taken != tc.taken {
				t.Errorf("the subagent's rules %+v, want github denied: %v", got, tc.taken)
			}
		})
	}
}

// A subagent of an earlier host life still runs when the next one reads the directory's servers: it took its rules
// from a list that may have been shorter, so it gets the denies before the first prompt.
func TestImplementer_deniesForAnEarlierLifesSubagent(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	f.mcpList = func(int) (int, string) {
		return http.StatusOK, `[{"name":"github","status":{"status":"connected"}}]`
	}
	r := newRig(t, opts{serve: f, implementer: true})
	r.waitJobReports(event.KindTaskStarted, 1)
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	got := f.childRuleLists(child)
	if len(got) != 1 || !slices.Contains(got[0], opencode.Rule{Action: "github_*", Resource: "*", Effect: "deny"}) {
		t.Errorf("the subagent's rules %+v, want github denied", got)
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
