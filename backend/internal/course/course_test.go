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
	if _, ok := stepOf(steps, event.CourseStepIdMock); ok {
		t.Fatal("mock shown without a mock")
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

func TestMockSendsPlanBack(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	// Feedback, a second mock in another turn: round 2.
	l.turn = "t2"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w2", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w3", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 2)
	l.turn = "t3"
	l.proposed()
	// The plan sent back to the mock: a mock write in a turn of its own after the plan went out, round 3.
	l.turn = "t4"
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w4", Name: "Edit", Kind: event.ToolKindEdit, Path: "docs/ideas/mocks/x.html"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 3)
	l.approved()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 3)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
}

// The orchestrator checks a reworked plan before it proposes it: that check belongs to the new cycle.
func TestCheckBeforeANewProposalCounts(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	l.agent("pr1", "plan-reviewer").done("pr1").proposed()
	s := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	if s.At == nil {
		t.Fatal("check lost its time")
	}
	// One from before the approval does not, and keeps no time.
	l2 := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").done("u1").proposed()
	if s := want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStatePending, 1); s.At != nil {
		t.Fatalf("a reset check keeps its time %v", s.At)
	}
}

// A push runs the gate: running while the call runs, then passed at the push's end; a commit or rebase reads git
// again.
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
	// A HEAD pushed outside the session's calls passes with no time.
	l.saw([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}})
	if s := want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}}),
		event.CourseStepIdGate, event.CourseStateDone, 0); s.At != nil {
		t.Fatalf("gate at %v from an older push", s.At)
	}
	l.bash("r", "git rebase origin/master", event.ToolStatusOk)
	if !l.f.GitMoved() {
		t.Fatal("a rebase did not ask for git")
	}
	// Not a gate run: --no-verify, a dry run, a background push.
	for _, cmd := range []string{"git push --no-verify origin x", "git push -n origin x", "echo push"} {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: cmd, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
		if s := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0); s.State != event.CourseStateDone {
			t.Fatalf("%s: %s", cmd, s.State)
		}
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: cmd, Status: event.ToolStatusOk})
	}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "bg", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push origin x", Background: true})
	want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0)
}

func pushStart(l *log, id, cmd string) {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
}

// The push's end is the gate's time, also when git is read meanwhile, and stays running until git is read after it.
func TestGateTimeFromThePushRead(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	pushStart(l, "p", "git push origin x && gh pr create")
	l.saw(pushed) // the ref moved, the call still runs
	early := l.at.Add(time.Millisecond)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusOk})
	end := l.at
	old := []Git{{Repo: "o/r", Head: "c3", Pushed: "c2", Hook: true, Ahead: 1}}
	want(t, l.f.Steps(old), event.CourseStepIdGate, event.CourseStateRunning, 0) // read still due
	l.f.SawGit(old, early)                                                       // a read begun before the push ended uses up nothing
	want(t, l.f.Steps(old), event.CourseStepIdGate, event.CourseStateRunning, 0)
	l.saw(pushed)
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0); s.At == nil || !s.At.Equal(end) {
		t.Fatalf("gate at %v, want %v", s.At, end)
	}
	// A push that changes nothing lends its time to no later HEAD.
	pushStart(l, "q", "git push")
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "q", Status: event.ToolStatusOk})
	l.saw(pushed)
	later := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}}
	l.saw(later)
	if s := want(t, l.f.Steps(later), event.CourseStepIdGate, event.CourseStateDone, 0); s.At != nil {
		t.Fatalf("gate at %v from a no-op push", s.At)
	}
	// A failed read gives the push's read up; so does a restart (the replayed push was read long ago).
	for _, give := range []func(){l.f.GitUnread, l.f.Recovered} {
		pushStart(l, "r", "git push")
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "r", Status: event.ToolStatusOk})
		give()
		want(t, l.f.Steps(later), event.CourseStepIdGate, event.CourseStateDone, 0)
	}
}

// A push whose call never ends (a lost turn) runs no longer than its turn; with no hook there is no gate to run.
func TestGatePushEndsWithTurnOrNoHook(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	old := []Git{{Repo: "o/r", Head: "c3", Pushed: "c2", Hook: true, Ahead: 1}}
	pushStart(l, "p", "git push origin x")
	want(t, l.f.Steps(old), event.CourseStepIdGate, event.CourseStateRunning, 0)
	l.f.GitMoved()
	l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost})
	want(t, l.f.Steps(old), event.CourseStepIdGate, event.CourseStateStale, 0)
	if !l.f.GitMoved() {
		t.Fatal("a turn that ended mid-push did not ask for git")
	}
	pushStart(l, "h", "git push origin x")
	want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c3", Hook: false, Ahead: 1}}), event.CourseStepIdGate,
		event.CourseStateOff, 0)
}

func TestPushesAndRunsGit(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git push origin x":                             true,
		"cd w && git push -u origin x":                  true,
		"git push -fn origin x":                         false,
		"git push origin :old":                          false,
		"git push -d origin old":                        false,
		"git -c core.hooksPath=/dev/null push origin x": false,
		"git push --no-verify origin x":                 false,
	} {
		if got := pushes(cmd); got != want {
			t.Errorf("pushes(%q) = %v", cmd, got)
		}
	}
	for cmd, want := range map[string]bool{
		"git rebase origin/master": true,
		"env X=1 git commit -m x":  true,
		"cat .gitignore":           false,
		"git status --short":       false,
		"git -C w log --oneline":   false,
		"(git rebase --continue)":  true,
		"timeout 900 git push":     true,
		"go run github.com/a/b@v1": false,
	} {
		if got := runsGit(cmd); got != want {
			t.Errorf("runsGit(%q) = %v", cmd, got)
		}
	}
}

// A plan check still running when the reworked plan comes keeps its call; one open at the approval ends there.
func TestPlanCheckAcrossCycles(t *testing.T) {
	l := newLog(t).proposed().agent("pr0", "plan-reviewer").done("pr0").approved().agent("u1", "implementer").done("u1")
	l.agent("pr1", "plan-reviewer").proposed()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 0)
	l.done("pr1")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 0); s.Count != 1 {
		t.Fatalf("new plan's checks %d, want 1", s.Count)
	}

	l2 := newLog(t).proposed().agent("pr1", "plan-reviewer").approved()
	l2.done("pr1").agent("u1", "implementer").done("u1").proposed()
	want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStatePending, 0)
}

func TestNewPlanAfterUnitsOpensACycle(t *testing.T) {
	l := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings)
	l.proposed()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdPlanCheck, event.CourseStatePending, 1)
	want(t, steps, event.CourseStepIdUnits, event.CourseStatePending, 1)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStatePending, 1)
	l.approved().agent("u2", "implementer").done("u2").commit("c2")
	// The old cycle's review does not cover the new units.
	missing, _, _ := l.f.Check("gh pr merge 3", []Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}})
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 2)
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
	// An auto-merge will bring something the release before it lacks.
	l.bash("y2", "gh release create v1.2.1", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStateDone, 0)
	l.bash("m3", "gh pr merge 14 --auto --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
	l.proposed()
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
}

func TestReleasing(t *testing.T) {
	for cmd, want := range map[string]bool{
		"gh workflow run Release -f bump=patch":        true,
		"gh workflow run release.yaml":                 true,
		"gh workflow run CI":                           false,
		"gh release create v1.2.0 --generate-notes":    true,
		"gh release view v1.2.0":                       false,
		"git tag v1.2.0 && git push origin v1.2.0":     true,
		"git push origin refs/tags/v1.2.0":             true,
		"git push --follow-tags origin master":         false,
		"git push origin :refs/tags/v1.2.0":            false,
		"git push origin :v1.2.0":                      false,
		"git push -u origin v2.0-migration":            false,
		"git push origin HEAD:1.4-hotfix":              false,
		"gh workflow run -R o/r Release -f bump=patch": true,
		"gh workflow run release-drafter.yaml":         false,
		"gh release create v1 --draft":                 false,
		"goreleaser release --snapshot --clean":        false,
		"git push origin flow/x":                       false,
		"git push --dry-run --tags":                    false,
		"make release":                                 true,
		"make test":                                    false,
		"cd w && goreleaser release --clean":           true,
		"echo 'gh workflow run Release'":               false,
	} {
		if got := Releasing(cmd); got != want {
			t.Errorf("Releasing(%q) = %v", cmd, got)
		}
	}
}

// gh pr merge --auto is guarded like a merge but merges nothing yet.
func TestAutoMergeIsNotDone(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.bash("m", "gh pr merge 12 --auto --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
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
	l.bash("m1", "gh pr merge 5", event.ToolStatusOk)
	steps = l.f.Steps(pushed)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateOverridden, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateDone, 0)
	// The override holds for its commit only.
	l.commit("c4")
	if missing, _, _ := l.f.Check("gh pr merge 5", []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}}); len(missing) != 1 {
		t.Fatalf("override carried to a new commit: %v", missing)
	}
}

// A refusal the agent then mends (it runs the review) no longer waits for the owner.
func TestRefusalTakenBackOnceStamped(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	missing, head, _ := l.f.Check("gh pr merge 5", pushed)
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateRefused, 1)
	l.review("r", twoFindings)
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 1)
}

// Units in started sessions: nothing of the orchestrator's own is ahead, the refusal misses only the review. Once it
// ran, the merge no longer waits for the owner, and the untouched gate is no part of it.
func TestRefusalReadsWhatItMissed(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	idle := []Git{{Repo: "o/r", Head: "c0", Hook: true}}
	missing, head, _ := l.f.Check("gh pr merge 12", idle)
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 12", Missing: missing, Head: head})
	want(t, l.f.Steps(idle), event.CourseStepIdGate, event.CourseStatePending, 0)
	l.review("r", twoFindings)
	want(t, l.f.Steps(idle), event.CourseStepIdMerge, event.CourseStatePending, 0)

	// A gate the refusal missed shows as missing while it stays unpassed.
	l2 := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings)
	unpushed := []Git{{Repo: "o/r", Head: "c3", Hook: true, Ahead: 1}}
	missing, head, _ = l2.f.Check("gh pr merge 12", unpushed)
	l2.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 12", Missing: missing, Head: head})
	want(t, l2.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStateMissing, 0)
	want(t, l2.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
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
		// Two repositories, one with work: the untouched one neither gates nor blocks.
		{"one repo of two changed", []Git{{Head: "x0", Hook: true}, {Head: "c2", Pushed: "c2", Hook: true, Ahead: 2}},
			event.CourseStateDone, false},
		{"both changed, one not pushed", []Git{{Head: "x1", Hook: true, Ahead: 1}, {Head: "c2", Pushed: "c2", Hook: true, Ahead: 2}},
			event.CourseStatePending, true},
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
	// The review's commit comes from git once it is read.
	l.review("r1", twoFindings)
	l.saw(git)
	if r := want(t, l.f.Steps(git), event.CourseStepIdCodeReview, event.CourseStateDone, 1); r.Commit != "c1" {
		t.Fatalf("review commit %q", r.Commit)
	}
	// Nothing ahead of the base: nothing to review or gate.
	fresh := newLog(t).proposed().approved()
	if missing, _, _ := fresh.f.Check("gh pr merge 4", []Git{{Head: "b", Hook: true}}); len(missing) != 0 {
		t.Fatalf("nothing to merge, missing %v", missing)
	}
}

func TestSubagentCallsDoNotCount(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer")
	l.parent = "u1"
	l.agent("x", "implementer").bash("m", "gh pr merge 3", event.ToolStatusOk)
	l.parent = ""
	steps := l.f.Steps(nil)
	if u := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 1); u.Count != 1 {
		t.Fatalf("units %+v", u)
	}
	want(t, steps, event.CourseStepIdMerge, event.CourseStatePending, 0)
}

func TestReviewBeforeUnitsIgnored(t *testing.T) {
	l := newLog(t).proposed().approved().review("r0", twoFindings)
	// A unit after it: the review saw none of its work, and the unit is a unit, not a fix.
	l.agent("u1", "implementer")
	want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	if _, ok := stepOf(l.f.Steps(nil), event.CourseStepIdFixes); ok {
		t.Fatal("unit counted as a fix")
	}
}

// The orchestrator fixes something itself, no unit, and reviews it: the review counts.
func TestReviewWithoutUnits(t *testing.T) {
	l := newLog(t).proposed().approved().commit("c3").review("r", twoFindings)
	want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	if missing, _, _ := l.f.Check("gh pr merge 5", pushed); len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}
}

func TestMixedComposition(t *testing.T) {
	l := newLog(t).proposed()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"role": "plan-reviewer", "prompt": "check"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "r"})
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	for _, c := range []struct{ tool, session string }{{"c2", "a"}, {"c3", "b"}} {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: c.tool, Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
		l.add(event.KindChildStarted, event.ChildStarted{Session: c.session})
	}
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	// A waits for the owner, then ends; the plan reviewer's report and a peer's count for nothing: B still runs.
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeNeedsUser})
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	l.add(event.KindChildReported, event.ChildReported{Session: "r", Outcome: event.ReportOutcomeDone})
	l.add(event.KindChildReported, event.ChildReported{Session: "b", Outcome: event.ReportOutcomeDone, Peer: true})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	l.add(event.KindChildReported, event.ChildReported{Session: "b", Outcome: event.ReportOutcomeFailed})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	// Units ran in started sessions, whose worktrees this host does not read: a merge still needs the review.
	if missing, _, _ := l.f.Check("gh pr merge 12 --rebase", nil); !slices.Contains(missing, event.CourseStepIdCodeReview) {
		t.Fatalf("merge of a started session's work without review: missing %v", missing)
	}
}

// An implementer session that reported done gets its next unit by message: units run again until its next report.
// A message to one still running, to a plan reviewer or to a session of another cycle starts nothing.
func TestMessageRunsAnImplementerAgain(t *testing.T) {
	send := func(l *log, tool, session string, st event.ToolStatus) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__send_message",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": session, "text": "next unit"})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: st})
	}
	l := newLog(t).proposed()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"role": "plan-reviewer", "prompt": "check"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "r"})
	l.approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a"})
	send(l, "m0", "a", event.ToolStatusOk) // steers the running unit
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)

	send(l, "m1", "r", event.ToolStatusOk)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	send(l, "m3", "a", event.ToolStatusOk)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 2); s.Count != 2 {
		t.Fatalf("units count %d, want 2", s.Count)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeNeedsUser})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 2)
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 2)

	// A message that was not delivered runs nothing and counts nothing.
	send(l, "m2", "a", event.ToolStatusError)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 2); s.Count != 2 {
		t.Fatalf("units count %d after a failed message, want 2", s.Count)
	}

	// After the review a message is a fix; one not delivered leaves no fix behind.
	l.review("rv", twoFindings)
	send(l, "m6", "a", event.ToolStatusError)
	if _, ok := stepOf(l.f.Steps(nil), event.CourseStepIdFixes); ok {
		t.Fatalf("a fix shown for a message not delivered: %+v", l.f.Steps(nil))
	}
	want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	send(l, "m4", "a", event.ToolStatusOk)
	want(t, l.f.Steps(nil), event.CourseStepIdFixes, event.CourseStateRunning, 1)
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	want(t, l.f.Steps(nil), event.CourseStepIdFixes, event.CourseStateDone, 1)

	// A new plan opens a new cycle; the implementer takes its units by message too.
	l.proposed().approved()
	send(l, "m5", "a", event.ToolStatusOk)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 0)
}

// A wait's answer withdraws the sessions' reports: the answer itself ends the unit of one at rest, not of one that
// waits for the owner or still works.
func TestWaitAnswerEndsAUnit(t *testing.T) {
	wait := func(l *log, tool, out string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__wait_for_sessions",
			Kind: event.ToolKindMCP, Input: raw(map[string]any{"sessions": []string{"a"}})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
	}
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a"})
	wait(l, "w1", `a "Unit" status=working mode=auto`+"\nThe sessions are still working.")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	wait(l, "w2", `a "Unit" status=question mode=auto`)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
	wait(l, "w3", `a "Unit \"x\"" status=done mode=auto repos=o/r`+"\n  all done")
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)

	// The next unit by message, then its wait: the session is at rest again, the unit ends.
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m1", Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": "a", "text": "next"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusOk})
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 2)
	wait(l, "w4", `a "Unit" status=failed mode=auto`)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 2)
}

// Without git the head is the first worktree's last commit, the same on every call.
func TestHeadFollowsWorktreeOrder(t *testing.T) {
	l := newLog(t)
	l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b"})
	l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a"})
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/a", Head: "a1"})
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Head: "b1"})
	for range 20 {
		if h := l.f.Head(nil); h != "b1" {
			t.Fatalf("head %s, want b1", h)
		}
	}
}

// A re-review that fails leaves the first review's stamp.
func TestFailedReReviewKeepsTheStamp(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	first := want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "r2", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "medium"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "r2", Status: event.ToolStatusInterrupted})
	s := want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateDone, 2)
	if s.Count != first.Count || s.Level != first.Level {
		t.Fatalf("stamp changed: %+v, was %+v", s, first)
	}
	if missing, _, _ := l.f.Check("gh pr merge 5", pushed); len(missing) != 0 {
		t.Fatalf("missing %v after a failed re-review", missing)
	}
}

// A cut review output counts no findings and says so; a clean one counts 0.
func TestReviewCountOrCut(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "r", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "r", Status: event.ToolStatusOk, Output: "Result: [{\"summary\":", OutputTruncated: true})
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateDone, 1); !s.Cut || s.Count != 0 {
		t.Fatalf("cut output: %+v", s)
	}
}

// A push --no-verify to a feature branch is refused for its gate only and is no merge.
func TestNoVerifyBranchPushIsNoMerge(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/r", BaseRef: "origin/master"})
	cmd := "git push --no-verify -u origin feature"
	missing, head, merge := l.f.Check(cmd, pushed)
	if !merge || !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdGate}) {
		t.Fatalf("missing %v merge %v", missing, merge)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd, Missing: missing, Head: head})
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
}
