package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

func pcStarted(l *log, tool, name string, in map[string]string) *log {
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: name, Kind: event.ToolKindMCP, Input: raw(in)})
}

func pcFinished(l *log, tool string, st event.ToolStatus) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: st})
}

func pcRejected(l *log) *log {
	return l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionRejected})
}

var pcReviewer = map[string]string{"prompt": "check", "role": "plan-reviewer"}

func wantChecked(t *testing.T, l *log, want bool, when string) {
	t.Helper()
	if got := l.f.PlanChecked(); got != want {
		t.Fatalf("%s: PlanChecked %v, want %v", when, got, want)
	}
	// The log replayed into a fresh fold says the same.
	r := NewSpec()
	if !l.f.spec {
		r = New()
	}
	for _, e := range l.events {
		r.Apply(e)
	}
	r.Recovered()
	if got := r.PlanChecked(); got != want {
		t.Fatalf("%s: replayed PlanChecked %v, want %v", when, got, want)
	}
}

func TestPlanChecked_spec(t *testing.T) {
	l := newSpecLog(t)
	wantChecked(t, l, false, "no call")
	// A plan-reviewer subagent call checks nothing in a spec session: it defines none.
	l.agent("a1", "plan-reviewer")
	pcFinished(l, "a1", event.ToolStatusError)
	wantChecked(t, l, false, "an Agent plan-reviewer call")

	pcStarted(l, "c1", "mcp__flow__create_session", pcReviewer)
	wantChecked(t, l, false, "create in flight")
	pcFinished(l, "c1", event.ToolStatusOk)
	wantChecked(t, l, true, "create ended ok")
	pcRejected(l.proposed())
	wantChecked(t, l, true, "re-proposal after a rejected checked plan")

	// The approval ends the cycle's attempt: the next plan needs its own.
	l.approved()
	wantChecked(t, l, false, "after the approval")
	l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html").done("m1")
	wantChecked(t, l, false, "a mock round after the approval")
	// A refused reviewer (no key for its model, a second one open) ended too: the proposal may go to the owner.
	pcStarted(l, "c2", "mcp__flow__create_session", pcReviewer)
	wantChecked(t, l, false, "second create in flight")
	pcFinished(l, "c2", event.ToolStatusError)
	wantChecked(t, l, true, "create refused")
	l.proposed().approved()
	wantChecked(t, l, false, "after the second approval")
}

// A message to the review session counts once it ended, delivered or not; a call still open ends with its turn.
func TestPlanChecked_sendAndTurnEnd(t *testing.T) {
	l := newSpecLog(t).session("c1", "rv1", "plan-reviewer")
	wantChecked(t, l, false, "create without its end")
	l.turnEnded()
	wantChecked(t, l, true, "create open at the turn's end")
	l.proposed().approved()
	wantChecked(t, l, false, "after the approval")
	pcStarted(l, "s1", "mcp__flow__send_message", map[string]string{"session": "rv1", "text": "again"})
	wantChecked(t, l, false, "message in flight")
	pcFinished(l, "s1", event.ToolStatusError)
	wantChecked(t, l, true, "message not delivered")
	// A message to another session is no check.
	l2 := newSpecLog(t)
	pcStarted(l2, "s2", "mcp__flow__send_message", map[string]string{"session": "x", "text": "hi"})
	pcFinished(l2, "s2", event.ToolStatusOk)
	wantChecked(t, l2, false, "message to no review session")
}

// A create that starts a round of two review sessions is one call: its end sets the fact.
func TestPlanChecked_round(t *testing.T) {
	l := newSpecLog(t)
	pcStarted(l, "c1", "mcp__flow__create_session", pcReviewer)
	for _, id := range []string{"rv1", "rv2"} {
		l.add(event.KindChildStarted, event.ChildStarted{Session: id, Title: "plan check", Mode: event.PermissionModePlan})
	}
	wantChecked(t, l, false, "round started, its call not ended")
	pcFinished(l, "c1", event.ToolStatusOk)
	wantChecked(t, l, true, "round's call ended ok")
}

// Outside a spec course the fact is never set: the guard asks only a spec session's host.
func TestPlanChecked_orchestrator(t *testing.T) {
	l := newLog(t)
	pcFinished(pcStarted(l, "c1", "mcp__flow__create_session", pcReviewer), "c1", event.ToolStatusOk)
	l.agent("a1", "plan-reviewer").done("a1")
	wantChecked(t, l, false, "orchestrator")
}
