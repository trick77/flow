package course

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// A handoff (create_session with kind) is the owner's own session: no unit round, no child and no plan review; a
// normal create_session without kind still starts a unit.
func TestHandoff_notAUnitOrReview(t *testing.T) {
	t.Run("unit", func(t *testing.T) {
		l := newLog(t).proposed().approved()
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "h1", Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "plan it", "kind": "spec"})})
		l.add(event.KindChildStarted, event.ChildStarted{Session: "hs", Title: "handoff", Mode: event.PermissionModePlan,
			Kind: event.SessionKindSpec, Provider: impl.Provider, Model: impl.Model})
		if l.f.unitRuns() || len(l.f.children) != 0 || len(l.f.creates) != 0 || l.f.Units() != nil {
			t.Fatalf("handoff counts as a unit: runs %v children %v creates %+v units %+v",
				l.f.unitRuns(), l.f.children, l.f.creates, l.f.Units())
		}
		if s, ok := stepOf(l.f.Steps(nil), event.CourseStepIdUnits); ok && s.State == event.CourseStateRunning {
			t.Fatalf("units step running: %+v", s)
		}
		wantReplay(t, l)
	})
	t.Run("normal create", func(t *testing.T) {
		l := newLog(t).proposed().approved().session("c1", "u1", "")
		if !l.f.unitRuns() || !l.f.children["u1"] || len(l.f.Units()) != 1 {
			t.Fatalf("normal create: runs %v children %v units %+v", l.f.unitRuns(), l.f.children, l.f.Units())
		}
	})
	t.Run("review round", func(t *testing.T) {
		l := newSpecLog(t).roundStart("c1", []string{"rv1"}, []Model{flash})
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c2", Name: "mcp__flow__create_session",
			Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "plan it", "kind": "spec"})})
		l.add(event.KindChildStarted, event.ChildStarted{Session: "hs", Title: "plan check", Mode: event.PermissionModePlan,
			Kind: event.SessionKindSpec, Provider: flash.Provider, Model: flash.Model})
		if l.f.reviewer("hs") || len(l.f.rv.reviewers) != 1 || len(l.f.children) != 0 {
			t.Fatalf("handoff matched the review round: reviewers %+v children %v", l.f.rv.reviewers, l.f.children)
		}
		if len(l.f.creates) != 1 || !slices.Equal(l.f.creates[0].got, []string{"rv1"}) {
			t.Fatalf("creates %+v", l.f.creates)
		}
		wantReplay(t, l)
	})
}
