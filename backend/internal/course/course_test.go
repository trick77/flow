package course

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// log builds a session log for the fold, one event a second, seq counting from 1.
type log struct {
	t      *testing.T
	f      *Fold
	at     time.Time
	turn   string
	parent string
	events []event.Event // the log so far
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
	e.Seq = int64(len(l.events) + 1)
	l.events = append(l.events, e)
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
func (l *log) turnEnded() *log {
	return l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
}

// wrote is a write by the subagent of the Agent call parent.
func (l *log) wrote(parent, id, path string) *log {
	l.parent = parent
	defer func() { l.parent = "" }()
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Write", Kind: event.ToolKindWrite, Path: path})
}
func (l *log) commit(head string) *log {
	return l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/r", Count: 1, Ahead: 1, Head: head})
}
func (l *log) review(id, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "high origin/master...HEAD"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: out})
}

// session starts a session through Flow's MCP tool; role is empty for an implementer.
func (l *log) session(tool, id, role string) *log {
	in := map[string]string{"prompt": "unit"}
	if role != "" {
		in["role"] = role
	}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(in)})
	return l.add(event.KindChildStarted, event.ChildStarted{Session: id})
}

// saw is a git read that began after the last event.
func (l *log) saw(git []Git) { l.f.SawGit(git, l.at.Add(time.Millisecond)) }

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

var pushed = []Git{{Repo: "o/r", Head: "c3", Pushed: "c3", Hook: true, Ahead: 1}}

func TestFullCourse(t *testing.T) {
	l := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").agent("u2", "implementer").done("u1")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 2 {
		t.Fatalf("units count %d", u.Count)
	}
	l.done("u2").commit("c1").review("r1", twoFindings)
	l.saw(nil) // no git read: the log's HEAD
	r := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	if r.Count != 2 || r.Level != "high" || r.Commit != "c1" {
		t.Fatalf("review %+v", r)
	}
	// A fix after the review: fixes, never a new unit, and the review stays done.
	l.agent("f1", "implementer").done("f1").commit("c3")
	steps = l.f.Steps(pushed)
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
	if m := want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1); m.Pr != 812 {
		t.Fatalf("merge %+v", m)
	}
}

// The orchestrator writes the mock itself: built when its turn ends, then the owner looks; a write in a later turn
// is the next round.
func TestMockByTheOrchestrator(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w2", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/X.HTML"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	if _, ok := stepOf(l.f.Steps(nil), event.CourseStepIdMockReview); ok {
		t.Fatal("mock review shown while the mock is built")
	}
	l.turnEnded()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	// Feedback, a second mock in another turn: round 2.
	l.turn = "t2"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w3", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w4", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	l.turnEnded()
	l.turn = "t3"
	l.proposed()
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 1)
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStateDone, 1)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))

	// A plan proposed in the turn that wrote the mock: the mock is built, the owner looks at it with the plan, and
	// the approval ends that look.
	l2 := newLog(t)
	l2.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "m.html"})
	l2.proposed()
	steps = l2.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 1)
	l2.approved()
	steps = l2.f.Steps(nil)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	wantBacks(t, l2.f.Backs(nil))
}

// A mock and its plan proposed in one turn, the plan rejected: the owner's look stays open, the next round went back
// from it.
func TestMockWithThePlanRejected(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "m.html"})
	l.proposed()
	l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionRejected})
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	l.turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	l.turn = "t2"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w2", Name: "Edit", Kind: event.ToolKindEdit, Path: "m.html"})
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true},
		sp{event.CourseStepIdMockReview, 2, true},
		sp{event.CourseStepIdPlan, 2, false}, // a rejected plan is still to come
		sp{event.CourseStepIdMock, l.seq(), false})
}

// A push runs the gate: running while the call runs, then passed at the push's end.
func TestGateWhilePushing(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	l.f.GitMoved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git commit -qm x && git push origin flow/x"})
	old := []Git{{Repo: "o/r", Head: "c3", Pushed: "c2", Hook: true, Ahead: 1}}
	want(t, l.f.Steps(old), event.CourseStepIdGate, event.CourseStateRunning, 0)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusOk})
	end := l.at
	if !l.f.GitMoved() {
		t.Fatal("a push did not ask for git")
	}
	l.saw(pushed)
	s := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0)
	if s.At == nil || !s.At.Equal(end) {
		t.Fatalf("gate at %v, want %v", s.At, end)
	}
}

func TestCommandClassifiers(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   func(string) bool
		cmds map[string]bool
	}{
		{"pushes", pushes, map[string]bool{
			"cd w && git push -u origin x":                  true,
			"git push -fn origin x":                         false,
			"git push -d origin old":                        false,
			"git -c core.hooksPath=/dev/null push origin x": false,
			"git push --no-verify origin x":                 false,
		}},
		{"runsGit", runsGit, map[string]bool{
			"env X=1 git commit -m x": true,
			"git status --short":      false,
		}},
		{"Releasing", Releasing, map[string]bool{
			"gh workflow run Release -f bump=patch":    true,
			"gh workflow run CI":                       false,
			"gh release create v1.2.0":                 true,
			"git tag v1.2.0 && git push origin v1.2.0": true,
			"git push origin :refs/tags/v1.2.0":        false,
			"git push -u origin v2.0-migration":        false,
			"make release":                             true,
		}},
	} {
		for cmd, want := range c.cmds {
			if got := c.fn(cmd); got != want {
				t.Errorf("%s(%q) = %v", c.name, cmd, got)
			}
		}
	}
}

func TestNewPlanAfterUnitsOpensACycle(t *testing.T) {
	l := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings)
	l.proposed()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdUnits, event.CourseStatePending, 1)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStatePending, 1)
	l.approved().agent("u2", "implementer").done("u2").commit("c2")
	// The old cycle's review does not cover the new units.
	missing, _, _ := l.f.Check("gh pr merge 3", []Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}})
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
}

// The release follows the merge: done by a release command that ended ok, back to pending with the next merge.
func TestReleaseAfterMerge(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	l.bash("x", "gh workflow run Release -f bump=patch", event.ToolStatusError)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
	l.bash("y", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStateDone, 0); s.At == nil {
		t.Fatal("release without its time")
	}
	l.bash("m2", "gh pr merge 13 --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
}

func TestRefusedThenOverridden(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	missing, head, _ := l.f.Check("gh pr merge 5", pushed)
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) || head != "c3" {
		t.Fatalf("missing %v head %s", missing, head)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	steps := l.f.Steps(pushed)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateMissing, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateRefused, 1)
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateOverridden, 0)
	if missing, _, _ := l.f.Check("gh pr merge 5", pushed); len(missing) != 0 {
		t.Fatalf("override not taken: %v", missing)
	}
	// The override holds for its commit only.
	l.commit("c4")
	if missing, _, _ := l.f.Check("gh pr merge 5", []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}}); len(missing) != 1 {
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
		{"pushed at HEAD", []Git{{Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}}, event.CourseStateDone, false},
		{"pushed before the last commit", []Git{{Head: "c2", Pushed: "c1", Hook: true, Ahead: 1}}, event.CourseStateStale, true},
		{"never pushed", []Git{{Head: "c2", Hook: true, Ahead: 1}}, event.CourseStatePending, true},
		{"no pre-push hook", []Git{{Head: "c2", Ahead: 1}}, event.CourseStateOff, false},
		{"one repo of two changed", []Git{{Head: "x0", Hook: true}, {Head: "c2", Pushed: "c2", Hook: true, Ahead: 2}},
			event.CourseStateDone, false},
	}
	for _, c := range cases {
		want(t, l.f.Steps(c.git), event.CourseStepIdGate, c.state, 0)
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

// One turn: a unit, then the merge, no review and no commits.added yet (it comes at the turn's end): git's commits
// ahead of the base require the review.
func TestReviewRequiredWithinTheTurn(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	if !l.f.GitMoved() {
		t.Fatal("a unit's end asked for no git read")
	}
	git := []Git{{Repo: "o/r", Head: "c1", Pushed: "c1", Hook: true, Ahead: 1}}
	missing, head, _ := l.f.Check("gh pr merge 4", git)
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) || head != "c1" {
		t.Fatalf("missing %v head %s", missing, head)
	}
}

func TestMixedComposition(t *testing.T) {
	l := newLog(t).proposed().session("c1", "r", "plan-reviewer")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	l.session("c2", "a", "").session("c3", "b", "")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	// A waits for the owner, then ends; the plan reviewer's report counts for nothing: B still runs.
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeNeedsUser})
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	l.add(event.KindChildReported, event.ChildReported{Session: "r", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	l.add(event.KindChildReported, event.ChildReported{Session: "b", Outcome: event.ReportOutcomeFailed})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	// Units ran in started sessions, whose worktrees this host does not read: a merge still needs the review.
	if missing, _, _ := l.f.Check("gh pr merge 12 --rebase", nil); !slices.Contains(missing, event.CourseStepIdCodeReview) {
		t.Fatalf("merge of a started session's work without review: missing %v", missing)
	}
}

// An implementer session that reported done gets its next unit by message: units run again until its next report;
// after the review a message is a fix.
func TestMessageRunsAnImplementerAgain(t *testing.T) {
	send := func(l *log, tool, session string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__send_message",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": session, "text": "next unit"})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk})
	}
	l := newLog(t).proposed().approved().session("c2", "a", "")
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	send(l, "m1", "a")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 2); s.Count != 2 {
		t.Fatalf("units count %d, want 2", s.Count)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 2)
	l.review("rv", twoFindings)
	send(l, "m2", "a")
	want(t, l.f.Steps(nil), event.CourseStepIdFixes, event.CourseStateRunning, 1)
}

// A wait's answer ends the unit of a session at rest, not of one that still works.
func TestWaitAnswerEndsAUnit(t *testing.T) {
	wait := func(l *log, tool, out string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__wait_for_sessions",
			Kind: event.ToolKindMCP, Input: raw(map[string]any{"sessions": []string{"a"}})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
	}
	l := newLog(t).proposed().approved().session("c1", "a", "")
	wait(l, "w1", `a "Unit" status=working mode=auto`+"\nThe sessions are still working.")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	wait(l, "w3", `a "Unit \"x\"" status=done mode=auto repos=o/r`+"\n  all done")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
}
