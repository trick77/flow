package course

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func back(from, to event.CourseStepId, count int) event.CourseBack {
	return event.CourseBack{From: from, To: to, Count: count}
}

func wantBacks(t *testing.T, got []event.CourseBack, want ...event.CourseBack) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("backs %+v, want %+v", got, want)
	}
}

func mock(l *log, id, turn string) {
	l.turn = turn
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Write", Kind: event.ToolKindEdit, Path: "docs/mock.html"})
}

// A course that runs straight through took no way back.
func TestBacks_noneOnAStraightRun(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer").done("pr1").proposed().approved().
		agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		agent("f1", "implementer").done("f1").bash("p", "git push origin x", event.ToolStatusOk)
	l.saw(pushed)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	wantBacks(t, l.f.Backs(pushed))
}

// The same plan checked again went back from its check; the next plan's first check did not.
func TestBacks_planCheckAgain(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer").done("pr1")
	wantBacks(t, l.f.Backs(nil))
	l.agent("pr2", "plan-reviewer").done("pr2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
	l.proposed().approved().agent("pr3", "plan-reviewer").done("pr3")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A mock written again in a later turn went back to the plan; further writes of one turn did not.
func TestBacks_mockAgain(t *testing.T) {
	l := newLog(t)
	mock(l, "w1", "t1")
	mock(l, "w2", "t1")
	wantBacks(t, l.f.Backs(nil))
	mock(l, "w3", "t2")
	mock(l, "w4", "t3")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMock, event.CourseStepIdPlan, 2))
}

// A review after fixes went back from them; a review run twice with no fix between did not.
func TestBacks_reviewAfterFixes(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		review("r1", twoFindings).review("r2", twoFindings)
	wantBacks(t, l.f.Backs(nil))
	l.agent("f1", "implementer").done("f1").review("r3", twoFindings)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdFixes, event.CourseStepIdCodeReview, 1))
}

// One round of fixes is one way back, however often its review runs: at another level, or again after it failed.
func TestBacks_oneReviewPerRoundOfFixes(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings).
		agent("f1", "implementer").done("f1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "r2", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "medium"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "r2", Status: event.ToolStatusError})
	wantBacks(t, l.f.Backs(nil)) // the failed call reviewed nothing
	l.review("r3", twoFindings).review("r4", twoFindings)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdFixes, event.CourseStepIdCodeReview, 1))
	l.agent("f2", "implementer").done("f2").review("r5", twoFindings)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdFixes, event.CourseStepIdCodeReview, 2))
}

// A reviewer call that failed and runs again, and reviewers side by side, are one check: nothing sent the plan back.
func TestBacks_planCheckRetriedOrSideBySide(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer")
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "pr1", Status: event.ToolStatusError})
	l.agent("pr2", "plan-reviewer").agent("pr3", "plan-reviewer").done("pr2").done("pr3")
	wantBacks(t, l.f.Backs(nil))

	// Review sessions: two started in one turn check side by side, one started in a later turn checks again.
	session := func(l *log, tool string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"role": "plan-reviewer", "prompt": "check"})})
		l.add(event.KindChildStarted, event.ChildStarted{Session: tool})
	}
	l2 := newLog(t)
	session(l2, "c1")
	session(l2, "c2")
	wantBacks(t, l2.f.Backs(nil))
	l2.turn = "t2"
	session(l2, "c3")
	wantBacks(t, l2.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A push that did not fail at the gate sends nothing back: refused by the guard, stopped by the owner, made before
// the plan, or mended by a push Flow saw only in git.
func TestBacks_pushThatIsNoFailedGate(t *testing.T) {
	start := func() *log {
		return newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings)
	}
	fix := func(l *log) *log { return l.agent("f1", "implementer").done("f1") }

	l := start()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push origin HEAD:master"})
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "git push origin HEAD:master",
		Missing: []event.CourseStepId{event.CourseStepIdGate}, Head: "c1"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusError})
	wantBacks(t, fix(l).f.Backs(nil),
		event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdGate, Count: 1, Open: true})

	wantBacks(t, fix(start().bash("p", "git push origin x", event.ToolStatusInterrupted)).f.Backs(nil))
	wantBacks(t, fix(start().bash("p", "git push origin x", event.ToolStatusDenied)).f.Backs(nil))

	early := newLog(t).bash("p", "git push origin x", event.ToolStatusError).proposed().approved().
		agent("u1", "implementer").done("u1")
	wantBacks(t, early.f.Backs(nil))

	// Tried again where its end is in no event (in the background), or through a wrapper that passed.
	l = start().bash("p", "git push origin x", event.ToolStatusError)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p2", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push origin x", Background: true})
	wantBacks(t, fix(l).f.Backs(nil))
	l = start().bash("p", "git push origin x", event.ToolStatusError).bash("p2", "make push", event.ToolStatusOk)
	wantBacks(t, fix(l).f.Backs(nil))

	// Refused for its gate alone (no merge tried): the refused call's error is no failed gate either.
	l = start()
	cmd := "git push --no-verify origin x"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p", Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd,
		Missing: []event.CourseStepId{event.CourseStepIdGate}, Head: "c1"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusError})
	wantBacks(t, fix(l).f.Backs(nil))
}

// Two sessions started for one failed push: the first never comes about, the second mends it. The way stays, once.
func TestBacks_oneOfTwoUnitsNeverStarted(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		bash("p", "git push origin x", event.ToolStatusError)
	for _, tool := range []string{"c1", "c2"} {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "b"})
	l.add(event.KindChildReported, event.ChildReported{Session: "b", Outcome: event.ReportOutcomeDone})
	l.agent("u2", "implementer").done("u2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdUnits, 1))
}

// A fix that never started is none to review: the review run again went no way back.
func TestBacks_noReviewOfAFixThatNeverStarted(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "fix"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
	l.review("r2", twoFindings)
	wantBacks(t, l.f.Backs(nil))
}

// A review session, then a reviewer call that fails and is run again: two checks, one way back.
func TestBacks_planCheckSessionThenRetriedCall(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"role": "plan-reviewer", "prompt": "check"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "r"})
	l.turn = "t2"
	l.agent("pr1", "plan-reviewer")
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "pr1", Status: event.ToolStatusError})
	l.turn = "t3"
	l.agent("pr2", "plan-reviewer").done("pr2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A unit that never came about took no way back, and the push it was to mend is still failed.
func TestBacks_unitThatNeverStarted(t *testing.T) {
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a"})
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	l.bash("p", "git push origin x", event.ToolStatusError)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m1", Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": "a", "text": "mend it"})})
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdUnits, 1))
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusError})
	wantBacks(t, l.f.Backs(nil))

	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c2", Status: event.ToolStatusError})
	wantBacks(t, l.f.Backs(nil))

	l.agent("u2", "implementer").done("u2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdUnits, 1))
}

// A unit that starts after a failed push went back from the gate, once; a push that passed in between clears it.
func TestBacks_unitAfterAFailedPush(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings).
		bash("p1", "git push origin x", event.ToolStatusError).
		agent("f1", "implementer").done("f1").agent("f2", "implementer").done("f2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdFixes, 1))
	l.bash("p2", "git push origin x", event.ToolStatusError).bash("p3", "git push origin x", event.ToolStatusOk).
		agent("f3", "implementer").done("f3")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdFixes, 1))

	// Before any review the unit is no fix: the way back lands on the units.
	l2 := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		bash("p1", "git push origin x", event.ToolStatusError).agent("u2", "implementer").done("u2")
	wantBacks(t, l2.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdUnits, 1))
}

// A refused merge points at what it missed, open until that is there.
func TestBacks_refusedMergeIsOpenUntilStamped(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	unpushed := []Git{{Repo: "o/r", Head: "c3", Hook: true, Ahead: 1}}
	missing, head, _ := l.f.Check("gh pr merge 5", unpushed)
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	review := event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdCodeReview, Count: 1, Open: true}
	gate := event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdGate, Count: 1, Open: true}
	wantBacks(t, l.f.Backs(unpushed), review, gate)
	l.review("r", twoFindings)
	review.Open = false
	wantBacks(t, l.f.Backs(unpushed), review, gate)
	gate.Open = false
	wantBacks(t, l.f.Backs(pushed), review, gate)

	// The owner's pass closes them too: nothing waits any more.
	l2 := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	l2.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5",
		Missing: []event.CourseStepId{event.CourseStepIdCodeReview}, Head: "c3"})
	l2.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	wantBacks(t, l2.f.Backs(pushed), back(event.CourseStepIdMerge, event.CourseStepIdCodeReview, 1))
}

// A new plan after an approval went back from the furthest step the cycle had reached.
func TestBacks_newCycle(t *testing.T) {
	l := newLog(t).proposed().approved().proposed()
	wantBacks(t, l.f.Backs(nil)) // nothing built yet: the plan only runs again
	l.approved().agent("u1", "implementer").done("u1").proposed()
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdUnits, event.CourseStepIdPlan, 1))
	l.approved().agent("u2", "implementer").done("u2").review("r", twoFindings).
		bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk).proposed()
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdUnits, event.CourseStepIdPlan, 1),
		back(event.CourseStepIdMerge, event.CourseStepIdPlan, 1))
}
