package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// specRig is a rig with a spec session on a Claude model, the DeepSeek key stored so its reviewer can run.
func specRig(t *testing.T) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"claude-opus-5-5","mode":"plan","kind":"spec",
		"title":"spec"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return r, row(t, r, s.Summary.ID)
}

// A spec session starts its review session on the model that reads its plan, in plan, in its worktrees; no other
// session, no second review session while one is open (finished too), none without that model's key.
func TestSpecReview_create(t *testing.T) {
	r, spec := specRig(t)
	ctx := t.Context()
	_, err := r.svc.childCreate(ctx, "c0", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "a plain child", err, apitypes.ErrorCodeInvalidRequest)
	_, err = r.svc.childCreate(ctx, "c0b", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer",
		Model: "m"})
	failsWith(t, "a reviewer with a model", err, apitypes.ErrorCodeInvalidRequest)
	rev := reviewer(t, r, "c1", spec)
	if rev.Provider != "opencode" || rev.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) ||
		rev.Mode != "plan" || rev.ModeCap != "plan" || rev.ReviewRole != "plan-reviewer" || rev.WorksIn == nil ||
		*rev.WorksIn != spec.ID || rev.ParentID == nil || *rev.ParentID != spec.ID {
		t.Errorf("reviewer %+v", rev)
	}
	for _, status := range []string{"working", "done"} {
		move(t, r, rev.ID, status, row(t, r, rev.ID).LastSeq+1, "OBJECTIONS: 0")
		_, err = r.svc.childCreate(ctx, "c2-"+status, spec, flowdproto.ChildCreate{Title: "t", Prompt: "p",
			Role: "plan-reviewer"})
		failsWith(t, "a second reviewer, the first "+status, err, apitypes.ErrorCodeTooManySessions)
		if err == nil || !strings.Contains(err.Error(), rev.ID) || !strings.Contains(err.Error(), "send_message") {
			t.Errorf("refusal %v", err)
		}
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("the refused create archived the reviewer")
	}
	r.svc.endSpecReview(ctx, spec.ID, "")
	r.svc.Keys = keyList{}
	_, err = r.svc.childCreate(ctx, "c3", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "no OpenCode key", err, apitypes.ErrorCodeProviderUnavailable)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	reviewer(t, r, "c4", spec)
}

// A spec session's review session survives its answer: once that turn ended, was told and the quiet time is over (an
// orchestrator's next create would archive it), a further create is refused and leaves it, and a further send_message
// reaches it and starts its next turn.
func TestSpecReview_keptWarm(t *testing.T) {
	r, spec := specRig(t)
	ctx := t.Context()
	rev := reviewer(t, r, "c1", spec)
	turns := func() int {
		n := 0
		for _, e := range logOf(t, r, rev.ID) {
			if e.Kind == event.KindTurnEnded {
				n++
			}
		}
		return n
	}
	eventually(t, "the review's first turn ended", func() bool { return turns() >= 1 })
	finish(t, r, rev.ID)
	if !r.svc.finishedWorker(row(t, r, rev.ID)) {
		t.Fatal("the reviewer does not count as finished: the test proves nothing")
	}
	_, err := r.svc.childCreate(ctx, "c2", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "a second reviewer", err, apitypes.ErrorCodeTooManySessions)
	if _, err := r.svc.childSend(ctx, "m1", spec, flowdproto.ChildSend{Session: rev.ID,
		Text: "Changed since: step 2."}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second turn ended", func() bool { return turns() >= 2 })
	var got *event.UserMessage
	for _, e := range logOf(t, r, rev.ID) {
		if e.Kind != event.KindMessageUser {
			continue
		}
		if p, err := e.Payload(); err == nil && p.(*event.UserMessage).MessageID == "m1" {
			got = p.(*event.UserMessage)
		}
	}
	if got == nil || got.Origin != event.MessageOriginParentSession || got.FromSession != spec.ID {
		t.Errorf("message %+v", got)
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("the reviewer was archived")
	}
}

// A model change of a spec session that changes the model reading its plan ends the open review session, so the next
// check starts one on the new reader, never the new writer itself; a refused change ends nothing.
func TestSpecReview_modelChangeNewReader(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil { // the follower mirrors the new model into the row
		t.Fatal(err)
	}
	both := keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"},
		{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}}
	r.svc.Keys = both
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"opencode","model":"`+opencodeDefaultModel+
		`","mode":"plan","kind":"spec","title":"spec"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	rev := reviewer(t, r, "c1", row(t, r, s.Summary.ID))
	if rev.Model != opencodeMimoModel {
		t.Fatalf("DeepSeek Flash's plan read by %s", rev.Model)
	}
	// Refused: MiMo's reader, DeepSeek Flash, has no key.
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}}
	if w := patch(t, r, s.Summary.ID, `{"model":"`+opencodeMimoModel+`"}`); !strings.Contains(w.Body.String(),
		"provider_unavailable") {
		t.Fatalf("MiMo without its reader: %d %s", w.Code, w.Body)
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("a refused change ended the reviewer")
	}
	r.svc.Keys = both
	if w := patch(t, r, s.Summary.ID, `{"model":"`+opencodeMimoModel+`"}`); w.Code != http.StatusOK {
		t.Fatalf("MiMo: %d %s", w.Code, w.Body)
	}
	if row(t, r, rev.ID).ArchivedAt == nil || hostUnit(t, r, rev.ID) != flowdproto.UnitInactive {
		t.Error("the reviewer on the old reader was not ended")
	}
	waitRow(t, r, s.Summary.ID, func(se Session) bool { return se.Model == opencodeMimoModel })
	if next := reviewer(t, r, "c2", row(t, r, s.Summary.ID)); next.Model != opencodeDefaultModel {
		t.Errorf("MiMo's plan read by %s", next.Model)
	}
}

// A model change of a spec session that keeps the model reading its plan (Opus → Sonnet, both read by DeepSeek Flash)
// keeps the open review session warm: a further check still goes to it.
func TestSpecReview_modelChangeSameReader(t *testing.T) {
	r, spec := specRig(t)
	rev := reviewer(t, r, "c1", spec)
	if w := patch(t, r, spec.ID, `{"model":"claude-sonnet-5-5"}`); w.Code != http.StatusOK {
		t.Fatalf("sonnet: %d %s", w.Code, w.Body)
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("the reviewer was ended")
	}
	_, err := r.svc.childCreate(t.Context(), "c2", row(t, r, spec.ID), flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer"})
	failsWith(t, "a second reviewer", err, apitypes.ErrorCodeTooManySessions)
}

// The owner's approval of a spec's plan stamps spec_approved_at and ends its review session; a new plan clears the
// stamp until its own approval. A rejection stamps nothing.
func TestSpecReview_approval(t *testing.T) {
	r, spec := specRig(t)
	ctx := t.Context()
	rev := reviewer(t, r, "c1", spec)
	seq := row(t, r, spec.ID).LastSeq
	follow := func(evs ...event.Event) Session {
		t.Helper()
		for i := range evs {
			seq++
			evs[i].Seq = seq
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: evs}, row(t, r, spec.ID), map[string]bool{},
			map[string]toolInfo{})
		r.svc.reviewing.Wait()
		return row(t, r, spec.ID)
	}
	proposed := func(id string) event.Event {
		return ev(t, 0, 0, event.KindPlanProposed, event.PlanProposed{RequestID: id, Plan: "# Plan"})
	}
	resolved := func(id string, d event.PlanDecision) event.Event {
		return ev(t, 0, 0, event.KindPlanResolved, event.PlanResolved{RequestID: id, Decision: d,
			Mode: event.PermissionModePlan})
	}
	if se := follow(proposed("p1"), resolved("p1", event.PlanDecisionRejected)); se.SpecApprovedAt != nil {
		t.Errorf("stamped by a rejection: %v", se.SpecApprovedAt)
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("a rejection ended the reviewer")
	}
	se := follow(proposed("p2"), resolved("p2", event.PlanDecisionApproved))
	if se.SpecApprovedAt == nil || !se.SpecApprovedAt.Equal(noteNow) {
		t.Errorf("spec_approved_at %v, want %v", se.SpecApprovedAt, noteNow)
	}
	if sum := summary(se, "", nil); sum.SpecApprovedAt == nil {
		t.Error("the summary lacks the approval")
	}
	if row(t, r, rev.ID).ArchivedAt == nil || hostUnit(t, r, rev.ID) != flowdproto.UnitInactive {
		t.Error("the reviewer was not ended")
	}
	if se := follow(proposed("p3")); se.SpecApprovedAt != nil {
		t.Errorf("a new plan kept the approval %v", se.SpecApprovedAt)
	}
	// A new plan's check starts a new review session: the old one is gone.
	reviewer(t, r, "c2", spec)
}
