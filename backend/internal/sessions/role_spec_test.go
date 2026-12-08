package sessions

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// An orchestrator session's spec names its role and the composition's subagents with their models and efforts; a
// standard session's has neither.
func TestSpec_role(t *testing.T) {
	r := newRig(t)
	spec := func(body string) flowdproto.SessionSpec {
		t.Helper()
		w := create(t, r, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.Spec(t.Context(), se)
		if err != nil {
			t.Fatal(err)
		}
		return sp
	}
	sp := spec(`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"ask","title":"o"}`)
	want := []flowdproto.AgentSpec{{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortMedium},
		{Name: "planner", Model: "claude-fable-5-2", Effort: event.EffortHigh},
		{Name: "plan-reviewer", Model: "claude-opus-5-5", Effort: event.EffortHigh},
		{Name: "reviewer", Model: "claude-fable-5-2", Effort: event.EffortHigh},
		{Name: "review-judge", Model: "claude-fable-5-2", Effort: event.EffortHigh}}
	if sp.Role != "orchestrator" || !slices.Equal(sp.Agents, want) {
		t.Errorf("orchestrator: role %q, agents %+v; want %+v", sp.Role, sp.Agents, want)
	}
	sp = spec(`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask","title":"plain"}`)
	if sp.Role != "" || sp.Agents != nil {
		t.Errorf("standard: role %q, agents %+v", sp.Role, sp.Agents)
	}
}
