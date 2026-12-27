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
	want := []event.CourseObjection{{Claim: "a long claim", Why: "b", Change: "c", Pass: 1, Session: "rv1"},
		{Claim: "d", Why: "e", Change: "f", Pass: 1, Session: "rv1"}}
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
		wantObjections := []event.CourseObjection{{Claim: "a", Why: "b", Change: "c", Pass: 1, Session: "rv1"},
			{Claim: "d", Why: "e", Change: "f", Pass: 1, Session: "rv2"},
			{Claim: "a", Why: "b", Change: "c", Pass: 1, Session: "rv2"}}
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
	one := event.CourseCheckAnswer{Session: "rv1", Pass: 1, Provider: flash.Provider, Model: flash.Model}
	answers(l, one)
	l.waited("w2", "rv2", "I could not read it.")
	answers(l, one)

	l.proposed().rejected().send("s1", "rv2")
	l.waited("w3", "rv2", "OBJECTIONS: 2\n  1. a → b\n  2. c → d")
	two := event.CourseCheckAnswer{Session: "rv2", Pass: 2, Count: 2, Provider: mimo.Provider, Model: mimo.Model}
	answers(l, one, two)
	// Cut short behind its block: it did not review the plan.
	l.proposed().rejected().send("s2", "rv1").waitedAt("w4", "rv1", "failed", "OBJECTIONS: 1\n  1. a → b")
	answers(l, one, two)

	l.proposed().approved()
	answers(l, one, two)
	l.session("c2", "rv3", "plan-reviewer")
	answers(l)
}

// says is a text of the session itself.
func (l *log) says(text string) *log {
	return l.add(event.KindAssistantText, event.AssistantText{BlockID: "b", Text: text})
}

// checkedByTwo is a spec session whose round of two answered pass 1: s-rv1 with a and b, s-rv2 with c.
func checkedByTwo(t *testing.T) *log {
	l := newSpecLog(t).roundStart("c1", []string{"s-rv1", "s-rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	return l.waitedAll("w1", map[string]string{"s-rv1": "OBJECTIONS: 2\n1. a\n2. b", "s-rv2": "OBJECTIONS: 1\n1. c"},
		"s-rv1", "s-rv2")
}

// wantVerdicts compares each objection as "<claim> <session> <verdict> <reason> <models>".
func wantVerdicts(t *testing.T, l *log, want ...string) {
	t.Helper()
	var got []string
	for _, o := range l.f.Objections() {
		got = append(got, fmt.Sprintf("%s %s %s %s %d", o.Claim, o.Session, o.Verdict, o.Reason, o.Models))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("objections %q, want %q", got, want)
	}
	wantReplay(t, l)
}

func TestVerdicts_ofARound(t *testing.T) {
	for _, c := range []struct {
		name  string
		texts []string
		want  []string
	}{
		{"same point, its verdict further down", []string{"VERDICTS: 3\ns-rv1 1 taken\ns-rv1 2 = s-rv2 1\ns-rv2 1 rejected → no"},
			[]string{"a s-rv1 taken  0", "b s-rv1 rejected no 2", "c s-rv2 rejected no 2"}},
		{"unknown objections, a cut id", []string{"VERDICTS: 4\ns-rv1 3 taken\nrv 1 taken\nx 1 taken\nrv2 1 taken"},
			[]string{"a s-rv1   0", "b s-rv1   0", "c s-rv2 taken  0"}},
		{"same point as one without a verdict", []string{"VERDICTS: 2\ns-rv1 1 = s-rv2 1\ns-rv1 2 = s-rv1 2"},
			[]string{"a s-rv1   0", "b s-rv1   0", "c s-rv2   0"}},
		{"same point twice from one reviewer", []string{"VERDICTS: 2\ns-rv1 1 = s-rv1 2\ns-rv1 2 taken"},
			[]string{"a s-rv1 taken  0", "b s-rv1 taken  0", "c s-rv2   0"}},
		{"a later block replaces what it names", []string{
			"VERDICTS: 3\ns-rv1 1 rejected → no\ns-rv1 2 = s-rv2 1\ns-rv2 1 rejected → never", "VERDICTS: 1\ns-rv2 1 taken"},
			[]string{"a s-rv1 rejected no 0", "b s-rv1 rejected never 0", "c s-rv2 taken  0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := checkedByTwo(t)
			for _, text := range c.texts {
				l.says(text)
			}
			wantVerdicts(t, l, c.want...)
		})
	}
}

// An answer read again takes its objections' verdicts and their group with it.
func TestVerdicts_answeredAgain(t *testing.T) {
	l := checkedByTwo(t).says("VERDICTS: 2\ns-rv1 1 = s-rv2 1\ns-rv2 1 taken")
	l.f.checkAnswered("OBJECTIONS: 1\n1. d", 1, "s-rv2")
	if got := l.f.Objections(); got[0].Models != 0 || got[2].Claim != "d" || got[2].Verdict != "" {
		t.Fatalf("objections %+v", got)
	}
}

func TestVerdicts_ofASubagentCheck(t *testing.T) {
	l := newLog(t).proposed().checked("pr1", "OBJECTIONS: 2\n1. a\n2. b")
	l.parent = "pr1"
	l.says("VERDICTS: 1\n1 rejected → a subagent's own word")
	l.parent = ""
	wantVerdicts(t, l, "a    0", "b    0")
	l.says("VERDICTS: 2\n1 taken\n2 rejected → no")
	wantVerdicts(t, l, "a  taken  0", "b  rejected no 0")
}

func TestVerdicts_ofTheNewestPass(t *testing.T) {
	l := checkedByTwo(t).says("VERDICTS: 1\ns-rv1 1 rejected → no").proposed().rejected().send("s1", "s-rv1")
	l.waited("w2", "s-rv1", "OBJECTIONS: 1\n  1. d").says("VERDICTS: 1\ns-rv1 1 taken")
	wantVerdicts(t, l, "a s-rv1 rejected no 0", "b s-rv1   0", "c s-rv2   0", "d s-rv1 taken  0")
}

// A failed reviewer asked again answers the next pass; the block judges its round as one.
func TestVerdicts_ofARetriedReviewer(t *testing.T) {
	l := newSpecLog(t).roundStart("c1", []string{"s-rv1", "s-rv2"}, []Model{flash, mimo})
	pcFinished(l, "c1", event.ToolStatusOk)
	l.waited("w1", "s-rv1", "OBJECTIONS: 2\n  1. a\n  2. b").waitedAt("w2", "s-rv2", "failed", "")
	l.send("s1", "s-rv2").waited("w3", "s-rv2", "OBJECTIONS: 1\n  1. c")
	l.says("VERDICTS: 4\n1 taken\ns-rv1 1 rejected → no\ns-rv1 2 taken\ns-rv2 1 = s-rv1 2")
	wantVerdicts(t, l, "a s-rv1 rejected no 0", "b s-rv1 taken  2", "c s-rv2 taken  2")
}

// A reviewer that raised nothing in a newer pass has no objection left to judge.
func TestVerdicts_ofAReviewerSatisfiedSince(t *testing.T) {
	l := checkedByTwo(t).proposed().rejected().send("s1", "s-rv1").waited("w2", "s-rv1", "OBJECTIONS: 0")
	l.says("VERDICTS: 2\ns-rv1 1 taken\ns-rv2 1 taken")
	wantVerdicts(t, l, "a s-rv1   0", "b s-rv1   0", "c s-rv2 taken  0")
}

// Unrated names what a VERDICTS block can still judge, nothing else: the guard holds the plan until it is empty.
func TestUnrated(t *testing.T) {
	again := func(l *log, answer string) *log {
		return l.proposed().rejected().send("s1", "s-rv1").waited("w2", "s-rv1", answer)
	}
	for _, c := range []struct {
		name string
		log  func(*testing.T) *log
		want []string
	}{
		{"no verdict", checkedByTwo, []string{"s-rv1 1", "s-rv1 2", "s-rv2 1"}},
		{"all judged, one as the same point", func(t *testing.T) *log {
			return checkedByTwo(t).says("VERDICTS: 3\ns-rv1 1 taken\ns-rv1 2 = s-rv2 1\ns-rv2 1 rejected → no")
		}, []string{}},
		{"some judged", func(t *testing.T) *log {
			return checkedByTwo(t).says("VERDICTS: 1\ns-rv1 1 taken")
		}, []string{"s-rv1 2", "s-rv2 1"}},
		{"a newer pass of one reviewer", func(t *testing.T) *log {
			return again(checkedByTwo(t), "OBJECTIONS: 1\n  1. d")
		}, []string{"s-rv2 1", "s-rv1 1"}},
		{"a newer pass without objections", func(t *testing.T) *log {
			return again(checkedByTwo(t), "OBJECTIONS: 0")
		}, []string{"s-rv2 1"}},
		{"a round without objections", func(t *testing.T) *log {
			l := newSpecLog(t).roundStart("c1", []string{"s-rv1"}, []Model{flash})
			return pcFinished(l, "c1", event.ToolStatusOk).waited("w1", "s-rv1", "OBJECTIONS: 0")
		}, []string{}},
		{"an approved plan's, put back by a message not delivered", func(t *testing.T) *log {
			l := checkedByTwo(t).proposed().approved()
			pcStarted(l, "s1", "mcp__flow__send_message", map[string]string{"session": "s-rv1", "text": "again"})
			return pcFinished(l, "s1", event.ToolStatusError)
		}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.log(t).f.Unrated(); got == nil || !slices.Equal(got, c.want) {
				t.Fatalf("unrated %#v, want %q", got, c.want)
			}
		})
	}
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
// answered.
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

// Reviews of two worktrees side by side: both count, the step is done once the last ended. One that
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
		"second fails": {"a", "b", true, false, event.CourseStatePending, 0, 1},
		"first fails":  {"a", "b", false, true, event.CourseStatePending, 0, 1},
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
				if d := l.f.ReviewDebt(); d != nil {
					t.Fatalf("before the work: debt %+v", d)
				}
				do(l)
				l.reviewStep(c.state, c.count, c.cut)
				if d := l.f.ReviewDebt(); (d != nil) != (c.state == reviewStale) || d != nil && (d.Count != c.count || d.Cut != c.cut) {
					t.Fatalf("debt %+v", d)
				}
				wantReplay(t, l)
			})
		}
	}
}

// Work between two light reviews of two worktrees: they are no one review. A command that leaves the branch's work
// alone is no work.
func TestReviewDebt_whatIsWork(t *testing.T) {
	l := builtLog(t).reviewerOf("a", "/a", result(9)).done("a").commits("c1").reviewerOf("b", "/b", result(9)).done("b")
	l.commits("c2").reviewStep(reviewDone, 9, false)

	l = builtLog(t).review("r", result(12)).bash("g", "git fetch origin", event.ToolStatusOk).
		reviewStep(reviewDone, 12, false)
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
		l.reviewerOf("a2", "/a", result(0)).done("a2").reviewerOf("b2", "/b", result(0)).done("b2").reviewStep(reviewDone, 0, false)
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
		l := newLog(t).proposed().approved().session("s1", "u1", "")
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

// Work after a merge may go into the cycle's next pull request: owed while git shows a branch still to merge. With
// nothing left the merged cycle stays done, whatever came after it, and so it does where git was not read (a replay).
func TestReviewDebt_afterAMerge(t *testing.T) {
	const reset, merge = "git fetch origin && git reset --hard origin/master", "gh pr merge 8"
	ok, review := event.ToolStatusOk, event.CourseStepIdCodeReview
	branch2 := []Git{{Repo: "o/r", Head: "d1", Pushed: "d1", Hook: true, Ahead: 1}}
	at := func() *log {
		l := builtLog(t).review("r1", result(12))
		l.saw(pushed)
		return l.bash("m", "gh pr merge 7 --rebase", ok)
	}
	for name, c := range map[string]struct {
		work  func(l *log)
		git   []Git
		state event.CourseState
	}{
		"late commit, nothing left":          {func(l *log) { l.commits("c1") }, []Git{{Repo: "o/r", Head: "d1", Hook: true}}, reviewDone},
		"late commit, still the merged HEAD": {func(l *log) { l.commits("c1") }, pushed, reviewDone},
		"late commit, git not read":          {func(l *log) { l.commits("c1") }, nil, reviewDone},
		"second pull request":                {func(l *log) { l.bash("s", reset, ok).commits("c1") }, branch2, reviewStale},
		"reset to another commit":            {func(l *log) { l.bash("s", "git reset --hard HEAD~1", ok) }, branch2, reviewStale},
		"reset and work in one":              {func(l *log) { l.bash("s", reset+" && git cherry-pick a1", ok) }, branch2, reviewStale},
		"reset alone":                        {func(l *log) { l.bash("s", reset, ok) }, branch2, reviewDone},
	} {
		t.Run(name, func(t *testing.T) {
			l := at()
			c.work(l)
			l.saw(c.git)
			if s := want(t, l.f.Steps(c.git), review, c.state, 0); s.Count != 12 {
				t.Errorf("step %+v", s)
			}
			if d := l.f.ReviewDebt(); (d != nil) != (c.state == reviewStale) {
				t.Errorf("debt %+v", d)
			}
			if v := l.f.CheckIn(merge, "", c.git); slices.Contains(v.Missing, review) != (c.state == reviewStale) {
				t.Errorf("missing %v", v.Missing)
			}
		})
	}
	l := at().bash("s", reset, ok).commits("c1")
	want(t, l.f.Steps(branch2), review, reviewStale, 0)
	l.review("r2", result(1))
	want(t, l.f.Steps(branch2), review, reviewDone, 0)

	// Work before the merge that went in without its further review: the cycle merged through shows no debt either.
	l = builtLog(t).review("r1", result(12)).commits("c1")
	l.saw(pushed)
	want(t, l.f.Steps(pushed), review, reviewStale, 0)
	l.bash("m", "gh pr merge 7 --rebase", ok)
	want(t, l.f.Steps(pushed), review, reviewDone, 0)
}

// The next cycle owes nothing for the last one's review.
func TestReviewDebt_mergedAndNextCycle(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).bash("m", "gh pr merge 7", event.ToolStatusOk)
	l.fix("u2").reviewStep(event.CourseStatePending, 0, false)
	l.review("r2", result(3)).fix("f1").reviewStep(reviewDone, 3, false)

	// A new plan while a debt is owed.
	l = builtLog(t).review("r1", result(12)).commits("c1").reviewStep(reviewStale, 12, false).proposed().approved()
	if d := l.f.ReviewDebt(); d != nil {
		t.Fatalf("the new cycle owes the old one's review: %+v", d)
	}
	l.fix("u2").review("r2", result(10)).fix("f1").reviewStep(reviewStale, 10, false)
}

// The further review has to cover every worktree of the heavy one, in one round or several; work in between asks for
// the ones before it again. The debt names those still missing.
func TestReviewDebt_everyWorktree(t *testing.T) {
	ok := event.ToolStatusOk
	heavy := func() *log {
		return builtLog(t).reviewerOf("a", "/a", result(9)).done("a").reviewerOf("b", "/b", result(9)).done("b").fix("f1")
	}
	l := heavy()
	if d := l.f.ReviewDebt(); d == nil || !slices.Equal(d.Missing, []string{"/a", "/b"}) {
		t.Fatalf("debt %+v", d)
	}
	l.reviewerOf("a2", "/a", result(0)).done("a2").reviewStep(reviewStale, 18, false)
	if d := l.f.ReviewDebt(); d == nil || !slices.Equal(d.Missing, []string{"/b"}) {
		t.Fatalf("after /a: debt %+v", d)
	}
	l.reviewerOf("b2", "/b", result(1)).done("b2").reviewStep(reviewDone, 1, false)
	heavy().reviewerOf("a2", "/a", "").reviewerOf("b2", "/b", "").reviewerEnds("a2", ok, result(1)).
		reviewerEnds("b2", ok, result(2)).reviewStep(reviewDone, 3, false)
	l = heavy().reviewerOf("a2", "/a", result(0)).done("a2").commits("c2").reviewerOf("b2", "/b", result(0)).done("b2").
		reviewStep(reviewStale, 18, false).reviewerOf("a3", "/a", result(0)).done("a3").reviewStep(reviewDone, 0, false)
	wantBacks(t, l.f.Backs(nil), event.CourseBack{From: event.CourseStepIdFixes, To: event.CourseStepIdCodeReview, Count: 1})
	wantReplay(t, l)

}

// A path no call ever got through is no worktree to cover, and covering it alone covers nothing.
func TestReviewDebt_failedWorktree(t *testing.T) {
	ok, failed := event.ToolStatusOk, event.ToolStatusError
	mistyped := func() *log {
		return builtLog(t).reviewerOf("a", "/a", "").reviewerOf("b", "/b", "").reviewerEnds("a", ok, result(12)).
			reviewerEnds("b", failed, "").fix("f1").reviewStep(reviewStale, 12, false)
	}
	mistyped().reviewerOf("a2", "/a", result(0)).done("a2").reviewStep(reviewDone, 0, false)
	mistyped().reviewerOf("b2", "/b", result(0)).done("b2").reviewStep(reviewStale, 12, false)
}

// A further review that names no worktree, or one the heavy review did not, read the whole diff from there: the
// worktrees were merged into one and removed. Not while a fix is open, nor without findings Flow can read, nor when the
// place is one of the heavy review's under another spelling.
func TestReviewDebt_wholeDiffFromElsewhere(t *testing.T) {
	heavy := func() *log {
		return builtLog(t).reviewerOf("a", "/w/a", result(9)).done("a").reviewerOf("b", "/w/b", result(9)).done("b").fix("f1")
	}
	heavy().review("r2", result(1)).reviewStep(reviewDone, 1, false)
	heavy().reviewerOf("c", "/w/main", result(1)).done("c").reviewStep(reviewDone, 1, false)
	heavy().review("r2", "I could not read the diff.").reviewStep(reviewStale, 18, false)
	heavy().agent("f2", "implementer").review("r2", result(1)).done("f2").reviewStep(reviewStale, 18, false)
	for _, same := range []string{"a", "../a", "/w/a/ui", "/w/a/"} {
		l := heavy().reviewerOf("a2", same, result(0)).done("a2").reviewStep(reviewStale, 18, false)
		if d := l.f.ReviewDebt(); d == nil || !slices.Equal(d.Missing, []string{"/w/b"}) {
			t.Errorf("%s: debt %+v", same, d)
		}
	}
	// One worktree in another: each is its own.
	builtLog(t).reviewerOf("a", "/w", result(9)).done("a").reviewerOf("b", "/w/b", result(9)).done("b").fix("f1").
		reviewerOf("b2", "/w/b", result(0)).done("b2").reviewStep(reviewStale, 18, false)
}

// A command whose end nobody saw counts as the work it was to do: one in the background given up with its agent
// process, one in the foreground whose turn ended without it.
func TestReviewDebt_lostCommand(t *testing.T) {
	gone := func(l *log) {
		l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost})
	}
	for cmd, state := range map[string]event.CourseState{
		"git commit -am fix && git push": reviewStale, "git commit -am fix": reviewStale, "git push": reviewDone,
	} {
		l := builtLog(t).review("r1", result(12)).background("c1", cmd, "")
		gone(l)
		l.reviewStep(state, 12, false)
		wantReplay(t, l)
		l = builtLog(t).review("r1", result(12)).shellStarted("c1", cmd).turnEnded().reviewStep(state, 12, false)
		wantReplay(t, l)
	}
	// Called before the review began, it is work of before it.
	l := builtLog(t).background("c1", "git commit -am fix", "").review("r1", result(12))
	gone(l)
	l.reviewStep(reviewDone, 12, false)
	// Called while it ran, given up by a restart right after it.
	l = builtLog(t).reviewer("r1", "").background("c1", "git commit -am fix", "").reviewerEnds("r1", event.ToolStatusOk, result(12))
	l.f.Recovered()
	l.reviewStep(reviewStale, 12, false)
}

// A unit or session open when the heavy review ran committed what it had not seen, at the latest when it ended.
func TestReviewDebt_unitEndsAfterTheReview(t *testing.T) {
	for name, c := range map[string]struct{ begin, end func(l *log) }{
		"run": {func(l *log) { l.agent("u2", "implementer") }, func(l *log) { l.done("u2") }},
		"session": {func(l *log) { l.session("s1", "c1", "") }, func(l *log) {
			l.add(event.KindChildReported, event.ChildReported{Session: "c1", Outcome: event.ReportOutcomeDone})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t)
			c.begin(l)
			l.review("r1", result(12)).reviewStep(reviewDone, 12, false)
			c.end(l)
			l.reviewStep(reviewStale, 12, false).review("r2", result(0)).reviewStep(reviewDone, 0, false)
			wantReplay(t, l)
		})
	}
}

// A fix session that hung and was ended runs no more: the further review counts. An end_session that failed ended
// nothing.
func TestReviewDebt_endedFixSession(t *testing.T) {
	for st, state := range map[event.ToolStatus]event.CourseState{event.ToolStatusOk: reviewDone, event.ToolStatusError: reviewStale} {
		l := builtLog(t).review("r1", result(12)).session("s1", "f1", "")
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "e1", Name: "mcp__flow__end_session", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"session": "f1"})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "e1", Status: st})
		fixes := event.CourseStateRunning
		if st == event.ToolStatusOk {
			fixes = event.CourseStateDone
		}
		want(t, l.f.Steps(nil), event.CourseStepIdFixes, fixes, 0)
		l.review("r2", result(0))
		want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, state, 0)
		wantReplay(t, l)
	}
}

// A command that failed after its commit is work; one whose commit itself failed, that never ran or was refused is not.
func TestReviewDebt_failedChain(t *testing.T) {
	failed := event.ToolStatusError
	for _, c := range []struct {
		cmd    string
		status event.ToolStatus
		state  event.CourseState
	}{
		{"git commit -am fix && git push", failed, reviewStale},
		{"git commit -am fix && git push", event.ToolStatusInterrupted, reviewStale},
		{"git commit -am fix && git push", event.ToolStatusDenied, reviewDone},
		{"git commit -m \"a; b\" && git push", failed, reviewStale},
		{"bash -c 'cd /w; git commit -am fix; git push'", failed, reviewStale},
		{"git commit -am fix", failed, reviewDone},
		{"cd /w && git commit -am fix", failed, reviewDone},
		{"git commit -m 'one; two' 2>&1", failed, reviewDone},
		{"git commit -m \"$(cat <<'EOF'\none\n\ntwo\nEOF\n)\"", failed, reviewDone},
	} {
		l := builtLog(t).review("r1", result(12)).bash("c1", c.cmd, c.status)
		if s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, c.state, 0); s.Count != 12 {
			t.Errorf("%s: %+v", c.cmd, s)
		}
	}
	builtLog(t).review("r1", result(12)).background("c1", "git commit -am fix && git push", "").
		taskEnded("c1", event.TaskEndStatusFailed).reviewStep(reviewStale, 12, false)

	// One refused for the gate alone ran nothing.
	const refused = "git commit -am fix && gh pr merge 7"
	l := builtLog(t).review("r1", result(12))
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash, Command: refused})
	l.add(event.KindCourseRefused, event.CourseRefused{Command: refused, Head: "c3",
		Missing: []event.CourseStepId{event.CourseStepIdGate}})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: failed}).reviewStep(reviewDone, 12, false)
}

// A commit in a shell's script or a substitution is work as any other, for the debt and the acceptance alike.
func TestChangesWork_inAScript(t *testing.T) {
	for cmd, work := range map[string]bool{
		`bash -lc "git commit -am fix && git push"`:      true,
		`sh -c 'git commit -am fix'`:                     true,
		`sudo -u x bash -c "cd /w && git commit -am f"`:  true,
		`eval "git revert HEAD"`:                         true,
		`echo "$(git commit -am fix)"`:                   true,
		"out=`git cherry-pick a1`":                       true,
		`bash -lc "git push && git status"`:              false,
		`echo "$(git log -1)"`:                           false,
		`grep -n "git commit" a.go`:                      false,
		`bash -c "git reset --hard HEAD~1 && git clean"`: true,
	} {
		if got := changesWork(cmd); got != work {
			t.Errorf("%s: %v", cmd, got)
			continue
		}
		state := reviewDone
		if work {
			state = reviewStale
		}
		builtLog(t).review("r1", result(12)).bash("c1", cmd, event.ToolStatusOk).reviewStep(state, 12, false)
	}
}

// builtTwo is a build over the worktrees of o/a and o/b.
func builtTwo(t *testing.T) *log {
	return newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"}).
		proposed().approved().fix("u1")
}

// twoTreesGit is builtTwo's git with commits of its own in both, pushed.
var twoTreesGit = []Git{{Repo: "o/a", Dir: "/w/s/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
	{Repo: "o/b", Dir: "/w/s/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: 1}}

// A command that commits and merges at once is judged before the commit: a heavy review not followed by its further
// one is lacking, in one repository and where the merge's cannot be told.
func TestReviewDebt_commitAndMergeInOne(t *testing.T) {
	const cmd = "git commit -am fix && git push && gh pr merge 7"
	review := []event.CourseStepId{event.CourseStepIdCodeReview}
	l := builtLog(t).review("r1", result(12))
	if v := l.f.CheckIn(cmd, "", pushed); !slices.Equal(v.Missing, review) {
		t.Fatalf("missing %v", v.Missing)
	}
	// Only what comes before the merge is in it.
	for _, after := range []string{"", " --rebase && git fetch origin && git reset --hard origin/master",
		" && git reset --hard HEAD~1", " && git commit -am next"} {
		if v := l.f.CheckIn("gh pr merge 7"+after, "", pushed); len(v.Missing) != 0 {
			t.Fatalf("merge first%s: missing %v", after, v.Missing)
		}
	}
	l.commits("c1").review("r2", result(12))
	if v := l.f.CheckIn(cmd, "", pushed); len(v.Missing) != 0 {
		t.Fatalf("after the further review: missing %v", v.Missing)
	}
	if v := builtLog(t).review("r1", result(9)).f.CheckIn(cmd, "", pushed); len(v.Missing) != 0 {
		t.Fatalf("after a light review: missing %v", v.Missing)
	}
	l = builtTwo(t).review("r1", result(12))
	if v := l.f.CheckIn("cd $X && "+cmd, "/w/s/a", twoTreesGit); !slices.Equal(v.Missing, review) {
		t.Fatalf("an unknown repository: missing %v", v.Missing)
	}
}

// The refusal of such a command shows what it waits for: the review stale, the merge refused, until the further review
// is through, the owner lets it pass or a new cycle begins.
func TestReviewDebt_commitAndMergeRefused(t *testing.T) {
	const cmd = "git commit -am fix && git push && gh pr merge 7"
	refused := func() *log {
		l := builtLog(t).review("r1", result(12))
		l.shellStarted("m", cmd)
		v := l.f.CheckIn(cmd, "", pushed)
		l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd, Head: v.Head, Missing: v.Missing})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusError})
		want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateRefused, 0)
		if d := l.f.ReviewDebt(); d == nil || d.Count != 12 {
			t.Fatalf("debt %+v", d)
		}
		return l.reviewStep(reviewStale, 12, false)
	}
	l := refused()
	wantReplay(t, l)
	l.review("r2", result(1)).reviewStep(reviewDone, 1, false)
	if v := l.f.CheckIn(cmd, "", pushed); len(v.Missing) != 0 {
		t.Fatalf("after the further review: missing %v", v.Missing)
	}

	l = refused()
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: l.f.CheckIn(cmd, "", pushed).Head})
	if v := l.f.CheckIn(cmd, "", pushed); len(v.Missing) != 0 {
		t.Fatalf("overridden: missing %v", v.Missing)
	}

	l = refused().proposed().approved()
	want(t, l.f.Steps(pushed), event.CourseStepIdCodeReview, event.CourseStatePending, 0)
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
}

// One of two repositories merged, the other still to merge: work after it is stale in either, whether git was read
// before it or only now (a replay), and done once both are merged.
func TestReviewDebt_oneOfTwoMerged(t *testing.T) {
	for _, read := range []bool{true, false} {
		for cmd, state := range map[string]event.CourseState{
			"cd /w/s/b && git commit -am fix":            reviewStale,
			"cd $DIR && git commit -am fix":              reviewStale,
			"git -C /w/s/a commit -am changelog":         reviewStale,
			"git -C /w/s/a reset --hard origin/master":   reviewDone,
			"git -C /w/s/a reset --hard origin/flow/top": reviewStale,
		} {
			l := builtTwo(t).review("r1", result(12))
			if read {
				l.saw(twoTreesGit)
			}
			l.bashIn("m", "gh pr merge 1", "/w/s/a", event.ToolStatusOk)
			want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 0)
			if read {
				l.saw(twoTreesGit)
			}
			l.bashIn("c", cmd, "/w/s/a", event.ToolStatusOk)
			if s := want(t, l.f.Steps(twoTreesGit), event.CourseStepIdCodeReview, state, 0); s.Count != 12 {
				t.Errorf("%s, git read %v: %+v", cmd, read, s)
			}
			v := l.f.CheckIn("gh pr merge 2", "/w/s/b", twoTreesGit)
			if slices.Contains(v.Missing, event.CourseStepIdCodeReview) != (state == reviewStale) {
				t.Errorf("%s, git read %v: missing %v", cmd, read, v.Missing)
			}
			l.saw(twoTreesGit)
			l.bashIn("m2", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
			if read {
				want(t, l.f.Steps(twoTreesGit), event.CourseStepIdCodeReview, reviewDone, 0)
			}
		}
	}
}

// The worktree is the args' first absolute path, else the word after the level; two reviews that name none are two.
func TestReviewDebt_target(t *testing.T) {
	for args, want := range map[string]string{
		"high /w/a origin/master...HEAD": "/w/a", "/w/a origin/master...HEAD": "/w/a", "/w/a/ HEAD~1...HEAD": "/w/a",
		"medium \"/w/a\" x": "/w/a", "high origin/master...HEAD": "", "high": "", "": "",
		"high repo-a origin/master...HEAD": "repo-a", "repo-a origin/master...HEAD": "repo-a", "ultra ./repo-a/ x": "repo-a",
		"high --comment ../b HEAD~1..HEAD": "../b", "--fix": "", "main..HEAD": "",
	} {
		if got := reviewTarget(args); got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
	call := func(l *log, id, args string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Skill", Kind: event.ToolKindOther,
			Input: raw(map[string]string{"skill": "code-review", "args": args})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: result(9)})
	}
	l := builtLog(t)
	call(l, "a", "/a origin/master...HEAD")
	call(l, "b", "/b origin/master...HEAD")
	l.commits("c1").reviewStep(reviewStale, 18, false)

	l = builtLog(t)
	call(l, "a", "high origin/master...HEAD")
	call(l, "b", "high origin/master...HEAD")
	l.commits("c1").reviewStep(reviewStale, 18, false).review("r2", result(0)).reviewStep(reviewDone, 0, false)

	l = builtLog(t)
	call(l, "a", "high repo-a origin/master...HEAD")
	call(l, "b", "high repo-b origin/master...HEAD")
	l.commits("c1").reviewStep(reviewStale, 18, false)
	call(l, "a2", "medium repo-a origin/master...HEAD")
	l.reviewStep(reviewStale, 18, false)
	call(l, "b2", "medium repo-b origin/master...HEAD")
	l.reviewStep(reviewDone, 9, false)
}

// Beside an open review, one without a name failed and another began: nobody can tell it is the same one again.
func TestCodeReviewer_unnamedFailedAgain(t *testing.T) {
	call := func(l *log, id, args string, st event.ToolStatus) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Skill", Kind: event.ToolKindOther,
			Input: raw(map[string]string{"skill": "code-review", "args": args})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Output: result(0)})
	}
	for args, state := range map[string]event.CourseState{"high": event.CourseStatePending, "high repo-a": reviewDone} {
		l := builtLog(t).reviewer("r", "")
		call(l, "x", args, event.ToolStatusError)
		call(l, "y", args, event.ToolStatusOk)
		l.reviewerEnds("r", event.ToolStatusOk, result(0))
		want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, state, 0)
	}
}

// A further review whose answer holds no findings Flow can read reviewed nothing for sure; an empty array and a cut
// output do count.
func TestReviewDebt_unreadableFurtherReview(t *testing.T) {
	at := func() *log { return builtLog(t).review("r1", result(12)).commits("c1") }
	at().review("r2", "I could not read the diff.").reviewStep(reviewStale, 12, false).
		review("r3", "Result:\n[]").reviewStep(reviewDone, 0, false)
	at().reviewAt("r2", "medium", "Result:\n[", event.ToolStatusOk, true).reviewStep(reviewDone, 0, true)
}

// A review before the build whose stamp is stale already goes with the first unit too: the build's own is a first one.
func TestReviewDebt_staleReviewBeforeTheBuild(t *testing.T) {
	l := newLog(t).proposed().approved().review("r0", result(12)).commits("c0").reviewStep(reviewStale, 12, false)
	l.implement("u1", "x").edit("u1", "e1", "a.go", 1, 0).done("u1").reviewStep(event.CourseStatePending, 0, false)
	l.review("r1", result(11)).reviewStep(reviewDone, 11, false).fix("f1").reviewStep(reviewStale, 11, false)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdUnits, reviewDone, 0); s.Count != 1 {
		t.Fatalf("units %+v", s)
	}
	wantReplay(t, l)

	// The first unit handed out by a message that was not delivered: the stamp and its debt are back.
	l = newLog(t).proposed().approved().session("s0", "u0", "")
	l.add(event.KindChildReported, event.ChildReported{Session: "u0", Outcome: event.ReportOutcomeDone})
	l.proposed().approved().review("r0", result(12)).commits("c0").sendFailed("m1", "u0").reviewStep(reviewStale, 12, false)
	l.review("r1", result(0)).reviewStep(reviewDone, 0, false)
}

// Work while worktrees of one round are still under review drops no result: the round counts whole.
func TestReviewDebt_roundStaysTogether(t *testing.T) {
	ok := event.ToolStatusOk
	for name, n := range map[string][2]int{"light each": {5, 8}, "heavy first": {10, 3}} {
		l := builtLog(t).reviewerOf("a", "/a", "").reviewerOf("b", "/b", "").reviewerEnds("a", ok, result(n[0])).commits("c1").
			reviewerEnds("b", ok, result(n[1]))
		if s := want(t, l.f.Steps(nil), event.CourseStepIdCodeReview, reviewStale, 0); s.Count != 13 {
			t.Errorf("%s: %+v", name, s)
		}
		wantReplay(t, l)
	}
}

// A command in the background is work from its call on: a review begun after it saw its commit, whenever the push
// behind it ends.
func TestReviewDebt_backgroundPush(t *testing.T) {
	const cmd = "git commit -am fix && git push"
	ok, ended := event.ToolStatusOk, event.TaskEndStatusCompleted
	for name, fixed := range map[string]bool{"after a fix run": true, "the commit alone": false} {
		t.Run(name, func(t *testing.T) {
			at := func() *log {
				l := builtLog(t).review("r1", result(12))
				if fixed {
					l.fix("f1")
				}
				return l.background("p", cmd, "")
			}
			l := at().reviewer("r2", "").taskEnded("p", ended).reviewerEnds("r2", ok, result(0)).reviewStep(reviewDone, 0, false)
			wantReplay(t, l)
			l.fix("f2").reviewStep(reviewDone, 0, false)
			// The push ends after the further review: that one was it.
			at().reviewer("r2", result(11)).done("r2").taskEnded("p", ended).commits("c2").reviewStep(reviewDone, 11, false)
		})
	}
	// Called before the first review began: nothing changed since.
	builtLog(t).background("p", cmd, "").review("r1", result(12)).taskEnded("p", ended).reviewStep(reviewDone, 12, false).
		commits("c1").reviewStep(reviewStale, 12, false)
	// Called while the further review ran: it may have missed the commit.
	builtLog(t).review("r1", result(12)).fix("f1").reviewer("r2", "").background("p", cmd, "").taskEnded("p", ended).
		reviewerEnds("r2", ok, result(0)).reviewStep(reviewStale, 12, false)
}

// A refused start during the further review: that review saw everything after all.
func TestReviewDebt_unitNeverStartedDuringTheFurtherReview(t *testing.T) {
	l := builtLog(t).review("r1", result(12)).fix("f1").reviewer("r2", "")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "s1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "fix"})})
	l.reviewerEnds("r2", event.ToolStatusOk, result(4)).reviewStep(reviewStale, 12, false)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "s1", Status: event.ToolStatusError})
	l.reviewStep(reviewDone, 4, false).commits("c1").reviewStep(reviewDone, 4, false)
	wantBacks(t, l.f.Backs(nil), event.CourseBack{From: event.CourseStepIdFixes, To: event.CourseStepIdCodeReview, Count: 1})
	wantReplay(t, l)
}
