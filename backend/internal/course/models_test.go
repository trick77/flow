package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

var (
	lead = Model{event.ProviderClaude, "claude-opus-5-5"}
	impl = Model{event.ProviderClaude, "claude-sonnet-5-5"}
	peer = Model{event.ProviderOpencode, "deepseek/deepseek-v4"}
)

// turnOn is a turn.started on m.
func (l *log) turnOn(m Model) *log {
	return l.add(event.KindTurnStarted, event.TurnStarted{Provider: m.Provider, Model: m.Model})
}

// modelOf is the model the course names for step id (zero: none).
func modelOf(t *testing.T, l *log, id event.CourseStepId) Model {
	t.Helper()
	s, ok := stepOf(l.f.Steps(nil), id)
	if !ok {
		t.Fatalf("no step %s", id)
	}
	return Model{s.Provider, s.Model}
}

func wantModel(t *testing.T, l *log, id event.CourseStepId, want Model) {
	t.Helper()
	if got := modelOf(t, l, id); got != want {
		t.Fatalf("%s names %+v, want %+v", id, got, want)
	}
}

// The plan and the code review run on the turn's model, units and fixes on the implementer subagent's; the steps no
// model runs name none.
func TestModels_subagents(t *testing.T) {
	l := newLog(t)
	l.f.Implementer = impl
	l.turnOn(lead).proposed()
	wantModel(t, l, event.CourseStepIdPlan, lead)
	l.approved().implement("u1", "unit").edit("u1", "e1", "a.go", 1, 0).done("u1")
	wantModel(t, l, event.CourseStepIdUnits, impl)
	l.turnOn(peer).review("r1", "1 finding")
	wantModel(t, l, event.CourseStepIdCodeReview, peer)
	l.implement("f1", "fix").edit("f1", "e2", "a.go", 1, 0).done("f1")
	wantModel(t, l, event.CourseStepIdFixes, impl)
	l.commit("h1").bash("b1", "git push origin HEAD:master", event.ToolStatusOk)
	for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease} {
		wantModel(t, l, id, Model{})
	}
}

// An implementer subagent with no model of its own runs on the turn's.
func TestModels_implementerInherits(t *testing.T) {
	l := newLog(t)
	l.turnOn(lead).proposed().approved().implement("u1", "unit").edit("u1", "e1", "a.go", 1, 0)
	wantModel(t, l, event.CourseStepIdUnits, lead)
}

// A started session's unit names its model once its child.started comes; a message that runs it again for a fix
// names it again.
func TestModels_sessions(t *testing.T) {
	l := newLog(t)
	l.turnOn(lead).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	wantModel(t, l, event.CourseStepIdUnits, Model{})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "s2", Provider: peer.Provider, Model: peer.Model})
	wantModel(t, l, event.CourseStepIdUnits, peer)
	l.add(event.KindChildReported, event.ChildReported{Session: "s2", Outcome: event.ReportOutcomeDone})
	l.review("r1", "1 finding").send("m1", "s2")
	wantModel(t, l, event.CourseStepIdFixes, peer)
	wantModel(t, l, event.CourseStepIdUnits, peer)
}

// A new cycle keeps each step's last model: the old cycle's markers still name what their passes ran on.
func TestModels_keptOverANewCycle(t *testing.T) {
	l := newLog(t)
	l.f.Implementer = impl
	l.turnOn(lead).proposed().approved().implement("u1", "unit").edit("u1", "e1", "a.go", 1, 0).done("u1").
		review("r1", "0 findings").commit("h1").bash("b1", "git push origin HEAD:master", event.ToolStatusOk)
	l.turnOn(peer).proposed()
	if s, _ := stepOf(l.f.Steps(nil), event.CourseStepIdUnits); s.State != event.CourseStatePending {
		t.Fatalf("units %s, want a new cycle", s.State)
	}
	wantModel(t, l, event.CourseStepIdUnits, impl)
	wantModel(t, l, event.CourseStepIdCodeReview, lead)
	wantModel(t, l, event.CourseStepIdPlan, peer)
}

// A unit session whose create_session fails leaves its step's last model.
func TestModels_failedCreate(t *testing.T) {
	l := newLog(t)
	l.f.Implementer = impl
	l.turnOn(lead).proposed().approved().implement("u1", "unit").edit("u1", "e1", "a.go", 1, 0).done("u1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
	wantModel(t, l, event.CourseStepIdUnits, impl)
}

// A mock names what wrote it: the implementer run, the orchestrator itself, a spec session's mock-writer.
func TestModels_mock(t *testing.T) {
	l := newLog(t)
	l.f.Implementer = impl
	l.turnOn(lead).implement("m1", "mock").wrote("m1", "w1", "m/x.html")
	wantModel(t, l, event.CourseStepIdMock, impl)

	l = newLog(t)
	l.turnOn(lead).add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindWrite,
		Path: "m/x.html"})
	wantModel(t, l, event.CourseStepIdMock, lead)

	l = newSpecLog(t)
	l.turnOn(peer).agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html")
	wantModel(t, l, event.CourseStepIdMock, peer)
}
