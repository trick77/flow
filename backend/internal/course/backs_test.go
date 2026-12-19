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

// A course that runs straight through took no way back.
func TestBacks_noneOnAStraightRun(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer").done("pr1").proposed().approved().
		agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		agent("f1", "implementer").done("f1").bash("p", "git push origin x", event.ToolStatusOk)
	l.saw(pushed)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	wantBacks(t, l.f.Backs(pushed))
}

// The same plan checked again went back from its check.
func TestBacks_planCheckAgain(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer").done("pr1")
	wantBacks(t, l.f.Backs(nil))
	l.agent("pr2", "plan-reviewer").done("pr2")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A review after fixes went back from them; a review run twice with no fix between did not.
func TestBacks_reviewAfterFixes(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		review("r1", twoFindings).review("r2", twoFindings)
	wantBacks(t, l.f.Backs(nil))
	l.agent("f1", "implementer").done("f1").review("r3", twoFindings)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdFixes, event.CourseStepIdCodeReview, 1))
}

// A unit that starts after a failed push went back from the gate.
func TestBacks_unitAfterAFailedPush(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings).
		bash("p1", "git push origin x", event.ToolStatusError).
		agent("f1", "implementer").done("f1")
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdGate, event.CourseStepIdFixes, 1))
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

// A refused merge points at what it missed, open until that is there.
func TestBacks_refusedMergeIsOpenUntilStamped(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	unpushed := []Git{{Repo: "o/r", Head: "c3", Hook: true, Ahead: 1}}
	v := l.f.CheckIn("gh pr merge 5", "", unpushed)
	missing, head := v.Missing, v.Head
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	review := event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdCodeReview, Count: 1, Open: true}
	gate := event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdGate, Count: 1, Open: true}
	wantBacks(t, l.f.Backs(unpushed), review, gate)
	l.review("r", twoFindings)
	review.Open = false
	gate.Open = false
	wantBacks(t, l.f.Backs(pushed), review, gate)
}

// A new plan after an approval went back from the furthest step the cycle had reached.
func TestBacks_newCycle(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").proposed()
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdUnits, event.CourseStepIdPlan, 1))
}
