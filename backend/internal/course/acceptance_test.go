package course

import (
	"reflect"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const (
	specPlan = "# Plan\n\n## Acceptance criteria\n- AC-1: The theme is kept (check: theme.test.ts)\n- AC-2: It follows the system\n\n## Units\n"
	answered = "ACCEPTANCE: 1\nAC-1 changed → Kept in the session → ui/theme.ts:12\nEXTRAS: 1\n1. A reset button → ui/theme.ts:40"
)

var (
	opus      = Model{Provider: event.ProviderClaude, Model: "claude-opus-5-5"}
	unpushed  = []Git{{Repo: "o/r", Head: "c1", Hook: true, Ahead: 1}}
	gatedC1   = []Git{{Repo: "o/r", Head: "c1", Pushed: "c1", Hook: true, Ahead: 1}}
	noHook    = []Git{{Repo: "o/r", Head: "c1", Ahead: 1}}
	firstSpec = &event.MessageSpec{SessionID: "spec1", Title: "Dark mode", Plan: specPlan}
)

// reviewed is a build from a spec with criteria whose one unit is committed and reviewed.
func reviewed(t *testing.T) *log {
	l := newFromSpecLog(t)
	l.f.AcceptanceReviewer = opus
	l.owner("m1", firstSpec)
	l.add(event.KindTurnStarted, event.TurnStarted{})
	return l.agent("u1", "implementer").done("u1").commit("c1").review("r1", "Result:\n[]")
}

// judged runs the acceptance-reviewer once with this answer.
func (l *log) judged(id, out string) *log {
	l.agent(id, "acceptance-reviewer")
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: out})
}

func (l *log) acceptance(git []Git, state event.CourseState) event.CourseStep {
	l.t.Helper()
	s, ok := stepOf(l.f.Steps(git), event.CourseStepIdAcceptance)
	if !ok || s.State != state {
		l.t.Fatalf("acceptance %+v (listed %v), want %s", s, ok, state)
	}
	return s
}

// The step stands between the fixes and the gate, runs while the subagent does and holds every criterion of the
// spec in its words: one the answer leaves out was not checked.
func TestAcceptance_step(t *testing.T) {
	l := reviewed(t)
	l.acceptance(unpushed, event.CourseStatePending)
	if l.f.Acceptance() != nil {
		t.Fatal("a result before the check")
	}
	l.agent("a1", "acceptance-reviewer")
	if s := l.acceptance(unpushed, event.CourseStateRunning); s.Model != opus.Model {
		t.Fatalf("model %q", s.Model)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "a1", Status: event.ToolStatusOk, Output: answered})
	l.acceptance(unpushed, event.CourseStateDone)
	want := &event.CourseAcceptance{Criteria: []event.CourseCriterion{
		{ID: "AC-1", Text: "The theme is kept (check: theme.test.ts)", Result: event.CourseAcceptanceResultChanged,
			Note: "Kept in the session", Evidence: "ui/theme.ts:12"},
		{ID: "AC-2", Text: "It follows the system", Result: event.CourseAcceptanceResultNotChecked},
	}, Extras: []event.CourseExtra{{What: "A reset button", Where: "ui/theme.ts:40"}}}
	if got := l.f.Acceptance(); !reflect.DeepEqual(got, want) {
		t.Fatalf("acceptance %+v, want %+v", got, want)
	}
	got := ids(l.f.Steps(unpushed))
	for i, id := range got {
		if id == event.CourseStepIdAcceptance && (got[i-1] != event.CourseStepIdCodeReview || got[i+1] != event.CourseStepIdGate) {
			t.Fatalf("steps %v", got)
		}
	}
	// The merge guard never asks for it, whatever it says.
	if v := l.f.CheckIn("gh pr merge 7 --rebase", "", gatedC1); !v.Merge || len(v.Missing) != 0 {
		t.Fatalf("guard: %v %v", v.Missing, v.Merge)
	}
}

// The subagent's handback is its answer, not its call's output, which only points at it; a background run's call ends
// at once, its handback later.
func TestAcceptance_handback(t *testing.T) {
	for _, background := range []bool{false, true} {
		l := reviewed(t).add(event.KindToolStarted, event.ToolStarted{ToolID: "a1", Name: "Agent",
			Kind: event.ToolKindSubagent, AgentType: "acceptance-reviewer", Background: background})
		points := func() {
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "a1", Status: event.ToolStatusOk,
				Output: "This agent's report was delivered to you as a message (its SubagentHandback call)."})
		}
		if background {
			points()
			l.acceptance(unpushed, event.CourseStateRunning)
		}
		l.parent = "a1"
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "h1", Name: "SubagentHandback",
			Kind: event.ToolKindOther, Input: raw(map[string]string{"message": answered})})
		l.parent = ""
		if !background {
			l.acceptance(unpushed, event.CourseStateRunning)
			points()
		}
		l.acceptance(unpushed, event.CourseStateDone)
		if a := l.f.Acceptance(); a == nil || a.Criteria[0].Result != event.CourseAcceptanceResultChanged {
			t.Errorf("background %v: %+v", background, a)
		}
	}
}

// Two repositories: one pushed without a check says so although the first has nothing to push, and the first merge
// ends nothing while the other repository is still to merge: later work leaves the check stale.
func TestAcceptance_severalRepositories(t *testing.T) {
	build := func() *log {
		l := newFromSpecLog(t)
		l.f.AcceptanceReviewer = opus
		for _, r := range []string{"a", "b"} {
			l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/" + r, Branch: "x", Path: "/w/s/" + r,
				BaseRef: "origin/master"})
		}
		l.owner("m1", firstSpec).add(event.KindTurnStarted, event.TurnStarted{})
		return l.agent("u1", "implementer").done("u1").review("r1", "Result:\n[]")
	}
	git := func(a, b int) []Git {
		return []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: a},
			{Repo: "o/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: b}}
	}
	l := build()
	l.bashIn("pb", "git push -u origin x", "/w/s/b", event.ToolStatusOk)
	l.acceptance(git(0, 1), event.CourseStateMissing)

	l = build().judged("a1", answered)
	l.bashIn("pa", "git push -u origin x", "/w/s/a", event.ToolStatusOk)
	l.bashIn("pb", "git push -u origin x", "/w/s/b", event.ToolStatusOk)
	l.saw(git(1, 1))
	l.bashIn("ma", "gh pr merge 7 --rebase", "/w/s/a", event.ToolStatusOk)
	l.acceptance(git(1, 1), event.CourseStateDone)
	l.bashIn("cb", "git commit -am fix", "/w/s/b", event.ToolStatusOk)
	l.acceptance(git(1, 1), event.CourseStateStale)
}

// A proof's absolute path shows from its worktree, with the worktree's name once there are several.
func TestAcceptance_paths(t *testing.T) {
	l := reviewed(t)
	for i, want := range []string{"ui/theme.ts:12", "app/ui/theme.ts:12"} {
		name := []string{"app", "lib"}[i]
		l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/" + name, Path: "/w/" + name, Branch: "b"})
		l.judged("a"+name, "ACCEPTANCE: 1\nAC-1 met → Kept → /w/app/ui/theme.ts:12")
		if got := l.f.Acceptance().Criteria[0].Evidence; got != want {
			t.Errorf("%d worktrees: %q, want %q", i+1, got, want)
		}
	}
	// A screenshot in the session directory opens in its preview; code, and a file elsewhere, does not.
	l.judged("shot", "ACCEPTANCE: 3\nAC-1 met → Seen → `/w/.scratch/acceptance/1.png`\nAC-2 met → Read → /w/app/a.ts:1\n"+
		"DEFECTS: 2\n1. Cut → /w/.scratch/acceptance/2.png\n2. Gone → /tmp/3.png")
	got := l.f.Acceptance()
	if got.Criteria[0].To != "/.scratch/acceptance/1.png" || got.Criteria[1].To != "" {
		t.Errorf("criteria %+v", got.Criteria)
	}
	if want := []event.CourseDefect{
		{What: "Cut", Where: "/w/.scratch/acceptance/2.png", To: "/.scratch/acceptance/2.png"},
		{What: "Gone", Where: "/tmp/3.png"}}; !slices.Equal(got.Defects, want) {
		t.Errorf("defects %+v", got.Defects)
	}
}

// No step without criteria in the spec, without the subagent (an older server), or in a course with a plan of its own;
// a run there counts for nothing.
func TestAcceptance_notListed(t *testing.T) {
	old := newFromSpecLog(t)
	old.f.AcceptanceReviewer = opus
	old.owner("m1", &event.MessageSpec{SessionID: "s", Title: "t", Plan: "# Plan\n- AC-1: outside a section"})
	without := newFromSpecLog(t).owner("m1", firstSpec)
	planned := newLog(t)
	planned.f.AcceptanceReviewer = opus
	for name, l := range map[string]*log{"no criteria": old, "no subagent": without, "planned": planned} {
		l.judged("a1", answered)
		if _, ok := stepOf(l.f.Steps(nil), event.CourseStepIdAcceptance); ok || l.f.Acceptance() != nil {
			t.Errorf("%s: an acceptance step", name)
		}
	}
}

// Work after the check leaves it stale: a fix, the orchestrator's own commit, an approved revision; a rebase does not,
// and neither does a unit that never came about. Its result stays, and a further check replaces it.
func TestAcceptance_stale(t *testing.T) {
	for name, c := range map[string]struct {
		do    func(*log)
		state event.CourseState
	}{
		"fix":         {func(l *log) { l.agent("f1", "implementer") }, event.CourseStateStale},
		"commit":      {func(l *log) { l.bash("b", "git add -A && git -C /x commit -m y", event.ToolStatusOk) }, event.CourseStateStale},
		"revert":      {func(l *log) { l.bash("b", "git revert --no-edit c1", event.ToolStatusOk) }, event.CourseStateStale},
		"cherry-pick": {func(l *log) { l.bash("b", "git cherry-pick c9", event.ToolStatusOk) }, event.CourseStateStale},
		"hard reset":  {func(l *log) { l.bash("b", "git reset --hard HEAD~1", event.ToolStatusOk) }, event.CourseStateStale},
		"failed commit": {func(l *log) { l.bash("b", "git commit -m y", event.ToolStatusError) },
			event.CourseStateDone},
		"rebase": {func(l *log) { l.bash("b", "git rebase origin/master", event.ToolStatusOk) }, event.CourseStateDone},
		"revision": {func(l *log) {
			l.owner("m2", &event.MessageSpec{SessionID: "r", Title: "t", Plan: specPlan, Revision: event.SpecRevisionApproved})
		}, event.CourseStateStale},
		"refused session": {func(l *log) {
			l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
				Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
		}, event.CourseStateDone},
	} {
		t.Run(name, func(t *testing.T) {
			l := reviewed(t).judged("a1", answered)
			c.do(l)
			l.acceptance(unpushed, c.state)
			if l.f.Acceptance() == nil {
				t.Fatal("the result is gone")
			}
		})
	}
	l := reviewed(t).judged("a1", answered).agent("f1", "implementer").done("f1").judged("a2",
		"ACCEPTANCE: 2\nAC-1 met → x\nAC-2 met → y")
	if s := l.acceptance(unpushed, event.CourseStateDone); s.Round != 2 {
		t.Fatalf("round %d", s.Round)
	}
	if r := l.f.Acceptance().Criteria; r[0].Result != event.CourseAcceptanceResultMet {
		t.Fatalf("second answer %+v", r)
	}
}

// A check that ends without an answer: its call failed or its turn ended leave the step as it was, an unreadable
// answer is missing.
func TestAcceptance_noAnswer(t *testing.T) {
	l := reviewed(t).agent("a1", "acceptance-reviewer")
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "a1", Status: event.ToolStatusError})
	l.acceptance(unpushed, event.CourseStatePending)
	l.agent("a2", "acceptance-reviewer").turnEnded()
	l.acceptance(unpushed, event.CourseStatePending)
	l.judged("a3", "Everything looks fine.")
	l.acceptance(unpushed, event.CourseStateMissing)
	l.judged("a4", answered).agent("a5", "acceptance-reviewer").turnEnded()
	l.acceptance(unpushed, event.CourseStateDone)
}

// A branch that went on without the check says so, so the step is never still to come in front of a merge that waits:
// pushed, whoever pushed it, or at rest in a repository without a gate. Not while a fix is under way.
func TestAcceptance_skipped(t *testing.T) {
	l := reviewed(t)
	l.acceptance(gatedC1, event.CourseStateMissing)
	l.acceptance(noHook, event.CourseStatePending)
	l.agent("f1", "implementer")
	l.acceptance(gatedC1, event.CourseStatePending)
	l.done("f1").turnEnded()
	l.acceptance(noHook, event.CourseStateMissing)
	l.acceptance(unpushed, event.CourseStatePending)
	l.add(event.KindTurnStarted, event.TurnStarted{}).judged("a1", answered)
	l.acceptance(gatedC1, event.CourseStateDone)
}

// A merge keeps the stamp; merged without any check, the step goes. The cycle after the merge has none of its own,
// but one that builds a revision approved since.
func TestAcceptance_cycles(t *testing.T) {
	merge := func(l *log) *log {
		l.bash("p", "git push origin x", event.ToolStatusOk).saw(gatedC1)
		return l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	}
	if _, ok := stepOf(merge(reviewed(t)).f.Steps(gatedC1), event.CourseStepIdAcceptance); ok {
		t.Fatal("listed after a merge without a check")
	}
	l := merge(reviewed(t).judged("a1", answered))
	l.acceptance(gatedC1, event.CourseStateDone)
	l.agent("u2", "implementer")
	if _, ok := stepOf(l.f.Steps(nil), event.CourseStepIdAcceptance); ok || l.f.Acceptance() != nil {
		t.Fatal("listed in the round after the merge")
	}
	l = merge(reviewed(t).judged("a1", answered))
	l.owner("m2", &event.MessageSpec{SessionID: "r", Title: "t", Plan: specPlan, Revision: event.SpecRevisionApproved})
	l.acceptance(gatedC1, event.CourseStateDone)
	l.agent("u2", "implementer")
	l.acceptance(nil, event.CourseStatePending)
	if l.f.Acceptance() != nil {
		t.Fatal("the old cycle's result")
	}
}
