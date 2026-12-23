package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// approvedSpec makes a spec session of the project whose plan the owner approved, straight in the store (no host):
// what a composition starts from. It has a worktree of each of repoIDs. Its id.
func approvedSpec(t *testing.T, r *rig, projectID string, repoIDs ...string) string {
	t.Helper()
	id := store.NewID()
	at := time.Now().UTC()
	var wts []Worktree
	for _, repo := range repoIDs {
		wts = append(wts, Worktree{ID: store.NewID(), SessionID: id, RepoID: repo, Branch: "flow/spec-" + id,
			Path: "/w/" + id + "/" + repo, BaseRef: "origin/master"})
	}
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: projectID, Name: "spec-" + id, Title: "The spec",
		TitleSource: "owner", Provider: "claude", Model: "opus", Kind: "spec", SpecApprovedAt: &at,
		Mode: "plan", ModeCap: "plan"}, wts); err != nil {
		t.Fatal(err)
	}
	return id
}

// builtRow adds the row of a build started from the spec, without the create's own steps (settleBuilt).
func builtRow(t *testing.T, r *rig, spec string) {
	t.Helper()
	id := store.NewID()
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: "build-" + id, Provider: "claude",
		Model: "m", Mode: "auto", SpecID: &spec, FromSpec: true}, nil); err != nil {
		t.Fatal(err)
	}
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
	l := &specLog{t: t, id: id}
	l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: "Plan one"})
	l.add(event.KindCourseUpdated, planCourse(1))
	l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "q1", Decision: event.PlanDecisionRejected})
	l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q2", Plan: "Plan two"})
	l.add(event.KindCourseUpdated, planCourse(2))
	l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "q2", Decision: event.PlanDecisionApproved})
	r.sb.api.Seed(id, l.log, int64(len(l.log)))
}

// specLog builds a spec session's log for the fake sandbox.
type specLog struct {
	t   *testing.T
	id  string
	log []event.Event
}

func (l *specLog) add(kind event.EventKind, p any) {
	l.t.Helper()
	e, err := event.New(l.id, kind, time.Now().UTC(), p)
	if err != nil {
		l.t.Fatal(err)
	}
	e.Seq = int64(len(l.log) + 1)
	l.log = append(l.log, e)
}

// planCourse is the course.updated the course logs after a proposal of version v.
func planCourse(v int) event.CourseUpdated {
	return event.CourseUpdated{Steps: []event.CourseStep{{ID: event.CourseStepIdPlan, State: event.CourseStateDone,
		Round: 1, Version: v}}}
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
// goes with a spec that holds no plan, Flow's mark for the host to tell the agent to ask the owner for it, and the
// build session keeps running with no spec on its row.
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
	if got := userMessages(t, r, s.Summary.ID); len(got) != 1 || got[0].Text != "Build it" || got[0].Spec == nil ||
		*got[0].Spec != (event.MessageSpec{}) {
		t.Errorf("messages %+v", got)
	}

	// Its row kept, its log not in the sandbox: the same, naming the spec.
	spec = approvedSpec(t, r, "p1")
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","message":{"clientId":"m3","text":"Build that"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if got := userMessages(t, r, s.Summary.ID); len(got) != 1 || got[0].Spec == nil ||
		*got[0].Spec != (event.MessageSpec{SessionID: spec, Title: "The spec"}) {
		t.Errorf("messages %+v", got)
	}
}

// specLogDown is a flowd whose read of one session's log fails as flowd's trouble does.
type specLogDown struct {
	flowdproto.API
	spec string
}

func (d specLogDown) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if id != d.spec {
		return d.API.Events(ctx, id, after)
	}
	return func(yield func(event.Event, error) bool) {
		yield(event.Event{}, fmt.Errorf("%w: stream ended", flowdproto.ErrUnavailable))
	}
}

// A spec log that cannot be read now fails the first message as sandbox_unavailable with nothing sent: the host
// would never attach the plan to a later one. The owner's retry, the read working again, sends it with the plan.
func TestFromSpec_readFailsTheSend(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","holdMessage":true,"message":{"clientId":"m1","text":"Build it"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	send := func() error {
		_, err := r.svc.Command(t.Context(), s.Summary.ID, "m1", event.CmdMessageSend, event.MessageSend{
			MessageID: "m1", Text: "Build it", Origin: event.MessageOriginUser})
		return err
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: specLogDown{API: r.sb.api, spec: spec}}
	failsWith(t, "the read failing", send(), apitypes.ErrorCodeSandboxUnavailable)
	if got := userMessages(t, r, s.Summary.ID); len(got) != 0 {
		t.Fatalf("sent anyway: %+v", got)
	}
	r.svc.Sandboxes = r.sb
	if err := send(); err != nil {
		t.Fatal(err)
	}
	want := event.MessageSpec{SessionID: spec, Title: "The spec", Version: 2, Plan: "Plan two"}
	if got := userMessages(t, r, s.Summary.ID); len(got) != 1 || got[0].Spec == nil || *got[0].Spec != want {
		t.Errorf("retried %+v", got)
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
		{"a spec session with one", spec, "opus", "spec"},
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
		Mode: "auto", SpecID: spec}, nil, runTarget{schedule: "target"})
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
	// Sent in plan, made in auto: a build from a spec never plans.
	if s.Summary.SpecID != spec || s.Summary.Mode != apitypes.PermissionModeAuto || s.Summary.Role != "standard" ||
		!s.Summary.FromSpec || s.Summary.ModeCap != "" {
		t.Errorf("summary %+v", s.Summary)
	}
}

// A build from a spec runs in auto, never in plan: a change to plan is conflict (field mode), auto stays open (a row
// from before the rule leaves plan by it). A build without a spec still takes plan.
func TestFromSpec_neverPlan(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, fromSpec(t, r, "p1",
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"plan","title":"b"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	if spec, ok := r.sb.api.Spec(id); !ok || spec.Mode != event.PermissionModeAuto || !spec.FromSpec {
		t.Errorf("host spec %+v (found %v)", spec, ok)
	}
	if w := patch(t, r, id, `{"mode":"plan"}`); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"field":"mode"`) {
		t.Errorf("mode plan: %d %s", w.Code, w.Body)
	}
	if se := row(t, r, id); se.Mode != "auto" {
		t.Errorf("mode after the refusal: %s", se.Mode)
	}
	// A row from before the rule, in plan: auto takes it out.
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, id, `{"mode":"auto"}`); w.Code != http.StatusOK {
		t.Errorf("mode auto: %d %s", w.Code, w.Body)
	}

	plain := newSession(t, r)
	if w := patch(t, r, plain, `{"mode":"plan"}`); w.Code != http.StatusOK {
		t.Errorf("plain build, mode plan: %d %s", w.Code, w.Body)
	}
}

// A build from a spec needs no text: the first message goes out without one, the session takes the spec's title and
// asks the helper for none. Without a spec, or with held images, a blank text stays invalid.
func TestFromSpec_noText(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
		spec+`","message":{"clientId":"m1","text":"  "}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Title != "The spec" || s.Summary.TitlePending {
		t.Errorf("summary %+v", s.Summary)
	}
	got := userMessages(t, r, s.Summary.ID)
	if len(got) != 1 || got[0].Text != "" || got[0].Spec == nil || got[0].Spec.Plan != "Plan two" {
		t.Fatalf("first message %+v", got)
	}
	for what, body := range map[string]string{
		"no spec": `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",` +
			`"message":{"clientId":"m2","text":""}}`,
		"held images": `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"` +
			spec + `","holdMessage":true,"message":{"clientId":"m3","text":""}}`,
	} {
		if w := create(t, r, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"message"`) {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
	}
}

// A build from a spec keeps the spec's title when the owner sends a note along: the plan is the task, so the note
// names nothing and the helper is not asked. A title the owner gives wins.
func TestFromSpec_title(t *testing.T) {
	r := newRig(t)
	titles := &fakeTitler{title: "Deploy at the End", ok: true}
	r.svc.Titles = titles
	build := func(clientID, extra string) apitypes.SessionSummary {
		t.Helper()
		spec := approvedSpec(t, r, "p1")
		seedSpecLog(t, r, spec)
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","specId":"`+
			spec+`",`+extra+`"message":{"clientId":"`+clientID+`","text":"deploy at the end"}}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		return s.Summary
	}
	s := build("m1", "")
	if s.Title != "The spec" || s.TitlePending {
		t.Errorf("with a note: title %q, pending %v", s.Title, s.TitlePending)
	}
	if se := row(t, r, s.ID); se.Title != "The spec" || se.TitleSource != "derived" || se.TitlePending {
		t.Errorf("row: title %q, source %q, pending %v", se.Title, se.TitleSource, se.TitlePending)
	}
	if got := userMessages(t, r, s.ID); len(got) != 1 || got[0].Text != "deploy at the end" {
		t.Errorf("first message %+v", got)
	}
	if s := build("m2", `"title":"My own name",`); s.Title != "My own name" || s.TitlePending {
		t.Errorf("with an owner's title: title %q, pending %v", s.Title, s.TitlePending)
	}
	if n := titles.count(); n != 0 {
		t.Errorf("the helper was asked %d times", n)
	}
}

// A message with no text stands for the build it starts as the session's task and in the recap.
func TestMessageText(t *testing.T) {
	for _, tc := range []struct {
		m    event.UserMessage
		want string
	}{
		{event.UserMessage{Text: "Go", Origin: event.MessageOriginUser}, "Go"},
		{event.UserMessage{Origin: event.MessageOriginUser, Spec: &event.MessageSpec{Title: "Limits"}},
			"Build the approved spec Limits"},
		{event.UserMessage{Origin: event.MessageOriginUser}, "Build the approved spec"},
		{event.UserMessage{Origin: event.MessageOriginParentSession}, ""},
	} {
		if got := messageText(&tc.m); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.m, got, tc.want)
		}
	}
}

// ownersBuild is the owner's build from spec with a first message, created; its row.
func ownersBuild(t *testing.T, r *rig, spec, clientID string) Session {
	t.Helper()
	if w := create(t, r, buildBody(spec, clientID)); w.Code != http.StatusCreated {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	build, err := r.svc.Store.ByClientID(t.Context(), clientID)
	if err != nil {
		t.Fatal(err)
	}
	return build
}

// The owner's build sets its spec aside (the Done shelf) by the time the create answers; the build itself is not,
// and its first message went out: the spec's settle does not wait on the build, which is not its child.
func TestFromSpec_buildSettlesTheSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	build := ownersBuild(t, r, spec, "b1")
	if !settledRow(t, r, spec) {
		t.Error("spec not settled after its build's create")
	}
	if settledRow(t, r, build.ID) {
		t.Error("build settled")
	}
	if got := userMessages(t, r, build.ID); len(got) != 1 || got[0].Text != "go" || got[0].Spec == nil {
		t.Errorf("build's first message %+v", got)
	}
}

// A pinned spec is set aside all the same, which clears its pin; the build is made.
func TestFromSpec_buildUnpinsThePinnedSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	pinned := true
	if err := r.svc.Store.Update(t.Context(), spec, Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	ownersBuild(t, r, spec, "b1")
	if se := row(t, r, spec); se.Pinned || se.SettledAt == nil {
		t.Errorf("pinned spec: pinned %v, settled at %v", se.Pinned, se.SettledAt)
	}
}

// A settle the store refuses (the spec's row says working: the busy guard) is logged, the build is made all the
// same and the spec stays in the list.
func TestFromSpec_buildSettleRefused(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if err := r.svc.Store.ApplyMirror(t.Context(), spec, Mirror{At: time.Now().UTC(),
		Status: string(event.SessionStatusWorking)}); err != nil {
		t.Fatal(err)
	}
	build := ownersBuild(t, r, spec, "b1")
	if settledRow(t, r, spec) {
		t.Error("busy spec settled")
	}
	if se := row(t, r, spec); se.BuiltBy == nil || *se.BuiltBy != build.ID {
		t.Errorf("spec built by %v", se.BuiltBy)
	}
}

// A repeated create (the first's clientId) answers the build and does not set the spec aside again: the owner's
// reopen meanwhile stands.
func TestFromSpec_buildRepeatKeepsAReopen(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	ownersBuild(t, r, spec, "b1")
	if !settledRow(t, r, spec) {
		t.Fatal("spec not settled after its build's create")
	}
	settled := false
	if _, err := r.svc.Update(t.Context(), spec, apitypes.SessionUpdate{}, Flags{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	ownersBuild(t, r, spec, "b1")
	if settledRow(t, r, spec) {
		t.Error("spec settled again by the create's repeat")
	}
}

// The settle does not ride on the create's request: a client gone by then still leaves the spec set aside, its retry
// answering early would not.
func TestFromSpec_settleOutlivesTheRequest(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	builtRow(t, r, spec)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.svc.settleBuilt(ctx, spec)
	if !settledRow(t, r, spec) {
		t.Error("spec not settled on a cancelled request's context")
	}
}

// A build from an archived spec is made; the spec stays archived and is not set aside.
func TestFromSpec_buildFromAnArchivedSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if err := r.svc.Store.Archive(t.Context(), spec, false); err != nil {
		t.Fatal(err)
	}
	build := ownersBuild(t, r, spec, "b1")
	se := row(t, r, spec)
	if se.ArchivedAt == nil || se.SettledAt != nil {
		t.Errorf("archived spec: archived at %v, settled at %v", se.ArchivedAt, se.SettledAt)
	}
	if se.BuiltBy == nil || *se.BuiltBy != build.ID {
		t.Errorf("spec built by %v", se.BuiltBy)
	}
}

// No build while the spec session waits for the owner's answer to a plan or question: its answer starts a turn on
// the spec session, which a build would refuse or run on the built spec. Once the wait is over, the build is made.
func TestBuild_specWaitingForTheOwner(t *testing.T) {
	for _, status := range []event.SessionStatus{event.SessionStatusPlan, event.SessionStatusQuestion} {
		t.Run(string(status), func(t *testing.T) {
			r := newRig(t)
			spec := approvedSpec(t, r, "p1")
			seedSpecLog(t, r, spec)
			ctx := t.Context()
			if err := r.svc.Store.ApplyMirror(ctx, spec, Mirror{Status: string(status), WaitingFor: "the owner",
				SetWaitingFor: true}); err != nil {
				t.Fatal(err)
			}
			if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusConflict ||
				!strings.Contains(w.Body.String(), "still working") {
				t.Fatalf("build while the spec waits: %d %s", w.Code, w.Body)
			}
			if se := row(t, r, spec); se.BuiltBy != nil {
				t.Fatalf("built by %v", se.BuiltBy)
			}
			if err := r.svc.Store.ApplyMirror(ctx, spec, Mirror{Status: string(event.SessionStatusDone),
				SetWaitingFor: true}); err != nil {
				t.Fatal(err)
			}
			if w := create(t, r, buildBody(spec, "b2")); w.Code != http.StatusCreated {
				t.Errorf("build once the wait is over: %d %s", w.Code, w.Body)
			}
		})
	}
}

// A built spec takes no question reply, waiting for one or not, and its host is not started for it: its answer
// would start a turn on the built spec, as a plan's would.
func TestReplyQuestion_frozenSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusCreated {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, spec, Mirror{Status: "question", WaitingFor: "Which one?",
		SetWaitingFor: true}); err != nil {
		t.Fatal(err)
	}
	_, err := r.svc.ReplyQuestion(ctx, spec, "q1", event.QuestionReply{RequestID: "q1",
		Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o1"}}}})
	failsWith(t, "reply to a built spec", err, apitypes.ErrorCodeConflict)
	if running, err := hostRunning(ctx, r.sb.api, spec); running {
		t.Errorf("the refused reply started the spec's host (%v)", err)
	}
}
