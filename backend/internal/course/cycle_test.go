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

func wantEarlier(t *testing.T, got []event.CourseEarlier, want ...event.CourseEarlier) {
	t.Helper()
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

func tp(t time.Time) *time.Time { return &t }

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
	if !reflect.DeepEqual(f.Steps(nil), l.f.Steps(nil)) || !reflect.DeepEqual(f.Earlier(), l.f.Earlier()) ||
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
	wantEarlier(t, l.f.Earlier(), earlier...)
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
