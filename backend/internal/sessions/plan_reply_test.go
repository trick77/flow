package sessions

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
)

// testClock is a clock a test moves while followers read it.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// planScript proposes plan pl1 for the message "plan", asks question q1 for "ask" (a turn that stays open) and
// echoes any other.
func planScript(text string) []event.EventDraft {
	switch text {
	case "plan":
		b, _ := json.Marshal(event.PlanProposed{RequestID: "pl1", Plan: "# Move the API\n\n1. step"})
		return []event.EventDraft{{Kind: event.KindPlanProposed, Data: b}}
	case "ask":
		b, _ := json.Marshal(event.QuestionAsked{RequestID: "q1", Questions: []event.Question{}})
		return []event.EventDraft{{Kind: event.KindQuestionAsked, Data: b}}
	}
	return flowdfake.Echo(text)
}

// planRig is a rig with the idle stop on at an hour, one clock for Flow and the host, the Notify calls recorded,
// and a followed session whose turn waits on plan pl1. setup runs before the service starts.
func planRig(t *testing.T, setup ...func(*rig)) (*rig, *testClock, *noted, string) {
	t.Helper()
	r := newRig(t)
	for _, f := range setup {
		f(r)
	}
	clock := &testClock{t: time.Now()}
	r.svc.Now, r.sb.api.Now = clock.now, clock.now
	r.svc.IdleStopAfter = time.Hour
	r.sb.api.Script = planScript
	n := &noted{}
	r.svc.Notify = func(_, what string, d NoteDetail) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.got = append(n.got, what)
		n.details = append(n.details, d)
	}
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	if _, err := r.svc.Command(t.Context(), id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "plan", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the row waiting on the plan", func() bool {
		se := row(t, r, id)
		return se.Status == "plan" && se.TurnStartedAt != nil && se.WaitingFor != ""
	})
	return r, clock, n, id
}

// idleStopPlan lets the session's host be stopped idle and waits for the mirror to reach the log's end.
func idleStopPlan(t *testing.T, r *rig, clock *testClock, id string) {
	t.Helper()
	idlePass(t, r) // first sight
	clock.add(75 * time.Minute)
	if n := idlePass(t, r); n != 1 {
		t.Fatalf("idle pass stopped %d hosts, want 1", n)
	}
	mirrored(t, r, id)
}

// mirrored waits until the row holds the log's last event.
func mirrored(t *testing.T, r *rig, id string) {
	t.Helper()
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the mirror at the log's end", func() bool { return row(t, r, id).LastSeq >= st.LastSeq })
}

// planLog reads the session's log as "kind" or "kind:detail" (a plan's decision, a status, a resume's reason, a
// message's origin).
func planLog(t *testing.T, r *rig, id string) []string {
	t.Helper()
	var out []string
	for _, e := range logOf(t, r, id) {
		p, err := e.Payload()
		if err != nil {
			t.Fatal(err)
		}
		s := string(e.Kind)
		switch p := p.(type) {
		case *event.PlanResolved:
			s += ":" + string(p.Decision)
		case *event.SessionStatusChanged:
			s += ":" + string(p.Status)
		case *event.SessionResumed:
			s += ":" + string(p.Reason)
		case *event.UserMessage:
			s += ":" + string(p.Origin)
		case *event.TurnEnded:
			s += ":" + string(p.Outcome)
		}
		out = append(out, s)
	}
	return out
}

func count(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

// An idle stop ends the host of a session that waits on a plan and leaves the plan open: the row still says plan
// and what it waits for, with no turn open, the owner is not told a second time, and later passes neither start nor
// touch it. The owner's approval then starts the host, held, and the agent goes on in a turn of its own under
// Flow's line, which is no task of the owner's.
func TestReplyPlan_afterIdleStop(t *testing.T) {
	r, clock, n, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	se := row(t, r, id)
	if se.Status != "plan" || se.WaitingFor != "Move the API" || se.TurnStartedAt != nil || !se.TurnInterrupted {
		t.Errorf("row after the idle stop: status %q waiting for %q turn %v interrupted %v", se.Status, se.WaitingFor,
			se.TurnStartedAt, se.TurnInterrupted)
	}
	log := planLog(t, r, id)
	if got := strings.Join(log[len(log)-4:], " "); got !=
		"plan.proposed session.status:plan turn.ended:interrupted stream.caught_up" {
		t.Errorf("log's end after the idle stop: %s", got)
	}
	if slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "plan.resolved") }) {
		t.Errorf("the idle stop resolved the plan: %v", log)
	}
	// Later passes: the stopped host is neither started nor stopped again, and the plan stays.
	clock.add(3 * time.Hour)
	if stopped := idlePass(t, r); stopped != 0 {
		t.Errorf("a later pass stopped %d hosts", stopped)
	}
	clock.add(3 * time.Hour)
	idlePass(t, r)
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("an idle pass started the host")
	}
	if got := planLog(t, r, id); !slices.Equal(got, log) {
		t.Errorf("later idle passes wrote to the log:\n got %v\nwant %v", got, log)
	}
	if se := row(t, r, id); se.Status != "plan" || se.WaitingFor != "Move the API" {
		t.Errorf("row after later passes: %q %q", se.Status, se.WaitingFor)
	}

	ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the turn the approval started to end", func() bool { return row(t, r, id).Status == "done" })
	mirrored(t, r, id)
	got := strings.Join(planLog(t, r, id)[len(log)-1:], " ")
	if want := "session.resumed:command plan.resolved:approved message.user:plan_reply turn.started " +
		"session.status:working assistant.text turn.ended:completed session.status:done stream.caught_up"; got != want {
		t.Errorf("log after the reply:\n got %s\nwant %s", got, want)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Errorf("host after the reply: %s, want it left running for the turn", u)
	}
	se = row(t, r, id)
	if se.TurnPrompt != "plan" || se.WaitingFor != "" || se.Mode != "auto" {
		t.Errorf("row after the reply: prompt %q waiting for %q mode %q", se.TurnPrompt, se.WaitingFor, se.Mode)
	}
	if notes := n.list(); count(notes, NotePlan) != 1 {
		t.Errorf("notified %v, want the plan told once", notes)
	}
	// A second click is the same command: nothing more happens, the host stays.
	if ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved}); err != nil || !ran {
		t.Errorf("second reply: ran %v, %v", ran, err)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Errorf("host after the second reply: %s", u)
	}
}

// A rejection of a plan an idle stop left open starts the host too: the agent's turn gets the feedback.
func TestReplyPlan_rejectAfterIdleStop(t *testing.T) {
	r, clock, _, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	before := len(planLog(t, r, id))
	ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionRejected, Feedback: "smaller steps"})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the turn the rejection started to end", func() bool { return row(t, r, id).Status == "done" })
	var feedback, text string
	for _, e := range logOf(t, r, id)[before-1:] {
		p, _ := e.Payload()
		switch p := p.(type) {
		case *event.PlanResolved:
			feedback = string(p.Decision) + " " + p.Feedback
		case *event.UserMessage:
			text = string(p.Origin) + " " + p.Text
		}
	}
	if feedback != "rejected smaller steps" || text != "plan_reply smaller steps" {
		t.Errorf("resolved %q, message %q", feedback, text)
	}
	if se := row(t, r, id); se.TurnPrompt != "plan" {
		t.Errorf("row: prompt %q, want the owner's task kept", se.TurnPrompt)
	}
}

// The line behind the owner's answer to a plan (message.user, origin plan_reply) is Flow's: it is neither the
// session's task nor the owner writing.
func TestMirror_planReplyMessage(t *testing.T) {
	r, se, _ := noteRig(t)
	msg := func(seq int64, id, text string, origin event.MessageOrigin) event.Event {
		return ev(t, seq, 0, event.KindMessageUser, event.UserMessage{MessageID: id, Text: text, Origin: origin})
	}
	r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{
		msg(1, "reply-pl1", flowdfake.PlanReplyText, event.MessageOriginPlanReply), turnStarted(t, 2)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1"); got.TurnPrompt != "" || got.OwnerWrote || got.TurnStartedAt == nil {
		t.Errorf("row: prompt %q owner wrote %v turn %v", got.TurnPrompt, got.OwnerWrote, got.TurnStartedAt)
	}
}

// A spec session, capped at plan, whose host was stopped idle with its plan open: the approval starts the host,
// which only resolves (the agent stays in plan, no turn), and the host is stopped again. The row is done, waits for
// nothing, and the spec is approved.
func TestReplyPlan_cappedAtPlanOnlyResolves(t *testing.T) {
	r := newRig(t)
	clock := &testClock{t: time.Now()}
	r.svc.Now, r.sb.api.Now = clock.now, clock.now
	r.svc.IdleStopAfter = time.Hour
	r.sb.api.Script = planScript
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"claude-opus-5-5","mode":"plan",
		"kind":"spec","title":"s"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	if _, err := r.svc.Command(t.Context(), id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "plan", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the row waiting on the plan", func() bool { return row(t, r, id).Status == "plan" })
	idleStopPlan(t, r, clock, id)
	before := len(planLog(t, r, id))
	ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the row done", func() bool { return row(t, r, id).Status == "done" })
	mirrored(t, r, id)
	if got := strings.Join(planLog(t, r, id)[before-1:], " "); got !=
		"session.resumed:command plan.resolved:approved session.status:done stream.caught_up" {
		t.Errorf("log after the reply: %s", got)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the host started for an approval that only resolves still runs")
	}
	if se := row(t, r, id); se.WaitingFor != "" || se.TurnStartedAt != nil || se.SpecApprovedAt == nil || se.Mode != "plan" {
		t.Errorf("row: waiting for %q turn %v approved %v mode %q", se.WaitingFor, se.TurnStartedAt, se.SpecApprovedAt,
			se.Mode)
	}
}

// A reply the host does not take (the row still says plan, the host knows no such open plan) leaves nothing
// running: the host started for it is stopped again, and the plan stays open for its own reply.
func TestReplyPlan_refusedStopsTheHostItStarted(t *testing.T) {
	r, clock, _, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	ran, err := r.svc.ReplyPlan(t.Context(), id, "other", event.PlanReply{RequestID: "other",
		Decision: event.PlanReplyDecisionApproved})
	if !ran {
		t.Error("ran false: the host was asked")
	}
	failsWith(t, "a reply to another request", err, apitypes.ErrorCodeRequestNotPending)
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the host started for a refused reply still runs")
	}
	mirrored(t, r, id)
	if se := row(t, r, id); se.Status != "plan" || se.WaitingFor != "Move the API" {
		t.Errorf("row after the refused reply: %q %q", se.Status, se.WaitingFor)
	}
	if ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved}); err != nil || !ran {
		t.Errorf("the plan's own reply: ran %v, %v", ran, err)
	}
}

// A message sent while a stopped host's plan is open starts a turn first: the host expires the plan, and the
// reply that comes after is not pending.
func TestReplyPlan_messageFirstExpires(t *testing.T) {
	r, clock, _, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	if _, err := r.svc.Command(t.Context(), id, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2",
		Text: "never mind", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the message's turn to end", func() bool { return row(t, r, id).Status == "done" })
	if log := planLog(t, r, id); count(log, "plan.resolved:expired") != 1 {
		t.Errorf("log: %v", log)
	}
	_, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	failsWith(t, "a reply after the plan expired", err, apitypes.ErrorCodeRequestNotPending)
}

// A sandbox stop leaves a session that waits on a plan waiting: its row keeps status and text, where any other
// open turn is cut off as failed.
func TestTurnCutOff_keepsThePlan(t *testing.T) {
	r, _, _, id := planRig(t)
	before := row(t, r, id)
	r.svc.turnCutOff(t.Context(), before)
	if se := row(t, r, id); se.Status != "plan" || se.WaitingFor != before.WaitingFor || se.TurnStartedAt == nil {
		t.Errorf("row after the cut-off: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
	}
}

// The end of a turn whose plan stays open (no plan.resolved, no status behind it) leaves the row waiting on the
// plan with no turn open, the plan told once. A status plan logged once more behind it would be no news either: a
// follower that never saw the plan (a Flow restart) keeps what the row waits for and tells nobody.
func TestMirror_planStaysOpenBehindTheTurnsEnd(t *testing.T) {
	plan := func(t *testing.T, seq int64) event.Event {
		return ev(t, seq, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "# Move the API"})
	}
	for name, outcome := range map[string]event.TurnOutcome{"interrupted": event.TurnOutcomeInterrupted,
		"lost": event.TurnOutcomeLost} {
		t.Run(name+", seen from the start", func(t *testing.T) {
			r, se, n := noteRig(t)
			ns := &noteState{}
			r.svc.mirrorPass(t.Context(), scripted{API: r.sb.api, evs: []event.Event{turnStarted(t, 1), plan(t, 2),
				status(t, 3, event.SessionStatusPlan), turnEnded(t, 4, outcome)}},
				se, map[string]bool{}, map[string]toolInfo{}, ns)
			r.svc.sendHeld(t.Context(), ns)
			if got := n.list(); !slices.Equal(got, want(NotePlan)) {
				t.Errorf("notified %q, want the plan once", got)
			}
			if se := row(t, r, "s1"); se.Status != "plan" || se.WaitingFor != "Move the API" || se.TurnStartedAt != nil {
				t.Errorf("row: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
			}
		})
		t.Run(name+", a follower that never saw the plan", func(t *testing.T) {
			r, _, n := noteRig(t)
			if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{LastSeq: 3, Status: "plan", TurnStarted: true,
				WaitingFor: "Move the API", SetWaitingFor: true}); err != nil {
				t.Fatal(err)
			}
			ns := &noteState{}
			r.svc.mirrorPass(t.Context(), scripted{API: r.sb.api, evs: []event.Event{turnEnded(t, 4, outcome),
				status(t, 5, event.SessionStatusPlan)}}, row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{}, ns)
			r.svc.sendHeld(t.Context(), ns)
			if got := n.list(); len(got) != 0 {
				t.Errorf("notified %q, want nothing", got)
			}
			if se := row(t, r, "s1"); se.Status != "plan" || se.WaitingFor != "Move the API" || se.TurnStartedAt != nil {
				t.Errorf("row: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
			}
		})
	}
}

// An implementer whose lead is in plan takes no plan reply: it would start a turn. Its stopped host stays stopped.
func TestReplyPlan_workerOfLeadInPlan(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	if err := r.sb.api.StopSession(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, c.ID, Mirror{Status: "plan"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.svc.ReplyPlan(ctx, c.ID, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	failsWith(t, "reply while the lead plans", err, apitypes.ErrorCodeInvalidRequest)
	if err == nil || !strings.Contains(err.Error(), "approve the plan first") {
		t.Errorf("reply while the lead plans: %v", err)
	}
	if u := hostUnit(t, r, c.ID); u == flowdproto.UnitActive {
		t.Error("the refused reply started the implementer's host")
	}
}

// A built spec takes no plan reply, waiting for one or not, and its host is not started for it.
func TestReplyPlan_frozenSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusCreated {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, spec, Mirror{Status: "plan"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.svc.ReplyPlan(ctx, spec, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	failsWith(t, "reply to a built spec", err, apitypes.ErrorCodeConflict)
	if running, err := hostRunning(ctx, r.sb.api, spec); running {
		t.Errorf("the refused reply started the spec's host (%v)", err)
	}
}
