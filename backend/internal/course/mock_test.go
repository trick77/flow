package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

const mockPage = "docs/ideas/mocks/x.html"

// mockRound is an implementer run that writes only the mock page.
func mockRound(l *log, id string) *log {
	return l.agent(id, "implementer").wrote(id, id+"w", mockPage).done(id)
}

func notShown(t *testing.T, steps []event.CourseStep, ids ...event.CourseStepId) {
	t.Helper()
	for _, id := range ids {
		if s, ok := stepOf(steps, id); ok {
			t.Fatalf("%s shown: %+v", id, s)
		}
	}
}

// A short plan approved for a mock, a run that writes only HTML: a mock round, the approval belongs to it. The final
// plan is no new cycle; the run after its approval is a unit.
func TestMockRoundBySubagent(t *testing.T) {
	l := newLog(t).proposed().approved().agent("m1", "implementer")
	notShown(t, l.f.Steps(nil), event.CourseStepIdMock)
	if u := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStatePending, 0); u.Count != 0 {
		t.Fatalf("units counted before the run's first write: %+v", u)
	}
	l.wrote("m1", "w1", mockPage)
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStatePending, 0)
	l.done("m1")
	steps = l.f.Steps(nil)
	if r := l.f.steps[event.CourseStepIdPlan].rounds; r != 0 {
		t.Fatalf("plan rounds %d, want 0", r)
	}
	want(t, steps, event.CourseStepIdPlan, event.CourseStatePending, 0)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStatePending, 0); u.Count != 0 {
		t.Fatalf("units %+v", u)
	}
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	if l.f.approved {
		t.Fatal("the mock's approval still counts for the plan")
	}

	l.proposed()
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 1)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	wantBacks(t, l.f.Backs(nil))

	l.approved().agent("u1", "implementer").wrote("u1", "w2", "a.go")
	steps = l.f.Steps(nil)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	wantBacks(t, l.f.Backs(nil))
}

// Further rounds before the final plan, each in a later turn: each one a way back from the owner's look.
func TestMockRoundsAgain(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	l.turnEnded()
	l.turn = "t2"
	mockRound(l, "m2")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
	l.turnEnded()
	l.turn = "t3"
	mockRound(l, "m3")
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 3)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 3)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 2))
	l.proposed().approved()
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 3)
}

// A run that writes a page and then code was a unit all along: what its page changed is put back.
func TestMockRoundTakenBack(t *testing.T) {
	l := newLog(t).proposed().approved()
	approvedAt := l.at
	l.agent("u1", "implementer")
	start := l.at
	l.wrote("u1", "w1", mockPage).wrote("u1", "w2", "a.go")
	steps := l.f.Steps(nil)
	notShown(t, steps, event.CourseStepIdMock, event.CourseStepIdMockReview)
	if p := want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1); p.At == nil || !p.At.Equal(approvedAt) {
		t.Fatalf("plan %+v", p)
	}
	if !l.f.approved || !l.f.approvedAt.Equal(approvedAt) {
		t.Fatal("approval not put back")
	}
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 || !u.At.Equal(start) {
		t.Fatalf("units %+v, want started %v", u, start)
	}
	l.done("u1")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)

	// After an earlier round awaiting its look: the way back from it is taken back too. The unit ends that look.
	l2 := newLog(t).proposed().approved()
	mockRound(l2, "m1")
	l2.turnEnded()
	l2.turn = "t2"
	l2.agent("u1", "implementer").wrote("u1", "w1", mockPage)
	wantBacks(t, l2.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
	l2.wrote("u1", "w2", "a.go")
	wantBacks(t, l2.f.Backs(nil))
	steps = l2.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1)
}

// After a mock round the orchestrator builds without a new plan: the first unit ends the owner's look, and the course
// goes on to its review and merge.
func TestUnitsAfterAMockEndItsLook(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	l.turnEnded()
	l.turn = "t2"
	l.agent("u1", "implementer").wrote("u1", "w1", "a.go")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	wantBacks(t, l.f.Backs(nil))
	l.done("u1")
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateDone, 1)
	if s := l.f.Spans(); s[len(s)-1].Step != event.CourseStepIdUnits || s[len(s)-2].Step != event.CourseStepIdMockReview ||
		s[len(s)-2].End == nil {
		t.Fatalf("spans %+v", s)
	}

	// The orchestrator's own mock still being written when a unit counts: built and looked at, both over.
	l2 := newLog(t)
	l2.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "m.html"})
	want(t, l2.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l2.agent("u1", "implementer").wrote("u1", "w2", "a.go")
	steps = l2.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1)
	l2.turnEnded()
	notRunning(t, l2.f.Steps(nil), event.CourseStepIdMockReview)
}

func notRunning(t *testing.T, steps []event.CourseStep, id event.CourseStepId) {
	t.Helper()
	if s, ok := stepOf(steps, id); ok && s.State == event.CourseStateRunning {
		t.Fatalf("%s still running: %+v", id, s)
	}
}

// A second run that writes a mock in the turn of the first, before the owner has seen it: one round, no way back.
// Its look begins when the last run of the turn ends. One in a later turn is the next round.
func TestMockRunsOfOneTurnAreOneRound(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	l.agent("m2", "implementer").wrote("m2", "m2w", mockPage)
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 1)
	notShown(t, steps, event.CourseStepIdMockReview)
	wantBacks(t, l.f.Backs(nil))
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdMock, 1, false})
	l.done("m2")
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	wantBacks(t, l.f.Backs(nil))
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdMock, 1, true}, sp{event.CourseStepIdMockReview, l.seq(), false})

	// A later turn: the owner saw it, this is round 2.
	l.turnEnded()
	l.turn = "t2"
	mockRound(l, "m3")
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))

	// A further run of that turn joins round 2: the look it had taken back (done, round 1) stays as it was.
	l.agent("m4", "implementer").wrote("m4", "m4w", mockPage)
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	l.done("m4")
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
}

// Runs side by side: one that writes code makes both units, the one that only wrote a page too.
func TestParallelRunsBothUnits(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").agent("u2", "implementer")
	l.wrote("u1", "w1", mockPage)
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l.wrote("u2", "w2", "a.go")
	steps := l.f.Steps(nil)
	notShown(t, steps, event.CourseStepIdMock, event.CourseStepIdMockReview)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 2 {
		t.Fatalf("units %+v", u)
	}
	l.done("u1")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	l.done("u2")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
}

// A run that wrote nothing is a unit at its end, from its start.
func TestRunWithoutWritesIsAUnit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStatePending, 0)
	l.done("u1")
	u := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	if u.Count != 1 || !u.At.Equal(l.at) {
		t.Fatalf("units %+v", u)
	}
	if !l.f.GitMoved() {
		t.Fatal("a unit's end asked for no git read")
	}
}

// Once a unit counted in the cycle, a run that writes only a page is a fix from its start.
func TestPageAfterAUnitIsAFix(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings)
	l.agent("f1", "implementer")
	if fx := want(t, l.f.Steps(nil), event.CourseStepIdFixes, event.CourseStateRunning, 1); fx.Count != 1 {
		t.Fatalf("fixes %+v", fx)
	}
	l.wrote("f1", "w1", mockPage).done("f1")
	steps := l.f.Steps(nil)
	notShown(t, steps, event.CourseStepIdMock, event.CourseStepIdMockReview)
	want(t, steps, event.CourseStepIdFixes, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
}

// The work of a mock round built by an implementer is merged like any: its review counts though the round took the
// short plan's approval back, and the guard lets the merge through.
func TestReviewAfterAMockRoundCounts(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	l.commit("c3").bash("p", "git push origin x", event.ToolStatusOk).review("r1", twoFindings)
	want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	if missing, _, merge := l.f.Check("gh pr merge 812 --rebase", pushed); !merge || len(missing) != 0 {
		t.Fatalf("check: %v %v", missing, merge)
	}
}

// A run that joined another's mock round and then writes code is a unit; the round, whose own run ended, is built,
// and the unit ends the owner's look at it.
func TestMockRoundBuiltWhenTheJoinedRunTurnsUnit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("a", "implementer").agent("b", "implementer")
	l.wrote("a", "w1", "docs/a.html").wrote("b", "w2", "docs/b.html").done("a")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l.wrote("b", "w3", "b.go")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
}

// The short plan's check belongs to the mock round, like its approval: the real plan's first check is its first, no
// way back. A run that turns out a unit puts the check back as it was.
func TestShortPlanCheckBelongsToTheMock(t *testing.T) {
	l := newLog(t).proposed().agent("pr0", "plan-reviewer").done("pr0").approved()
	mockRound(l, "m1")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStatePending, 1); s.Count != 0 {
		t.Fatalf("plan check %+v", s)
	}
	l.turnEnded()
	l.turn = "t2"
	l.proposed().agent("pr1", "plan-reviewer").done("pr1")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1); s.Count != 1 {
		t.Fatalf("plan check %+v", s)
	}
	wantBacks(t, l.f.Backs(nil))

	l2 := newLog(t).proposed().agent("pr0", "plan-reviewer").done("pr0").approved()
	before := l2.f.Spans()
	l2.agent("u1", "implementer").wrote("u1", "w1", mockPage).wrote("u1", "w2", "a.go")
	if s := want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1); s.Count != 1 || !l2.f.checkOK {
		t.Fatalf("plan check not put back: %+v", s)
	}
	wantSpans(t, before, sp{event.CourseStepIdPlan, 1, true}, sp{event.CourseStepIdPlanCheck, 2, true})
	wantSpans(t, l2.f.Spans(), sp{event.CourseStepIdPlan, 1, true}, sp{event.CourseStepIdPlanCheck, 2, true},
		sp{event.CourseStepIdUnits, 5, false})
}

// A message not delivered takes back only its own unit: a run counted as a unit with it stays one.
func TestFailedMessageKeepsARunItCounted(t *testing.T) {
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a"})
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	l.proposed().approved().agent("u2", "implementer")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m1", Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": "a", "text": "next"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusError})
	if u := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 0); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	l.wrote("u2", "w1", "a.go").done("u2")
	if u := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 0); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
}

// A review that ended while a run was still undecided saw that run: it stays once the run counts as a unit.
func TestReviewDuringAnUndecidedRunStays(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").review("r", twoFindings)
	l.wrote("u1", "w1", "a.go").done("u1")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateDone, 1)
	notShown(t, steps, event.CourseStepIdFixes)
}
