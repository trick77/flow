package course

import (
	"reflect"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// newFromSpecLog is a log for the course of an orchestrator started from an approved spec.
func newFromSpecLog(t *testing.T) *log {
	l := newLog(t)
	l.f = NewFromSpec()
	l.f.Defaults = []string{"master"}
	return l
}

// owner logs an owner's message; spec is what it carries (nil: none).
func (l *log) owner(id string, spec *event.MessageSpec) *log {
	return l.add(event.KindMessageUser, event.UserMessage{MessageID: id, Text: "go", Origin: event.MessageOriginUser,
		Spec: spec})
}

// The spec step is done from the start and stands for mock, mock review, plan and plan check; its facts come with
// the first message, a later one changes none of them.
func TestFromSpec_specStep(t *testing.T) {
	l := newFromSpecLog(t)
	steps := l.f.Steps(nil)
	if s := want(t, steps, event.CourseStepIdSpec, event.CourseStateDone, 1); s.Spec != nil || s.At != nil {
		t.Fatalf("spec before the first message %+v", s)
	}
	if got := ids(steps); !slices.Equal(got, []event.CourseStepId{event.CourseStepIdSpec, event.CourseStepIdUnits,
		event.CourseStepIdCodeReview, event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease}) {
		t.Fatalf("steps %v", got)
	}
	l.owner("m1", &event.MessageSpec{SessionID: "spec1", Title: "Dark mode", Version: 3, Plan: "the plan"})
	at := l.at
	l.owner("m2", &event.MessageSpec{SessionID: "other", Title: "x", Plan: "y"})
	s := want(t, l.f.Steps(nil), event.CourseStepIdSpec, event.CourseStateDone, 1)
	if s.Spec == nil || *s.Spec != (event.CourseSpec{SessionID: "spec1", Title: "Dark mode", Version: 3}) ||
		s.At == nil || !s.At.Equal(at) {
		t.Fatalf("spec %+v", s)
	}
	// An approved revision delivered later replaces it: the build works by that one now. The step keeps its time.
	l.owner("revision-rev1-1", &event.MessageSpec{SessionID: "rev1", Title: "Dark mode, scoped", Version: 4,
		Plan: "p4", Revision: event.SpecRevisionApproved})
	s = want(t, l.f.Steps(nil), event.CourseStepIdSpec, event.CourseStateDone, 1)
	if s.Spec == nil || *s.Spec != (event.CourseSpec{SessionID: "rev1", Title: "Dark mode, scoped", Version: 4}) ||
		s.At == nil || !s.At.Equal(at) {
		t.Fatalf("spec after the revision %+v", s)
	}
	// Any other course shows no spec step.
	if _, ok := stepOf(New().Steps(nil), event.CourseStepIdSpec); ok {
		t.Fatal("spec step in a planned course")
	}
	if _, ok := stepOf(NewSpec().Steps(nil), event.CourseStepIdSpec); ok {
		t.Fatal("spec step in a spec session's course")
	}
}

// From the spec on the course runs as a planned one from its approval: units (an HTML page a unit writes is no mock
// round), review, fix, gate, merge. A plan proposed, approved or checked anyway counts for nothing.
func TestFromSpec_course(t *testing.T) {
	l := newFromSpecLog(t).owner("m1", &event.MessageSpec{SessionID: "spec1", Title: "Dark mode", Plan: "p"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w0", Name: "Write", Kind: event.ToolKindWrite, Path: "mock/x.html"})
	l.agent("u1", "implementer").wrote("u1", "w1", "ui/page.html")
	if u := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	l.proposed().agent("pr1", "plan-reviewer").done("pr1").approved()
	l.session("c1", "rev", "plan-reviewer")
	l.done("u1").commit("c1").review("r1", twoFindings)
	l.agent("f1", "implementer").done("f1").commit("c3")
	l.bash("p", "git push origin x", event.ToolStatusOk)
	l.saw(pushed)
	steps := l.f.Steps(pushed)
	if got := ids(steps); slices.ContainsFunc(got, func(id event.CourseStepId) bool { return slices.Contains(specSteps, id) }) {
		t.Fatalf("steps %v", got)
	}
	want(t, steps, event.CourseStepIdSpec, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdFixes, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdGate, event.CourseStateDone, 1)
	if l.f.Mocks() != nil || l.f.Objections() != nil || l.f.Earlier() != nil {
		t.Fatalf("mocks %+v, objections %+v, earlier %+v", l.f.Mocks(), l.f.Objections(), l.f.Earlier())
	}
	if missing, head, merge := l.f.Check("gh pr merge 7 --rebase", pushed); !merge || len(missing) != 0 || head != "c3" {
		t.Fatalf("check: %v %s %v", missing, head, merge)
	}
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
}

// A plan reviewer session started anyway counts for nothing, and the implementer session after it is matched to its
// own call.
func TestFromSpec_reviewerSession(t *testing.T) {
	l := newFromSpecLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "rev"})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "impl"})
	if u := l.f.Units(); len(u) != 1 || u[0].ID != "impl" {
		t.Fatalf("units %+v", u)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "impl", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	if l.f.Passes() != nil {
		t.Fatalf("passes %+v", l.f.Passes())
	}
}

// After the merge the owner's next message opens nothing; the next unit opens the next cycle. The spec step stays
// done with its facts, no plan step comes up, and the round's merge needs its own review as ever.
func TestFromSpec_secondRound(t *testing.T) {
	ref := event.CourseSpec{SessionID: "spec1", Title: "Dark mode", Version: 2}
	l := newFromSpecLog(t).owner("m1", &event.MessageSpec{SessionID: "spec1", Title: "Dark mode", Version: 2, Plan: "p"})
	l.agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings)
	l.bash("p", "git push origin x", event.ToolStatusOk)
	l.saw([]Git{{Repo: "o/r", Head: "c1", Pushed: "c1", Hook: true, Ahead: 1}})
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	mergedAt := l.at
	l.turnEnded()
	l.turn = "t2"
	l.owner("m2", nil)
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	if l.f.Earlier() != nil {
		t.Fatalf("earlier before the next unit %+v", l.f.Earlier())
	}
	l.agent("u2", "implementer")
	start := l.seq()
	steps := l.f.Steps(nil)
	if s := want(t, steps, event.CourseStepIdSpec, event.CourseStateDone, 1); s.Spec == nil || *s.Spec != ref {
		t.Fatalf("spec %+v", s)
	}
	if got := ids(steps); !slices.Equal(got, []event.CourseStepId{event.CourseStepIdSpec, event.CourseStepIdUnits,
		event.CourseStepIdCodeReview, event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease}) {
		t.Fatalf("steps %v", got)
	}
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 0); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStatePending, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStatePending, 0)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: start, Pr: 7, MergedAt: tp(mergedAt)})

	l.done("u2").commit("c4")
	git := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}}
	if missing, _, _ := l.f.Check("gh pr merge 8 --rebase", git); !slices.Equal(missing,
		[]event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
	l.review("r2", twoFindings)
	if missing, _, merge := l.f.Check("gh pr merge 8 --rebase", git); !merge || len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}

	// A replay of the same log folds the same course.
	f := NewFromSpec()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	if !reflect.DeepEqual(f.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(summaries(f.Earlier()), summaries(l.f.Earlier())) {
		t.Fatal("replay differs")
	}
}
