package course

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// mergedLog is a planned cycle run to a done merge of pull request 7: a unit, a review, a fix, a review again, the
// gate, the merge. It returns the time the merge ended.
func mergedLog(t *testing.T) (*log, time.Time) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1").review("r1", twoFindings).
		agent("f1", "implementer").done("f1").commit("c3")
	// A fix after the review and before the merge is a fix, as ever.
	if s := want(t, l.f.Steps(nil), event.CourseStepIdFixes, event.CourseStateDone, 1); s.Count != 1 {
		t.Fatalf("fixes %+v", s)
	}
	l.review("r2", twoFindings).created("c", "gh pr create --fill", 7).bash("p", "git push origin x", event.ToolStatusOk)
	l.saw(pushed)
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
	return l, l.at
}

// wantFresh checks the course of a round just opened without a plan by one unit.
func wantFresh(t *testing.T, l *log) {
	t.Helper()
	steps := l.f.Steps(nil)
	for _, id := range []event.CourseStepId{event.CourseStepIdPlan, event.CourseStepIdPlanCheck} {
		if s := want(t, steps, id, event.CourseStateNone, 0); s.At != nil || s.Count != 0 {
			t.Fatalf("%s carries the old cycle: %+v", id, s)
		}
	}
	if s := want(t, steps, event.CourseStepIdUnits, event.CourseStateRunning, 0); s.Count != 1 {
		t.Fatalf("units %+v", s)
	}
	for _, id := range []event.CourseStepId{event.CourseStepIdCodeReview, event.CourseStepIdFixes,
		event.CourseStepIdMerge, event.CourseStepIdRelease} {
		if _, ok := stepOf(steps, id); !ok && id == event.CourseStepIdFixes {
			continue // shown only once a fix ran
		}
		if s := want(t, steps, id, event.CourseStatePending, 0); s.At != nil || s.Count != 0 || s.Pr != 0 {
			t.Fatalf("%s carries the old cycle: %+v", id, s)
		}
	}
	if p, pl, r := l.f.Passes(), l.f.Pull(), l.f.Release(); p != nil || pl != nil || r != nil {
		t.Fatalf("old figures: %+v %+v %+v", p, pl, r)
	}
	if g := l.f.GateLine(pushed); g != "" {
		t.Fatalf("gate line %q", g)
	}
}

// wantEarlier checks the entries' summaries; the newest entry's steps and spans are checked on their own.
func wantEarlier(t *testing.T, got []event.CourseEarlier, want ...event.CourseEarlier) {
	t.Helper()
	got = summaries(got)
	if !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Fatalf("earlier %s, want %s", earlierText(got), earlierText(want))
	}
}

func earlierText(es []event.CourseEarlier) string {
	s := "["
	for _, e := range es {
		s += fmt.Sprintf("{seq %d pr %d version %q merged %v released %v}", e.Seq, e.Pr, e.Version, e.MergedAt, e.ReleasedAt)
	}
	return s + "]"
}

// summaries is the entries without their steps and spans.
func summaries(es []event.CourseEarlier) []event.CourseEarlier {
	es = slices.Clone(es)
	for i := range es {
		es[i].Steps, es[i].Spans = nil, nil
	}
	return es
}

// fromLog is the steps without what git reads gave them: the gate, and the commit a review or merge done without one
// got from HEAD. Git reads are not in the log, a replay does not see them.
func fromLog(steps []event.CourseStep) []event.CourseStep {
	out := slices.DeleteFunc(slices.Clone(steps), func(s event.CourseStep) bool {
		return s.ID == event.CourseStepIdGate
	})
	for i := range out {
		if out[i].ID == event.CourseStepIdCodeReview || out[i].ID == event.CourseStepIdMerge {
			out[i].Commit = ""
		}
	}
	return out
}

func tp(t time.Time) *time.Time { return &t }

func TestCycle_earlierKeepsTheNewestStations(t *testing.T) {
	l, _ := mergedLog(t)
	steps, spans := l.f.Steps(pushed), l.f.Spans()
	l.agent("u2", "implementer")
	start := l.seq()
	e := l.f.Earlier()
	if len(e) != 1 || !reflect.DeepEqual(e[0].Steps, steps) || !reflect.DeepEqual(e[0].Spans, spans) {
		t.Fatalf("earlier %+v, want steps %+v spans %+v", e, steps, spans)
	}
	want(t, e[0].Steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	if s := want(t, e[0].Steps, event.CourseStepIdUnits, event.CourseStateDone, 1); s.Count != 1 {
		t.Fatalf("units %+v", s)
	}
	want(t, e[0].Steps, event.CourseStepIdCodeReview, event.CourseStateDone, 2)
	if s := want(t, e[0].Steps, event.CourseStepIdFixes, event.CourseStateDone, 1); s.Count != 1 {
		t.Fatalf("fixes %+v", s)
	}
	if s := want(t, e[0].Steps, event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" {
		t.Fatalf("gate %+v", s)
	}
	if s := want(t, e[0].Steps, event.CourseStepIdMerge, event.CourseStateDone, 1); s.Pr != 7 {
		t.Fatalf("merge %+v", s)
	}
	want(t, e[0].Steps, event.CourseStepIdRelease, event.CourseStatePending, 0)
	if len(e[0].Spans) == 0 {
		t.Fatal("no spans kept")
	}
	// What a caller does with the entry is its own.
	e[0].Steps[0].State, e[0].Spans[0].Seq = event.CourseStateMissing, -1
	if got := l.f.Earlier(); !reflect.DeepEqual(got[0].Steps, steps) || !reflect.DeepEqual(got[0].Spans, spans) {
		t.Fatal("earlier written through")
	}

	// A replay folds the same entry but for what git reads gave it: its gate keeps the pass the push ended ok before
	// the merge gave the log, on the log's last head, and the review's commit is unknown. Git read after the replay
	// belongs to the cycle then open.
	f := New()
	f.Defaults = []string{"master"}
	for _, ev := range l.events {
		f.Apply(ev)
	}
	r := f.Earlier()
	if len(r) != 1 || !reflect.DeepEqual(fromLog(r[0].Steps), fromLog(steps)) ||
		!reflect.DeepEqual(r[0].Spans, spans) {
		t.Fatalf("replay %+v, want steps %+v spans %+v", r, steps, spans)
	}
	if s := want(t, r[0].Steps, event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c3" {
		t.Fatalf("replay gate %+v", s)
	}
	if s := want(t, r[0].Steps, event.CourseStepIdCodeReview, event.CourseStateDone, 2); s.Commit != "" {
		t.Fatalf("review %+v", s)
	}

	// The next finished cycle takes them over: the one before stays a summary.
	l.done("u2").commit("c4").review("r3", twoFindings).bash("m2", "gh pr merge 8 --rebase", event.ToolStatusOk)
	steps2 := l.f.Steps(pushed)
	l.agent("u3", "implementer")
	e = l.f.Earlier()
	if len(e) != 2 || e[0].Steps != nil || e[0].Spans != nil || !reflect.DeepEqual(e[1].Steps, steps2) {
		t.Fatalf("earlier %+v", e)
	}
	want(t, e[1].Steps, event.CourseStepIdPlan, event.CourseStateNone, 0)
	if s := want(t, e[1].Steps, event.CourseStepIdMerge, event.CourseStateDone, 1); s.Pr != 8 {
		t.Fatalf("merge %+v", s)
	}
	// u2's start, the review's start after its end and the commit, the merge's start.
	wantSpans(t, e[1].Spans, sp{event.CourseStepIdUnits, start, true},
		sp{event.CourseStepIdCodeReview, start + 3, true}, sp{event.CourseStepIdMerge, start + 5, true})
}

func TestCycle_earlierSpansBounded(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1")
	for i := range 20 {
		id := fmt.Sprint(i)
		l.review("r"+id, twoFindings).agent("f"+id, "implementer").done("f" + id)
	}
	l.bash("m", "gh pr merge 5", event.ToolStatusOk)
	spans := l.f.Spans()
	if len(spans) <= maxEarlierSpans {
		t.Fatalf("only %d spans", len(spans))
	}
	l.agent("u2", "implementer")
	if e := l.f.Earlier(); len(e) != 1 || !reflect.DeepEqual(e[0].Spans, spans[len(spans)-maxEarlierSpans:]) {
		t.Fatalf("earlier %+v", e)
	}
}

func TestCycle_unitAfterTheMerge(t *testing.T) {
	l, mergedAt := mergedLog(t)
	backs := l.f.Backs(pushed)
	if len(backs) == 0 {
		t.Fatal("no way back to keep")
	}
	l.agent("u2", "implementer")
	start := l.seq()
	wantFresh(t, l)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: start, Pr: 7, MergedAt: tp(mergedAt)})
	if u := l.f.Units(); len(u) != 1 || u[0].ID != "u2" || u[0].Step != event.CourseStepIdUnits {
		t.Fatalf("units %+v", u)
	}
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdUnits, start, false})
	wantBacks(t, l.f.Backs(pushed), backs...)

	// The round's merge is judged like a planned cycle's from units on: no plan needed, its own review is.
	l.done("u2").commit("c4")
	git := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 1}}
	if missing, _, _ := l.f.Check("gh pr merge 8 --rebase", git); !slices.Equal(missing,
		[]event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v", missing)
	}
	l.review("r3", twoFindings)
	if missing, _, merge := l.f.Check("gh pr merge 8 --rebase", git); !merge || len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}
	wantBacks(t, l.f.Backs(git), backs...)

	// A replay of the same log folds the same course.
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	if !reflect.DeepEqual(f.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(summaries(f.Earlier()), summaries(l.f.Earlier())) ||
		!reflect.DeepEqual(f.Units(), l.f.Units()) || !reflect.DeepEqual(f.Spans(), l.f.Spans()) ||
		!reflect.DeepEqual(f.Backs(nil), l.f.Backs(nil)) {
		t.Fatal("replay differs")
	}
}

func TestCycle_releasedBeforeTheUnit(t *testing.T) {
	l, mergedAt := mergedLog(t)
	l.run("rel", "gh release create v1.2.3 --generate-notes", "", event.ToolStatusOk)
	releasedAt := l.events[len(l.events)-2].TS
	l.agent("u2", "implementer")
	wantFresh(t, l)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: l.seq(), Pr: 7, Version: "v1.2.3",
		MergedAt: tp(mergedAt), ReleasedAt: tp(releasedAt)})
}

func TestCycle_unitSessionAfterTheMerge(t *testing.T) {
	l, mergedAt := mergedLog(t)
	l.session("c9", "b", "")
	start := l.seq() - 1 // the create_session call
	wantFresh(t, l)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: start, Pr: 7, MergedAt: tp(mergedAt)})
	if u := l.f.Units(); len(u) != 1 || u[0].ID != "b" || !u[0].Session || u[0].Step != event.CourseStepIdUnits {
		t.Fatalf("units %+v", u)
	}
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdUnits, start, false})
}

func TestCycle_messageAfterTheMerge(t *testing.T) {
	l := newLog(t).proposed().approved().session("c1", "a", "")
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeDone})
	l.review("r", twoFindings).bash("m", "gh pr merge 5", event.ToolStatusOk)
	mergedAt := l.at
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "s1", Name: "mcp__flow__send_message",
		Kind: event.ToolKindMCP, Input: raw(map[string]string{"session": "a", "text": "next round"})})
	start := l.seq()
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "s1", Status: event.ToolStatusOk})
	wantFresh(t, l)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: start, Pr: 5, MergedAt: tp(mergedAt)})
	wantSpans(t, l.f.Spans(), sp{event.CourseStepIdUnits, start, false})
}

// A fix that started before the merge and ends after it is the merged cycle's: no new one.
func TestCycle_unitOpenAcrossTheMerge(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c1").review("r", twoFindings).
		agent("f1", "implementer").bash("m", "gh pr merge 5", event.ToolStatusOk).done("f1")
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateDone, 1)
	want(t, steps, event.CourseStepIdMerge, event.CourseStateDone, 1)
	if s := want(t, steps, event.CourseStepIdFixes, event.CourseStateDone, 1); s.Count != 1 {
		t.Fatalf("fixes %+v", s)
	}
	wantEarlier(t, l.f.Earlier())
}

func TestCycle_newPlanAfterTheMerge(t *testing.T) {
	l, mergedAt := mergedLog(t)
	l.proposed()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdMerge, event.CourseStatePending, 0)
	wantEarlier(t, l.f.Earlier(), event.CourseEarlier{Seq: l.seq(), Pr: 7, MergedAt: tp(mergedAt)})
}

// A plan proposed in a round without one, before its merge: the plan runs, no cycle is finished.
func TestCycle_planInARoundWithoutOne(t *testing.T) {
	l, _ := mergedLog(t)
	l.agent("u2", "implementer").done("u2")
	earlier := l.f.Earlier()
	l.proposed()
	steps := l.f.Steps(nil)
	want(t, steps, event.CourseStepIdPlan, event.CourseStateRunning, 2)
	want(t, steps, event.CourseStepIdPlanCheck, event.CourseStatePending, 0)
	want(t, steps, event.CourseStepIdUnits, event.CourseStatePending, 0)
	if got := l.f.Earlier(); !reflect.DeepEqual(got, earlier) {
		t.Fatalf("earlier %+v, want %+v", got, earlier)
	}
	l.approved()
	want(t, l.f.Steps(nil), event.CourseStepIdPlan, event.CourseStateDone, 2)
}

func TestCycle_earlierBounded(t *testing.T) {
	l := newLog(t).proposed().approved()
	for i := 1; i <= 9; i++ {
		id := fmt.Sprint(i)
		l.agent("u"+id, "implementer").done("u"+id).review("r"+id, twoFindings).
			bash("m"+id, fmt.Sprintf("gh pr merge %d", i), event.ToolStatusOk)
	}
	l.agent("u10", "implementer")
	e := l.f.Earlier()
	if len(e) != maxEarlier || e[0].Pr != 2 || e[len(e)-1].Pr != 9 || e[len(e)-1].Seq != l.seq() {
		t.Fatalf("earlier %s", earlierText(e))
	}
}

// shippedLog is a planned cycle whose push passed the gate on c3 (with a gate line) and whose merge of pull request 7
// is done, git read after each.
func shippedLog(t *testing.T) *log {
	l := builtLog(t).review("r1", twoFindings).run("p1", "git push -u origin flow/a 2>&1", gateOut, event.ToolStatusOk)
	l.saw(pushed)
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	l.saw(pushed)
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" || s.At == nil {
		t.Fatalf("gate %+v", s)
	}
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
	return l
}

// wantGatePending checks the gate says nothing yet: no commit, no time, no line.
func wantGatePending(t *testing.T, l *log, git []Git) {
	t.Helper()
	if s := want(t, l.f.Steps(git), event.CourseStepIdGate, event.CourseStatePending, 0); s.Commit != "" || s.At != nil {
		t.Fatalf("gate %+v", s)
	}
	if g := l.f.GateLine(git); g != "" {
		t.Fatalf("gate line %q", g)
	}
}

func TestCycle_gateWaitsForTheRoundsOwnHead(t *testing.T) {
	l := shippedLog(t)
	l.agent("u2", "implementer")
	// HEAD is still what the merged cycle pushed: this round has passed no gate.
	wantGatePending(t, l, pushed)
	e := l.f.Earlier()
	if len(e) != 1 {
		t.Fatalf("earlier %+v", e)
	}
	if s := want(t, e[0].Steps, event.CourseStepIdGate, event.CourseStateDone, 1); s.Commit != "c3" {
		t.Fatalf("earlier gate %+v", s)
	}
	l.done("u2")
	l.saw(pushed)
	wantGatePending(t, l, pushed)

	// The guard judges a merge with nothing new as before: git says the gate passed, only the round's review lacks.
	if missing, head, merge := l.f.Check("gh pr merge 8 --rebase", pushed); !merge || head != "c3" ||
		!slices.Equal(missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("missing %v head %q", missing, head)
	}

	// A commit not pushed yet: the gate as git says, stale on the old push.
	unpushed := []Git{{Repo: "o/r", Head: "c4", Pushed: "c3", Hook: true, Ahead: 2}}
	l.commit("c4")
	l.saw(unpushed)
	if s := want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStateStale, 0); s.Commit != "c3" {
		t.Fatalf("gate %+v", s)
	}

	// Its push passes the gate on the new HEAD, with the push's time and line.
	next := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}}
	l.run("p2", "git push 2>&1", gateOut, event.ToolStatusOk)
	end := l.at
	l.saw(next)
	if s := want(t, l.f.Steps(next), event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c4" ||
		s.At == nil || !s.At.Equal(end) {
		t.Fatalf("gate %+v", s)
	}
	if g := l.f.GateLine(next); g != "ship: check passed in 3m1s" {
		t.Fatalf("gate line %q", g)
	}

	// Once moved, a reset back to the old commit is this round's own: the gate reads git as ever.
	l.saw(pushed)
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c3" {
		t.Fatalf("gate %+v", s)
	}
}

func TestCycle_gateWaitsInAPlannedCycle(t *testing.T) {
	l := shippedLog(t)
	l.proposed()
	wantGatePending(t, l, pushed)
	l.approved().agent("u2", "implementer").done("u2")
	l.saw(pushed)
	wantGatePending(t, l, pushed)

	// A HEAD pushed outside the orchestrator's calls (by the unit) passes the gate without a time; a read not taken
	// yet already counts.
	next := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}}
	if s := want(t, l.f.Steps(next), event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c4" {
		t.Fatalf("gate %+v", s)
	}
	l.saw(next)
	if s := want(t, l.f.Steps(next), event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c4" || s.At != nil {
		t.Fatalf("gate %+v", s)
	}
}

// Git reads are not in the log: a replay remembers no HEAD for the open cycle, its gate reads git as ever.
func TestCycle_gateAfterAReplay(t *testing.T) {
	l := shippedLog(t)
	l.agent("u2", "implementer")
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	f.Recovered()
	f.SawGit(pushed, l.at.Add(time.Millisecond))
	if s := want(t, f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0); s.Commit != "c3" {
		t.Fatalf("gate %+v", s)
	}
}

// The pass a merged cycle's gate kept sits in its Earlier entry; the next cycle's gate reads git as before.
func TestCycle_gateKeptInTheEarlierEntry(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings).
		bash("p", "git push origin x", event.ToolStatusOk)
	end := l.at
	l.saw(pushed)
	l.bash("m", "gh pr merge 5 --rebase", event.ToolStatusOk)
	gone := []Git{{Repo: "o/r", Head: "c3", Pushed: "", Hook: true, Ahead: 1}} // the merged branch's ref deleted
	l.saw(gone)
	l.agent("u2", "implementer")
	e := l.f.Earlier()
	if len(e) != 1 {
		t.Fatalf("earlier %+v", e)
	}
	s := want(t, e[0].Steps, event.CourseStepIdGate, event.CourseStateDone, 1)
	if s.Commit != "c3" || s.At == nil || !s.At.Equal(end) {
		t.Fatalf("earlier gate %+v, want c3 at %v", s, end)
	}
	// The new cycle kept nothing: its gate is what git says, no commit, no time.
	wantGatePending(t, l, gone)
}
