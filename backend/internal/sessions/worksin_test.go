package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
)

// An orchestrator in plan hands an implementer no message, and none is made in plan itself; a mode between is fine.
func TestWorksIn_plan(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	_, err := r.svc.childCreate(t.Context(), "c2", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModePlan})
	failsWith(t, "mode plan", err, apitypes.ErrorCodeInvalidRequest)
	if _, err := r.svc.childCreate(t.Context(), "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModeAcceptEdits}); err != nil {
		t.Errorf("mode accept_edits: %v", err)
	}
	if _, err := r.svc.childSend(t.Context(), "m1", lead, flowdproto.ChildSend{Session: c.ID, Text: "more"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	// lead is the row from before the change: the send looks again.
	_, err = r.svc.childSend(t.Context(), "m2", lead, flowdproto.ChildSend{Session: c.ID, Text: "more"})
	failsWith(t, "send in plan", err, apitypes.ErrorCodeInvalidRequest)
	if err == nil || !strings.Contains(err.Error(), "approve the plan first") {
		t.Errorf("send in plan: %v", err)
	}
}

// While the orchestrator is in plan the owner's own message, or a queued one sent now, starts nothing either and the
// queue stays; a held command (an interrupt, a removal) goes. Out of plan the message is taken.
func TestWorksIn_planOwnerMessage(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	ctx := t.Context()
	c := worker(t, r, "c1", lead)
	if err := r.sb.api.StopSession(ctx, c.ID, false); err != nil {
		t.Fatal(err)
	}
	mode := func(m string) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(ctx, lead.ID, Mirror{Mode: m}); err != nil {
			t.Fatal(err)
		}
	}
	mode("plan")
	send := func(id string) error {
		_, err := r.svc.Command(ctx, c.ID, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: "go",
			Origin: event.MessageOriginUser, WhenBusy: event.WhenBusyQueue})
		return err
	}
	failsWith(t, "message", send("o1"), apitypes.ErrorCodeInvalidRequest)
	_, _, err := r.svc.CommandHeld(ctx, c.ID, "n1", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "q"}, true, false)
	failsWith(t, "send now", err, apitypes.ErrorCodeInvalidRequest)
	if u := hostUnit(t, r, c.ID); u != flowdproto.UnitInactive {
		t.Errorf("host %s", u)
	}
	if _, ran, err := r.svc.CommandIfRunning(ctx, c.ID, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}); err != nil || !ran {
		t.Errorf("interrupt: %v %v", ran, err)
	}
	// A host that runs all the same gets no message either.
	if _, err := r.sb.api.EnsureSession(ctx, specOf(t, r, c.ID)); err != nil {
		t.Fatal(err)
	}
	failsWith(t, "message to a running host", send("o2"), apitypes.ErrorCodeInvalidRequest)
	mode("auto")
	if err := send("o3"); err != nil {
		t.Errorf("out of plan: %v", err)
	}
}

func specOf(t *testing.T, r *rig, id string) flowdproto.SessionSpec {
	t.Helper()
	sp, err := r.svc.Spec(t.Context(), row(t, r, id))
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

// An orchestrator's change to plan, read from its log, stops its implementers' hosts; they stay. Another change stops
// none, one already stopped is left alone.
func TestWorksIn_changeToPlanStops(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c, down := worker(t, r, "c1", lead), worker(t, r, "c2", lead)
	if err := r.sb.api.StopSession(t.Context(), down.ID, false); err != nil {
		t.Fatal(err)
	}
	var stops []string
	api := stopLog{API: r.sb.api, stops: &stops}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	seq := lead.LastSeq
	change := func(mode event.PermissionMode) {
		t.Helper()
		seq++
		r.svc.mirror(t.Context(), scripted{API: api, evs: []event.Event{ev(t, seq, 0, event.KindSessionSettings,
			event.SessionSettings{Mode: mode})}}, row(t, r, lead.ID), map[string]bool{}, map[string]toolInfo{})
		r.svc.planning.Wait()
	}
	change(event.PermissionModeAcceptEdits)
	if len(stops) != 0 {
		t.Errorf("stopped %v for accept_edits", stops)
	}
	change(event.PermissionModePlan)
	if !slices.Equal(stops, []string{c.ID}) {
		t.Errorf("stopped %v, want %s", stops, c.ID)
	}
	if row(t, r, c.ID).ArchivedAt != nil || hostUnit(t, r, c.ID) != flowdproto.UnitInactive {
		t.Errorf("after the change: %+v", row(t, r, c.ID))
	}
	// A pass that starts in plan stops one that runs (a stop Flow did not get to), and only then.
	for range 2 {
		change(event.PermissionModePlan)
	}
	if len(stops) != 1 {
		t.Errorf("stopped %v with none running", stops)
	}
	if _, err := r.sb.api.EnsureSession(t.Context(), specOf(t, r, c.ID)); err != nil {
		t.Fatal(err)
	}
	change(event.PermissionModePlan)
	if len(stops) != 2 || hostUnit(t, r, c.ID) != flowdproto.UnitInactive {
		t.Errorf("stopped %v with one running", stops)
	}
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if len(r.svc.locks) != 0 {
		t.Errorf("locks left %v", r.svc.locks)
	}
}

// failingStops fails the first n StopSessions.
type failingStops struct {
	flowdproto.API
	n *atomic.Int32
}

func (f failingStops) StopSession(ctx context.Context, id string, remove bool) error {
	if f.n.Add(-1) >= 0 {
		return flowdproto.ErrUnavailable
	}
	return f.API.StopSession(ctx, id, remove)
}

// A stop that fails is tried again while the pass goes on, and given up with it.
func TestWorksIn_planStopRetried(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	if err := r.svc.Store.ApplyMirror(t.Context(), lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	n.Store(1)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: failingStops{API: r.sb.api, n: &n}}
	r.svc.Retry = time.Millisecond
	ended, end := context.WithCancel(t.Context())
	end()
	r.svc.keepWorkersStopped(t.Context(), ended, lead.ID)
	if u := hostUnit(t, r, c.ID); u != flowdproto.UnitActive {
		t.Fatalf("host %s after a failed stop", u)
	}
	n.Store(2)
	r.svc.keepWorkersStopped(t.Context(), t.Context(), lead.ID)
	if u := hostUnit(t, r, c.ID); u != flowdproto.UnitInactive || n.Load() != -1 {
		t.Errorf("host %s, stops left %d", u, n.Load())
	}
}

// A create that fails archives none of the finished implementers.
func TestChildCreate_failedKeepsFinished(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	finished(t, r, lead)
	r.svc.ProjectReady = func(context.Context, flowdproto.API, string, bool) error {
		return apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, "setup.sh exited 1")
	}
	if _, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"}); err == nil {
		t.Fatal("no failure")
	}
	if row(t, r, "w").ArchivedAt != nil {
		t.Error("archived by a failed create")
	}
	r.svc.ProjectReady = nil
	worker(t, r, "c2", lead)
	if row(t, r, "w").ArchivedAt == nil {
		t.Error("not archived by a create")
	}
}

// finished is a done and reported implementer "w" of lead's.
func finished(t *testing.T, r *rig, lead Session) {
	t.Helper()
	ctx := t.Context()
	if err := r.svc.Store.Create(ctx, Session{ID: "w", ProjectID: "p1", ParentID: &lead.ID, WorksIn: &lead.ID,
		Name: "w", Provider: "opencode", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, "w", Mirror{Status: "done", LastSeq: 4}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.MarkReported(ctx, "w", 4); err != nil {
		t.Fatal(err)
	}
}

// An implementer whose last turn was interrupted is no finished one: told failed, with the reason, and kept. So is one
// with a message in its queue. The next turn's end makes it finished.
func TestWorksIn_interruptedIsNotFinished(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	finished(t, r, lead)
	ctx := t.Context()
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{sessionEv(t, "w", turnStarted(t, 5)),
		sessionEv(t, "w", turnEnded(t, 6, event.TurnOutcomeInterrupted)),
		sessionEv(t, "w", status(t, 7, event.SessionStatusWorking)),
		sessionEv(t, "w", status(t, 8, event.SessionStatusDone))}}, row(t, r, "w"), map[string]bool{}, map[string]toolInfo{})
	se := row(t, r, "w")
	if !se.TurnInterrupted || se.Status != "done" {
		t.Fatalf("row %+v", se)
	}
	info, err := r.svc.childInfo(ctx, se)
	if err != nil || info.Status != event.SessionStatusFailed || !strings.HasPrefix(info.LastText, interruptedText) {
		t.Errorf("info %+v, %v", info, err)
	}
	if !r.svc.report(ctx, r.sb.api, se) {
		t.Fatal("not reported")
	}
	reps := reportsIn(t, r, lead.ID)
	if len(reps) != 1 || reps[0].Outcome != event.ReportOutcomeFailed || !strings.HasPrefix(reps[0].Summary, interruptedText) {
		t.Errorf("reports %+v", reps)
	}
	r.svc.mu.Lock()
	delete(r.svc.lastActive, "w")
	r.svc.mu.Unlock()
	if r.svc.finishedWorker(row(t, r, "w")) {
		t.Error("finished after an interrupted turn")
	}
	for _, m := range []Mirror{{TurnStarted: true, LastSeq: 9}, {TurnEnded: true, LastSeq: 10}} {
		if err := r.svc.Store.ApplyMirror(ctx, "w", m); err != nil {
			t.Fatal(err)
		}
	}
	if !r.svc.finishedWorker(row(t, r, "w")) {
		t.Errorf("not finished: %+v", row(t, r, "w"))
	}
	q := ev(t, 1, 0, event.KindMessageQueued, event.MessageQueued{MessageID: "m1", Text: "x"})
	d := ev(t, 2, 0, event.KindMessageDequeued, event.MessageDequeued{MessageID: "m1", Reason: event.DequeueReasonSent})
	caughtUp := ev(t, 0, 0, event.KindStreamCaughtUp, event.StreamCaughtUp{})
	for _, evs := range [][]event.Event{{q, caughtUp}, {q, d, caughtUp}} {
		r.svc.Sandboxes = &fakeSandboxesAPI{api: scripted{API: r.sb.api, evs: evs}}
		if err := r.svc.archiveIfFinished(ctx, "w"); err != nil {
			t.Fatal(err)
		}
		if got := row(t, r, "w").ArchivedAt != nil; got != (len(evs) == 3) {
			t.Errorf("%d events: archived %v", len(evs), got)
		}
	}
}

func sessionEv(t *testing.T, id string, e event.Event) event.Event {
	t.Helper()
	e.Session = id
	return e
}

// A lead whose own removal fails leaves its implementers stopped, not archived.
func TestArchive_failedRemoveKeepsWorkers(t *testing.T) {
	for name, archive := range map[string]func(*Service, context.Context, string) error{
		"drop": (*Service).Archive, "unless loss": (*Service).ArchiveUnlessLoss} {
		r, lead := leadRig(t, "orchestrated-opencode")
		c := worker(t, r, "a", lead)
		r.svc.Sandboxes = &fakeSandboxesAPI{api: failingRemove{API: r.sb.api, id: lead.ID}}
		failsWith(t, name, archive(r.svc, t.Context(), lead.ID), apitypes.ErrorCodeSandboxUnavailable)
		for _, id := range []string{c.ID, lead.ID} {
			if row(t, r, id).ArchivedAt != nil {
				t.Errorf("%s: %s archived", name, id)
			}
		}
		if u := hostUnit(t, r, c.ID); u != flowdproto.UnitInactive {
			t.Errorf("%s: implementer's host %s", name, u)
		}
		r.svc.Sandboxes = &fakeSandboxesAPI{api: r.sb.api}
		if err := archive(r.svc, t.Context(), lead.ID); err != nil || row(t, r, c.ID).ArchivedAt == nil {
			t.Errorf("%s again: %v", name, err)
		}
	}
}

// failingRemove fails the removal of session id.
type failingRemove struct {
	flowdproto.API
	id string
}

func (f failingRemove) StopSession(ctx context.Context, id string, remove bool) error {
	if remove && id == f.id {
		return flowdproto.ErrUnavailable
	}
	return f.API.StopSession(ctx, id, remove)
}

// A create that reached an implementer's host before the change to plan was read is stopped after it.
func TestWorksIn_createAcrossChangeToPlan(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	ctx := t.Context()
	unlock := r.svc.Lock("children-" + lead.ID) // a create under way
	created, err := r.svc.create(ctx, apitypes.SessionCreate{ProjectID: "p1", Provider: apitypes.ProviderOpencode,
		Model: "deepseek/deepseek-flash", Mode: "auto", Title: "t", Message: &apitypes.MessageCreate{ClientID: "c1",
			Text: "p"}}, &parentLink{ID: lead.ID, ModeCap: "auto", WorksIn: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	r.svc.planning.Go(func() { r.svc.stopWorkers(ctx, lead.ID) })
	unlock()
	r.svc.planning.Wait()
	if u := hostUnit(t, r, created.Summary.ID); u != flowdproto.UnitInactive {
		t.Errorf("the implementer's host is %s", u)
	}
}

// A message that lands between archiveFinished's look and the session's lock keeps the session, as does a turn.
func TestArchiveFinished_messageMeanwhile(t *testing.T) {
	for name, land := range map[string]func(*rig) error{
		"message": func(r *rig) error { r.svc.Touch("w"); return nil },
		"turn": func(r *rig) error {
			return r.svc.Store.ApplyMirror(context.Background(), "w", Mirror{Status: "working", LastSeq: 5})
		},
		"none": func(*rig) error { return nil },
	} {
		r, lead := leadRig(t, "orchestrated-opencode")
		ctx := t.Context()
		if err := r.svc.Store.Create(ctx, Session{ID: "w", ProjectID: "p1", ParentID: &lead.ID, WorksIn: &lead.ID,
			Name: "w", Provider: "opencode", Model: "m", Mode: "auto"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.ApplyMirror(ctx, "w", Mirror{Status: "done", LastSeq: 4}); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.MarkReported(ctx, "w", 4); err != nil {
			t.Fatal(err)
		}
		list, err := r.svc.Store.Children(ctx, lead.ID)
		if err != nil {
			t.Fatal(err)
		}
		unlock := r.svc.Lock("w")
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.svc.archiveFinished(ctx, list)
		}()
		eventually(t, "the archive waiting for the lock", func() bool {
			r.svc.mu.Lock()
			defer r.svc.mu.Unlock()
			return r.svc.locks["w"].users == 2
		})
		if err := land(r); err != nil {
			t.Fatal(err)
		}
		unlock()
		<-done
		if got := row(t, r, "w").ArchivedAt != nil; got != (name == "none") {
			t.Errorf("%s: archived %v", name, got)
		}
	}
}

// leadRig is a rig with a session of the composition, past its plan (mode auto); nothing runs beside it.
func leadRig(t *testing.T, composition string) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1","r2"],"provider":"claude","claudeAuth":"api_key","model":"`+
		composition+`","mode":"auto","title":"lead"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Store.ApplyMirror(t.Context(), s.Summary.ID, Mirror{Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	return r, row(t, r, s.Summary.ID)
}

// worker starts an implementer session of lead's.
func worker(t *testing.T, r *rig, reqID string, lead Session) Session {
	t.Helper()
	got, err := r.svc.childCreate(t.Context(), reqID, lead, flowdproto.ChildCreate{Title: "Build " + reqID, Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	return row(t, r, got.Session)
}

// failsWith checks err is an API error with code.
func failsWith(t *testing.T, what string, err error, code apitypes.ErrorCode) {
	t.Helper()
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != code {
		t.Errorf("%s: %v, want %s", what, err, code)
	}
}

// Either composition's id makes an orchestrator in plan on the composition's model, with the id on the row and in the
// API; the spec names it and only the roles that are subagents. A standard session has none of it.
func TestComposition_createAndSpec(t *testing.T) {
	explore := flowdproto.AgentSpec{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium}
	planReviewer := flowdproto.AgentSpec{Name: "plan-reviewer", Model: "claude-opus-5-5", Effort: event.EffortHigh}
	planner := flowdproto.AgentSpec{Name: "planner", Model: "claude-fable-5-2", Effort: event.EffortHigh}
	reviewer := flowdproto.AgentSpec{Name: "reviewer", Model: "claude-fable-5-2", Effort: event.EffortHigh}
	judge := flowdproto.AgentSpec{Name: "review-judge", Model: "claude-fable-5-2", Effort: event.EffortHigh}
	for _, tc := range []struct {
		model, composition, role, runs, mode string
		agents                               []flowdproto.AgentSpec
	}{
		{"orchestrated", "orchestrated", "orchestrator", "claude-opus-5-5", "plan", []flowdproto.AgentSpec{explore,
			{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortMedium},
			planner, planReviewer, reviewer, judge}},
		{"orchestrated-opencode", "orchestrated-opencode", "orchestrator", "claude-opus-5-5", "plan",
			[]flowdproto.AgentSpec{explore, planner, planReviewer, reviewer, judge}},
		{"m", "", "standard", "m", "ask", nil},
	} {
		r := newRig(t)
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"`+tc.model+
			`","mode":"ask","title":"t"}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		if w.Code != http.StatusCreated || s.Composition != tc.composition || s.Summary.Composition != tc.composition ||
			s.WorksIn != "" || s.Summary.WorksIn != "" {
			t.Fatalf("%s: %d %s", tc.model, w.Code, w.Body)
		}
		se := row(t, r, s.Summary.ID)
		if se.Composition != tc.composition || se.Role != tc.role || se.Model != tc.runs || se.Mode != tc.mode {
			t.Errorf("%s: row %+v", tc.model, se)
		}
		sp, ok := r.sb.api.Spec(se.ID)
		if !ok || sp.Composition != tc.composition || sp.WorkIn != "" || !slices.Equal(sp.Agents, tc.agents) {
			t.Errorf("%s: spec %+v", tc.model, sp)
		}
	}
	// An orchestrator's row without an id, or with an unknown one, runs the orchestrated composition.
	for _, id := range []string{"", "later"} {
		if c, ok := providerSpecs.rowComposition(Session{Role: "orchestrator", Composition: id}); !ok || c.ID != apitypes.Orchestrated {
			t.Errorf("row with id %q: %+v %v", id, c, ok)
		}
	}
}

// A composition's id in an update: the session's own is no change, any other one a conflict on the model.
func TestUpdate_compositions(t *testing.T) {
	for _, tc := range []struct {
		runs, sends string
		code        int
	}{
		{"orchestrated", "orchestrated", http.StatusOK},
		{"orchestrated", "orchestrated-opencode", http.StatusConflict},
		{"orchestrated-opencode", "orchestrated-opencode", http.StatusOK},
		{"orchestrated-opencode", "orchestrated", http.StatusConflict},
		{"m", "orchestrated-opencode", http.StatusConflict},
	} {
		r, se := leadRig(t, tc.runs)
		w := patch(t, r, se.ID, `{"model":"`+tc.sends+`"}`)
		if w.Code != tc.code || tc.code == http.StatusConflict && !strings.Contains(w.Body.String(), `"field":"model"`) {
			t.Errorf("%s gets %s: %d %s", tc.runs, tc.sends, w.Code, w.Body)
		}
		if got := settingsOf(t, r, se.ID); len(got) != 0 {
			t.Errorf("%s gets %s: session.settings %+v", tc.runs, tc.sends, got)
		}
	}
}

// An implementer session runs on the composition's provider and model without Claude credentials, works in the
// orchestrator's worktrees and has none of its own; its parent is told its own repositories.
func TestChildCreate_worksIn(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	got, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "Build it", Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repos, []string{"trick77/toolkit", "trick77/ship"}) || got.Mode != event.PermissionModeAuto {
		t.Errorf("info %+v", got)
	}
	c := row(t, r, got.Session)
	if c.Provider != "opencode" || c.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) || c.ClaudeAuth != "" ||
		c.Effort != "default" || c.Role != "standard" || c.Composition != "" || c.Mode != "auto" || c.ModeCap != "auto" ||
		c.ParentID == nil || *c.ParentID != lead.ID || c.WorksIn == nil || *c.WorksIn != lead.ID {
		t.Errorf("row %+v", c)
	}
	if wts, err := r.svc.Store.Worktrees(t.Context(), c.ID); err != nil || len(wts) != 0 {
		t.Errorf("worktrees %+v, %v", wts, err)
	}
	sp, ok := r.sb.api.Spec(c.ID)
	if !ok || sp.WorkIn != lead.ID || sp.Composition != "" || sp.Agents != nil || len(sp.Worktrees) != 0 {
		t.Errorf("spec %+v", sp)
	}
	// The same request again answers the same session.
	if again, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "x", Prompt: "y"}); err != nil ||
		again.Session != c.ID {
		t.Errorf("again %+v, %v", again, err)
	}
	// A stopped host starts again, as a resume: it cuts no worktree a fresh fetch would be for.
	resumes := recordResumes(r.svc)
	if err := r.sb.api.StopSession(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(t.Context(), c.ID); err != nil || !slices.Equal(resumes(), []bool{true}) {
		t.Errorf("start after a stop: %v, resumes %v", err, resumes())
	}
}

func TestChildCreate_worksInRefusals(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	for name, in := range map[string]flowdproto.ChildCreate{
		"provider": {Title: "t", Prompt: "p", Provider: event.ProviderOpencode},
		"model":    {Title: "t", Prompt: "p", Model: "deepseek/deepseek-flash"},
		"repos":    {Title: "t", Prompt: "p", Repos: []string{"toolkit"}},
	} {
		_, err := r.svc.childCreate(t.Context(), "c-"+name, lead, in)
		failsWith(t, name, err, apitypes.ErrorCodeInvalidRequest)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.svc.childCreate(t.Context(), "c-plan", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "plan", err, apitypes.ErrorCodeInvalidRequest)
	// A caller archived since it was read.
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	_, err = r.svc.childCreate(t.Context(), "c-late", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "archived", err, apitypes.ErrorCodeSessionArchived)
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("sessions left %+v", list)
	}
	// No session starts an orchestrator of either composition.
	r, par := leadRig(t, "m")
	_, err = r.svc.childCreate(t.Context(), "c-o", par, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Model: apitypes.OrchestratedOpencode})
	failsWith(t, "orchestrating child", err, apitypes.ErrorCodeInvalidRequest)
}

// A composition's roles run on a model their provider lists and name no effort it does not take; an implementer on
// OpenCode names none, so it runs at its model's default whatever model the catalog lists first.
func TestComposition_efforts(t *testing.T) {
	for lead, spec := range providerSpecs {
		for _, c := range spec.Compositions {
			for _, role := range append([]apitypes.CompositionRole{c.Orchestrator}, c.Subagents...) {
				p := cmp.Or(role.Provider, lead)
				if _, ok := providerSpecs[p].model(role.Model); !ok {
					t.Errorf("%s: %s does not list %s's model %s", c.ID, p, role.Name, role.Model)
				}
				if !providerSpecs.takesEffort(p, role.Model, string(role.Effort)) {
					t.Errorf("%s: %s on %s does not take %q", c.ID, role.Name, role.Model, role.Effort)
				}
			}
		}
	}
	c, _ := providerSpecs.compositionByID(apitypes.OrchestratedOpencode)
	if r, ok := providerSpecs.implementer(c); !ok || r.Provider != apitypes.ProviderOpencode ||
		r.Model != providerSpecs.defaultModel(r.Provider) || r.Effort != "" {
		t.Errorf("implementer %+v, %v", r, ok)
	}
}

// A composition the table does not list has no implementer; a listed one without the role runs its lead's default model.
func TestImplementer_unknownAndWithoutRole(t *testing.T) {
	if r, ok := providerSpecs.implementer(apitypes.Composition{ID: "later"}); ok {
		t.Errorf("unlisted: %+v", r)
	}
	c, _ := providerSpecs.compositionByID(apitypes.Orchestrated)
	c.Subagents = nil
	want := apitypes.CompositionRole{Name: implementerName, Provider: apitypes.ProviderClaude,
		Model: "claude-opus-5-5", Effort: apitypes.EffortDefault}
	if r, ok := providerSpecs.implementer(c); !ok || r != want {
		t.Errorf("without the role: %+v, %v", r, ok)
	}
}

// emptyLead is a rig with a project without repositories and in it a session of the composition (or model), past its
// plan.
func emptyLead(t *testing.T, composition string) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	if err := r.svc.Projects.(projects.SQL).Create(t.Context(), projects.Project{ID: "p2", Name: "Scratch",
		Dir: "scratch-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	return r, scratch(t, r, composition)
}

// scratch makes a session without a repository in emptyLead's project, in mode auto.
func scratch(t *testing.T, r *rig, model string) Session {
	t.Helper()
	w := create(t, r, `{"projectId":"p2","repoIds":[],"provider":"claude","model":"`+model+`","mode":"auto","title":"lead"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Store.ApplyMirror(t.Context(), s.Summary.ID, Mirror{Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	return row(t, r, s.Summary.ID)
}

// An orchestrator without repositories starts implementers: they work in it, have no repository and no branch either,
// and no more than the orchestrator wait for the project's setup.
func TestWorksIn_noRepos(t *testing.T) {
	r, lead := emptyLead(t, "orchestrated-opencode")
	resumes := recordResumes(r.svc)
	got, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "Build it", Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Repos == nil || len(got.Repos) != 0 {
		t.Errorf("info %+v", got)
	}
	c := row(t, r, got.Session)
	if c.WorksIn == nil || *c.WorksIn != lead.ID || c.Branch != "" || c.Provider != "opencode" || c.Effort != "default" {
		t.Errorf("row %+v", c)
	}
	if sp, ok := r.sb.api.Spec(c.ID); !ok || sp.WorkIn != lead.ID || len(sp.Worktrees) != 0 {
		t.Errorf("spec %+v", sp)
	}
	if d, err := r.svc.Describe(t.Context(), c); err != nil || d.WorksIn != lead.ID || d.Summary.WorksIn != lead.ID ||
		d.Summary.Branch != "" || d.Summary.Repos == nil || len(d.Summary.Repos) != 0 || len(d.Worktrees) != 0 {
		t.Errorf("session %+v, %v", d, err)
	}
	if calls := resumes(); len(calls) != 0 {
		t.Errorf("ProjectReady called: %v", calls)
	}
	_, err = r.svc.childCreate(t.Context(), "c2", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Repos: []string{"toolkit"}})
	failsWith(t, "repos", err, apitypes.ErrorCodeInvalidRequest)
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, c.ID).ArchivedAt == nil {
		t.Error("the implementer stays after its orchestrator's archive")
	}
}

// A session without a repository is none that works in another: not the orchestrator itself, not one started by
// another kind of session without a repository, not one beside an orchestrator, whose archive leaves it alone.
func TestScratch_isNoWorksIn(t *testing.T) {
	r, lead := emptyLead(t, "orchestrated-opencode")
	beside := scratch(t, r, "m")
	std := worker(t, r, "std", beside)
	sub := worker(t, r, "sub", scratch(t, r, "orchestrated"))
	for name, se := range map[string]Session{"orchestrator": lead, "standard": beside, "started by a standard one": std,
		"started by an orchestrator with subagents": sub} {
		d, err := r.svc.Describe(t.Context(), se)
		if err != nil || se.WorksIn != nil || d.WorksIn != "" || d.Summary.WorksIn != "" || d.Summary.Branch != "" ||
			len(d.Summary.Repos) != 0 {
			t.Errorf("%s: %+v, %v", name, d, err)
		}
		if sp, ok := r.sb.api.Spec(se.ID); !ok || sp.WorkIn != "" {
			t.Errorf("%s: spec %+v", name, sp)
		}
	}
	for _, id := range []string{lead.ID, beside.ID} {
		if err := r.svc.Archive(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if row(t, r, std.ID).ArchivedAt != nil {
		t.Error("archiving a standard session archived the one it started")
	}
}

// The first start of an implementer in an orchestrator's worktrees asks for the project's setup, as a resume; a failed
// setup refuses it.
func TestWorksIn_projectReady(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	resumes := recordResumes(r.svc)
	worker(t, r, "c1", lead)
	if got := resumes(); !slices.Equal(got, []bool{true}) {
		t.Errorf("resume flags %v, want [true]", got)
	}
	r.svc.ProjectReady = func(context.Context, flowdproto.API, string, bool) error {
		return apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, "setup.sh exited 1")
	}
	_, err := r.svc.childCreate(t.Context(), "c2", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "failed setup", err, apitypes.ErrorCodeProjectSetupFailed)
}

// A create archives the implementer sessions that are done or failed and reported; every other one stays.
func TestChildCreate_archivesFinishedWorkers(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	for _, tc := range []struct {
		id, status  string
		seq, told   int64
		own, active bool
		archived    bool
	}{
		{id: "reported", status: "done", seq: 4, told: 4, archived: true},
		{id: "unreported", status: "done", seq: 4, told: 3},
		{id: "working", status: "working", seq: 5, told: 5},
		{id: "failed", status: "failed", seq: 4, told: 4, archived: true},
		{id: "failed-unreported", status: "failed", seq: 4, told: 3},
		{id: "cut-off", status: "failed"},
		{id: "follow-up", status: "done", seq: 4, told: 4, active: true},
		{id: "own-worktrees", status: "done", seq: 4, told: 4, own: true},
	} {
		se := Session{ID: tc.id, ProjectID: "p1", ParentID: &lead.ID, WorksIn: &lead.ID, Name: tc.id,
			Provider: "opencode", Model: "m", Mode: "auto", Branch: "flow/" + tc.id}
		if tc.own {
			se.WorksIn = nil
		}
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.ApplyMirror(t.Context(), tc.id, Mirror{Status: tc.status, LastSeq: tc.seq}); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.MarkReported(t.Context(), tc.id, tc.told); err != nil {
			t.Fatal(err)
		}
		if tc.active {
			r.svc.Touch(tc.id)
		}
		worker(t, r, "after-"+tc.id, lead)
		if got := row(t, r, tc.id).ArchivedAt != nil; got != tc.archived {
			t.Errorf("%s: archived %v", tc.id, got)
		}
		// The place it held is free for the next case.
		list, _ := r.svc.Store.Children(t.Context(), lead.ID)
		for _, c := range list {
			if err := r.svc.Archive(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An archived implementer whose report a wait still held leaves no hold behind.
func TestWorksIn_archivedWhileHeld(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	r.svc.holdReports([]string{c.ID})
	if err := r.svc.Archive(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	r.svc.releaseReports(t.Context(), []string{c.ID}, map[string]int64{c.ID: 3})
	noHolds(t, r)
	if list, err := r.svc.Store.Unreported(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("unreported %+v, %v", list, err)
	}
}

// The API shows an implementer session on the orchestrator's branch as it is now, with its repositories and no
// worktrees of its own; a rename of the branch reaches open browsers for both. With the orchestrator's row gone there
// is no branch.
func TestWorksIn_describe(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	check := func(branch string) {
		t.Helper()
		got, err := r.svc.Describe(t.Context(), row(t, r, c.ID))
		if err != nil {
			t.Fatal(err)
		}
		sum, err := r.svc.Summary(t.Context(), row(t, r, c.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.WorksIn != lead.ID || got.Worktrees == nil || len(got.Worktrees) != 0 {
			t.Errorf("session %+v", got)
		}
		for _, s := range []apitypes.SessionSummary{got.Summary, sum} {
			if s.WorksIn != lead.ID || s.Branch != branch || !slices.Equal(s.Repos, []string{"toolkit", "ship"}) {
				t.Errorf("summary %+v, want branch %s", s, branch)
			}
		}
	}
	check("flow/lead")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	r.svc.renameBranch(t.Context(), lead.ID, "Better name")
	check("flow/better-name")
	for _, id := range []string{lead.ID, c.ID} {
		e := <-updates
		if e.SessionID != id || e.Session == nil || e.Session.Branch != "flow/better-name" {
			t.Errorf("update %+v, want %s on the new branch", e, id)
		}
	}
	// The implementer's own name is no branch to rename.
	renames := len(r.sb.api.Renames())
	r.svc.renameBranch(t.Context(), c.ID, "Other name")
	if n := len(r.sb.api.Renames()); n != renames {
		t.Errorf("%d renames for a session without a branch", n-renames)
	}
	if err := r.svc.Store.Delete(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	if sum, err := r.svc.Summary(t.Context(), row(t, r, c.ID)); err != nil || sum.Branch != "" || sum.WorksIn != "" ||
		len(sum.Repos) != 0 {
		t.Errorf("orphan %+v, %v", sum, err)
	}
}

// stopLog records the sessions stopped, "-" before one removed.
type stopLog struct {
	flowdproto.API
	stops *[]string
}

func (l stopLog) StopSession(ctx context.Context, id string, remove bool) error {
	mark := ""
	if remove {
		mark = "-"
	}
	*l.stops = append(*l.stops, mark+id)
	return l.API.StopSession(ctx, id, remove)
}

// Archiving an orchestrator stops the sessions working in its worktrees before any of it is removed, then archives them. Refused for
// work that would be lost, it leaves all of them stopped, not archived.
func TestArchive_workersFirst(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	a, b := worker(t, r, "a", lead), worker(t, r, "b", lead)
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	r.sb.api.SetArchiveLoss(lead.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "trick77/ship",
		ChangedFiles: 1}}})
	failsWith(t, "work in the worktree", r.svc.ArchiveUnlessLoss(t.Context(), lead.ID),
		apitypes.ErrorCodeWorkWouldBeLost)
	if want := []string{a.ID, b.ID, lead.ID}; !slices.Equal(stops, want) {
		t.Errorf("stops %v, want %v", stops, want)
	}
	for _, id := range []string{a.ID, b.ID, lead.ID} {
		if row(t, r, id).ArchivedAt != nil || hostUnit(t, r, id) != flowdproto.UnitInactive {
			t.Errorf("%s after a refused archive: %+v", id, row(t, r, id))
		}
	}
	for name, archive := range map[string]func(*Service, context.Context, string) error{
		"drop": (*Service).Archive, "unless loss": (*Service).ArchiveUnlessLoss} {
		r, lead := leadRig(t, "orchestrated-opencode")
		a, b := worker(t, r, "a", lead), worker(t, r, "b", lead)
		stops = nil
		r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
		if err := archive(r.svc, t.Context(), lead.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		removed := slices.DeleteFunc(slices.Clone(stops), func(s string) bool { return s[0] != '-' })
		if !slices.Equal(stops[:2], []string{a.ID, b.ID}) {
			t.Errorf("%s: stops %v, want the implementers' first", name, stops)
		}
		if want := []string{"-" + lead.ID, "-" + a.ID, "-" + b.ID}; !slices.Equal(removed, want) {
			t.Errorf("%s: removed %v, want %v", name, removed, want)
		}
		for _, id := range []string{a.ID, b.ID, lead.ID} {
			if row(t, r, id).ArchivedAt == nil {
				t.Errorf("%s: %s not archived", name, id)
			}
		}
		r.svc.mu.Lock()
		if len(r.svc.locks) != 0 || len(r.svc.worktreesUnsure) != 0 {
			t.Errorf("%s: left locks %v, unsure %v", name, r.svc.locks, r.svc.worktreesUnsure)
		}
		r.svc.mu.Unlock()
	}
}

// A stopped sandbox: the orchestrator and its implementers are archived with their cleanup pending.
func TestArchive_workersStoppedSandbox(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c", lead)
	r.sb.warmErr = sandboxes.ErrNotWarm
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{c.ID, lead.ID} {
		if se := row(t, r, id); se.ArchivedAt == nil || !se.CleanupPending {
			t.Errorf("%s: %+v", id, se)
		}
	}
}

// An orchestrator archived while one of its implementers is being made: the archive waits and takes it along.
func TestArchive_whileAWorkerIsMade(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	r.sb.ensuring, r.sb.proceed = make(chan struct{}), make(chan struct{})
	ctx := t.Context()
	made := make(chan error, 1)
	var got flowdproto.ChildInfo
	go func() {
		var err error
		got, err = r.svc.childCreate(ctx, "c1", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
		made <- err
	}()
	<-r.sb.ensuring // the implementer's row is there, its host waits for the sandbox
	archived := make(chan error, 1)
	go func() { archived <- r.svc.Archive(ctx, lead.ID) }()
	close(r.sb.proceed)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-r.sb.ensuring:
			case <-stop:
				return
			}
		}
	}()
	if err := <-made; err != nil {
		t.Fatal(err)
	}
	if err := <-archived; err != nil {
		t.Fatal(err)
	}
	if row(t, r, lead.ID).ArchivedAt == nil || row(t, r, got.Session).ArchivedAt == nil {
		t.Errorf("lead archived %v, implementer archived %v", row(t, r, lead.ID).ArchivedAt, row(t, r, got.Session).ArchivedAt)
	}
	if st, _ := r.sb.api.Session(ctx, got.Session); st.Unit == flowdproto.UnitActive {
		t.Error("the implementer's host runs on")
	}
}
