package course

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// sp is a span as the tests read it: its step, the seq that began it, whether it ended.
type sp struct {
	step  event.CourseStepId
	seq   int
	ended bool
}

func wantSpans(t *testing.T, got []event.CourseSpan, want ...sp) {
	t.Helper()
	read := make([]sp, len(got))
	for i, s := range got {
		read[i] = sp{s.Step, s.Seq, s.End != nil}
	}
	if !reflect.DeepEqual(read, want) && (len(read) != 0 || len(want) != 0) {
		t.Fatalf("spans %+v, want %+v", read, want)
	}
}

// seq is the seq of the last event logged.
func (l *log) seq() int { return len(l.events) }

func TestSpans_fullCourse(t *testing.T) {
	l := newLog(t).proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").done("u1").commit("c1")
	l.review("r1", twoFindings)
	l.agent("f1", "implementer").done("f1").commit("c3").
		bash("p", "git push origin x", event.ToolStatusOk).
		bash("m", "gh pr merge 812 --rebase", event.ToolStatusOk).
		bash("y", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdPlanCheck, 2, true},
		sp{event.CourseStepIdUnits, 5, true},
		sp{event.CourseStepIdCodeReview, 8, true},
		sp{event.CourseStepIdFixes, 10, true},
		sp{event.CourseStepIdGate, 13, true},
		sp{event.CourseStepIdMerge, 15, true},
		sp{event.CourseStepIdRelease, 17, true})
	spans := l.f.Spans()
	if p := spans[0]; !p.At.Equal(l.events[0].TS) || !p.End.Equal(l.events[3].TS) {
		t.Fatalf("plan span %+v", p)
	}
	// A merge and a release run from their command's start to its end.
	for _, i := range []int{6, 7} {
		if s := spans[i]; !s.At.Equal(l.events[s.Seq-1].TS) || !s.End.After(s.At) || !s.End.Equal(l.events[s.Seq].TS) {
			t.Fatalf("%s span %+v", s.Step, s)
		}
	}
}

// The plan's span begins with the call that proposed it, not with the proposal it logged later.
func TestSpans_planFromItsCall(t *testing.T) {
	l := newLog(t).agent("pr1", "plan-reviewer").done("pr1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "x1", Name: "ExitPlanMode", Kind: event.ToolKindPlan})
	call := l.seq()
	l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "p1", ToolID: "x1", Plan: "x"}).approved().done("x1")
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlanCheck, 1, true},
		sp{event.CourseStepIdPlan, call, true})
	if p := l.f.Spans()[1]; !p.At.Equal(l.events[call-1].TS) || !p.End.After(p.At) {
		t.Fatalf("plan span %+v, want from the call's start %v", p, l.events[call-1].TS)
	}
	// A proposal whose call the fold never saw begins where it was logged.
	l = newLog(t).proposed()
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdPlan, 1, false})
}

// A refused merge whose call was logged before the refusal spans from that call.
func TestSpans_refusalFromItsCall(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 3"})
	call := l.seq()
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 3",
		Missing: []event.CourseStepId{event.CourseStepIdCodeReview}})
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdMerge, call, true})
}

// The starts the fold keeps are bounded: a call that never ended is forgotten, and its pass begins at its end.
func TestSpans_startsBounded(t *testing.T) {
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 3"})
	for i := range maxStarts {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: fmt.Sprintf("r%d", i), Name: "Read", Kind: event.ToolKindRead})
	}
	if len(l.f.starts) != maxStarts {
		t.Fatalf("%d starts kept, want %d", len(l.f.starts), maxStarts)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdMerge, l.seq(), true})
	if len(l.f.starts) != maxStarts {
		t.Fatalf("%d starts kept after an unknown call's end", len(l.f.starts))
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "r0", Status: event.ToolStatusOk})
	if len(l.f.starts) != maxStarts-1 {
		t.Fatalf("%d starts kept, want an ended call forgotten", len(l.f.starts))
	}
}

func TestSpans_reviewAgainAfterFixes(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1")
	first := l.seq() + 1
	l.review("r1", twoFindings)
	l.agent("f1", "implementer").done("f1").commit("c2")
	second := l.seq() + 1
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "r2", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "medium"})})
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdCodeReview, first, true},
		sp{event.CourseStepIdFixes, first + 2, true},
		sp{event.CourseStepIdCodeReview, second, false})
}

// A run counted as a unit at its first write: its span is where the run began.
func TestSpans_deferredUnitFromItsStart(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer")
	start := l.seq()
	l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted}).wrote("u1", "w1", "a.go")
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, start, false})
	if u := l.f.Spans()[1]; !u.At.Equal(l.events[start-1].TS) {
		t.Fatalf("units span at %v, want the run's start %v", u.At, l.events[start-1].TS)
	}
}

// The short plan proposed and approved for a mock is the mock round's; the final plan has its own span.
func TestSpans_mockRounds(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	built := l.seq()
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true},
		sp{event.CourseStepIdMockReview, built, false})
	if m := l.f.Spans()[0]; !m.At.Equal(l.events[0].TS) {
		t.Fatalf("mock span %+v, want the short plan's proposal", m)
	}
	l.turnEnded()
	l.turn = "t2"
	second := l.seq() + 1
	mockRound(l, "m2")
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true},
		sp{event.CourseStepIdMockReview, built, true},
		sp{event.CourseStepIdMock, second, true},
		sp{event.CourseStepIdMockReview, l.seq(), false})
	l.proposed()
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdMock, 1, true},
		sp{event.CourseStepIdMockReview, built, true},
		sp{event.CourseStepIdMock, second, true},
		sp{event.CourseStepIdMockReview, second + 2, true},
		sp{event.CourseStepIdPlan, l.seq(), false})
}

// A run that wrote a page and then code was a unit: the spans are those of a plain unit run.
func TestSpans_mockRoundTakenBack(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").wrote("u1", "w1", mockPage)
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdMock, 1, false})
	l.wrote("u1", "w2", "a.go")
	plain := newLog(t).proposed().approved().agent("u1", "implementer").wrote("u1", "w1", "a.go")
	if got, want := l.f.Spans(), plain.f.Spans(); len(want) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("spans %+v, want %+v", got, want)
	}
}

// A gate git says passed with no push of the session's: its span is where the log stood. A push in the background
// ends with its task, not with a git read while it runs.
func TestSpans_gateFromGit(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	l.saw(pushed)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdGate, l.seq(), true})

	l = newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	push := l.seq() + 1
	bgPush(l, "p")
	l.saw(pushed)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdGate, push, false})
	l.taskEnded("p", event.TaskEndStatusCompleted)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdGate, push, true})
}

// bgPush is a push launched into the background: it runs until its task ends.
func bgPush(l *log, id string) { l.background(id, "git push origin x", "") }

// A push in the background whose gate fails: its pass ends with its task, or with the agent process it ran in. The
// next push begins a pass of its own.
func TestSpans_failedBackgroundPush(t *testing.T) {
	start := func() *log {
		return newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	}
	unpushed := []Git{{Repo: "o/r", Head: "c3", Pushed: "c2", Hook: true, Ahead: 1}}
	for name, fail := range map[string]func(l *log){
		"failed":  func(l *log) { l.taskEnded("p1", event.TaskEndStatusFailed) },
		"stopped": func(l *log) { l.taskEnded("p1", event.TaskEndStatusStopped) },
		"lost":    func(l *log) { l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost}) },
	} {
		l := start()
		first := l.seq() + 1
		bgPush(l, "p1")
		fail(l)
		wantSpans(t, l.f.Spans(),
			sp{event.CourseStepIdPlan, 1, true},
			sp{event.CourseStepIdUnits, 3, true},
			sp{event.CourseStepIdGate, first, true})
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p2", Name: "Bash", Kind: event.ToolKindBash,
			Command: "git push origin x"})
		second := l.seq()
		if first == second {
			t.Fatal(name)
		}
		wantSpans(t, l.f.Spans(),
			sp{event.CourseStepIdPlan, 1, true},
			sp{event.CourseStepIdUnits, 3, true},
			sp{event.CourseStepIdGate, first, true},
			sp{event.CourseStepIdGate, second, false})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p2", Status: event.ToolStatusOk})
		if g := l.f.Spans()[2]; g.End == nil || !g.End.After(g.At) {
			t.Fatalf("%s: first gate span %+v", name, g)
		}
	}

	// Neither git that says it is not passed yet nor the turn's end ends it: the push still runs.
	l := start()
	first := l.seq() + 1
	bgPush(l, "p1")
	l.saw(unpushed)
	l.turnEnded()
	l.saw(unpushed)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdGate, first, false})
}

// A unit's start taken back (a message not delivered, a session never started) leaves no pass behind.
func TestSpans_unitStartTakenBack(t *testing.T) {
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a"})
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	once := []sp{{event.CourseStepIdPlan, 1, true}, {event.CourseStepIdUnits, 3, true}}
	wantSpans(t, l.f.Spans(), once...)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m1", Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": "a", "text": "next"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusError})
	wantSpans(t, l.f.Spans(), once...)
	want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)

	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c2", Status: event.ToolStatusError})
	wantSpans(t, l.f.Spans(), once...)
}

func TestSpans_newCycleClears(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings)
	l.proposed()
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdPlan, l.seq(), false})
}

// A plan checked before its proposal opens the new cycle: the check is the new plan's, its span stays, an open one
// too.
func TestSpans_newCycleKeepsTheNewPlansCheck(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1")
	check := l.seq() + 1
	l.agent("pr1", "plan-reviewer").done("pr1").proposed()
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlanCheck, check, true},
		sp{event.CourseStepIdPlan, l.seq(), false})

	l = newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1")
	check = l.seq() + 1
	l.agent("pr1", "plan-reviewer").proposed()
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlanCheck, check, false},
		sp{event.CourseStepIdPlan, l.seq(), false})
	l.done("pr1")
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlanCheck, check, true},
		sp{event.CourseStepIdPlan, check + 1, false})
}

// A gate git says passed on the first read after a replay is no pass the log can place: no span. One seen passing
// live after it is.
func TestSpans_gateFromGitAfterReplay(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	l.f = f
	l.saw(pushed)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true})
	l.saw(pushed)
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true})

	u2 := l.seq() + 1
	l.agent("u2", "implementer").done("u2").commit("c4")
	l.saw([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}})
	wantSpans(t, l.f.Spans(),
		sp{event.CourseStepIdPlan, 1, true},
		sp{event.CourseStepIdUnits, 3, true},
		sp{event.CourseStepIdUnits, u2, true},
		sp{event.CourseStepIdGate, l.seq(), true})
}

func TestSpans_capDropsTheOldest(t *testing.T) {
	l := newLog(t).proposed()
	for i := range maxSpans + 5 {
		id := fmt.Sprintf("pr%d", i)
		l.agent(id, "plan-reviewer").done(id)
	}
	spans := l.f.Spans()
	if len(spans) != maxSpans {
		t.Fatalf("%d spans, want %d", len(spans), maxSpans)
	}
	if first, last := spans[0], spans[len(spans)-1]; first.Step != event.CourseStepIdPlanCheck || first.Seq != 12 ||
		last.Seq != l.seq()-1 {
		t.Fatalf("first %+v last %+v", first, last)
	}
}

// The spans come from the log alone: the same log folds to the same spans.
func TestSpans_replay(t *testing.T) {
	l := newLog(t).proposed().approved()
	mockRound(l, "m1")
	l.proposed().agent("pr1", "plan-reviewer").done("pr1").approved().
		agent("u1", "implementer").wrote("u1", "w1", "a.go").done("u1").commit("c1").review("r1", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	replay := func() []event.CourseSpan {
		f := New()
		f.Defaults = []string{"master"}
		for _, e := range l.events {
			f.Apply(e)
		}
		return f.Spans()
	}
	a, b := replay(), replay()
	if len(a) == 0 || !reflect.DeepEqual(a, b) || !reflect.DeepEqual(a, l.f.Spans()) {
		t.Fatalf("replays differ:\n%+v\n%+v\n%+v", a, b, l.f.Spans())
	}
}
