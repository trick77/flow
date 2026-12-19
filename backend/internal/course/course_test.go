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
	if v := l.f.CheckIn("gh pr merge 812 --rebase", "", pushed); !v.Merge || len(v.Missing) != 0 || v.Head != "c3" {
		t.Fatalf("check: %v %s %v", v.Missing, v.Head, v.Merge)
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

// A gate the merge passed keeps its pass where git can no longer tell it: the merged branch's remote-tracking ref
// deleted after a rebase merge, the SHA rewritten.
func TestGateKeptAfterMerge(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	end := l.at
	l.saw(pushed)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	for _, c := range []struct {
		name string
		git  []Git
	}{
		{"the ref gone", []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 0}}},
		{"still ahead of the base", []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}},
		{"not read", nil},
	} {
		s := want(t, l.f.Steps(c.git), event.CourseStepIdGate, event.CourseStateDone, 1)
		if s.Commit != "c3" || s.At == nil || !s.At.Equal(end) {
			t.Fatalf("%s: gate %+v, want c3 at %v", c.name, s, end)
		}
	}
	// A commit after the merge is not through the gate, and a pushed ref again says stale as ever.
	s := want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c4", Pushed: "", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStatePending, 1)
	if s.Commit != "" || s.At != nil {
		t.Fatalf("a commit after the merge: gate %+v", s)
	}
	if s := want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c4", Pushed: "c3", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStateStale, 1); s.Commit != "c3" {
		t.Fatalf("pushed at the old commit: gate %+v", s)
	}
}

// A merge with no push before it keeps nothing: the gate git watched with a pending pass reads git as ever after it.
func TestGateNotKeptFromAPendingPass(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	unpushed := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}
	l.saw(unpushed)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	s := want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStatePending, 1)
	if s.Commit != "" || s.At != nil {
		t.Fatalf("gate %+v", s)
	}
}

// A gate that was off at the merge stays off after it.
func TestGateOffKeptAfterMerge(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	off := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Ahead: 1}} // no pre-push hook
	l.saw(off)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(nil), event.CourseStepIdGate, event.CourseStateOff, 1)
	want(t, l.f.Steps(off), event.CourseStepIdGate, event.CourseStateOff, 1)
}

// Git reads are not in the log: a replay keeps the gate done on the log's last head when a push call ended ok before
// the merge, at that push's end.
func TestGateKeptAfterAReplay(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	end := l.at
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	for name, fold := range map[string]*Fold{"the log alone": l.f, "a replay": f} {
		s := want(t, fold.Steps(nil), event.CourseStepIdGate, event.CourseStateDone, 1)
		if s.Commit != "c3" || s.At == nil || !s.At.Equal(end) {
			t.Fatalf("%s: gate %+v, want c3 at %v", name, s, end)
		}
	}
}

// The incident: rebased, pushed and merged in one turn, whose commits are logged at its end. A replay took the log's
// head before the rebase for the gated commit, so the stamp was gone once the merged branch's ref was. The gate's own
// record names the commit: the run that passed inside the push call, in any repository of the session.
func TestGateKeptAfterAReplayOfARebase(t *testing.T) {
	const pr = "gh pr merge 5 --rebase"
	for _, c := range []struct {
		name, repo, dir, merge string
		ran                    string // the commit the gate passed on
		late                   bool   // the run ended after the push: none of its own
		want                   event.CourseState
	}{
		{"the first repository", "o/a", "/w/s/a", pr, "new", false, event.CourseStateDone},
		{"another repository", "o/b", "/w/s/b", pr, "new", false, event.CourseStateDone},
		{"a default push", "o/a", "/w/s/a", "git push origin HEAD:master", "new", false, event.CourseStateDone},
		{"a commit after the push", "o/a", "/w/s/a", pr, "mid", false, event.CourseStatePending},
		{"a check by hand after the push", "o/a", "/w/s/a", pr, "new", true, event.CourseStatePending},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings).
				add(event.KindCommitsAdded, event.CommitsAdded{Repo: c.repo, Count: 1, Ahead: 1, Head: "old"}).
				bashIn("p", "git push --force-with-lease origin HEAD", c.dir, event.ToolStatusOk)
			end := l.at
			l.bashIn("m", c.merge, c.dir, event.ToolStatusOk)
			if c.merge != pr {
				end = l.at // the merge is the push
			}
			run := event.CheckRan{Repo: c.repo, Head: c.ran, Started: end.Add(-500 * time.Millisecond),
				Ended: end.Add(-100 * time.Millisecond), Result: event.CheckResultPass, Steps: []event.CheckStep{}}
			beside := run // a check by hand on another commit while the push ran
			beside.Head = "beside"
			if c.late {
				run.Ended = end.Add(time.Millisecond)
			}
			l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: c.repo, Count: 1, Ahead: 1, Head: "new"}).
				add(event.KindCheckRan, beside).add(event.KindCheckRan, run).add(event.KindCheckRan, beside)
			f := New()
			f.Defaults = []string{"master"}
			for _, e := range l.events {
				f.Apply(e)
			}
			f.Recovered()
			git := []Git{{Repo: c.repo, Head: "new", Hook: true, Ahead: 1}}
			f.SawGit(git, l.at.Add(time.Millisecond))
			repo := c.repo
			if f.otherOf(repo) == nil && len(f.others) == 0 {
				repo = "" // the only repository of the cycle goes unnamed
			}
			s := repoStep(t, f.Steps(git), event.CourseStepIdGate, repo)
			if s.State != c.want {
				t.Fatalf("gate %+v, want %s", s, c.want)
			}
			if c.want == event.CourseStateDone && (s.Commit != "new" || s.At == nil || !s.At.Equal(end)) {
				t.Fatalf("gate %+v, want new at %v", s, end)
			}
		})
	}
}

// The kept gate is bound to the commit it passed on: a replay takes it from the log's last head. A HEAD moved on is
// not through it (pending), and a worktree without the gate's hook leaves the gate to git's own `off`.
func TestGateKeptBindsToItsCommit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	s := want(t, f.Steps([]Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStateDone, 1)
	if s.Commit != "c3" {
		t.Fatalf("gate %+v", s)
	}
	s = want(t, f.Steps([]Git{{Repo: "o/r", Head: "c4", Pushed: "", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStatePending, 1)
	if s.Commit != "" || s.At != nil {
		t.Fatalf("a commit after the merge: gate %+v", s)
	}
	want(t, f.Steps([]Git{{Repo: "o/r", Head: "c3", Hook: false, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStateOff, 1)
}

// A kept gate the log gave no commit binds to the HEAD of the first git read after it, and from then on holds for
// that HEAD alone.
func TestGateKeptBindsToTheNextRead(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	bound := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}
	f.SawGit(bound, l.at.Add(time.Millisecond))
	if s := want(t, f.Steps(bound), event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" {
		t.Fatalf("gate %+v, want c3", s)
	}
	want(t, f.Steps([]Git{{Repo: "o/r", Head: "c4", Pushed: "", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStatePending, 1)
}

// A default-branch push that skipped the gate keeps no pass of its own: it ran none. One that ran it keeps done at
// its end.
func TestGateOfAGateSkippingDefaultPush(t *testing.T) {
	unpushed := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}
	for _, c := range []struct {
		name string
		cmd  string
		kept bool
	}{
		{"no verify", "git push --no-verify origin HEAD:master", false},
		{"a dry run", "git push --dry-run origin HEAD:master", false},
		{"the gate ran", "git push origin HEAD:master", true},
	} {
		l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
		l.saw(unpushed)
		l.bash("m", c.cmd, event.ToolStatusOk)
		end := l.at
		l.saw(unpushed)
		if !c.kept {
			s := want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStatePending, 1)
			if s.Commit != "" || s.At != nil {
				t.Fatalf("%s: gate %+v, want no pass", c.name, s)
			}
			continue
		}
		s := want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStateDone, 1)
		if s.Commit != "c3" || s.At == nil || !s.At.Equal(end) {
			t.Fatalf("%s: gate %+v, want c3 at %v", c.name, s, end)
		}
	}
}

// A default-branch push in a repository with a gate but no hook ran nothing: the owner's override let it through,
// and the gate after it stays missing, with no commit and no time of a pass.
func TestGateMissingKeptAfterAnOverriddenDefaultPush(t *testing.T) {
	hookless := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Gated: true, Ahead: 1}}
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.saw(hookless)
	cmd := "git push origin HEAD:master"
	v := l.f.CheckIn(cmd, "", hookless)
	missing, head := v.Missing, v.Head
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdGate}) {
		t.Fatalf("missing %v", missing)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd, Missing: missing, Head: head})
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: head})
	l.bash("m", cmd, event.ToolStatusOk)
	l.saw(hookless)
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	for _, c := range []struct {
		name string
		git  []Git
	}{
		{"not read", nil},
		{"nothing ahead", []Git{{Repo: "o/r", Head: "c3", Pushed: "", Gated: true, Ahead: 0}}},
		{"still ahead", hookless},
	} {
		s := want(t, l.f.Steps(c.git), event.CourseStepIdGate, event.CourseStateMissing, 1)
		if s.Commit != "" || s.At != nil {
			t.Fatalf("%s: gate %+v, want no pass", c.name, s)
		}
	}
}

// The kept gate follows the last push: a commit after it, or a push call that ends in error, takes the pass back.
// A replay then keeps nothing, not the old push's end, and neither does the Earlier entry it closes.
func TestGateNotKeptFromAnOldPush(t *testing.T) {
	for _, c := range []struct {
		name string
		tail func(l *log)
	}{
		{"a commit after the push", func(l *log) { l.commit("c3") }},
		{"a push that ends in error", func(l *log) {
			l.bash("p2", "git push origin x", event.ToolStatusError)
		}},
		{"both", func(l *log) {
			l.commit("c3").bash("p2", "git push origin x", event.ToolStatusError)
		}},
	} {
		l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c2").review("r", twoFindings).
			bash("p", "git push origin x", event.ToolStatusOk)
		c.tail(l)
		l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
		f := New()
		f.Defaults = []string{"master"}
		for _, e := range l.events {
			f.Apply(e)
		}
		f.Recovered()
		if s := want(t, f.Steps(nil), event.CourseStepIdGate, event.CourseStatePending, 1); s.At != nil {
			t.Fatalf("%s: gate %+v, want no pass of the old push", c.name, s)
		}
		l.agent("u2", "implementer") // the cycle closes into Earlier
		f.Apply(l.events[len(l.events)-1])
		e := f.Earlier()
		if len(e) != 1 {
			t.Fatalf("%s: earlier %+v", c.name, e)
		}
		if s := want(t, e[0].Steps, event.CourseStepIdGate, event.CourseStatePending, 0); s.At != nil {
			t.Fatalf("%s: earlier gate %+v", c.name, s)
		}
	}
}

// The kept gate carries the time of the gate's own pass on its commit (SawGit), zero included: a HEAD an implementer
// pushed itself has none, and no other push's end stands in for it.
func TestGateKeptWithoutAnotherPushsTime(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c2").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk) // the orchestrator's push of c2
	l.saw([]Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}})
	l.commit("c3") // the implementer pushed c3 itself: no push call of this session
	l.saw([]Git{{Repo: "o/r", Head: "c3", Pushed: "c3", Hook: true, Ahead: 1}})
	if s := want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c3", Pushed: "c3", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" || s.At != nil {
		t.Fatalf("before the merge: gate %+v, want c3 without a time", s)
	}
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	if s := want(t, l.f.Steps([]Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}}),
		event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" || s.At != nil {
		t.Fatalf("gate %+v, want c3 without a time", s)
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
	missing := l.f.CheckIn("gh pr merge 3", "", []Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}}).Missing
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
	v := l.f.CheckIn("gh pr merge 5", "", pushed)
	missing, head := v.Missing, v.Head
	if !slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) || head != "c3" {
		t.Fatalf("missing %v head %s", missing, head)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Missing: missing, Head: head})
	steps := l.f.Steps(pushed)
	want(t, steps, event.CourseStepIdCodeReview, event.CourseStateMissing, 0)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateRefused, 1)
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateOverridden, 0)
	if v := l.f.CheckIn("gh pr merge 5", "", pushed); len(v.Missing) != 0 {
		t.Fatalf("override not taken: %v", v.Missing)
	}
	// The override holds for its commit only.
	l.commit("c4")
	if v := l.f.CheckIn("gh pr merge 5", "", []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}}); len(v.Missing) != 1 {
		t.Fatalf("override carried to a new commit: %v", v.Missing)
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
		{"no pre-push hook, gated", []Git{{Head: "c2", Ahead: 1, Gated: true}}, event.CourseStateMissing, true},
		{"a hook in one, a gate without one in the other", []Git{{Repo: "o/a", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1},
			{Repo: "o/b", Head: "c3", Pushed: "c3", Gated: true, Ahead: 1}}, event.CourseStateMissing, true},
		{"a hook in one, neither hook nor gate in the other", []Git{{Repo: "o/a", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1},
			{Repo: "o/b", Head: "c3", Pushed: "c3", Ahead: 1}}, event.CourseStateDone, false},
		{"one repo of two changed", []Git{{Head: "x0", Hook: true}, {Head: "c2", Pushed: "c2", Hook: true, Ahead: 2}},
			event.CourseStateDone, false},
	}
	for _, c := range cases {
		want(t, l.f.Steps(c.git), event.CourseStepIdGate, c.state, 0)
		missing := l.f.CheckIn("gh pr merge 1", "", c.git).Missing
		if got := slices.Contains(missing, event.CourseStepIdGate); got != c.miss {
			t.Errorf("%s: gate missing %v, want %v", c.name, got, c.miss)
		}
	}
	missing := l.f.CheckIn("git push --no-verify origin x", "", pushed).Missing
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
	v := l.f.CheckIn("gh pr merge 4", "", git)
	missing, head := v.Missing, v.Head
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
	if v := l.f.CheckIn("gh pr merge 12 --rebase", "", nil); !slices.Contains(v.Missing, event.CourseStepIdCodeReview) {
		t.Fatalf("merge of a started session's work without review: missing %v", v.Missing)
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
