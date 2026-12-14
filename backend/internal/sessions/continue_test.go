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

// followSpec mirrors evs into the spec session's row as its follower would, after the row's last seq, and returns the
// row once the approval's review end ran.
func followSpec(t *testing.T, r *rig, id string, evs ...event.Event) Session {
	t.Helper()
	seq := row(t, r, id).LastSeq
	for i := range evs {
		seq++
		evs[i].Seq = seq
	}
	r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: evs}, row(t, r, id), map[string]bool{},
		map[string]toolInfo{})
	r.svc.reviewing.Wait()
	return row(t, r, id)
}

func specProposed(t *testing.T, id string) event.Event {
	return ev(t, 0, 0, event.KindPlanProposed, event.PlanProposed{RequestID: id, Plan: "# Plan"})
}

func specResolved(t *testing.T, id string, mode event.PermissionMode) event.Event {
	return ev(t, 0, 0, event.KindPlanResolved, event.PlanResolved{RequestID: id, Decision: event.PlanDecisionApproved,
		Mode: mode})
}

// specLift is the host's lift of a spec session's cap, logged under SpecContinueCmd.
func specLift(t *testing.T, mode event.PermissionMode) event.Event {
	e := ev(t, 0, 0, event.KindSessionSettings, event.SessionSettings{Mode: mode, ModeCap: event.PermissionModeAuto})
	e.Cmd = flowdproto.SpecContinueCmd
	return e
}

// An approval that continues (the host's lift right before it) stamps the approval and the continue, lifts the cap,
// sets the mode and ends the review session. A plan the continued session proposes later is build work: the spec's
// approval stays. An approval without a mode continues nothing.
func TestContinue_atTheApproval(t *testing.T) {
	r, spec := specRig(t)
	rev := reviewer(t, r, "c1", spec)
	se := followSpec(t, r, spec.ID, specProposed(t, "p1"), specResolved(t, "p1", event.PermissionModePlan))
	if se.SpecApprovedAt == nil || se.SpecContinuedAt != nil || se.ModeCap != "plan" {
		t.Fatalf("approval without a mode: approved %v, continued %v, cap %s", se.SpecApprovedAt, se.SpecContinuedAt,
			se.ModeCap)
	}

	r, spec = specRig(t)
	rev = reviewer(t, r, "c1", spec)
	se = followSpec(t, r, spec.ID, specProposed(t, "p1"), specLift(t, ""),
		specResolved(t, "p1", event.PermissionModeAuto))
	if se.SpecApprovedAt == nil || se.SpecContinuedAt == nil || se.ModeCap != "auto" || se.Mode != "auto" ||
		se.Kind != "spec" {
		t.Fatalf("row %+v", se)
	}
	if sum := summary(se, "", nil); sum.SpecContinuedAt == nil || sum.SpecApprovedAt == nil ||
		sum.ModeCap != apitypes.PermissionModeAuto {
		t.Errorf("summary %+v", sum)
	}
	if row(t, r, rev.ID).ArchivedAt == nil || hostUnit(t, r, rev.ID) != flowdproto.UnitInactive {
		t.Error("the reviewer was not ended")
	}
	approved, continued := *se.SpecApprovedAt, *se.SpecContinuedAt
	se = followSpec(t, r, spec.ID, specProposed(t, "p2"), specLift(t, ""))
	if se.SpecApprovedAt == nil || !se.SpecApprovedAt.Equal(approved) || !se.SpecContinuedAt.Equal(continued) {
		t.Errorf("a later plan of the continued session: approved %v, continued %v", se.SpecApprovedAt,
			se.SpecContinuedAt)
	}
	se = followSpec(t, r, spec.ID, specResolved(t, "p2", event.PermissionModeAuto))
	if !se.SpecApprovedAt.Equal(approved) {
		t.Errorf("its approval moved the spec's to %v", se.SpecApprovedAt)
	}
	// A build session from the spec is still allowed.
	if _, err := r.svc.specSession(t.Context(), "p1", spec.ID); err != nil {
		t.Errorf("from the continued spec: %v", err)
	}
}

// The owner's mode change to a build mode on an approved spec session continues it: the row at once (continued, cap
// lifted), the lift and mode to the agent under SpecContinueCmd, the review session ended by the approval before. On
// an unapproved spec it stays mode_above_cap. Once continued, the spec rules are gone: any model, any started
// session, deploy, and the spec of every start says continued.
func TestContinue_byModeChange(t *testing.T) {
	r, spec := specRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, spec.ID, `{"mode":"auto"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "mode_above_cap") {
		t.Fatalf("unapproved: %d %s", w.Code, w.Body)
	}
	if got := settingsOf(t, r, spec.ID); len(got) != 0 {
		t.Fatalf("a refused change reached the agent: %+v", got)
	}
	// Approved without a mode: the spec is ready, not continued.
	stampApproval(t, r, spec.ID)
	w := patch(t, r, spec.ID, `{"mode":"auto"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("approved: %d %s", w.Code, w.Body)
	}
	var out apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out.Summary.SpecContinuedAt == nil || out.Summary.Mode != apitypes.PermissionModeAuto ||
		out.Summary.ModeCap != apitypes.PermissionModeAuto || out.Summary.Kind != apitypes.SessionKindSpec ||
		out.Summary.SpecApprovedAt == nil {
		t.Errorf("answer %+v", out.Summary)
	}
	var lift *event.Event
	for _, e := range logOf(t, r, spec.ID) {
		if e.Kind == event.KindSessionSettings && e.Cmd == flowdproto.SpecContinueCmd {
			lift = &e
		}
	}
	var st event.SessionSettings
	if lift == nil || json.Unmarshal(lift.Data, &st) != nil || st.Mode != "auto" || st.ModeCap != "auto" {
		t.Fatalf("log %+v, want the lift with the mode", lift)
	}
	waitRow(t, r, spec.ID, func(se Session) bool {
		return se.Mode == "auto" && se.ModeCap == "auto" && se.SpecContinuedAt != nil && se.Kind == "spec"
	})
	se := row(t, r, spec.ID)
	sp, err := r.svc.Spec(t.Context(), se)
	if err != nil {
		t.Fatal(err)
	}
	if !sp.Spec || !sp.SpecContinued || sp.ModeCap != "auto" || len(sp.Settings) != 1 ||
		sp.Settings[0].ID != flowdproto.SpecContinueCmd || sp.Settings[0].Set.ModeCap != "auto" {
		t.Errorf("spec %+v", sp)
	}
	// The spec rules are lifted: a model that writes no spec, a session started without a role; a plan reviewer is
	// for orchestrators again.
	if w := patch(t, r, spec.ID, `{"model":"claude-haiku-5-5"}`); w.Code != http.StatusOK {
		t.Errorf("haiku: %d %s", w.Code, w.Body)
	}
	if _, err := r.svc.childCreate(t.Context(), "c1", se, flowdproto.ChildCreate{Title: "t", Prompt: "p"}); err != nil {
		t.Errorf("a started session: %v", err)
	}
	_, err = r.svc.childCreate(t.Context(), "c2", se, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: flowdproto.ReviewRolePlan})
	failsWith(t, "a plan reviewer", err, apitypes.ErrorCodeInvalidRequest)
}

// A continue while the host is down is held: the row says continued at once, the next start's spec carries the held
// mode with the cap lifted under SpecContinueCmd, and the host logs it before the agent starts.
func TestContinue_heldWhileDown(t *testing.T) {
	r, spec := specRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stampApproval(t, r, spec.ID)
	if err := r.sb.api.StopSession(t.Context(), spec.ID, false); err != nil {
		t.Fatal(err)
	}
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if w := patch(t, r, spec.ID, `{"mode":"auto"}`); w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	se := row(t, r, spec.ID)
	if se.SpecContinuedAt == nil || se.ModeCap != "auto" || se.Mode != "auto" {
		t.Fatalf("row %+v", se)
	}
	// No mirror announces it with the host down: the continue itself does, so other tabs leave the Build station.
	if got := updatesOf(updates, spec.ID); len(got) == 0 || got[len(got)-1].SpecContinuedAt == nil {
		t.Errorf("announced %+v, want the last one continued", got)
	}
	sp, err := r.svc.Spec(t.Context(), se)
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Settings) != 1 || sp.Settings[0].ID != flowdproto.SpecContinueCmd ||
		sp.Settings[0].Set != (event.SettingsSet{Mode: "auto", ModeCap: "auto"}) {
		t.Fatalf("held %+v, want the mode with the lift", sp.Settings)
	}
	if _, err := r.svc.Host(t.Context(), spec.ID); err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, e := range logOf(t, r, spec.ID) {
		if e.Kind == event.KindSessionSettings {
			cmds = append(cmds, e.Cmd)
		}
	}
	if len(cmds) != 1 || cmds[0] != flowdproto.SpecContinueCmd {
		t.Errorf("start logged %v, want the held lift once", cmds)
	}
	if rest, err := r.svc.Store.PendingSettings(t.Context(), spec.ID); err != nil || len(rest) != 0 {
		t.Errorf("still held after the start: %+v, %v", rest, err)
	}
}

// stampApproval approves the spec session's plan as its mirror does, without a mode: the spec is ready.
func stampApproval(t *testing.T, r *rig, id string) {
	t.Helper()
	m := Mirror{SpecApproved: &noteNow}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, m); err != nil {
		t.Fatal(err)
	}
}

// Continue here (build) starts the building with a message of the owner's that holds no text, once: the same build
// again is a duplicate, never a second message. A plain mode change continues without one.
func TestContinue_build(t *testing.T) {
	for _, build := range []bool{true, false} {
		r, spec := specRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		stampApproval(t, r, spec.ID)
		body := `{"mode":"auto"}`
		if build {
			body = `{"mode":"auto","build":true}`
		}
		if w := patch(t, r, spec.ID, body); w.Code != http.StatusOK {
			t.Fatalf("build %v: %d %s", build, w.Code, w.Body)
		}
		var sent []event.UserMessage
		for _, m := range userMessages(t, r, spec.ID) {
			if m.MessageID == specBuildCmd {
				sent = append(sent, m)
			}
		}
		if build && (len(sent) != 1 || sent[0].Text != "" || sent[0].Origin != event.MessageOriginUser) {
			t.Errorf("build: messages %+v", sent)
		}
		if !build && len(sent) != 0 {
			t.Errorf("mode change: messages %+v", sent)
		}
		if build {
			r.svc.startBuild(t.Context(), spec.ID)
			if n := len(userMessages(t, r, spec.ID)); n != 1 {
				t.Errorf("%d messages after a repeat", n)
			}
		}
		cancel()
	}
}
