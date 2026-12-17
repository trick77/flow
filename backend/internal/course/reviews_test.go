package course

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// checked is a plan reviewer Agent call that answers answer.
func (l *log) checked(id, answer string) *log {
	l.agent(id, "plan-reviewer")
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: answer})
}

// reviewAt is a code-review skill call at level that ends with st and out.
func (l *log) reviewAt(id, level, out string, st event.ToolStatus, cut bool) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": level + " origin/master...HEAD"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Output: out, OutputTruncated: cut})
}

// result is a code-review skill output with n findings.
func result(n int) string {
	var items []string
	for i := range n {
		items = append(items, fmt.Sprintf(`{"file": "f%d.go", "line": %d, "summary": "s%d"}`, i, i+1, i))
	}
	return "Result:\n```json\n[" + strings.Join(items, ",\n") + "]\n```"
}

func TestObjections_fromAnAgentCheck(t *testing.T) {
	l := newLog(t).proposed().checked("pr1", "Some words first.\nOBJECTIONS: 2\n1. a → b → c\n2. d -> e")
	want := []event.CourseObjection{{Claim: "a", Why: "b", Change: "c", Pass: 1}, {Claim: "d", Why: "e", Pass: 1}}
	if got := l.f.Objections(); !reflect.DeepEqual(got, want) {
		t.Fatalf("objections %+v, want %+v", got, want)
	}
	// A second check adds its own as pass 2, the first pass's stay; one with none adds none.
	l.checked("pr2", "OBJECTIONS: 1\n1. x → y → z")
	want = append(want, event.CourseObjection{Claim: "x", Why: "y", Change: "z", Pass: 2})
	if got := l.f.Objections(); !reflect.DeepEqual(got, want) {
		t.Fatalf("objections after the second check %+v", got)
	}
	l.checked("pr3", "OBJECTIONS: 0")
	if got := l.f.Objections(); !reflect.DeepEqual(got, want) {
		t.Fatalf("objections after a check with none %+v", got)
	}
	// The first check after the approval checks the next plan: pass 1 again, the earlier ones go.
	l.approved().checked("pr4", "OBJECTIONS: 0")
	if got := l.f.Objections(); got != nil {
		t.Fatalf("objections of the approved plan's checks %+v", got)
	}
}

// The cap drops the oldest pass's objections first.
func TestObjections_capDropsTheOldestPass(t *testing.T) {
	l := newLog(t).proposed()
	five := "OBJECTIONS: 5\n1. a\n2. b\n3. c\n4. d\n5. e"
	for i := range maxObjections/5 + 1 {
		l.checked(fmt.Sprintf("pr%d", i), five)
	}
	got := l.f.Objections()
	if len(got) != maxObjections || got[0].Pass != 2 || got[len(got)-1].Pass != maxObjections/5+1 {
		t.Fatalf("objections %+v", got)
	}
}

// The cap drops whole passes: no pass is left with part of its objections, the latest always stays.
func TestObjections_capDropsWholePasses(t *testing.T) {
	l := newLog(t).proposed()
	five := "OBJECTIONS: 5\n1. a\n2. b\n3. c\n4. d\n5. e"
	l.checked("pr1", five).checked("pr2", "OBJECTIONS: 2\n1. a\n2. b") // 7
	for i := range 3 {
		l.checked(fmt.Sprintf("pr%d", i+3), five) // 12, 17, 22: pass 1 goes whole
	}
	got := l.f.Objections()
	per := map[int]int{}
	for _, o := range got {
		per[o.Pass]++
	}
	if want := map[int]int{2: 2, 3: 5, 4: 5, 5: 5}; !reflect.DeepEqual(per, want) {
		t.Fatalf("objections per pass %v, want %v", per, want)
	}
}

func TestObjections_cutTo300Bytes(t *testing.T) {
	long := strings.Repeat("a", 299) + "é"
	l := newLog(t).proposed().checked("pr1", "OBJECTIONS: 1\n1. "+long+" → b")
	if got := l.f.Objections(); len(got) != 1 || got[0].Claim != strings.Repeat("a", 299) {
		t.Fatalf("objections %+v", got)
	}
}

func TestObjections_fromAReviewSession(t *testing.T) {
	l := newLog(t).proposed().session("c1", "rv1", "plan-reviewer")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "mcp__flow__wait_for_sessions", Kind: event.ToolKindMCP})
	out := "other \"x\" status=done mode=auto\n  OBJECTIONS: 1\n  1. not this → no → no\n" +
		"rv1 \"plan check\" status=done mode=auto review=plan-reviewer\n  OBJECTIONS: 2\n  1. a long\n  claim → b → c\n  \n  2. d → e → f"
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "w1", Status: event.ToolStatusOk, Output: out})
	want := []event.CourseObjection{{Claim: "a long claim", Why: "b", Change: "c", Pass: 1},
		{Claim: "d", Why: "e", Change: "f", Pass: 1}}
	if got := l.f.Objections(); !reflect.DeepEqual(got, want) {
		t.Fatalf("objections %+v, want %+v", got, want)
	}
}

func TestObjections_aSessionStillRunningIsNotRead(t *testing.T) {
	l := newLog(t).proposed().session("c1", "rv1", "plan-reviewer")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "mcp__flow__wait_for_sessions", Kind: event.ToolKindMCP})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "w1", Status: event.ToolStatusOk,
		Output: "rv1 \"plan check\" status=running mode=auto\n  OBJECTIONS: 1\n  1. half → way"})
	if got := l.f.Objections(); got != nil {
		t.Fatalf("objections of a running check %+v", got)
	}
}

func TestPasses_levelsAndFindings(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	l.reviewAt("r1", "high", twoFindings, event.ToolStatusOk, false)
	l.agent("f1", "implementer").done("f1")
	l.reviewAt("r2", "medium", result(1), event.ToolStatusOk, false)
	p := l.f.Passes()
	if len(p) != 2 {
		t.Fatalf("passes %+v", p)
	}
	if p[0].Level != "high" || p[0].Count != 2 || p[0].Cut || p[0].End == nil ||
		!reflect.DeepEqual(p[0].Findings, []event.CourseFinding{{File: "a.go", Line: 3, Summary: "x"}, {File: "b.go", Line: 4, Summary: "y"}}) {
		t.Fatalf("first pass %+v", p[0])
	}
	if !p[1].At.Before(*p[1].End) || p[1].Level != "medium" || p[1].Count != 1 ||
		!reflect.DeepEqual(p[1].Findings, []event.CourseFinding{{File: "f0.go", Line: 1, Summary: "s0"}}) {
		t.Fatalf("second pass %+v", p[1])
	}
	if r := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 2); r.Count != 1 || r.Level != "medium" {
		t.Fatalf("review step %+v", r)
	}
}

func TestPasses_runningHasNoEnd(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "r1", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review"})})
	p := l.f.Passes()
	if len(p) != 1 || p[0].End != nil || p[0].Level != "" || !p[0].At.Equal(l.at) {
		t.Fatalf("passes %+v", p)
	}
}

func TestPasses_cutOutputKeepsWhatIsReadable(t *testing.T) {
	cut := "Result:\n```json\n[{\"file\": \"a.go\", \"line\": 3, \"summary\": \"x\"}, {\"file\": \"b.go\", \"li\n…\n9, \"summary\": \"z\"}]\n```"
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		reviewAt("r1", "high", cut, event.ToolStatusOk, true)
	p := l.f.Passes()
	if len(p) != 1 || !p[0].Cut || p[0].Count != 0 ||
		!reflect.DeepEqual(p[0].Findings, []event.CourseFinding{{File: "a.go", Line: 3, Summary: "x"}}) {
		t.Fatalf("passes %+v", p)
	}
	if r := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 1); !r.Cut || r.Count != 0 {
		t.Fatalf("review step %+v", r)
	}
}

func TestPasses_failedReReviewLeavesThemAsBefore(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		reviewAt("r1", "high", twoFindings, event.ToolStatusOk, false)
	before := l.f.Passes()
	l.reviewAt("r2", "high", "", event.ToolStatusError, false)
	if got := l.f.Passes(); !reflect.DeepEqual(got, before) {
		t.Fatalf("passes %+v, want %+v", got, before)
	}
}

func TestPasses_findingsCapped(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").
		reviewAt("r1", "high", result(maxFindings+1), event.ToolStatusOk, false)
	p := l.f.Passes()
	if len(p) != 1 || p[0].Count != maxFindings+1 || len(p[0].Findings) != maxFindings ||
		p[0].Findings[maxFindings-1].Summary != fmt.Sprintf("s%d", maxFindings-1) {
		t.Fatalf("passes %+v", p)
	}
}

func TestPasses_capDropsTheOldest(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	for i := range maxPasses + 1 {
		l.reviewAt(fmt.Sprintf("r%d", i), fmt.Sprintf("l%d", i), result(1), event.ToolStatusOk, false)
	}
	p := l.f.Passes()
	if len(p) != maxPasses || p[0].Level != "l1" || p[maxPasses-1].Level != fmt.Sprintf("l%d", maxPasses) {
		t.Fatalf("passes %+v", p)
	}
}

func TestPasses_fixCarriesTheCountBeforeIt(t *testing.T) {
	l := newLog(t).proposed().approved().implement("u1", "x").done("u1").
		reviewAt("r1", "high", twoFindings, event.ToolStatusOk, false).implement("f1", "fix").done("f1")
	u := l.f.Units()
	if len(u) != 2 || u[0].After != 0 || u[1].Step != event.CourseStepIdFixes || u[1].After != 2 {
		t.Fatalf("units %+v", u)
	}
	// A pass whose output was cut has no count: the fix after it none either.
	l.reviewAt("r2", "high", "Result: [", event.ToolStatusOk, true).implement("f2", "fix").done("f2")
	if u := l.f.Units(); len(u) != 3 || u[2].Step != event.CourseStepIdFixes || u[2].After != 0 {
		t.Fatalf("units %+v", u)
	}
}

func TestPasses_newCycleClears(t *testing.T) {
	l := newLog(t).proposed().checked("pr1", "OBJECTIONS: 1\n1. a → b → c").approved().
		agent("u1", "implementer").done("u1").reviewAt("r1", "high", twoFindings, event.ToolStatusOk, false)
	l.proposed()
	if p := l.f.Passes(); p != nil {
		t.Fatalf("passes of the old cycle %+v", p)
	}
	if o := l.f.Objections(); o != nil {
		t.Fatalf("objections of the old cycle's check %+v", o)
	}
	// A check after the approval checked the next plan: the cycle that plan opens keeps it.
	l.approved().agent("u2", "implementer").done("u2").checked("pr2", "OBJECTIONS: 1\n1. x → y → z").proposed()
	if o := l.f.Objections(); len(o) != 1 || o[0].Claim != "x" {
		t.Fatalf("objections of the kept check %+v", o)
	}
}

func TestReviews_replay(t *testing.T) {
	l := newLog(t).proposed().checked("pr1", "OBJECTIONS: 1\n1. a → b → c").approved().
		implement("u1", "x").done("u1").reviewAt("r1", "high", twoFindings, event.ToolStatusOk, false).
		implement("f1", "fix").done("f1").reviewAt("r2", "medium", result(0), event.ToolStatusOk, false)
	f := New()
	for _, e := range l.events {
		f.Apply(e)
	}
	if !reflect.DeepEqual(f.Passes(), l.f.Passes()) || !reflect.DeepEqual(f.Objections(), l.f.Objections()) ||
		!reflect.DeepEqual(f.Units(), l.f.Units()) {
		t.Fatalf("replay %+v %+v, live %+v %+v", f.Passes(), f.Objections(), l.f.Passes(), l.f.Objections())
	}
}

// The plan check names the model of its latest pass: the subagent's, a review session's from its child.started, a
// further pass by message its session's.
func TestCheckModel_ofTheLatestPass(t *testing.T) {
	model := func(l *log) Model {
		t.Helper()
		s, ok := stepOf(l.f.Steps(nil), event.CourseStepIdPlanCheck)
		if !ok {
			t.Fatal("no plan check")
		}
		return Model{s.Provider, s.Model}
	}
	sub := Model{event.ProviderClaude, "claude-sonnet-5-5"}
	l := newLog(t)
	l.f.PlanReviewer = sub
	l.checked("pr1", "OBJECTIONS: 0")
	if got := model(l); got != sub {
		t.Fatalf("subagent check names %+v, want %+v", got, sub)
	}
	// A review session's create names none until its child.started.
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	if got := model(l); got != (Model{}) {
		t.Fatalf("starting review session names %+v", got)
	}
	ds := Model{event.ProviderOpencode, "deepseek/deepseek-v4"}
	l.add(event.KindChildStarted, event.ChildStarted{Session: "rv1", Provider: ds.Provider, Model: ds.Model}).
		waited("w1", "rv1", "OBJECTIONS: 0")
	if got := model(l); got != ds {
		t.Fatalf("review session check names %+v, want %+v", got, ds)
	}
	l.checked("pr2", "OBJECTIONS: 0").send("m1", "rv1")
	if got := model(l); got != ds {
		t.Fatalf("further pass by message names %+v, want %+v", got, ds)
	}
	// A new cycle keeps it for the last pass's marker until its own first pass.
	l.approved().proposed()
	if got := model(l); got != ds {
		t.Fatalf("new cycle names %+v, want the last pass's %+v", got, ds)
	}
	// A review session of the approved plan's check that starts late names nothing on the next plan's pass 1.
	l2 := newLog(t)
	l2.f.PlanReviewer = sub
	l2.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "check", "role": "plan-reviewer"})})
	l2.add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusOk})
	l2.proposed().approved().checked("pr1", "OBJECTIONS: 0")
	l2.add(event.KindChildStarted, event.ChildStarted{Session: "rv1", Provider: ds.Provider, Model: ds.Model})
	if got := model(l2); got != sub {
		t.Fatalf("late review session names %+v, want %+v", got, sub)
	}
}
