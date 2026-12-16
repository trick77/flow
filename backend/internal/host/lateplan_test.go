package host

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// planSpec is a Claude session in plan mode, held to modeCap ("" for none).
func planSpec(modeCap event.PermissionMode) Spec {
	s := steerSpec()
	s.Session.Mode, s.Session.ModeCap = event.PermissionModePlan, modeCap
	return s
}

// life starts a host on the log at path, as flowd would start the session's next one.
func life(t *testing.T, path string, sp Spec) (*rig, *fakeAdapter) {
	t.Helper()
	f := newFake()
	return startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f}), f
}

// planOpen is a host whose turn m1 waits on the plan "pl".
func planOpen(t *testing.T, path string, sp Spec) (*rig, *fakeAdapter) {
	t.Helper()
	r, f := life(t, path, sp)
	openTurn(t, r, f)
	f.out <- draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "x"})
	r.waitStatusAfter(event.KindPlanProposed, 1)
	return r, f
}

// shutdown stops the host as flowd does and ends its life; it returns the kinds the adapter got for it. Each life's
// shutdown has its own command id, as the log holds the earlier ones.
func shutdown(t *testing.T, r *rig, f *fakeAdapter, reason event.ShutdownReason) []event.CommandKind {
	t.Helper()
	id := "sd-" + strconv.Itoa(count(r.events(), event.KindSessionResumed))
	command(t, r, cmd(t, id, event.CmdHostShutdown, event.HostShutdown{Reason: reason}))
	waittest.Done(t, "the host stopped", r.h.Stopped())
	var got []event.CommandKind
	for len(got) == 0 || got[len(got)-1] != event.CmdHostShutdown {
		got = append(got, waittest.Recv(t, "a command for the adapter", f.got).Kind)
	}
	r.stop()
	return got
}

// stoppedWithPlan is the log of a session whose host an idle stop ended while the plan "pl" was open.
func stoppedWithPlan(t *testing.T, sp Spec) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r, f := planOpen(t, path, sp)
	shutdown(t, r, f, event.ShutdownReasonStop)
	return path
}

func planReply(t *testing.T, d event.PlanReplyDecision, feedback string) event.Command {
	t.Helper()
	return cmd(t, "reply-pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl", Decision: d, Feedback: feedback})
}

// lastStatus is the last session.status the log holds.
func lastStatus(t *testing.T, evs []event.Event) event.SessionStatus {
	t.Helper()
	var s event.SessionStatusChanged
	if err := json.Unmarshal(last(t, evs, event.KindSessionStatus).Data, &s); err != nil {
		t.Fatal(err)
	}
	return s.Status
}

// since is the kinds the log holds after its last event of kind.
func since(evs []event.Event, kind event.EventKind) []event.EventKind {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == kind {
			return kinds(evs[i+1:])
		}
	}
	return kinds(evs)
}

func notPending(t *testing.T, r *rig, c event.Command) {
	t.Helper()
	var ce *CommandError
	if _, err := r.h.Command(c); !errors.As(err, &ce) || ce.Code != hostproto.CodeNotPending {
		t.Errorf("%s: %v, want not pending", c.ID, err)
	}
}

// An idle stop leaves an open plan open: the turn ends interrupted, the adapter is told to stop, nothing resolves
// the plan and the session still waits for the owner.
func TestLatePlan_stopLeavesThePlanOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r, f := planOpen(t, path, planSpec(""))
	got := shutdown(t, r, f, event.ShutdownReasonStop)
	if !slices.Equal(got, []event.CommandKind{event.CmdTurnInterrupt, event.CmdHostShutdown}) {
		t.Errorf("the adapter got %v", got)
	}
	evs := r.events()
	if n := count(evs, event.KindPlanResolved); n != 0 {
		t.Errorf("%d plan.resolved, want none", n)
	}
	if ended := payloads[event.TurnEnded](t, evs, event.KindTurnEnded); len(ended) != 1 ||
		ended[0].Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", ended)
	}
	if s := lastStatus(t, evs); s != event.SessionStatusPlan {
		t.Errorf("status %s, want plan", s)
	}
	if got := since(evs, event.KindPlanProposed); !slices.Equal(got,
		[]event.EventKind{event.KindSessionStatus, event.KindTurnEnded}) {
		t.Errorf("after the plan: %v", got)
	}
}

// An archive ends the plan with the session, and a stop still expires a permission or a question: their answer
// could reach no one.
func TestLatePlan_whatStillExpiresOnShutdown(t *testing.T) {
	for name, tc := range map[string]struct {
		request  event.EventDraft
		reason   event.ShutdownReason
		resolved event.EventKind
	}{
		"plan, archive": {draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "x"}),
			event.ShutdownReasonArchive, event.KindPlanResolved},
		"permission, stop": {draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1",
			Tool: "Bash", Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto}),
			event.ShutdownReasonStop, event.KindPermissionResolved},
		"question, stop": {draft(event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1",
			Questions: []event.Question{}}), event.ShutdownReasonStop, event.KindQuestionResolved},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			r, f := life(t, path, planSpec(""))
			openTurn(t, r, f)
			f.out <- tc.request
			r.waitStatusAfter(tc.request.Kind, 1)
			shutdown(t, r, f, tc.reason)
			evs := r.events()
			var res struct{ Decision, Outcome string }
			_ = json.Unmarshal(last(t, evs, tc.resolved).Data, &res)
			if res.Decision+res.Outcome != "expired" {
				t.Errorf("%s %+v, want expired", tc.resolved, res)
			}
			if s := lastStatus(t, evs); s != event.SessionStatusDone {
				t.Errorf("status %s, want done", s)
			}
			// The next life holds no plan to answer.
			r2, _ := life(t, path, planSpec(""))
			notPending(t, r2, planReply(t, event.PlanReplyDecisionApproved, ""))
		})
	}
}

// An archive closes a plan an earlier stop left open.
func TestLatePlan_archiveExpiresIt(t *testing.T) {
	path := stoppedWithPlan(t, planSpec(""))
	r, f := life(t, path, planSpec(""))
	shutdown(t, r, f, event.ShutdownReasonArchive)
	evs := r.events()
	res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved)
	if len(res) != 1 || res[0].RequestID != "pl" || res[0].Decision != event.PlanDecisionExpired {
		t.Errorf("plan.resolved %+v", res)
	}
	if s := lastStatus(t, evs); s != event.SessionStatusDone {
		t.Errorf("status %s, want done", s)
	}
}

// A host that finds the turn of the host before open with a plan in it ends the turn lost and leaves the plan open:
// the session waits for the owner's answer, and takes it.
func TestLatePlan_lostTurnLeavesThePlanOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeLog(t, path,
		ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: event.ProviderClaude, Model: "m",
			Mode: event.PermissionModePlan, Cwd: "/"}),
		ev(t, event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m1", Text: "go",
			Origin: event.MessageOriginUser}),
		ev(t, event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "m1", Provider: event.ProviderClaude}),
		ev(t, event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusWorking}),
		ev(t, event.KindPlanProposed, "t-1", event.PlanProposed{RequestID: "pl", Plan: "x"}),
		ev(t, event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusPlan}))
	r, f := life(t, path, planSpec(""))
	evs := r.events()
	if ended := payloads[event.TurnEnded](t, evs, event.KindTurnEnded); len(ended) != 1 ||
		ended[0].Outcome != event.TurnOutcomeLost {
		t.Fatalf("turn.ended %+v", ended)
	}
	if n := count(evs, event.KindPlanResolved); n != 0 {
		t.Errorf("%d plan.resolved, want none", n)
	}
	if h := r.h.Hello(0); h.Status != event.SessionStatusPlan || h.Busy || lastStatus(t, evs) != event.SessionStatusPlan {
		t.Errorf("hello %+v, logged status %s, want plan and no turn", h, lastStatus(t, evs))
	}
	command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
	if m := nextSend(t, f); m.Origin != event.MessageOriginPlanReply {
		t.Errorf("the adapter got %+v", m)
	}
}

// The owner approves a plan whose turn has ended: the approval is logged with its mode, the mode is put in force as
// a settings change, and a turn of Flow's own message tells the agent. The adapter gets the mode and the message, no
// plan.reply: it no longer holds the request. The command applies once, in this host's life and the next.
func TestLatePlan_approvedStartsATurn(t *testing.T) {
	sp := planSpec("")
	path := stoppedWithPlan(t, sp)
	r, f := life(t, path, sp)
	if h := r.h.Hello(0); h.Status != event.SessionStatusPlan || h.Busy {
		t.Fatalf("hello %+v, want plan and no turn", h)
	}
	if dup, err := r.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); dup || err != nil {
		t.Fatal(dup, err)
	}
	evs := r.waitStatusAfter(event.KindTurnStarted, 2)
	want := []event.EventKind{event.KindPlanResolved, event.KindSessionSettings, event.KindMessageUser,
		event.KindTurnStarted, event.KindSessionStatus}
	if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
		t.Fatalf("the reply logged %v, want %v", got, want)
	}
	for _, e := range evs[len(evs)-len(want) : len(evs)-1] {
		if e.Cmd != "reply-pl" {
			t.Errorf("%s under command %q", e.Kind, e.Cmd)
		}
	}
	res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved)[0]
	if res.RequestID != "pl" || res.Decision != event.PlanDecisionApproved || res.Mode != event.PermissionModeAuto {
		t.Errorf("plan.resolved %+v", res)
	}
	if set := payloads[event.SessionSettings](t, evs, event.KindSessionSettings); len(set) != 1 ||
		set[0].Mode != event.PermissionModeAuto {
		t.Errorf("session.settings %+v", set)
	}
	u := userMessage(t, last(t, evs, event.KindMessageUser))
	if u.Origin != event.MessageOriginPlanReply || u.Text != "The owner approved the plan. Implement it." ||
		u.MessageID != "reply-pl" {
		t.Errorf("message.user %+v", u)
	}
	if started, turn := turnStartedOf(t, evs, 2); started.MessageID != u.MessageID || turn != "t-2" {
		t.Errorf("turn.started %+v in %s", started, turn)
	}
	if s := lastStatus(t, evs); s != event.SessionStatusWorking {
		t.Errorf("status %s, want working", s)
	}
	if st := r.h.AgentState(); st.Mode != event.PermissionModeAuto {
		t.Errorf("agent mode %s, want auto", st.Mode)
	}
	// What the adapter got, in order: the mode, then the message.
	c := waittest.Recv(t, "the mode change", f.got)
	var set event.SettingsSet
	if c.Kind != event.CmdSettingsSet || json.Unmarshal(c.Data, &set) != nil || set.Mode != event.PermissionModeAuto {
		t.Fatalf("the adapter got %s %s first", c.Kind, c.Data)
	}
	if m := sentMessage(t, f); m.Text != u.Text || m.Origin != event.MessageOriginPlanReply || m.MessageID != u.MessageID {
		t.Errorf("the adapter got %+v", m)
	}
	nothingSent(t, r, f)

	// The owner's next message goes into this turn as into any turn of the owner's.
	steerOne(t, r, f, "s1")

	// A retry is a duplicate now and after a restart.
	if dup, err := r.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !dup || err != nil {
		t.Errorf("retry: duplicate %v, %v", dup, err)
	}
	r.stop()
	r3, _ := life(t, path, sp)
	if dup, err := r3.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !dup || err != nil {
		t.Errorf("retry in the next life: duplicate %v, %v", dup, err)
	}
	evs = r3.events()
	told := 0
	for _, u := range payloads[event.UserMessage](t, evs, event.KindMessageUser) {
		if u.Origin == event.MessageOriginPlanReply {
			told++
		}
	}
	if n := count(evs, event.KindPlanResolved); n != 1 || told != 1 {
		t.Errorf("%d plan.resolved, %d messages of the reply, want one each", n, told)
	}
}

// An approval that leaves plan in force starts no turn: the plan is resolved, the session done, the adapter hears
// nothing.
func TestLatePlan_approvedUnderACapOfPlan(t *testing.T) {
	sp := planSpec(event.PermissionModePlan)
	r, f := life(t, stoppedWithPlan(t, sp), sp)
	command(t, r, cmd(t, "reply-pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto}))
	nothingSent(t, r, f)
	evs := r.events()
	res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved)
	if len(res) != 1 || res[0].Decision != event.PlanDecisionApproved || res[0].Mode != event.PermissionModePlan {
		t.Errorf("plan.resolved %+v", res)
	}
	if n, m := count(evs, event.KindTurnStarted), count(evs, event.KindMessageUser); n != 1 || m != 1 {
		t.Errorf("%d turn.started, %d message.user, want the first turn's alone", n, m)
	}
	if h := r.h.Hello(0); h.Status != event.SessionStatusDone || h.Busy {
		t.Errorf("hello %+v, want done and no turn", h)
	}
	notPending(t, r, cmd(t, "again", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved}))
}

// A plan sent back late starts a turn that tells the agent so, in the mode the session has; the feedback is masked
// in the message as it is in plan.resolved.
func TestLatePlan_rejectedStartsATurn(t *testing.T) {
	for name, tc := range map[string]struct{ feedback, want string }{
		"feedback":    {"smaller, and no " + secretValue, "The owner sent the plan back: smaller, and no [redacted]"},
		"no feedback": {"", "The owner wants you to keep planning."},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			f := newFake()
			r := startCfg(t, Config{Spec: sp, LogPath: stoppedWithPlan(t, sp), Adapter: f,
				Secrets: [][]byte{[]byte(secretValue)}})
			command(t, r, planReply(t, event.PlanReplyDecisionRejected, tc.feedback))
			evs := r.waitStatusAfter(event.KindTurnStarted, 2)
			want := []event.EventKind{event.KindPlanResolved, event.KindMessageUser, event.KindTurnStarted,
				event.KindSessionStatus}
			if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
				t.Fatalf("the reply logged %v, want %v", got, want)
			}
			res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved)[0]
			if res.Decision != event.PlanDecisionRejected || res.Mode != "" {
				t.Errorf("plan.resolved %+v", res)
			}
			if tc.feedback != "" {
				isMasked(t, last(t, evs, event.KindPlanResolved), secretValue)
			}
			if u := userMessage(t, last(t, evs, event.KindMessageUser)); u.Origin != event.MessageOriginPlanReply ||
				u.Text != tc.want {
				t.Errorf("message.user %+v", u)
			}
			if m := sentMessage(t, f); m.Text != tc.want || m.Origin != event.MessageOriginPlanReply {
				t.Errorf("the adapter got %+v", m)
			}
			nothingSent(t, r, f)
			if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
				t.Errorf("agent mode %s, want plan", st.Mode)
			}
		})
	}
}

// A turn that starts while the plan is open closes it as expired before its turn.started, whoever starts it; the
// owner's answer then finds nothing pending.
func TestLatePlan_anotherTurnExpiresIt(t *testing.T) {
	for name, tc := range map[string]struct {
		begin func(t *testing.T, r *rig, f *fakeAdapter)
		want  []event.EventKind
	}{
		"the owner's message": {func(t *testing.T, r *rig, _ *fakeAdapter) { command(t, r, send(t, "m2", "else")) },
			[]event.EventKind{event.KindMessageUser, event.KindPlanResolved, event.KindTurnStarted}},
		"a report": {func(t *testing.T, r *rig, _ *fakeAdapter) {
			command(t, r, report(t, "r1", "c1", event.ReportOutcomeDone, "one", "a"))
		}, []event.EventKind{event.KindMessageUser, event.KindChildReported, event.KindPlanResolved,
			event.KindTurnStarted}},
		"the provider": {func(_ *testing.T, _ *rig, f *fakeAdapter) { f.out <- providerTurn() },
			[]event.EventKind{event.KindPlanResolved, event.KindTurnStarted}},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			r, f := life(t, stoppedWithPlan(t, sp), sp)
			tc.begin(t, r, f)
			evs := r.waitStatusAfter(event.KindTurnStarted, 2)
			if got := durable(evs, len(evs)-len(tc.want)-1); !slices.Equal(got, tc.want) {
				t.Fatalf("the turn logged %v, want %v", got, tc.want)
			}
			res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved)
			if len(res) != 1 || res[0].RequestID != "pl" || res[0].Decision != event.PlanDecisionExpired {
				t.Errorf("plan.resolved %+v", res)
			}
			notPending(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
			if n := count(r.events(), event.KindPlanResolved); n != 1 {
				t.Errorf("%d plan.resolved after the late answer, want 1", n)
			}
		})
	}
}

// What starts no turn leaves the plan open: a settings change, and a host life in which nothing happens. A reply
// naming another request is refused.
func TestLatePlan_survivesLivesWithoutATurn(t *testing.T) {
	sp := planSpec("")
	path := stoppedWithPlan(t, sp)
	r, f := life(t, path, sp)
	nothingSent(t, r, f) // a settings.set
	shutdown(t, r, f, event.ShutdownReasonStop)
	if s := lastStatus(t, r.events()); s != event.SessionStatusPlan {
		t.Fatalf("status %s after a second stop, want plan", s)
	}
	r, f = life(t, path, sp)
	notPending(t, r, cmd(t, "other", event.CmdPlanReply, event.PlanReply{RequestID: "nope",
		Decision: event.PlanReplyDecisionApproved}))
	command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
	if m := nextSend(t, f); m.Origin != event.MessageOriginPlanReply {
		t.Errorf("the adapter got %+v", m)
	}
	evs := r.waitKind(event.KindTurnStarted, 2)
	if res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved); len(res) != 1 ||
		res[0].Decision != event.PlanDecisionApproved {
		t.Errorf("plan.resolved %+v", res)
	}
}

// A message queued behind the open plan survives the stop with it. A host started for the plan's answer (resume
// reason command) drains nothing first: the answer's turn runs, then the queued message. A host started for anything
// else drains the queue at once, which expires the plan.
func TestLatePlan_queuedMessageBehindIt(t *testing.T) {
	queuedBehind := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		r, f := planOpen(t, path, planSpec(""))
		command(t, r, send(t, "m2", "then this"))
		if !r.h.Queued("m2") {
			t.Fatal("m2 not queued behind the plan")
		}
		shutdown(t, r, f, event.ShutdownReasonStop)
		return path
	}
	t.Run("started for the answer", func(t *testing.T) {
		f := newFake()
		r := startCfg(t, Config{Spec: planSpec(""), LogPath: queuedBehind(t), Adapter: f,
			ResumeReason: event.ResumeReasonCommand})
		command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
		if m := nextSend(t, f); m.Origin != event.MessageOriginPlanReply {
			t.Fatalf("the adapter got %+v first", m)
		}
		endTurn(f, event.TurnOutcomeCompleted)
		if m := nextSend(t, f); m.MessageID != "m2" {
			t.Errorf("the adapter got %+v next", m)
		}
		evs := r.waitKind(event.KindTurnStarted, 3)
		if res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved); len(res) != 1 ||
			res[0].Decision != event.PlanDecisionApproved {
			t.Errorf("plan.resolved %+v", res)
		}
	})
	t.Run("started for a message", func(t *testing.T) {
		r, f := life(t, queuedBehind(t), planSpec(""))
		if m := nextSend(t, f); m.MessageID != "m2" {
			t.Fatalf("the adapter got %+v first", m)
		}
		evs := r.waitKind(event.KindTurnStarted, 2)
		if res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved); len(res) != 1 ||
			res[0].Decision != event.PlanDecisionExpired {
			t.Errorf("plan.resolved %+v", res)
		}
		notPending(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
	})
}

// The adapter's own expired resolution of the plan it was told to stop comes after the host let go of the request:
// it is dropped, and the plan stays open.
func TestLatePlan_adaptersExpiryIsDropped(t *testing.T) {
	sp := planSpec("")
	r, f := life(t, stoppedWithPlan(t, sp), sp)
	f.out <- draft(event.KindPlanResolved, event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionExpired})
	f.out <- draft(event.KindAssistantText, event.AssistantText{BlockID: "b", Text: "after"})
	evs := r.waitKind(event.KindAssistantText, 1)
	if n := count(evs, event.KindPlanResolved); n != 0 {
		t.Fatalf("%d plan.resolved, want none", n)
	}
	if s := r.h.Hello(0).Status; s != event.SessionStatusPlan {
		t.Errorf("status %s, want plan", s)
	}
	command(t, r, planReply(t, event.PlanReplyDecisionRejected, ""))
	r.waitKind(event.KindTurnStarted, 2)
}
