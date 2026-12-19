package course

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

func newSpecLog(t *testing.T) *log {
	l := newLog(t)
	l.f = NewSpec()
	l.f.Defaults = []string{"master"}
	return l
}

// send is a send_message call to session that was delivered.
func (l *log) send(tool, session string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__send_message", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"session": session, "text": "check again"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk})
}

// waited is a wait_for_sessions call whose answer tells session done with its last text answer.
func (l *log) waited(tool, session, answer string) *log {
	return l.waitedAt(tool, session, "done", answer)
}

// waitedAt is waited with the session at status.
func (l *log) waitedAt(tool, session, status, answer string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__wait_for_sessions", Kind: event.ToolKindMCP})
	out := session + " \"plan check\" status=" + status + " mode=plan review=plan-reviewer\n  " + answer
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
}

func (l *log) rejected() *log {
	return l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionRejected})
}

func ids(steps []event.CourseStep) []event.CourseStepId {
	var out []event.CourseStepId
	for _, s := range steps {
		out = append(out, s.ID)
	}
	return out
}

func wantIDs(t *testing.T, steps []event.CourseStep, want ...event.CourseStepId) {
	t.Helper()
	if got := ids(steps); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
}

// A spec session's course is mock, mock review, plan and plan check; nothing it runs after the approval shows a
// later step, and the guard asks for nothing.
func TestSpec_shape(t *testing.T) {
	l := newSpecLog(t)
	wantIDs(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStepIdPlanCheck)
	// The mock-writer's run is a mock round, whatever it writes; only its pages are listed.
	l.agent("m1", "mock-writer").edit("m1", "w1", "mocks/x.html", 1, 0).wrote("m1", "w2", "mocks/x.css")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l.done("m1").turnEnded()
	steps := l.f.Steps(nil)
	wantIDs(t, steps, event.CourseStepIdMock, event.CourseStepIdMockReview, event.CourseStepIdPlan,
		event.CourseStepIdPlanCheck)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	if m := l.f.Mocks(); len(m) != 1 || m[0].File != "mocks/x.html" || m[0].Round != 1 {
		t.Fatalf("mocks %+v", m)
	}

	l.session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0").proposed().approved()
	l.agent("u1", "implementer").wrote("u1", "w3", "a.go").done("u1").commit("c1").review("r1", twoFindings)
	l.bash("p1", "git push origin HEAD:master", event.ToolStatusOk).bash("m2", "gh pr merge 3 --rebase", event.ToolStatusOk)
	l.saw(pushed)
	steps = l.f.Steps(pushed)
	wantIDs(t, steps, event.CourseStepIdMock, event.CourseStepIdMockReview, event.CourseStepIdPlan,
		event.CourseStepIdPlanCheck)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	if l.f.Units() != nil || l.f.Passes() != nil || l.f.Pull() != nil || l.f.Earlier() != nil {
		t.Fatalf("units %+v passes %+v pull %+v earlier %+v", l.f.Units(), l.f.Passes(), l.f.Pull(), l.f.Earlier())
	}
	if slices.ContainsFunc(l.f.Spans(), func(s event.CourseSpan) bool { return !slices.Contains(specSteps, s.Step) }) {
		t.Fatalf("spans %+v", l.f.Spans())
	}
	if v := l.f.CheckIn("gh pr merge 3 --rebase", "", []Git{{Repo: "o/r", Head: "c9", Hook: true, Ahead: 1}}); len(v.Missing) != 0 {
		t.Fatalf("guard %+v", v)
	}
	if l.f.GitMoved() {
		t.Fatal("a spec session's course asks for git")
	}
}

// The session's own write of a mock asset counts as a mock round too.
func TestSpec_ownMockWrite(t *testing.T) {
	l := newSpecLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindWrite, Path: "m/x.svg"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	if l.f.Mocks() != nil {
		t.Fatalf("mocks %+v", l.f.Mocks())
	}
	l.turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 1)
}

// A spec session's approval is of its real, checked plan: a mock round after it, by the mock-writer or the session's
// own write, leaves the plan and its check as they were; a plan proposed after it opens the next cycle.
func TestSpec_mockAfterTheApproval(t *testing.T) {
	for _, own := range []bool{false, true} {
		l := newSpecLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0").
			proposed().approved()
		if own {
			l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindWrite,
				Path: "m/x.html"})
			l.turnEnded()
		} else {
			l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html").done("m1").turnEnded()
		}
		steps := l.f.Steps(nil)
		if p := want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1); p.Version != 1 {
			t.Fatalf("own %v: plan %+v", own, p)
		}
		if c := want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 1); c.Count != 1 || c.Read != 1 {
			t.Fatalf("own %v: check %+v", own, c)
		}
		want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
		want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
		wantSpans(t, l.f.Spans(),
			sp{event.CourseStepIdPlanCheck, 1, true},
			sp{event.CourseStepIdPlan, 5, true},
			sp{event.CourseStepIdMock, 7, true},
			sp{event.CourseStepIdMockReview, l.seq(), false})

		// The change after the approval is a new plan: the next cycle, the mock round since the approval its own.
		l.proposed()
		steps = l.f.Steps(nil)
		if p := want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2); p.Version != 1 {
			t.Fatalf("own %v: new plan %+v", own, p)
		}
		want(t, steps, event.CourseStepIdPlanCheck, event.CourseStatePending, 0)
		want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
		want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	}
}

// noLook fails when the owner's look at the mock has begun.
func noLook(t *testing.T, steps []event.CourseStep) {
	t.Helper()
	if s, ok := stepOf(steps, event.CourseStepIdMockReview); ok && s.State != event.CourseStatePending {
		t.Fatalf("mock review %+v, want none yet", s)
	}
}

// specReplay folds l's log again, as a restart does.
func specReplay(l *log) *Fold {
	f := NewSpec()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	return f
}

// A question in the mock's turn begins the owner's look; a mock written after its answer, in the same turn, is the
// next round.
func TestSpec_mockReviewWithAQuestion(t *testing.T) {
	l := newSpecLog(t)
	l.agent("m1", "mock-writer").edit("m1", "w1", "m/x.html", 1, 0).done("m1")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	l.add(event.KindQuestionAsked, event.QuestionAsked{RequestID: "r1", ToolID: "q1"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	// The next round changes only the style sheet: that is to be looked at too.
	l.agent("m2", "mock-writer").edit("m2", "w2", "m/x.css", 1, 0).done("m2")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 2)
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateDone, 1)
	l.add(event.KindQuestionAsked, event.QuestionAsked{RequestID: "r2", ToolID: "q2"})
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 2)
}

// A question after a run that wrote no page ends no round: there is nothing to look at, and the retry is the same round.
func TestSpec_questionWithNoMockPage(t *testing.T) {
	l := newSpecLog(t)
	l.agent("m1", "mock-writer").done("m1")
	l.add(event.KindQuestionAsked, event.QuestionAsked{RequestID: "r1", ToolID: "q1"})
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	noLook(t, l.f.Steps(nil))
	l.agent("m2", "mock-writer").edit("m2", "w2", "m/x.html", 1, 0).done("m2").turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateDone, 1)
}

// A page whose every write failed or never ended is listed while its run goes on, and gone with the run's end.
func TestSpec_mockPageNeverWritten(t *testing.T) {
	l := newSpecLog(t)
	l.agent("m1", "mock-writer").edit("m1", "w1", "m/x.html", 3, 0).wrote("m1", "w2", "m/failed.html")
	l.parent = "m1"
	l.ended("w2", event.ToolStatusError, 1)
	l.parent = ""
	l.wrote("m1", "w3", "m/cut.html")
	if m := l.f.Mocks(); len(m) != 3 || !m[2].Open {
		t.Fatalf("running: mocks %+v", m)
	}
	l.done("m1").turnEnded()
	if m := l.f.Mocks(); len(m) != 1 || m[0].File != "m/x.html" || m[0].Open {
		t.Fatalf("ended: mocks %+v", m)
	}
}

// The lead renders and links the mock after its mock-writer ended: the owner's look begins with the turn's end. The
// mock-writer runs of one turn are one round, each turn's runs the next.
func TestSpec_mockReviewWithTheTurn(t *testing.T) {
	l := newSpecLog(t)
	l.agent("m1", "mock-writer").edit("m1", "w1", "m/x.html", 1, 0).done("m1")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	noLook(t, l.f.Steps(nil))
	if r := specReplay(l); !reflect.DeepEqual(r.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(r.Spans(), l.f.Spans()) {
		t.Fatalf("replay steps %+v spans %+v, want %+v %+v", r.Steps(nil), r.Spans(), l.f.Steps(nil), l.f.Spans())
	}
	l.agent("m2", "mock-writer").edit("m2", "w2", "m/y.html", 1, 0).done("m2")
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	noLook(t, l.f.Steps(nil))
	l.turnEnded()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdMock, 1, true}, sp{event.CourseStepIdMockReview, 9, false})
	if m := l.f.Mocks(); len(m) != 2 || m[0].Round != 1 || m[1].Round != 1 {
		t.Fatalf("mocks %+v", m)
	}

	// The owner's change: the next turn's run is the next round, back from the look; built with that turn's end.
	l.turn = "t2"
	l.agent("m3", "mock-writer").wrote("m3", "w3", "m/x.html").done("m3")
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	l.turnEnded()
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true}, sp{event.CourseStepIdMockReview, 9, true},
		sp{event.CourseStepIdMock, 10, true}, sp{event.CourseStepIdMockReview, 13, false})

	r := specReplay(l)
	if !reflect.DeepEqual(r.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(r.Spans(), l.f.Spans()) {
		t.Fatalf("replay steps %+v spans %+v, want %+v %+v", r.Steps(nil), r.Spans(), l.f.Steps(nil), l.f.Spans())
	}
}

// A plan proposed in the mock's turn shows the mock with it: the look runs until the plan's approval, the turn's end
// begins no second one.
func TestSpec_mockWithThePlan(t *testing.T) {
	l := newSpecLog(t)
	l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html").done("m1").proposed()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 1)
	l.turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true}, sp{event.CourseStepIdMockReview, 4, false}, sp{event.CourseStepIdPlan, 4, false})
	l.turn = "t2"
	l.approved()
	steps = l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)

	// The owner saw the mock with the plan and rejected it: a further run in that turn is the next round, back from the
	// look, as the session's own write after a rejection is.
	for _, own := range []bool{false, true} {
		l = newSpecLog(t)
		mock := func(id string) {
			if own {
				l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Write", Kind: event.ToolKindWrite,
					Path: "m/x.html"})
				return
			}
			l.agent(id, "mock-writer").done(id)
		}
		mock("m1")
		l.proposed().add(event.KindPlanResolved, event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionRejected})
		mock("m2")
		steps = l.f.Steps(nil)
		want(t, steps, event.CourseStepIdMock, event.CourseStateRunning, 2)
		want(t, steps, event.CourseStepIdMockReview, event.CourseStateDone, 1)
		wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdMockReview, event.CourseStepIdMock, 1))
		l.turnEnded()
		steps = l.f.Steps(nil)
		want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 2)
		want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 2)
	}
}

// A turn that ends by interrupt or error ends the round too: the owner looks at what is there. A run whose end comes
// after its turn's (in the background) builds it at that end.
func TestSpec_mockTurnCutOff(t *testing.T) {
	for _, out := range []event.TurnOutcome{event.TurnOutcomeInterrupted, event.TurnOutcomeError} {
		l := newSpecLog(t)
		l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html")
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusInterrupted})
		want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
		l.add(event.KindTurnEnded, event.TurnEnded{Outcome: out})
		steps := l.f.Steps(nil)
		want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
		want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	}

	l := newSpecLog(t)
	l.agent("m1", "mock-writer").wrote("m1", "w1", "m/x.html").turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMock, event.CourseStateRunning, 1)
	noLook(t, l.f.Steps(nil))
	l.turn = "t2"
	l.done("m1")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdMock, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMockReview, event.CourseStateRunning, 1)
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdMock, 1, true}, sp{event.CourseStepIdMockReview, 4, false})
}

// An orchestrator's course does not know the mock-writer: its run changes nothing.
func TestSpec_mockWriterIsNoneOfAnOrchestrators(t *testing.T) {
	l := newLog(t).proposed().approved()
	before := l.f.Steps(nil)
	l.agent("m1", "mock-writer").wrote("m1", "w1", "mocks/x.html").done("m1")
	if got := l.f.Steps(nil); !reflect.DeepEqual(got, before) {
		t.Fatalf("steps %+v, want %+v", got, before)
	}
	if l.f.Mocks() != nil || l.f.Units() != nil {
		t.Fatalf("mocks %+v units %+v", l.f.Mocks(), l.f.Units())
	}
}

func TestPlanVersions(t *testing.T) {
	for name, l := range map[string]*log{"spec": newSpecLog(t), "orchestrator": newLog(t)} {
		l.proposed().rejected().proposed().rejected().proposed()
		if p := want(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStateRunning, 0); p.Version != 3 {
			t.Fatalf("%s: plan %+v", name, p)
		}
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStatePending, 0); c.Read != 0 {
			t.Fatalf("%s: read without a check %+v", name, c)
		}
		// The proposal after the approval opens a new cycle: version 1 again.
		l.approved().proposed()
		if p := want(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStateRunning, 0); p.Version != 1 {
			t.Fatalf("%s: plan of the new cycle %+v", name, p)
		}
	}
}

// A check runs before the proposal it belongs to; a second pass through the same review session while a plan waits
// reads the re-proposal that works its objections in.
func TestSpec_checkReadsTheVersionAfterIt(t *testing.T) {
	l := newSpecLog(t).session("c1", "rv1", "plan-reviewer")
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1); c.Read != 1 {
		t.Fatalf("check before any plan %+v", c)
	}
	l.waited("w1", "rv1", "OBJECTIONS: 1\n  1. a → b → c")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	l.proposed()
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1); c.Read != 1 {
		t.Fatalf("check of plan 1 %+v", c)
	}
	l.rejected().proposed().rejected().proposed()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateStale, 1)

	// v3 waits: a further pass through the same session reads it until v4 follows.
	l.send("s1", "rv1")
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2); c.Read != 3 || c.Count != 2 {
		t.Fatalf("second pass %+v", c)
	}
	l.waited("w2", "rv1", "OBJECTIONS: 1\n  1. d → e → f")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
	l.rejected().proposed()
	steps := l.f.Steps(nil)
	if c := want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 2); c.Read != 4 || c.Count != 2 {
		t.Fatalf("second pass after v4 %+v", c)
	}
	if p := want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 0); p.Version != 4 {
		t.Fatalf("plan %+v", p)
	}
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
	wantObj := []event.CourseObjection{{Claim: "a", Why: "b", Change: "c", Pass: 1}, {Claim: "d", Why: "e", Change: "f", Pass: 2}}
	if got := l.f.Objections(); !reflect.DeepEqual(got, wantObj) {
		t.Fatalf("objections %+v, want %+v", got, wantObj)
	}
}

// A revision after the check with none before it leaves the check stale; a further pass clears it.
func TestSpec_staleCheck(t *testing.T) {
	for _, reproposed := range []bool{false, true} {
		l := newSpecLog(t).proposed().rejected().proposed().rejected().session("c1", "rv1", "plan-reviewer").
			waited("w1", "rv1", "OBJECTIONS: 0").proposed()
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1); c.Read != 3 {
			t.Fatalf("check %+v", c)
		}
		l.rejected().proposed()
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateStale, 1); c.Read != 3 {
			t.Fatalf("stale check %+v", c)
		}
		l.send("s1", "rv1").waited("w2", "rv1", "OBJECTIONS: 0")
		read := 4
		if reproposed {
			l.rejected().proposed()
			read = 5
		}
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2); c.Read != read || c.Count != 2 {
			t.Fatalf("re-proposed %v: check %+v", reproposed, c)
		}
	}
}

// reviewerRefused is a create_session call for a plan reviewer that the server refused: no session started.
func (l *log) reviewerRefused(tool string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusError,
		Output: "too_many_sessions"})
}

// sendFailed is a send_message call to session that was not delivered.
func (l *log) sendFailed(tool, session string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__send_message", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"session": session, "text": "check again"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusError, Output: "archived"})
}

// A call to a review session that did not end ok asked for no pass: a refused second reviewer, a message not
// delivered leave the check, its spans, its ways back and the answers due as they were.
func TestSpec_failedReviewerCallCountsNoPass(t *testing.T) {
	l := newSpecLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 1\n  1. a → b → c").
		proposed()
	before, spans, objections := l.f.Steps(nil), l.f.Spans(), l.f.Objections()
	l.reviewerRefused("c2")
	if got := l.f.Steps(nil); !reflect.DeepEqual(got, before) {
		t.Fatalf("after a refused create: steps %+v, want %+v", got, before)
	}
	if !reflect.DeepEqual(l.f.Spans(), spans) || !reflect.DeepEqual(l.f.Objections(), objections) || l.f.Backs(nil) != nil {
		t.Fatalf("after a refused create: spans %+v objections %+v backs %+v", l.f.Spans(), l.f.Objections(), l.f.Backs(nil))
	}
	l.sendFailed("s1", "rv1")
	if got := l.f.Steps(nil); !reflect.DeepEqual(got, before) {
		t.Fatalf("after an undelivered message: steps %+v, want %+v", got, before)
	}
	if !reflect.DeepEqual(l.f.Spans(), spans) || l.f.Backs(nil) != nil || len(l.f.rv.sessions) != 0 {
		t.Fatalf("after an undelivered message: spans %+v backs %+v due %+v", l.f.Spans(), l.f.Backs(nil), l.f.rv.sessions)
	}

	// The message that goes out is the second pass, and its answer ends it.
	l.send("s2", "rv1")
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2); c.Count != 2 {
		t.Fatalf("second pass %+v", c)
	}
	l.waited("w2", "rv1", "OBJECTIONS: 0")
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2); c.Count != 2 {
		t.Fatalf("second pass answered %+v", c)
	}
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A plan proposed after the owner's "check again" (a rejection, a message to the reviewer, its answer) is a pass of the
// plan's own: the UI files a timeline item under the latest span at or before it, so v3 must not land in the check's.
func TestSpec_planAfterCheckAgainIsItsOwnPass(t *testing.T) {
	l := newSpecLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0") // seq 1-4
	l.proposed().rejected().proposed().rejected()                                                 // v1 seq 5, v2 seq 7
	l.send("s1", "rv1").waited("w2", "rv1", "OBJECTIONS: 0")                                      // seq 9-12
	l.proposed()                                                                                  // v3 seq 13
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlanCheck, 1, true},
		sp{event.CourseStepIdPlan, 5, true},
		sp{event.CourseStepIdPlanCheck, 9, true},
		sp{event.CourseStepIdPlan, 13, false})
	spans := l.f.Spans()
	ts := func(seq int) time.Time { return l.events[seq-1].TS }
	if s := spans[0]; !s.At.Equal(ts(1)) || !s.End.Equal(ts(4)) {
		t.Fatalf("first check %+v", s)
	}
	// The first plan pass holds v1 and v2 and ends where the second check began.
	if s := spans[1]; !s.At.Equal(ts(5)) || !s.End.Equal(ts(9)) {
		t.Fatalf("first plan pass %+v", s)
	}
	if s := spans[2]; !s.At.Equal(ts(9)) || !s.End.Equal(ts(12)) {
		t.Fatalf("second check %+v", s)
	}
	if s := spans[3]; !s.At.Equal(ts(13)) || !s.At.After(spans[2].At) {
		t.Fatalf("second plan pass %+v", s)
	}
	if p := want(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStateRunning, 2); p.Version != 3 {
		t.Fatalf("plan %+v", p)
	}
	if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2); c.Read != 3 {
		t.Fatalf("check %+v", c)
	}
	// A plain revision with no check between stays in its pass.
	l.rejected().proposed()
	if n := len(l.f.Spans()); n != 4 {
		t.Fatalf("spans %+v", l.f.Spans())
	}
}

// Only a review session done with a readable OBJECTIONS: block reviewed the plan: a failed or idle one, or an answer
// without the block, ends the pass missing; the next pass through the session is a retry, no way back.
func TestSpec_unreadCheckIsMissing(t *testing.T) {
	for name, wait := range map[string][2]string{
		"failed":     {"failed", "provider error"},
		"idle":       {"idle", "OBJECTIONS: 0"},
		"unreadable": {"done", "looks fine to me"},
	} {
		l := newSpecLog(t).session("c1", "rv1", "plan-reviewer").waitedAt("w1", "rv1", wait[0], wait[1]).proposed()
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateMissing, 1); c.Count != 1 {
			t.Fatalf("%s: check %+v", name, c)
		}
		wantSpans(t, l.f.Spans(), sp{event.CourseStepIdPlanCheck, 1, true}, sp{event.CourseStepIdPlan, 5, false})
		// The owner's approval of the unread plan does not make it reviewed.
		l2 := newSpecLog(t).session("c1", "rv1", "plan-reviewer").waitedAt("w1", "rv1", wait[0], wait[1]).proposed().approved()
		want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateMissing, 1)

		l.send("s1", "rv1").waited("w2", "rv1", "OBJECTIONS: 0")
		if c := want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2); c.Count != 2 {
			t.Fatalf("%s: retried check %+v", name, c)
		}
		if b := l.f.Backs(nil); b != nil {
			t.Fatalf("%s: backs %+v", name, b)
		}
	}
}

// An orchestrator does not check twice: a proposal after its check leaves the check as it was.
func TestOrchestrator_proposalAfterTheCheckIsNotStale(t *testing.T) {
	l := newLog(t).checked("pr1", "OBJECTIONS: 0").proposed().rejected().proposed()
	steps := l.f.Steps(nil)
	if c := want(t, steps, event.CourseStepIdPlanCheck, event.CourseStateDone, 1); c.Read != 1 {
		t.Fatalf("check %+v", c)
	}
	if p := want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 1); p.Version != 2 {
		t.Fatalf("plan %+v", p)
	}
	// Its review session's answer ends the check before the plan is proposed; the proposal leaves it as it was.
	l2 := newLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0")
	want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	l2.proposed().rejected().proposed()
	if c := want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1); c.Read != 1 {
		t.Fatalf("check %+v", c)
	}
}

// An orchestrator's review session ends its check pass with its answer: the pass's span ends there, before the
// plan's begins.
func TestOrchestrator_reviewSessionAnswerEndsTheCheck(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0").proposed()
	var check, plan *event.CourseSpan
	for _, sp := range l.f.Spans() {
		switch sp.Step {
		case event.CourseStepIdPlanCheck:
			check = &sp
		case event.CourseStepIdPlan:
			plan = &sp
		}
	}
	if check == nil || plan == nil || check.End == nil || check.Seq >= plan.Seq {
		t.Fatalf("check %+v plan %+v", check, plan)
	}
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
}

// An answer Flow cannot read leaves the plan unreviewed: missing, and the retry is no way back.
func TestOrchestrator_unreadableAnswerIsMissing(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").waitedAt("w1", "rv1", "failed", "no answer")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateMissing, 1)
	l.session("c2", "rv2", "plan-reviewer").waited("w2", "rv2", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
	wantBacks(t, l.f.Backs(nil))
}

// A further pass of the same review session after a done one went back from the check.
func TestOrchestrator_furtherPassGoesBack(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0").
		send("m1", "rv1").waited("w2", "rv1", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
	wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan, 1))
}

// A hung reviewer the orchestrator ends before a new one checks again is waited for no more: the new one's answer
// ends the check.
func TestOrchestrator_endedReviewerIsNotWaitedFor(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "e1", Name: "mcp__flow__end_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"session": "rv1"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "e1", Status: event.ToolStatusOk})
	l.session("c2", "rv2", "plan-reviewer").waited("w1", "rv2", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	// An end_session call that failed ended nothing: the reviewer is still waited for.
	l2 := newLog(t).session("c1", "rv1", "plan-reviewer")
	l2.add(event.KindToolStarted, event.ToolStarted{ToolID: "e1", Name: "mcp__flow__end_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"session": "rv1"})})
	l2.add(event.KindToolFinished, event.ToolFinished{ToolID: "e1", Status: event.ToolStatusError})
	l2.session("c2", "rv2", "plan-reviewer").waited("w1", "rv2", "OBJECTIONS: 0")
	want(t, l2.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
}

// A reviewer create of an earlier pass whose child.started never came holds no later pass open.
func TestOrchestrator_lostChildHoldsNoLaterPass(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c2", Status: event.ToolStatusOk})
	l.send("m1", "rv1").waited("w2", "rv1", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
}

// A reviewer whose create_session has no child.started yet holds the pass open: another's answer does not end it,
// its own does.
func TestOrchestrator_reviewerStillStartingHoldsTheCheck(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").waited("w1", "rv1", "OBJECTIONS: 0").send("m1", "rv1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	l.waited("w2", "rv1", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2)
	l.add(event.KindChildStarted, event.ChildStarted{Session: "rv2"})
	l.waited("w3", "rv2", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
}

// A reviewer the fold still waits for keeps the pass running: the approval ends it, as for a check whose answer
// never came.
func TestOrchestrator_unansweredReviewerEndsWithTheApproval(t *testing.T) {
	l := newLog(t).session("c1", "rv1", "plan-reviewer").session("c2", "rv2", "plan-reviewer").
		waited("w1", "rv2", "OBJECTIONS: 0").proposed()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
}

// planVersionOf is the plan step's version in steps, 0 without one.
func planVersionOf(steps []event.CourseStep) int {
	for _, s := range steps {
		if s.ID == event.CourseStepIdPlan {
			return s.Version
		}
	}
	return 0
}

// A revision spec session's first message carries the spec in force (revision base): its first proposal continues
// that spec's numbering. Any other first message, and the base on a later message, number from 1.
func TestSpec_revisionContinuesTheVersion(t *testing.T) {
	msg := func(rev event.SpecRevision) event.UserMessage {
		return event.UserMessage{MessageID: "m", Text: "change it", Origin: event.MessageOriginUser,
			Spec: &event.MessageSpec{SessionID: "s0", Title: "t", Version: 3, Plan: "p", Revision: rev}}
	}
	l := newSpecLog(t).add(event.KindMessageUser, msg(event.SpecRevisionBase)).proposed()
	if v := planVersionOf(l.f.Steps(nil)); v != 4 {
		t.Errorf("revision: version %d, want 4", v)
	}
	l = newSpecLog(t).add(event.KindMessageUser, msg("")).proposed()
	if v := planVersionOf(l.f.Steps(nil)); v != 1 {
		t.Errorf("no revision: version %d, want 1", v)
	}
	l = newSpecLog(t).proposed().add(event.KindMessageUser, msg(event.SpecRevisionBase)).proposed()
	if v := planVersionOf(l.f.Steps(nil)); v != 2 {
		t.Errorf("base after a proposal: version %d, want 2", v)
	}
}
