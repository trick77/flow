package sessions

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// approvedSpec makes a spec session of the project whose plan the owner approved, straight in the store (no host):
// what a composition starts from. Its id.
func approvedSpec(t *testing.T, r *rig, projectID string) string {
	t.Helper()
	id := store.NewID()
	at := time.Now().UTC()
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: projectID, Name: "spec-" + id, Title: "The spec",
		TitleSource: "owner", Provider: "claude", Model: "claude-opus-5-5", Kind: "spec", SpecApprovedAt: &at,
		Mode: "plan", ModeCap: "plan"}, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// specSlot in a parent's body for childRig stands for the id of a new approved spec session of p1.
const specSlot = "{spec}"

// fromSpec is a create's JSON body with the specId of a new approved spec session of the project.
func fromSpec(t *testing.T, r *rig, projectID, body string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(body, "{")
	if !ok {
		t.Fatalf("body %s", body)
	}
	return `{"specId":"` + approvedSpec(t, r, projectID) + `",` + rest
}

// seedSpecLog gives the spec session id a log in the sandbox: a first plan rejected, the second approved, each
// followed by the course's version of it.
func seedSpecLog(t *testing.T, r *rig, id string) {
	t.Helper()
	var log []event.Event
	add := func(kind event.EventKind, p any) {
		e, err := event.New(id, kind, time.Now().UTC(), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Seq = int64(len(log) + 1)
		log = append(log, e)
	}
	course := func(v int) event.CourseUpdated {
		return event.CourseUpdated{Steps: []event.CourseStep{{ID: event.CourseStepIdPlan, State: event.CourseStateDone,
			Round: 1, Version: v}}}
	}
	add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: "Plan one"})
	add(event.KindCourseUpdated, course(1))
	add(event.KindPlanResolved, event.PlanResolved{RequestID: "q1", Decision: event.PlanDecisionRejected})
	add(event.KindPlanProposed, event.PlanProposed{RequestID: "q2", Plan: "Plan two"})
	add(event.KindCourseUpdated, course(2))
	add(event.KindPlanResolved, event.PlanResolved{RequestID: "q2", Decision: event.PlanDecisionApproved})
	r.sb.api.Seed(id, log, int64(len(log)))
}

// userMessages are the message.user payloads of the session's log, in order.
func userMessages(t *testing.T, r *rig, id string) []event.UserMessage {
	t.Helper()
	var out []event.UserMessage
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindMessageUser {
			var m event.UserMessage
			if err := json.Unmarshal(e.Data, &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
	}
	return out
}

// The first message of a session from a spec carries the plan the owner approved last, with the spec's title and
// the plan's version, beside the owner's text as typed; a message after the first turn does not.
func TestFromSpec_firstMessage(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","message":{"clientId":"m1","text":"Build it"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	got := userMessages(t, r, s.Summary.ID)
	want := event.MessageSpec{SessionID: spec, Title: "The spec", Version: 2, Plan: "Plan two"}
	if len(got) != 1 || got[0].Text != "Build it" || got[0].Spec == nil || *got[0].Spec != want {
		t.Fatalf("first message %+v", got)
	}

	// Mirrored: the session has had its turn.
	if err := r.svc.Store.ApplyMirror(t.Context(), s.Summary.ID, Mirror{TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Command(t.Context(), s.Summary.ID, "m2", event.CmdMessageSend, event.MessageSend{
		MessageID: "m2", Text: "And more", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	got = userMessages(t, r, s.Summary.ID)
	if len(got) != 2 || got[1].Text != "And more" || got[1].Spec != nil {
		t.Errorf("second message %+v", got)
	}
}

// A spec whose log cannot be read (gone with its deleted row, or never written) does not fail the first message: it
// goes without the plan, and the build session keeps running with no spec on its row.
func TestFromSpec_planGone(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","holdMessage":true,"message":{"clientId":"m1","text":"Build it"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Store.Delete(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, s.Summary.ID); se.SpecID != nil {
		t.Errorf("spec_id %q after the spec's delete", *se.SpecID)
	}
	if _, err := r.svc.Command(t.Context(), s.Summary.ID, "m1", event.CmdMessageSend, event.MessageSend{
		MessageID: "m1", Text: "Build it", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if got := userMessages(t, r, s.Summary.ID); len(got) != 1 || got[0].Spec != nil {
		t.Errorf("messages %+v", got)
	}

	// Its row kept, its log not in the sandbox: the same.
	spec = approvedSpec(t, r, "p1")
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","message":{"clientId":"m3","text":"Build that"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if got := userMessages(t, r, s.Summary.ID); len(got) != 1 || got[0].Spec != nil {
		t.Errorf("messages %+v", got)
	}
}

// A build session starts only from an approved spec session of its project; another project's session answers as
// an unknown one. A spec session, a started session and a schedule's never name one. A plain build session from a
// spec keeps the mode asked for.
func TestCreate_fromSpecRefusals(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	build := newSession(t, r)
	unapproved := store.NewID()
	if err := r.svc.Store.Create(t.Context(), Session{ID: unapproved, ProjectID: "p1", Name: "u", Provider: "claude",
		Model: "m", Kind: "spec", Mode: "plan", ModeCap: "plan"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Projects.(projects.SQL).Create(t.Context(), projects.Project{ID: "p2", Name: "Other",
		Dir: "other-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	foreign := approvedSpec(t, r, "p2")
	for _, tc := range []struct{ what, specID, model, kind string }{
		{"unknown", "nope", "m", ""},
		{"another project's", foreign, "m", ""},
		{"a build session", build, "m", ""},
		{"not approved", unapproved, "m", ""},
		{"a spec session with one", spec, "claude-opus-5-5", "spec"},
	} {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"`+tc.model+
			`","mode":"auto","kind":"`+tc.kind+`","specId":"`+tc.specID+`"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"specId"`) {
			t.Errorf("%s: %d %s", tc.what, w.Code, w.Body)
		}
	}
	_, err := r.svc.create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude", Model: "m",
		Mode: "auto", SpecID: spec}, &parentLink{ID: build, ModeCap: "auto"})
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Field != "specId" {
		t.Errorf("started session: %v", err)
	}
	_, err = r.svc.createFor(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude", Model: "m",
		Mode: "auto", SpecID: spec}, nil, "target")
	if !errors.As(err, &ae) || ae.Field != "specId" {
		t.Errorf("schedule's session: %v", err)
	}

	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"plan","specId":"`+
		spec+`"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("plain from spec: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.SpecID != spec || s.Summary.Mode != apitypes.PermissionModePlan || s.Summary.Role != "standard" {
		t.Errorf("summary %+v", s.Summary)
	}
}
