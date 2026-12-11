package sessions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/helper"
)

func courseEvent(t *testing.T, seq int64, c event.CourseUpdated) event.Event {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return event.Event{V: 1, Seq: seq, TS: time.Now(), Kind: event.KindCourseUpdated, Data: b}
}

// The last course.updated goes into the row and the summary, and stays there for an archived session.
func TestCourse_mirrored(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	se, err := r.svc.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	first := event.CourseUpdated{Guard: true, Steps: []event.CourseStep{
		{ID: event.CourseStepIdPlan, State: event.CourseStateDone, Round: 1}}}
	last := event.CourseUpdated{Guard: true, Head: "5c1e0b2", Steps: []event.CourseStep{
		{ID: event.CourseStepIdPlan, State: event.CourseStateDone, Round: 1},
		{ID: event.CourseStepIdCodeReview, State: event.CourseStateMissing, Round: 0}},
		Backs: []event.CourseBack{{From: event.CourseStepIdMerge, To: event.CourseStepIdCodeReview, Count: 1, Open: true}}}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{courseEvent(t, 1, first), courseEvent(t, 2, last),
		backgroundEvent(t, 3, 0)}}, se, map[string]bool{}, map[string]toolInfo{})
	if se, err = r.svc.Store.Get(ctx, id); err != nil {
		t.Fatal(err)
	}
	sum, err := r.svc.Summary(ctx, se)
	if err != nil {
		t.Fatal(err)
	}
	want := apitypes.Course{Guard: true, Head: "5c1e0b2", Steps: []apitypes.CourseStep{
		{ID: apitypes.CourseStepIdPlan, State: apitypes.CourseStateDone, Round: 1},
		{ID: apitypes.CourseStepIdCodeReview, State: apitypes.CourseStateMissing}},
		Backs: []apitypes.CourseBack{{From: apitypes.CourseStepIdMerge, To: apitypes.CourseStepIdCodeReview, Count: 1, Open: true}}}
	if sum.Course == nil {
		t.Fatal("no course in the summary")
	}
	g, _ := json.Marshal(sum.Course)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("course %s, want %s", g, w)
	}
	// A session without a course has none.
	other, err := r.svc.Store.Get(ctx, newSession(t, r))
	if err != nil {
		t.Fatal(err)
	}
	if sum, _ := r.svc.Summary(ctx, other); sum.Course != nil {
		t.Fatalf("course on a session without one: %+v", sum.Course)
	}
}

func TestCourse_recapItems(t *testing.T) {
	var f recapFolder
	f.pack.budget = helper.RecapDeltaRunes
	for i, p := range []any{
		event.CourseRefused{Command: "gh pr merge 3", Head: "5c1e0b2aa",
			Missing: []event.CourseStepId{event.CourseStepIdCodeReview, event.CourseStepIdGate}},
		event.CourseOverridden{Head: "5c1e0b2aa"},
	} {
		kind := event.KindCourseRefused
		if _, ok := p.(event.CourseOverridden); ok {
			kind = event.KindCourseOverridden
		}
		e, err := event.New("s", kind, time.Now(), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Seq = int64(i + 1)
		f.add(e)
	}
	items := f.items()
	if len(items) != 2 || items[0].Kind != helper.RecapMergeGuard ||
		!strings.Contains(items[0].Text, "code review, gate") || !strings.Contains(items[1].Text, "5c1e0b2 ") {
		t.Fatalf("items %+v", items)
	}
}
