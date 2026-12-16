package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

// pcCall is a flow tool call that ends with st; spec_test.go's helpers are left alone on purpose.
func pcCall(l *log, tool, name string, in map[string]string, st event.ToolStatus) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: name, Kind: event.ToolKindMCP, Input: raw(in)})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: st})
}

func pcRejected(l *log) *log {
	return l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionRejected})
}

func wantChecked(t *testing.T, l *log, want bool, when string) {
	t.Helper()
	if got := l.f.PlanChecked(); got != want {
		t.Fatalf("%s: PlanChecked %v, want %v", when, got, want)
	}
}

func TestPlanChecked_spec(t *testing.T) {
	l := newSpecLog(t)
	wantChecked(t, l, false, "no check")
	// A refused second reviewer and a message not delivered began no pass.
	pcCall(l, "c0", "mcp__flow__create_session", map[string]string{"prompt": "check", "role": "plan-reviewer"},
		event.ToolStatusError)
	wantChecked(t, l, false, "refused create")
	pcCall(l, "s0", "mcp__flow__send_message", map[string]string{"session": "rv0", "text": "check"}, event.ToolStatusError)
	wantChecked(t, l, false, "message to no review session")

	l.session("c1", "rv1", "plan-reviewer")
	wantChecked(t, l, true, "check begun, not answered")
	pcRejected(l.proposed())
	wantChecked(t, l, true, "re-proposal after a rejected checked plan")
	pcCall(l, "s1", "mcp__flow__send_message", map[string]string{"session": "rv1", "text": "again"}, event.ToolStatusError)
	wantChecked(t, l, true, "an undelivered retry leaves the pass before it")

	// The approval ends the cycle's check: the next plan needs its own.
	l.approved()
	wantChecked(t, l, false, "after the approval")
	l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html").done("m1")
	wantChecked(t, l, false, "a mock round after the approval")
	// Flow ends the review session at the approval: a message to it is not delivered.
	pcCall(l, "s2", "mcp__flow__send_message", map[string]string{"session": "rv1", "text": "again"}, event.ToolStatusError)
	wantChecked(t, l, false, "an undelivered message after the approval")
	l.session("c2", "rv2", "plan-reviewer")
	wantChecked(t, l, true, "a check after the approval")
	l.proposed()
	wantChecked(t, l, true, "the new cycle's proposal, checked")
}

// A plan-reviewer subagent call counts as begun, also when it failed.
func TestPlanChecked_agentCall(t *testing.T) {
	l := newLog(t)
	l.agent("a1", "plan-reviewer")
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "a1", Status: event.ToolStatusError})
	wantChecked(t, l, true, "failed reviewer call")
	l.proposed().approved()
	wantChecked(t, l, false, "after the approval")
}
