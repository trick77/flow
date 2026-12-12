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

// Further rounds before the final plan: each one a way back from the owner's look.
func TestMockRoundsAgain(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	mockRound(l, "m2")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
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

	// After an earlier round awaiting its look: the way back from it is taken back too.
	l2 := newLog(t).proposed().approved()
	mockRound(l2, "m1")
	l2.agent("u1", "implementer").wrote("u1", "w1", mockPage)
	wantBacks(t, l2.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
	l2.wrote("u1", "w2", "a.go")
	wantBacks(t, l2.f.Backs(nil))
	steps = l2.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1)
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

// A run that joined another's mock round and then writes code is a unit; the round, whose own run ended, is built.
func TestMockRoundBuiltWhenTheJoinedRunTurnsUnit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("a", "implementer").agent("b", "implementer")
	l.wrote("a", "w1", "docs/a.html").wrote("b", "w2", "docs/b.html").done("a")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l.wrote("b", "w3", "b.go")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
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
