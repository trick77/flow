package course

import (
	"fmt"
	"reflect"
	"slices"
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

var (
	flash = Model{event.ProviderOpencode, "deepseek/deepseek-flash"}
	mimo  = Model{event.ProviderOpencode, "xiaomi-token-plan-sgp/mimo-v2.6-pro"}
)

// roundStart is a create_session call with role plan-reviewer and the child.started of each review session its round
// started (one per model, plan mode, the same title); the call has not ended.
func (l *log) roundStart(tool string, ids []string, models []Model) *log {
	pcStarted(l, tool, "mcp__flow__create_session", pcReviewer)
	for i, id := range ids {
		l.add(event.KindChildStarted, event.ChildStarted{Session: id, Title: "plan check", Mode: event.PermissionModePlan,
			Provider: models[i].Provider, Model: models[i].Model})
	}
	return l
}

// waitedAll is a wait_for_sessions call whose answer tells each session done with its answer.
func (l *log) waitedAll(tool string, answers map[string]string, order ...string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__wait_for_sessions", Kind: event.ToolKindMCP})
	var out []string
	for _, id := range order {
		out = append(out, id+" \"plan check\" status=done mode=plan review=plan-reviewer\n  "+
			strings.ReplaceAll(answers[id], "\n", "\n  "))
	}
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk,
		Output: strings.Join(out, "\n")})
}

// wantReplay: the log replayed into a fresh fold has the same steps, objections and reviewers.
func wantReplay(t *testing.T, l *log) {
	t.Helper()
	r := New()
	if l.f.spec {
		r = NewSpec()
	}
	r.Defaults = l.f.Defaults
	for _, e := range l.events {
		r.Apply(e)
	}
	if !reflect.DeepEqual(r.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(r.Objections(), l.f.Objections()) ||
		!reflect.DeepEqual(r.rv.reviewers, l.f.rv.reviewers) || !reflect.DeepEqual(r.rv.sessions, l.f.rv.sessions) {
		t.Fatalf("replay %+v %+v, live %+v %+v", r.Steps(nil), r.Objections(), l.f.Steps(nil), l.f.Objections())
	}
}

// One create starts a round of two reviewers: both are its pass's, each with its model; the pass ends once both
// answered, and each one's objections stay.
func TestRound_twoReviewersOnePass(t *testing.T) {
	for _, spec := range []bool{false, true} {
		l := newLog(t)
		if spec {
			l = newSpecLog(t)
		}
		l.roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
		pcFinished(l, "c1", event.ToolStatusOk)
		if l.f.reviewerModel("rv1") != flash || l.f.reviewerModel("rv2") != mimo {
			t.Fatalf("reviewers %+v", l.f.rv.reviewers)
		}
		if want := []checkWait{{"rv1", 1}, {"rv2", 1}}; !reflect.DeepEqual(l.f.rv.sessions, want) {
			t.Fatalf("answers due %+v, want %+v", l.f.rv.sessions, want)
		}
		// The step names one model: the round's first.
		wantModel(t, l, event.CourseStepIdPlanCheck, flash)
		wantReplay(t, l)

		l.waited("w1", "rv1", "OBJECTIONS: 1\n  1. a → b → c")
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 1)
		l.waited("w2", "rv2", "OBJECTIONS: 2\n  1. d → e → f\n  2. a → b → c")
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
		wantObjections := []event.CourseObjection{{Claim: "a", Why: "b", Change: "c", Pass: 1},
			{Claim: "d", Why: "e", Change: "f", Pass: 1}, {Claim: "a", Why: "b", Change: "c", Pass: 1}}
		if got := l.f.Objections(); !reflect.DeepEqual(got, wantObjections) {
			t.Fatalf("spec %v: objections %+v, want %+v", spec, got, wantObjections)
		}
		wantReplay(t, l)
	}
}

// Both answers in one wait: both reviewers' objections stay, and an answer read again replaces only its own.
func TestRound_bothAnswersInOneWait(t *testing.T) {
	l := newSpecLog(t).roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	l.waitedAll("w1", map[string]string{"rv1": "OBJECTIONS: 1\n1. a → b", "rv2": "OBJECTIONS: 1\n1. c → d"}, "rv1", "rv2")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 1)
	if got := l.f.Objections(); len(got) != 2 || got[0].Claim != "a" || got[1].Claim != "c" {
		t.Fatalf("objections %+v", got)
	}
	l.f.checkAnswered("OBJECTIONS: 0", 1, "rv1")
	if got := l.f.Objections(); len(got) != 1 || got[0].Claim != "c" {
		t.Fatalf("objections after rv1 answered again %+v", got)
	}
}

// Answers tells a reviewer that raised nothing from one that failed or was not asked, and follows the check: an
// undelivered further pass leaves it, the next cycle's first check clears it.
func TestAnswers_perReviewerAndPass(t *testing.T) {
	answers := func(l *log, want ...event.CourseCheckAnswer) {
		t.Helper()
		if got := l.f.Answers(); !slices.Equal(got, want) {
			t.Fatalf("answers %+v, want %+v", got, want)
		}
		wantReplay(t, l)
	}
	l := newSpecLog(t).roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	l.waited("w1", "rv1", "OBJECTIONS: 0")
	one := event.CourseCheckAnswer{Session: "rv1", Pass: 1}
	answers(l, one)
	l.waited("w2", "rv2", "I could not read it.")
	answers(l, one)

	l.proposed().rejected().send("s1", "rv2")
	l.waited("w3", "rv2", "OBJECTIONS: 2\n  1. a → b\n  2. c → d")
	two := event.CourseCheckAnswer{Session: "rv2", Pass: 2, Count: 2}
	answers(l, one, two)
	// Cut short behind its block: it did not review the plan.
	l.proposed().rejected().send("s2", "rv1").waitedAt("w4", "rv1", "failed", "OBJECTIONS: 1\n  1. a → b")
	answers(l, one, two)

	l.proposed().approved()
	answers(l, one, two)
	l.session("c2", "rv3", "plan-reviewer")
	answers(l)
}

// A create after a round pairs with its own child: a unit started later, and one whose create ran beside the round's.
func TestRound_laterCreatePairsWithItsChild(t *testing.T) {
	l := newLog(t).proposed().roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk).waited("w1", "rv1", "OBJECTIONS: 0").waited("w2", "rv2", "OBJECTIONS: 0")
	l.approved().session("c2", "u1", "")
	if !l.f.children["u1"] || l.f.reviewer("u1") {
		t.Fatalf("later unit: children %v reviewers %+v", l.f.children, l.f.rv.reviewers)
	}
	wantReplay(t, l)

	// Side by side: the unit's child comes after the round's, before the round's call ends.
	l = newLog(t).proposed().approved()
	pcStarted(l, "c1", "mcp__flow__create_session", pcReviewer)
	pcStarted(l, "c2", "mcp__flow__create_session", map[string]string{"prompt": "unit"})
	for _, c := range []event.ChildStarted{
		{Session: "rv1", Title: "plan check", Mode: event.PermissionModePlan, Provider: flash.Provider, Model: flash.Model},
		{Session: "rv2", Title: "plan check", Mode: event.PermissionModePlan, Provider: mimo.Provider, Model: mimo.Model},
		{Session: "u1", Title: "unit", Mode: event.PermissionModeAuto, Provider: impl.Provider, Model: impl.Model},
	} {
		l.add(event.KindChildStarted, c)
	}
	pcFinished(pcFinished(l, "c1", event.ToolStatusOk), "c2", event.ToolStatusOk)
	if !l.f.children["u1"] || l.f.implement["u1"] != impl || !l.f.reviewer("rv2") || l.f.reviewer("u1") {
		t.Fatalf("side by side: children %v reviewers %+v", l.f.children, l.f.rv.reviewers)
	}
	if len(l.f.creates) != 0 {
		t.Fatalf("creates left %+v", l.f.creates)
	}
	wantReplay(t, l)
}

// A round whose call's end never came (a lost turn) is whole with its turn: the next turn's round has its own child.
func TestRound_lostCallEndsWithItsTurn(t *testing.T) {
	l := newLog(t).proposed().roundStart("c1", []string{"rv1"}, []Model{flash}).turnEnded()
	l.turn = "t2"
	l.roundStart("c2", []string{"rv2"}, []Model{mimo})
	if want := []checkWait{{"rv1", 1}, {"rv2", 2}}; !reflect.DeepEqual(l.f.rv.sessions, want) {
		t.Fatalf("answers due %+v, want %+v", l.f.rv.sessions, want)
	}
	wantModel(t, l, event.CourseStepIdPlanCheck, mimo)
	wantReplay(t, l)
}

// A round whose later session failed to start: the server ended the earlier one, the call failed. No pass, no answer
// due, as for a refused create.
func TestRound_failedRoundCountsNoPass(t *testing.T) {
	l := newSpecLog(t).proposed()
	before, spans := l.f.Steps(nil), l.f.Spans()
	l.roundStart("c1", []string{"rv1"}, []Model{flash})
	pcFinished(l, "c1", event.ToolStatusError)
	if got := l.f.Steps(nil); !reflect.DeepEqual(got, before) {
		t.Fatalf("steps %+v, want %+v", got, before)
	}
	if !reflect.DeepEqual(l.f.Spans(), spans) || len(l.f.rv.sessions) != 0 || len(l.f.creates) != 0 {
		t.Fatalf("spans %+v due %+v creates %+v", l.f.Spans(), l.f.rv.sessions, l.f.creates)
	}
	wantReplay(t, l)
}

// "Check again" in a spec session: a message to each reviewer of the round side by side is one pass, ended once both
// answered; one not delivered leaves the other's.
func TestRound_checkAgainIsOnePass(t *testing.T) {
	l := newSpecLog(t).roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	l.waitedAll("w1", map[string]string{"rv1": "OBJECTIONS: 0", "rv2": "OBJECTIONS: 0"}, "rv1", "rv2").proposed().rejected()
	l.turnEnded()
	l.turn = "t2"
	l.send("s1", "rv1").send("s2", "rv2")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2)
	if want := []checkWait{{"rv1", 2}, {"rv2", 2}}; !reflect.DeepEqual(l.f.rv.sessions, want) {
		t.Fatalf("answers due %+v, want %+v", l.f.rv.sessions, want)
	}
	wantReplay(t, l)
	l.waited("w2", "rv1", "OBJECTIONS: 0")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2)
	l.waited("w3", "rv2", "OBJECTIONS: 1\n  1. x → y")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
	if got := l.f.Objections(); len(got) != 1 || got[0].Claim != "x" || got[0].Pass != 2 {
		t.Fatalf("objections %+v", got)
	}
	wantReplay(t, l)

	// The second message not delivered: the pass stands on the first one's answer.
	l.proposed().rejected().turnEnded()
	l.turn = "t3"
	l.send("s3", "rv1").sendFailed("s4", "rv2")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 3)
	if want := []checkWait{{"rv1", 3}}; !reflect.DeepEqual(l.f.rv.sessions, want) {
		t.Fatalf("answers due %+v, want %+v", l.f.rv.sessions, want)
	}
	// The first one not delivered, the second is: the pass stands on the second's.
	l.waited("w4", "rv1", "OBJECTIONS: 0").proposed().rejected().turnEnded()
	l.turn = "t4"
	l.sendFailed("s5", "rv1").send("s6", "rv2")
	want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 4)
	wantReplay(t, l)
}

// sendStarted is a send_message call to session whose end has not come.
func (l *log) sendStarted(tool, session string) *log {
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": session, "text": "check again"})})
}

// sendEnded ends send_message call tool with st.
func (l *log) sendEnded(tool string, st event.ToolStatus) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: st, Output: "archived"})
}

// checkedOnce is a spec session whose round of two read the plan once (pass 1, done) and whose plan the owner
// rejected; the next turn has begun.
func checkedOnce(t *testing.T) *log {
	l := newSpecLog(t).roundStart("c1", []string{"rv1", "rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	l.waitedAll("w1", map[string]string{"rv1": "OBJECTIONS: 1\n1. a → b", "rv2": "OBJECTIONS: 0"}, "rv1", "rv2")
	l.proposed().rejected().turnEnded()
	l.turn = "t2"
	return l
}

// Messages side by side to both reviewers of a round, neither delivered, in either order: no pass was opened. The
// check is as before them, and the approval after them ends no second pass.
func TestRound_checkAgainNeitherDelivered(t *testing.T) {
	for _, order := range [][]string{{"s1", "s2"}, {"s2", "s1"}} {
		l := checkedOnce(t)
		steps, spans, objections := l.f.Steps(nil), l.f.Spans(), l.f.Objections()
		due, child := slices.Clone(l.f.rv.sessions), l.f.checkChild
		l.sendStarted("s1", "rv1").sendStarted("s2", "rv2")
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2)
		for _, tool := range order {
			l.sendEnded(tool, event.ToolStatusError)
		}
		if got := l.f.Steps(nil); !reflect.DeepEqual(got, steps) {
			t.Fatalf("%v: steps %+v, want %+v", order, got, steps)
		}
		if !reflect.DeepEqual(l.f.Spans(), spans) || !reflect.DeepEqual(l.f.Objections(), objections) ||
			!reflect.DeepEqual(l.f.rv.sessions, due) || l.f.checkChild != child || len(l.f.checkSends) != 0 {
			t.Fatalf("%v: spans %+v objections %+v due %+v child %v sends %+v", order, l.f.Spans(), l.f.Objections(),
				l.f.rv.sessions, l.f.checkChild, l.f.checkSends)
		}
		wantReplay(t, l)
		// The new plan was read by no pass: the first's check is stale, no second one is done.
		l.proposed().approved()
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateStale, 1)
		wantReplay(t, l)
	}
}

// Messages side by side to both reviewers, one delivered and one not, in either order of their ends: the pass stands
// on the delivered one's answer.
func TestRound_checkAgainOneDelivered(t *testing.T) {
	for _, c := range []struct {
		failed, delivered, session string
		failFirst                  bool
	}{
		{"s1", "s2", "rv2", true}, {"s1", "s2", "rv2", false}, {"s2", "s1", "rv1", true}, {"s2", "s1", "rv1", false},
	} {
		l := checkedOnce(t)
		l.sendStarted("s1", "rv1").sendStarted("s2", "rv2")
		if c.failFirst {
			l.sendEnded(c.failed, event.ToolStatusError).sendEnded(c.delivered, event.ToolStatusOk)
		} else {
			l.sendEnded(c.delivered, event.ToolStatusOk).sendEnded(c.failed, event.ToolStatusError)
		}
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateRunning, 2)
		if want := []checkWait{{c.session, 2}}; !reflect.DeepEqual(l.f.rv.sessions, want) {
			t.Fatalf("%+v: answers due %+v, want %+v", c, l.f.rv.sessions, want)
		}
		wantReplay(t, l)
		l.waited("w2", c.session, "OBJECTIONS: 0")
		want(t, l.f.Steps(nil), event.CourseStepIdPlanCheck, event.CourseStateDone, 2)
		wantReplay(t, l)
	}
}

// reviewer is a code-reviewer Agent call whose subagent began the skill as id+"s"; out ends the skill ok, "" leaves
// it open.
func (l *log) reviewer(id, out string) *log { return l.reviewerOf(id, "/w", out) }

// reviewerOf is reviewer on the worktree dir.
func (l *log) reviewerOf(id, dir, out string) *log {
	l.agent(id, "code-reviewer")
	l.parent = id
	defer func() { l.parent = "" }()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id + "s", Name: "Skill", Kind: event.ToolKindOther,
		Input: raw(map[string]string{"skill": "code-review", "args": "medium " + dir + " origin/master...HEAD"})})
	if out != "" {
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id + "s", Status: event.ToolStatusOk, Output: out})
	}
	return l
}

// The skill run by the code-reviewer subagent is the code review, on the subagent's model; its findings are the
// skill's own.
func TestCodeReviewer_isTheReview(t *testing.T) {
	m := Model{Provider: event.ProviderClaude, Model: "claude-opus-5-5"}
	l := newLog(t)
	l.f.CodeReviewer = m
	l.proposed().approved().agent("u1", "implementer").done("u1").reviewer("r1", result(3)).done("r1")
	s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 1)
	if s.Count != 3 || s.Level != "medium" || s.Provider != m.Provider || s.Model != m.Model {
		t.Errorf("step %+v", s)
	}
	if p := l.f.Passes(); len(p) != 1 || p[0].End == nil || len(p[0].Findings) != 3 {
		t.Errorf("passes %+v", p)
	}
	l.agent("u2", "implementer").done("u2").reviewer("r2", result(0)).done("r2")
	want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 2)
}

// No review: the subagent never called the skill, was stopped within it, or another subagent called it.
func TestCodeReviewer_noReview(t *testing.T) {
	for name, run := range map[string]func(*log){
		"no skill call": func(l *log) { l.agent("r1", "code-reviewer").done("r1") },
		"stopped within the skill": func(l *log) {
			l.reviewer("r1", "").add(event.KindToolFinished, event.ToolFinished{ToolID: "r1", Status: event.ToolStatusError})
		},
		"another subagent's": func(l *log) {
			l.agent("x1", "Explore")
			l.parent = "x1"
			l.review("s1", result(1))
			l.parent = ""
			l.done("x1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
			run(l)
			want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
			if p := l.f.Passes(); len(p) != 0 {
				t.Errorf("passes %+v", p)
			}
			l.reviewer("r9", result(1)).done("r9") // a retry counts
			want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 0)
		})
	}
}

// Reviews of two worktrees side by side: both count, the step is done once the last ended, in whatever order. One that
// fails leaves its worktree unreviewed, so the step is not done; the other's pass stays.
func TestCodeReviewer_sideBySide(t *testing.T) {
	end := func(l *log, id string, status event.ToolStatus, out string) {
		l.parent = id
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id + "s", Status: status, Output: out})
		l.parent = ""
		l.done(id)
	}
	for name, c := range map[string]struct {
		first, second string // which run ends first, second
		firstOK       bool
		secondOK      bool
		state         event.CourseState
		count, passes int
	}{
		"in order":     {"a", "b", true, true, event.CourseStateDone, 5, 2},
		"in reverse":   {"b", "a", true, true, event.CourseStateDone, 5, 2},
		"second fails": {"a", "b", true, false, event.CourseStatePending, 0, 1},
		"first fails":  {"a", "b", false, true, event.CourseStatePending, 0, 1},
		"both fail":    {"a", "b", false, false, event.CourseStatePending, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").reviewer("a", "").reviewer("b", "")
			out := map[string]string{"a": result(2), "b": result(3)}
			run := func(id string, ok bool) {
				if ok {
					end(l, id, event.ToolStatusOk, out[id])
				} else {
					end(l, id, event.ToolStatusError, "")
				}
			}
			run(c.first, c.firstOK)
			want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateRunning, 0)
			run(c.second, c.secondOK)
			s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, c.state, 0)
			if s.Count != c.count || len(l.f.Passes()) != c.passes {
				t.Errorf("count %d, passes %+v", s.Count, l.f.Passes())
			}
		})
	}
}

// A review that failed and is begun again takes the failed one's place, beside the others or after them; one of another
// worktree does not.
func TestCodeReviewer_failedAgain(t *testing.T) {
	fail := func(l *log, id string) {
		l.parent = id
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id + "s", Status: event.ToolStatusError})
		l.parent = ""
		l.done(id)
	}
	for name, c := range map[string]struct {
		dir   string
		after bool // begun once the round is over
		state event.CourseState
		count int
	}{
		"beside the other": {"/b", false, event.CourseStateDone, 5},
		"after the other":  {"/b", true, event.CourseStateDone, 3},
		"another worktree": {"/c", false, event.CourseStatePending, 0},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
			l.reviewerOf("a", "/a", "").reviewerOf("b", "/b", "")
			fail(l, "b")
			again := func() { l.reviewerOf("b2", c.dir, result(3)).done("b2") }
			if !c.after {
				again()
			}
			l.parent = "a"
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "as", Status: event.ToolStatusOk, Output: result(2)})
			l.parent = ""
			l.done("a")
			if c.after {
				want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
				again()
			}
			if s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, c.state, 0); s.Count != c.count {
				t.Errorf("count %d, want %d", s.Count, c.count)
			}
		})
	}
}

// A run whose end never came ends with its turn: it holds no later review open.
func TestCodeReviewer_lostWithItsTurn(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").reviewer("r1", "")
	l.add(event.KindTurnEnded, event.TurnEnded{})
	want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
	l.add(event.KindTurnStarted, event.TurnStarted{})
	l.reviewer("r2", result(1)).done("r2")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateDone, 0); s.Count != 1 {
		t.Errorf("count %d", s.Count)
	}
}

// reviewStep wants the code review at state with this count and cut.
func (l *log) reviewStep(state event.CourseState, count int, cut bool) *log {
	l.t.Helper()
	if s := want(l.t, l.f.Steps(nil), event.CourseStepIdCodeReview, state, 0); s.Count != count || s.Cut != cut {
		l.t.Fatalf("code review %+v, want count %d, cut %v", s, count, cut)
	}
	return l
}

// reviewerEnds ends the open skill call of reviewerOf(id, dir, "") and the subagent with it.
func (l *log) reviewerEnds(id string, st event.ToolStatus, out string) *log {
	l.parent = id
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: id + "s", Status: st, Output: out})
	l.parent = ""
	return l.done(id)
}

// fix is an implementer run, begun and ended.
func (l *log) fix(id string) *log { return l.agent(id, "implementer").done(id) }

// commits is a git commit the orchestrator makes itself.
func (l *log) commits(id string) *log { return l.bash(id, "git commit -am fix", event.ToolStatusOk) }

const (
	reviewDone  = event.CourseStateDone
	reviewStale = event.CourseStateStale
)

// 10 findings and more: the first work after the review leaves its stamp stale, with its findings. Without work, and
// with fewer, it stays done.
func TestReviewDebt_heavy(t *testing.T) {
	ok, failed := event.ToolStatusOk, event.ToolStatusError
	for name, c := range map[string]struct {
		run   func(l *log)
		state event.CourseState // after the work
		count int
		cut   bool
	}{
		"10":   {func(l *log) { l.reviewer("r", result(10)).done("r") }, reviewStale, 10, false},
		"9":    {func(l *log) { l.reviewer("r", result(9)).done("r") }, reviewDone, 9, false},
		"cut":  {func(l *log) { l.reviewAt("r", "high", "Result:\n[", ok, true) }, reviewStale, 0, true},
		"none": {func(l *log) { l.reviewer("r", result(0)).done("r") }, reviewDone, 0, false},
		"9 and 9 side by side": {func(l *log) {
			l.reviewerOf("a", "/a", "").reviewerOf("b", "/b", "").reviewerEnds("b", ok, result(9)).reviewerEnds("a", ok, result(9))
		}, reviewStale, 18, false},
		"9 and 9 one after another": {func(l *log) {
			l.reviewerOf("a", "/a", result(9)).done("a").reviewerOf("b", "/b", result(9)).done("b")
		}, reviewStale, 18, false},
		"12, then 3 of the same worktree": {func(l *log) {
			l.reviewerOf("a", "/a", result(12)).done("a").reviewerOf("b", "/a", result(3)).done("b")
		}, reviewDone, 3, false},
		"12, then a failed one": {func(l *log) {
			l.reviewerOf("a", "/a", result(12)).done("a").reviewerOf("b", "/a", "").reviewerEnds("b", failed, "")
		}, reviewStale, 12, false},
	} {
		for work, do := range map[string]func(l *log){
			"fix run": func(l *log) { l.implement("f1", "fixes") },
			"commit":  func(l *log) { l.commits("c") },
			"background commit": func(l *log) {
				l.background("c", "git commit -am fix", "").taskEnded("c", event.TaskEndStatusCompleted)
			},
		} {
			t.Run(name+", "+work, func(t *testing.T) {
				l := builtLog(t)
				c.run(l)
				want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, reviewDone, 0)
				if _, _, stale := l.f.ReviewDebt(); stale {
					t.Fatal("a debt before any work")
				}
				do(l)
				l.reviewStep(c.state, c.count, c.cut)
				count, cut, stale := l.f.ReviewDebt()
				if stale != (c.state == reviewStale) || stale && (count != c.count || cut != c.cut) {
					t.Fatalf("debt %d %v %v", count, cut, stale)
				}
				wantReplay(t, l)
			})
		}
	}
}

// Work between two light reviews of two worktrees: they are no one review. A command that failed or leaves the
// branch's work alone is no work.
func TestReviewDebt_whatIsWork(t *testing.T) {
	l := builtLog(t).reviewerOf("a", "/a", result(9)).done("a").commits("c1").reviewerOf("b", "/b", result(9)).done("b")
	l.commits("c2").reviewStep(reviewDone, 9, false)

	l = builtLog(t).review("r", result(12)).bash("g", "git fetch origin", event.ToolStatusOk).
		bash("c", "git commit -am fix", event.ToolStatusError).reviewStep(reviewDone, 12, false)
	l.commits("c2").reviewStep(reviewStale, 12, false)
}

// The further review closes the debt for the cycle: no work after it, whatever it found, makes its stamp stale.
func TestReviewDebt_paidOnce(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).fix("f1").commits("c1").review("r2", result(11)).reviewStep(reviewDone, 11, false)
	wantBacks(t, l.f.Backs(nil), event.CourseBack{From: event.CourseStepIdFixes, To: event.CourseStepIdCodeReview, Count: 1})
	l.fix("f2").commits("c2").reviewStep(reviewDone, 11, false)
	l.review("r3", result(20)).fix("f3").reviewStep(reviewDone, 20, false)
	if v := l.f.CheckIn("gh pr merge 3", "", pushed); len(v.Missing) != 0 {
		t.Fatalf("missing %v", v.Missing)
	}
	wantReplay(t, l)
}

// A review that did not see all the fixes is not the further one: begun while a run was open, or work began while it
// ran. Its pass is listed, the next one counts.
func TestReviewDebt_reviewBesideWork(t *testing.T) {
	ok := event.ToolStatusOk
	for name, beside := range map[string]func(l *log){
		"begun during a fix": func(l *log) {
			l.agent("f2", "implementer").reviewer("r2", "").done("f2").reviewerEnds("r2", ok, result(0))
		},
		"a fix begins": func(l *log) {
			l.reviewer("r2", "").agent("f2", "implementer").reviewerEnds("r2", ok, result(0)).done("f2")
		},
		"a commit": func(l *log) { l.reviewer("r2", "").commits("c2").reviewerEnds("r2", ok, result(0)) },
	} {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t).review("r1", result(12)).fix("f1")
			beside(l)
			l.reviewStep(reviewStale, 12, false)
			if p := l.f.Passes(); len(p) != 2 || p[1].End == nil {
				t.Fatalf("passes %+v", p)
			}
			if s := want(t, l.f.Steps(nil), event.CourseStepIdUnits, reviewDone, 0); s.Count != 1 {
				t.Fatalf("units %+v: a fix counted as one", s)
			}
			l.reviewer("r3", result(1)).done("r3").reviewStep(reviewDone, 1, false)
			wantReplay(t, l)
		})
	}
}

// Work beside the heavy review itself, one of its worktrees still under review: stale once the round is over, however
// it ends.
func TestReviewDebt_workDuringTheFirstRound(t *testing.T) {
	for _, st := range []event.ToolStatus{event.ToolStatusOk, event.ToolStatusError} {
		l := builtLog(t).reviewerOf("a", "/a", "").reviewerOf("b", "/b", "").reviewerEnds("a", event.ToolStatusOk, result(10)).
			commits("c1")
		want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, event.CourseStateRunning, 0)
		l.reviewerEnds("b", st, result(0)).reviewStep(reviewStale, 10, false)
		l.review("r2", result(0)).reviewStep(reviewDone, 0, false)
	}
}

// Runs while the stamp is stale are fixes, and a further review that failed leaves it stale.
func TestReviewDebt_fixesAndFailedReview(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).fix("f1").fix("f2").
		reviewAt("r2", "medium", "", event.ToolStatusError, false).reviewStep(reviewStale, 12, false).fix("f3")
	steps := l.reviewStep(reviewStale, 12, false).f.Steps(nil)
	if s := want(t, steps, event.CourseStepIdFixes, reviewDone, 0); s.Count != 3 {
		t.Fatalf("fixes %+v", s)
	}
	if s := want(t, steps, event.CourseStepIdUnits, reviewDone, 0); s.Count != 1 {
		t.Fatalf("units %+v", s)
	}
	l.review("r3", result(0)).reviewStep(reviewDone, 0, false)
	wantReplay(t, l)
}

// A unit's start that never came about puts the stamp back, unless other work came meanwhile; one more after it is the
// first work again.
func TestReviewDebt_unitNeverStarted(t *testing.T) {
	create := func(l *log, id string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "fix"})})
	}
	refused := func(l *log, id string) {
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusError})
	}
	l := builtLog(t).review("r1", result(12))
	create(l, "s1")
	create(l, "s2")
	l.reviewStep(reviewStale, 12, false)
	refused(l, "s1")
	l.reviewStep(reviewStale, 12, false)
	refused(l, "s2")
	l.reviewStep(reviewDone, 12, false)
	create(l, "s3")
	l.commits("c1")
	refused(l, "s3")
	l.reviewStep(reviewStale, 12, false)
	wantReplay(t, l)

	// One refused between two light reviews splits them not.
	l = builtLog(t).reviewerOf("a", "/a", result(9)).done("a")
	create(l, "s1")
	refused(l, "s1")
	l.reviewerOf("b", "/b", result(9)).done("b").commits("c1").reviewStep(reviewStale, 18, false)

	// A message to an implementer, not delivered: the same, also with a commit beside it.
	at := func() *log {
		l := newLog(t).proposed().approved().session("c1", "u1", "")
		l.add(event.KindChildReported, event.ChildReported{Session: "u1", Outcome: event.ReportOutcomeDone})
		return l.review("r1", result(12))
	}
	at().sendFailed("m1", "u1").reviewStep(reviewDone, 12, false).commits("c1").reviewStep(reviewStale, 12, false)
	at().sendStarted("m1", "u1").commits("c1").sendEnded("m1", event.ToolStatusError).reviewStep(reviewStale, 12, false)
}

// The build's first unit takes back a review of the mock round's commits whole: nothing is owed for it.
func TestReviewDebt_reviewBeforeTheBuild(t *testing.T) {
	l := newLog(t).proposed().approved().review("r0", result(12)).implement("u1", "x").edit("u1", "e1", "a.go", 1, 0).done("u1")
	l.reviewStep(event.CourseStatePending, 0, false).commits("c1").reviewStep(event.CourseStatePending, 0, false)
	l.review("r1", result(2)).fix("f1").reviewStep(reviewDone, 2, false)
}

// Every way to merge is refused while the stamp is stale, and the refusal leaves it stale; the owner's override lets
// it through.
func TestReviewDebt_guard(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).commits("c1")
	l.saw(pushed)
	for _, cmd := range []string{"gh pr merge 7 --rebase", landCmd, "git push origin HEAD:master"} {
		if v := l.f.CheckIn(cmd, "", pushed); !slices.Equal(v.Missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
			t.Errorf("%s: missing %v", cmd, v.Missing)
		}
	}
	const merge = "gh pr merge 7 --rebase"
	l.add(event.KindCourseRefused, event.CourseRefused{Command: merge, Head: "c3",
		Missing: []event.CourseStepId{event.CourseStepIdCodeReview}})
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateRefused, 0)
	want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, reviewStale, 0)
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	if v := l.f.CheckIn(merge, "", pushed); len(v.Missing) != 0 {
		t.Fatalf("overridden, missing %v", v.Missing)
	}
	l.bash("m", merge, event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStateOverridden, 0)
}

// Work after the merge makes nothing stale, and the next cycle owes nothing for the last one's review.
func TestReviewDebt_mergedAndNextCycle(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).bash("m", "gh pr merge 7", event.ToolStatusOk).commits("c1")
	l.reviewStep(reviewDone, 12, false)
	l.fix("u2").reviewStep(event.CourseStatePending, 0, false)
	l.review("r2", result(3)).fix("f1").reviewStep(reviewDone, 3, false)

	// A new plan while a debt is owed.
	l = builtLog(t).review("r1", result(12)).commits("c1").reviewStep(reviewStale, 12, false).proposed().approved()
	if _, _, stale := l.f.ReviewDebt(); stale {
		t.Fatal("the new cycle owes the old one's review")
	}
	l.fix("u2").review("r2", result(10)).fix("f1").reviewStep(reviewStale, 10, false)
}
