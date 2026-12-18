package sessions

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// reviewer starts a review session of lead's.
func reviewer(t *testing.T, r *rig, reqID string, lead Session) Session {
	t.Helper()
	got, err := r.svc.childCreate(t.Context(), reqID, lead, flowdproto.ChildCreate{Title: "Review " + reqID,
		Prompt: "look at it", Role: flowdproto.ReviewRolePlan})
	if err != nil {
		t.Fatal(err)
	}
	return row(t, r, got.Session)
}

// setMode writes the session's mode as its log's mirror does and returns the row.
func setMode(t *testing.T, r *rig, id, mode string) Session {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Mode: mode}); err != nil {
		t.Fatal(err)
	}
	return row(t, r, id)
}

// finish makes a session done and reported, with nothing sent to it lately.
func finish(t *testing.T, r *rig, id string) {
	t.Helper()
	settle(t, r, id, "done")
}

// settle gives a session a status, reported, with nothing sent to it lately.
func settle(t *testing.T, r *rig, id, status string) {
	t.Helper()
	seq := row(t, r, id).LastSeq + 1
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status, LastSeq: seq}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.MarkReported(t.Context(), id, seq); err != nil {
		t.Fatal(err)
	}
	r.svc.mu.Lock()
	delete(r.svc.lastActive, id)
	r.svc.mu.Unlock()
}

// An orchestrator past plan starts a reviewer: on OpenCode's default model, in plan whatever mode was asked for and
// never above it, in the orchestrator's worktrees.
func TestReview_create(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	lead = setMode(t, r, lead.ID, "auto")
	info, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "t",
		Prompt: "p", Role: "plan-reviewer", Mode: event.PermissionModeAuto})
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode != event.PermissionModePlan || strings.Join(info.Repos, ",") != "trick77/toolkit,trick77/ship" {
		t.Errorf("info %+v", info)
	}
	c := row(t, r, info.Session)
	if c.Provider != "opencode" || c.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) ||
		c.Effort != "default" || c.ClaudeAuth != "" || c.Role != "standard" || c.Composition != "" ||
		c.Mode != "plan" || c.ModeCap != "plan" || c.Branch != "" || c.ReviewRole != "plan-reviewer" ||
		c.ParentID == nil || *c.ParentID != lead.ID || c.WorksIn == nil || *c.WorksIn != lead.ID {
		t.Errorf("row %+v", c)
	}
	sp, ok := r.sb.api.Spec(c.ID)
	if !ok || sp.WorkIn != lead.ID || sp.ReviewRole != "plan-reviewer" || sp.Mode != event.PermissionModePlan ||
		sp.ModeCap != event.PermissionModePlan || len(sp.Worktrees) != 0 {
		t.Errorf("spec %+v", sp)
	}
	w := patch(t, r, c.ID, `{"mode":"auto"}`)
	var e apitypes.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if e.Code != apitypes.ErrorCodeModeAboveCap || w.Code != e.Code.Status() {
		t.Errorf("raised to auto: %d %s", w.Code, w.Body)
	}
	if got := settingsOf(t, r, c.ID); len(got) != 0 {
		t.Errorf("session.settings %+v", got)
	}
}

// A review round runs on every OpenCode model whose key is stored, whatever the composition (orchestrated's subagent
// plan reviewer included): orchestrated-mimo's reviewer runs on DeepSeek with only that key, whether the composition
// can run being the catalog's matter. No key: refused, nothing made.
func TestReview_compositionModel(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	xiaomi := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}
	const mimo = opencodeMimoModel

	r, lead := leadRig(t, apitypes.OrchestratedMimo)
	r.svc.Keys = keyList{}
	_, err := r.svc.childCreate(t.Context(), "c0", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: flowdproto.ReviewRolePlan})
	failsWith(t, "no OpenCode key", err, apitypes.ErrorCodeProviderUnavailable)
	if children, err := r.svc.Store.Children(t.Context(), lead.ID); err != nil || len(children) != 0 {
		t.Errorf("children %+v, %v", children, err)
	}
	r.svc.Keys = keyList{deepseek}
	if revs := round(t, r, "c1", lead); len(revs) != 1 || revs[0].Model != opencodeDefaultModel {
		t.Errorf("orchestrated-mimo reviewers with only deepseek %+v", revs)
	}
	r.svc.Keys = keyList{xiaomi}
	if c := reviewer(t, r, "c2", lead); c.Provider != "opencode" || c.Model != mimo || c.Effort != "default" {
		t.Errorf("orchestrated-mimo reviewer %+v", c)
	}

	r, lead = leadRig(t, apitypes.Orchestrated)
	r.svc.Keys = keyList{xiaomi}
	if revs := round(t, r, "c1", lead); len(revs) != 1 || revs[0].Model != mimo {
		t.Errorf("orchestrated reviewers with only xiaomi %+v", revs)
	}
	r.svc.Keys = keyList{deepseek, xiaomi}
	if revs := round(t, r, "c2", lead); len(revs) != 2 || revs[0].Model != opencodeDefaultModel ||
		revs[1].Model != mimo {
		t.Errorf("orchestrated reviewers with both keys %+v", revs)
	}
}

// With both keys an orchestrator's create starts a round of two review sessions, one per OpenCode model, on the same
// prompt in plan in its worktrees; the same request again answers the same two.
func TestReview_round(t *testing.T) {
	for _, id := range []string{apitypes.OrchestratedOpencode, apitypes.OrchestratedMimo} {
		r, lead := leadRig(t, id)
		r.svc.Keys = bothKeys
		lead = setMode(t, r, lead.ID, "auto")
		revs := round(t, r, "c1", lead)
		var models []string
		for _, rev := range revs {
			models = append(models, rev.Model)
			if rev.Provider != "opencode" || rev.Mode != "plan" || rev.ModeCap != "plan" ||
				rev.ReviewRole != "plan-reviewer" || rev.WorksIn == nil || *rev.WorksIn != lead.ID ||
				rev.ParentID == nil || *rev.ParentID != lead.ID {
				t.Errorf("%s reviewer %+v", id, rev)
			}
			if p := firstPrompt(t, r, rev.ID); p != "look at it" {
				t.Errorf("%s %s prompt %q", id, rev.ID, p)
			}
		}
		if strings.Join(models, ",") != opencodeDefaultModel+","+opencodeMimoModel {
			t.Errorf("%s models %v", id, models)
		}
		if again := round(t, r, "c1", lead); len(again) != 2 || again[0].ID != revs[0].ID || again[1].ID != revs[1].ID {
			t.Errorf("%s sent again: %v", id, again)
		}
	}
}

// A round counts against the review limit whole: four unfinished reviews and a round of two exceed five.
func TestReview_roundLimit(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		move(t, r, reviewer(t, r, id, lead).ID, "working", 100, "x")
	}
	r.svc.Keys = bothKeys
	_, err := r.svc.childCreate(t.Context(), "c", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: flowdproto.ReviewRolePlan})
	failsWith(t, "a round of two", err, apitypes.ErrorCodeTooManySessions)
	if err == nil || !strings.Contains(err.Error(), "at most 5 review sessions at a time") {
		t.Errorf("refusal %v", err)
	}
	if children, err := r.svc.Store.Children(t.Context(), lead.ID); err != nil || len(children) != 4 {
		t.Errorf("children %d, %v", len(children), err)
	}
}

// A round larger than the limit starts when no review is unfinished: a limit of one takes a round of two.
func TestReview_roundAboveLimit(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	r.svc.MaxChildren = 1
	r.svc.Keys = bothKeys
	if revs := round(t, r, "c1", lead); len(revs) != 2 {
		t.Errorf("round %+v", revs)
	}
}

// Implementers and review sessions each have the limit to themselves; a review session done, failed or waiting for the
// owner holds no place.
func TestReview_limit(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	var workers, reviews []string
	work := func(id string) {
		workers = append(workers, worker(t, r, id, lead).ID)
		move(t, r, workers[len(workers)-1], "working", 100, "x")
	}
	review := func(id string) {
		reviews = append(reviews, reviewer(t, r, id, lead).ID)
		move(t, r, reviews[len(reviews)-1], "working", 100, "x")
	}
	full := func(role, want string) {
		t.Helper()
		_, err := r.svc.childCreate(t.Context(), "c", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: role})
		failsWith(t, want, err, apitypes.ErrorCodeTooManySessions)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5"} {
		work(id)
	}
	full("", "at most 5 started sessions at a time")
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		review(id)
	}
	full("plan-reviewer", "at most 5 review sessions at a time")
	finish(t, r, workers[0])
	work("w6")
	for i, status := range []string{"done", "failed", "question"} {
		settle(t, r, reviews[i], status)
		review("next-" + status)
		full("plan-reviewer", "at most 5 review sessions at a time")
	}
}

// The orchestrator's change to plan stops its implementer and not its reviewer, which then takes messages, its host
// stopped or not; the implementer takes none, and no new one is made.
func TestReview_leadInPlan(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	impl, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{ev(t, lead.LastSeq+1, 0, event.KindSessionSettings,
		event.SessionSettings{Mode: event.PermissionModePlan})}}, row(t, r, lead.ID), map[string]bool{}, map[string]toolInfo{})
	r.svc.planning.Wait()
	if i, v := hostUnit(t, r, impl.ID), hostUnit(t, r, rev.ID); i != flowdproto.UnitInactive || v != flowdproto.UnitActive {
		t.Errorf("implementer's host %s, reviewer's %s", i, v)
	}
	lead = row(t, r, lead.ID)
	send := func(id string, to Session) error {
		_, err := r.svc.childSend(ctx, id, lead, flowdproto.ChildSend{Session: to.ID, Text: "more"})
		return err
	}
	failsWith(t, "message to the implementer", send("m1", impl), apitypes.ErrorCodeInvalidRequest)
	if err := send("m2", rev); err != nil {
		t.Errorf("message to the reviewer: %v", err)
	}
	if err := r.sb.api.StopSession(ctx, rev.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := send("m3", rev); err != nil || hostUnit(t, r, rev.ID) != flowdproto.UnitActive {
		t.Errorf("message to the stopped reviewer: %v", err)
	}
	_, err := r.svc.childCreate(ctx, "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "implementer in plan", err, apitypes.ErrorCodeInvalidRequest)
}

// A create archives and ends none of the orchestrator's finished sessions: they stay listed and take messages.
func TestChildCreate_keepsFinished(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	w, old := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	finish(t, r, w.ID)
	finish(t, r, old.ID)
	reviewer(t, r, "c3", lead)
	worker(t, r, "c4", lead)
	for _, id := range []string{w.ID, old.ID} {
		if over(row(t, r, id)) {
			t.Errorf("%s was put away by a create", id)
		}
	}
	if _, err := r.svc.childSend(ctx, "m1", lead, flowdproto.ChildSend{Session: w.ID, Text: "more"}); err != nil {
		t.Errorf("message to the implementer: %v", err)
	}
}

// A review session sends its orchestrator no report in any state, also after a wait or a Flow restart, where an
// implementer's goes out in the same pass; the states count as reported, and a wait tells them all the same.
func TestReview_noReport(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	later := func() time.Time { return time.Now().Add(time.Hour) } // every quiet time is over
	r.svc.Now = later
	r.svc.MaxChildren = 10
	want := map[string]flowdproto.ChildInfo{}
	var ids []string
	for _, tc := range []struct {
		name, status string
		interrupted  bool
		told         event.SessionStatus
		text         string
	}{
		{"done", "done", false, event.SessionStatusDone, "OBJECTIONS: 0"},
		{"failed", "failed", false, event.SessionStatusFailed, "OBJECTIONS: 0"},
		{"interrupted", "done", true, event.SessionStatusFailed, interruptedText + "\n\nOBJECTIONS: 0"},
		{"approval", "approval", false, event.SessionStatusApproval, "OBJECTIONS: 0"},
		{"question", "question", false, event.SessionStatusQuestion, "OBJECTIONS: 0"},
		{"plan", "plan", false, event.SessionStatusPlan, "OBJECTIONS: 0"},
	} {
		id := reviewer(t, r, tc.name, lead).ID
		if tc.interrupted {
			if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{TurnEnded: true, Interrupted: true, LastSeq: 90}); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
		want[id] = flowdproto.ChildInfo{Status: tc.told, LastText: tc.text}
	}
	impl := worker(t, r, "impl", lead)
	for i, status := range []string{"done", "failed", "done", "approval", "question", "plan"} {
		move(t, r, ids[i], status, 100, "OBJECTIONS: 0")
	}
	move(t, r, impl.ID, "done", 100, "CHANGED: a")
	api := &parentReports{Fake: r.sb.api}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	// Each pass runs on a service of its own, as after a Flow restart.
	pass := func(what string) {
		t.Helper()
		fresh := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.svc.Hub,
			Log: r.svc.Log, Retry: r.svc.Retry, Now: later}
		fresh.reportPass(ctx, map[string]reportBackoff{})
		if got := api.sentTo(lead.ID); !slices.Equal(got, []string{"report-" + impl.ID + "-100"}) {
			t.Errorf("%s: reports %v, want the implementer's", what, got)
		}
		for _, id := range ids {
			if _, rep := seqs(t, r, id); rep != 100 {
				t.Errorf("%s: %s reported_seq %d", what, want[id].Status, rep)
			}
		}
	}
	pass("first")
	pass("restarted")
	infos, after, err := r.svc.childWait(ctx, "w-test", lead, flowdproto.ChildWait{Sessions: ids})
	if err != nil {
		t.Fatal(err)
	}
	after(false)
	for _, got := range infos {
		if w := want[got.Session]; got.Status != w.Status || got.LastText != w.LastText {
			t.Errorf("wait %+v, want %s %q", got, w.Status, w.LastText)
		}
	}
	if len(infos) != len(ids) {
		t.Errorf("wait told %d sessions", len(infos))
	}
	pass("after a wait")
}

// The report loop ends a review session waiting for the owner with no further create and no report; ended, it waits
// for nobody and the loop does not list it again.
func TestReview_stuckEnded(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	shortReports(r.svc)
	rev := reviewer(t, r, "c1", lead)
	move(t, r, rev.ID, "question", 100, "which?")
	goReports(t, r.svc)
	eventually(t, "the review session ended", func() bool { return row(t, r, rev.ID).EndedAt != nil })
	if list, err := r.svc.Store.StuckReviews(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("still stuck: %+v, %v", list, err)
	}
	if got := row(t, r, rev.ID); got.ArchivedAt != nil || got.Status != "done" {
		t.Errorf("row %+v", got)
	}
	if n, q := len(reportsIn(t, r, lead.ID)), queuedIn(t, r, lead.ID); n != 0 || q != 0 {
		t.Errorf("%d reports, %d queued", n, q)
	}
	if st, err := r.sb.api.Session(t.Context(), rev.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("its host runs or its log went: %v, %v", st.Unit, err)
	}
}

// Archiving an orchestrator takes its review sessions and the others it started along.
func TestReview_archivedWithLead(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	w, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, rev.ID).ArchivedAt == nil || row(t, r, lead.ID).ArchivedAt == nil {
		t.Error("the reviewer or the orchestrator stays")
	}
	if row(t, r, w.ID).ArchivedAt == nil {
		t.Error("the started session stays")
	}
	// lead is the row from before the archive: the create looks again.
	_, err := r.svc.childCreate(t.Context(), "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "archived", err, apitypes.ErrorCodeSessionArchived)
}
