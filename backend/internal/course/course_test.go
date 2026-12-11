package course

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// log builds a session log for the fold, one event a second.
type log struct {
	t      *testing.T
	f      *Fold
	at     time.Time
	turn   string
	parent string
}

func newLog(t *testing.T) *log {
	f := New()
	f.Defaults = []string{"master"}
	return &log{t: t, f: f, at: time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC), turn: "t1"}
}

func (l *log) add(kind event.EventKind, p any) *log {
	l.t.Helper()
	l.at = l.at.Add(time.Second)
	e, err := event.New("s1", kind, l.at, p)
	if err != nil {
		l.t.Fatal(err)
	}
	e.Turn, e.ParentTool = l.turn, l.parent
	l.f.Apply(e)
	return l
}

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func (l *log) proposed() *log {
	return l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "p" + l.at.String(), Plan: "x"})
}
func (l *log) approved() *log {
	return l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionApproved})
}
func (l *log) agent(id, typ string) *log {
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Agent", Kind: event.ToolKindSubagent, AgentType: typ})
}
func (l *log) done(id string) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk})
}
func (l *log) commit(head string) *log {
	return l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/r", Count: 1, Ahead: 1, Head: head})
}
func (l *log) review(id, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "high origin/master...HEAD"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: out})
}
func (l *log) bash(id, cmd string, st event.ToolStatus) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st})
}

func stepOf(steps []event.CourseStep, id event.CourseStepId) (event.CourseStep, bool) {
	i := slices.IndexFunc(steps, func(s event.CourseStep) bool { return s.ID == id })
	if i < 0 {
		return event.CourseStep{}, false
	}
	return steps[i], true
}

func want(t *testing.T, steps []event.CourseStep, id event.CourseStepId, state event.CourseState, round int) event.CourseStep {
	t.Helper()
	s, ok := stepOf(steps, id)
	if !ok {
		t.Fatalf("%s missing from %+v", id, steps)
	}
	if s.State != state || (round > 0 && s.Round != round) {
		t.Fatalf("%s: got %s round %d, want %s round %d", id, s.State, s.Round, state, round)
	}
	return s
}

const twoFindings = "Skill \"code-review\" completed (forked execution).\n\nResult:\n```json\n[\n  {\"file\": \"a.go\", \"line\": 3, \"summary\": \"x\"},\n  {\"file\": \"b.go\", \"line\": 4, \"summary\": \"y\"}\n]\n```"

var pushed = []Git{{Repo: "o/r", Head: "c3", Pushed: "c3", Hook: true}}

func TestFullCourse(t *testing.T) {
	l := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").agent("u2", "implementer").done("u1")
	steps := l.f.Steps(nil, true)
	want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 2 {
		t.Fatalf("units count %d", u.Count)
	}
	if _, ok := stepOf(steps, event.CourseStepIdMock); ok {
		t.Fatal("mock shown without a mock")
	}
	l.done("u2").commit("c1").review("r1", twoFindings)
	r := want(t, l.f.Steps(nil, true), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	if r.Count != 2 || r.Level != "high" || r.Commit != "c1" {
		t.Fatalf("review %+v", r)
	}
	// A fix after the review: fixes, never a new unit, and the review stays done.
	l.agent("f1", "implementer").done("f1").commit("c3")
	steps = l.f.Steps(pushed, true)
	want(t, steps, event.CourseStepIdUnits, event.CourseStateDone, 1)
	if fx := want(t, steps, event.CourseStepIdFixes, event.CourseStateDone, 1); fx.Count != 1 {
		t.Fatalf("fixes %+v", fx)
	}
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdGate, event.CourseStateDone, 1)
	if missing, head, merge := l.f.Check("gh pr merge 812 --rebase", pushed); !merge || len(missing) != 0 || head != "c3" {
		t.Fatalf("check: %v %s %v", missing, head, merge)
	}
	l.bash("m1", "gh pr merge 812 --rebase", event.ToolStatusOk)
	if m := want(t, l.f.Steps(pushed, true), event.CourseStepIdMerge, event.CourseStateDone, 1); m.Pr != 812 {
		t.Fatalf("merge %+v", m)
	}
}

func TestMockSendsPlanBack(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil, true), event.CourseStepIdMock, event.CourseStateRunning, 1)
	// Feedback, a second mock in another turn: round 2.
	l.turn = "t2"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w2", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w3", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil, true), event.CourseStepIdMock, event.CourseStateRunning, 2)
	l.turn = "t3"
	l.proposed()
	// The plan sent back to the mock: a mock write in a turn of its own after the plan went out, round 3.
	l.turn = "t4"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w4", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil, true), event.CourseStepIdMock, event.CourseStateRunning, 3)
	l.approved()
	steps := l.f.Steps(nil, true)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 3)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
}

func TestNewPlanAfterUnitsOpensACycle(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings)
	l.proposed()
	steps := l.f.Steps(nil, true)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdUnits, event.CourseStatePending, 1)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStatePending, 1)
	l.approved().agent("u2", "implementer").done("u2").commit("c2")
	// The old cycle's review does not cover the new units.
	missing, _, _ := l.f.Check("gh pr merge 3", []Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true}})
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
	want(t, l.f.Steps(nil, true), event.CourseStepIdUnits, event.CourseStateDone, 2)
}

func TestRefusedThenOverridden(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	missing, head, _ := l.f.Check("gh pr merge 5", pushed)
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) || head != "c3" {
		t.Fatalf("missing %v head %s", missing, head)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	steps := l.f.Steps(pushed, true)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateMissing, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateRefused, 1)
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	if missing, _, _ := l.f.Check("gh pr merge 5", pushed); len(missing) != 0 {
		t.Fatalf("override not taken: %v", missing)
	}
	l.bash("m1", "gh pr merge 5", event.ToolStatusOk)
	steps = l.f.Steps(pushed, true)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateOverridden, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateDone, 0)
	// The override holds for its commit only.
	l.commit("c4")
	if missing, _, _ := l.f.Check("gh pr merge 5", []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true}}); len(missing) != 1 {
		t.Fatalf("override carried to a new commit: %v", missing)
	}
}

func TestGateFromGit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c2").review("r", twoFindings)
	cases := []struct {
		name  string
		git   []Git
		state event.CourseState
		miss  bool
	}{
		{"pushed at HEAD", []Git{{Head: "c2", Pushed: "c2", Hook: true}}, event.CourseStateDone, false},
		{"pushed before the last commit", []Git{{Head: "c2", Pushed: "c1", Hook: true}}, event.CourseStateStale, true},
		{"never pushed", []Git{{Head: "c2", Hook: true}}, event.CourseStatePending, true},
		{"no pre-push hook", []Git{{Head: "c2"}}, event.CourseStateOff, false},
	}
	for _, c := range cases {
		want(t, l.f.Steps(c.git, true), event.CourseStepIdGate, c.state, 0)
		missing, _, _ := l.f.Check("gh pr merge 1", c.git)
		if got := slices.Contains(missing, event.CourseStepIdGate); got != c.miss {
			t.Errorf("%s: gate missing %v, want %v", c.name, got, c.miss)
		}
	}
	missing, _, _ := l.f.Check("git push --no-verify origin x", pushed)
	if !slices.Contains(missing, event.CourseStepIdGate) {
		t.Fatal("--no-verify let through")
	}
}

func TestSubagentCallsDoNotCount(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer")
	l.parent = "u1"
	l.agent("x", "implementer").bash("m", "gh pr merge 3", event.ToolStatusOk)
	l.parent = ""
	steps := l.f.Steps(nil, true)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	want(t, steps, event.CourseStepIdMerge, event.CourseStatePending, 0)
}

func TestReviewBeforeUnitsIgnored(t *testing.T) {
	l := newLog(t).proposed().approved().review("r0", twoFindings)
	want(t, l.f.Steps(nil, true), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
}

func TestMixedComposition(t *testing.T) {
	l := newLog(t).proposed()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"role": "plan-reviewer", "prompt": "check"})})
	want(t, l.f.Steps(nil, true), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
	l.approved()
	want(t, l.f.Steps(nil, true), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "unit 1"})})
	want(t, l.f.Steps(nil, true), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	l.add(event.KindChildReported, event.ChildReported{Session: "k", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil, true), event.CourseStepIdUnits, event.CourseStateDone, 1)
}
