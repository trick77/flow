package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/store"
)

// specRig is a rig with a spec session on a Claude model, the DeepSeek key stored so its reviewer can run.
func specRig(t *testing.T) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"opus","mode":"plan","kind":"spec",
		"title":"spec"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return r, row(t, r, s.Summary.ID)
}

// approveSpec approves the spec session's plan on its row, as the mirror does, and ends its review sessions.
func approveSpec(t *testing.T, r *rig, id string) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	if !r.svc.endSpecReview(t.Context(), id) {
		t.Error("the review sessions were not ended")
	}
}

// endFailsFirst fails the first EndSession, after then ran.
type endFailsFirst struct {
	flowdproto.API
	ends atomic.Int32
	then func()
}

func (f *endFailsFirst) EndSession(ctx context.Context, id string) error {
	if f.ends.Add(1) == 1 {
		f.then()
		return errors.New("no answer")
	}
	return f.API.EndSession(ctx, id)
}

// A failed end of the review session is tried again until it worked; a new plan proposed meanwhile ends the tries, as
// the review session reads that one.
func TestSpecReview_endRetried(t *testing.T) {
	for name, proposed := range map[string]bool{"tried again": false, "new plan meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			r, spec := specRig(t)
			rev := reviewer(t, r, "c1", spec)
			api := &endFailsFirst{API: r.sb.api, then: func() {
				if err := r.svc.Store.ApplyMirror(t.Context(), spec.ID, Mirror{SpecProposed: proposed}); err != nil {
					t.Error(err)
				}
			}}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
			seq := row(t, r, spec.ID).LastSeq
			r.svc.mirror(t.Context(), scripted{API: api, evs: []event.Event{ev(t, seq+1, 0, event.KindPlanResolved,
				event.PlanResolved{RequestID: "p1", Decision: event.PlanDecisionApproved, Mode: event.PermissionModePlan})}},
				row(t, r, spec.ID), map[string]bool{}, map[string]toolInfo{})
			r.svc.reviewing.Wait()
			if ended := over(row(t, r, rev.ID)); ended == proposed || api.ends.Load() == 0 {
				t.Errorf("ended %v after %d tries", ended, api.ends.Load())
			}
		})
	}
}

// The review session of an approved spec that Flow stopped before ending is ended by the report loop, mid-turn too; one
// started after the approval goes on, and so does every one once a new plan is proposed.
func TestSpecReview_endedLater(t *testing.T) {
	r, spec := specRig(t)
	shortReports(r.svc)
	ctx := t.Context()
	rev := reviewer(t, r, "c1", spec)
	move(t, r, rev.ID, "working", 100, "")
	mirror := func(m Mirror) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(ctx, spec.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	stuck := func(want string) {
		t.Helper()
		if list, err := r.svc.Store.StuckReviews(ctx); err != nil || idsOf(list) != want {
			t.Errorf("stuck %q, %v, want %q", idsOf(list), err, want)
		}
	}
	stuck("")
	approved := time.Now().Add(time.Second)
	mirror(Mirror{SpecApproved: &approved})
	if err := r.svc.Store.Create(ctx, Session{ID: "later", ProjectID: "p1", Name: "later", Provider: "opencode",
		Model: "m", Mode: "plan", ParentID: &spec.ID, WorksIn: &spec.ID, ReviewRole: flowdproto.ReviewRolePlan,
		Status: "working"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET created_at = ? WHERE id = 'later'`,
		store.Format(approved.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	stuck(rev.ID)
	mirror(Mirror{SpecProposed: true})
	stuck("")
	mirror(Mirror{SpecApproved: &approved})
	goReports(t, r.svc)
	eventually(t, "the review session ended", func() bool { return row(t, r, rev.ID).EndedAt != nil })
	stuck("")
	if u := hostUnit(t, r, rev.ID); u != flowdproto.UnitInactive {
		t.Errorf("its host is %s", u)
	}
	if over(row(t, r, "later")) {
		t.Error("a review session started after the approval is ended too")
	}
}

// A spec session starts its review session on the model that reads its plan, in plan, in its worktrees; no other
// session, no second review session while one is open (finished too), none without that model's key.
func TestSpecReview_create(t *testing.T) {
	r, spec := specRig(t)
	ctx := t.Context()
	_, err := r.svc.childCreate(ctx, "c0", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "a plain child", err, apitypes.ErrorCodeInvalidRequest)
	_, err = r.svc.childCreate(ctx, "c0b", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer",
		Repos: []string{"trick77/toolkit"}})
	failsWith(t, "a reviewer with repos", err, apitypes.ErrorCodeInvalidRequest)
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
	if over(row(t, r, rev.ID)) {
		t.Error("the refused create ended the reviewer")
	}
	approveSpec(t, r, spec.ID)
	r.svc.Keys = keyList{}
	_, err = r.svc.childCreate(ctx, "c3", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "no OpenCode key", err, apitypes.ErrorCodeProviderUnavailable)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	reviewer(t, r, "c4", spec)
}

// bothKeys are the keys of both OpenCode models: a review round of two.
var bothKeys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"},
	{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}}

// round starts a review round of lead's and returns its sessions' rows, the first first.
func round(t *testing.T, r *rig, reqID string, lead Session) []Session {
	t.Helper()
	got, err := r.svc.childCreate(t.Context(), reqID, lead, flowdproto.ChildCreate{Title: "Review " + reqID,
		Prompt: "look at it", Role: flowdproto.ReviewRolePlan})
	if err != nil {
		t.Fatal(err)
	}
	out := []Session{row(t, r, got.Session)}
	for _, c := range got.Reviews {
		if len(c.Reviews) > 0 || c.ReviewRole != "plan-reviewer" || c.Mode != event.PermissionModePlan {
			t.Errorf("further review %+v", c)
		}
		out = append(out, row(t, r, c.Session))
	}
	return out
}

// firstPrompt is the text of the session's first message.
func firstPrompt(t *testing.T, r *rig, id string) string {
	t.Helper()
	var text string
	eventually(t, "the first message of "+id, func() bool {
		for _, e := range logOf(t, r, id) {
			if e.Kind != event.KindMessageUser {
				continue
			}
			if p, err := e.Payload(); err == nil {
				text = p.(*event.UserMessage).Text
				return true
			}
		}
		return false
	})
	return text
}

// With both OpenCode keys one create starts a round of two review sessions: each takes a message, the owner's approval
// ends both.
func TestSpecReview_round(t *testing.T) {
	r, spec := specRig(t)
	r.svc.Keys = bothKeys
	ctx := t.Context()
	revs := round(t, r, "c1", spec)
	if len(revs) != 2 {
		t.Fatalf("round %+v", revs)
	}
	for i, rev := range revs {
		if _, err := r.svc.childSend(ctx, "m"+strconv.Itoa(i), spec, flowdproto.ChildSend{Session: rev.ID,
			Text: "Changed since: step 2."}); err != nil {
			t.Errorf("message to %s: %v", rev.ID, err)
		}
	}
	approveSpec(t, r, spec.ID)
	for _, rev := range revs {
		if !over(row(t, r, rev.ID)) {
			t.Errorf("%s not ended", rev.ID)
		}
	}
}

// failingCreate fails the store's create number fail, counted from 1.
type failingCreate struct {
	Store
	n, fail int
}

func (f *failingCreate) Create(ctx context.Context, se Session, wts []Worktree) error {
	f.n++
	if f.n == f.fail {
		return errors.New("disk full")
	}
	return f.Store.Create(ctx, se, wts)
}

// A spec session's open round is named whatever the limit: two working review sessions at a limit of two answer with
// both ids, not the limit.
func TestSpecReview_openRoundBeforeLimit(t *testing.T) {
	r, spec := specRig(t)
	r.svc.Keys = bothKeys
	r.svc.MaxChildren = 2
	revs := round(t, r, "c1", spec)
	for _, rev := range revs {
		move(t, r, rev.ID, "working", row(t, r, rev.ID).LastSeq+1, "x")
	}
	_, err := r.svc.childCreate(t.Context(), "c2", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer"})
	failsWith(t, "a second round", err, apitypes.ErrorCodeTooManySessions)
	if want := "your review sessions " + revs[0].ID + ", " + revs[1].ID + " are still open"; err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Errorf("refusal %v, want %s", err, want)
	}
}

// A request id sent again answers the whole round: one cut short (a key stored since stands in for a server stopped
// between its sessions) gets the session it lacks, once; one whose create failed is refused, and so is one whose
// missing session cannot be made, which then ends the round.
func TestSpecReview_replay(t *testing.T) {
	r, spec := specRig(t)
	ctx := t.Context()
	one := round(t, r, "c1", spec)
	if len(one) != 1 || one[0].Model != opencodeDefaultModel {
		t.Fatalf("one key: %+v", one)
	}
	r.svc.Keys = bothKeys
	for range 2 {
		got := round(t, r, "c1", spec)
		if len(got) != 2 || got[0].ID != one[0].ID || got[1].Model != opencodeMimoModel {
			t.Fatalf("sent again: %+v", got)
		}
		if p := firstPrompt(t, r, got[1].ID); p != "look at it" || got[1].Title != "Review c1" {
			t.Errorf("the missing session %+v, prompt %q", got[1], p)
		}
	}
	if children, err := r.svc.Store.Children(ctx, spec.ID); err != nil || len(children) != 2 {
		t.Errorf("children %d, %v", len(children), err)
	}
	approveSpec(t, r, spec.ID)

	store := r.svc.Store
	r.svc.Store = &failingCreate{Store: store, fail: 2}
	if _, err := r.svc.childCreate(ctx, "c2", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer"}); err == nil {
		t.Fatal("the round stood")
	}
	_, err := r.svc.childCreate(ctx, "c2", spec, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "a failed round sent again", err, apitypes.ErrorCodeInvalidRequest)
	if err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Errorf("refusal %v", err)
	}

	r.svc.Store = store
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	cut := round(t, r, "c3", spec)
	r.svc.Keys = bothKeys
	r.svc.Store = &failingCreate{Store: store, fail: 1}
	if _, err := r.svc.childCreate(ctx, "c3", spec, flowdproto.ChildCreate{Title: "Review c3", Prompt: "look at it",
		Role: "plan-reviewer"}); err == nil {
		t.Fatal("the missing session stood")
	}
	if !over(row(t, r, cut[0].ID)) {
		t.Error("the cut round was left open")
	}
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
	if over(row(t, r, rev.ID)) {
		t.Error("a rejection ended the reviewer")
	}
	se := follow(proposed("p2"), resolved("p2", event.PlanDecisionApproved))
	if se.SpecApprovedAt == nil || !se.SpecApprovedAt.Equal(noteNow) {
		t.Errorf("spec_approved_at %v, want %v", se.SpecApprovedAt, noteNow)
	}
	if sum := summary(se, "", nil); sum.SpecApprovedAt == nil {
		t.Error("the summary lacks the approval")
	}
	if got := row(t, r, rev.ID); got.EndedAt == nil || got.ArchivedAt != nil ||
		hostUnit(t, r, rev.ID) != flowdproto.UnitInactive {
		t.Errorf("the reviewer was not ended: %+v", got)
	}
	if se := follow(proposed("p3")); se.SpecApprovedAt != nil {
		t.Errorf("a new plan kept the approval %v", se.SpecApprovedAt)
	}
	// A new plan's check starts a new review session: the old one has ended.
	reviewer(t, r, "c2", spec)
}
