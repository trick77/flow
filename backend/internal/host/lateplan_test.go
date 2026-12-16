package host

import (
	"encoding/json"
	"errors"
	"log/slog"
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

// An approval that leaves plan in force starts no turn, so nothing would ever move the queue behind the plan again:
// it drains at once, as behind the turn an approval inside a turn ends.
func TestLatePlan_approvedUnderACapOfPlanDrains(t *testing.T) {
	sp := planSpec(event.PermissionModePlan)
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r, f := planOpen(t, path, sp)
	command(t, r, send(t, "m2", "then this"))
	shutdown(t, r, f, event.ShutdownReasonStop)
	f = newFake()
	r = startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f, ResumeReason: event.ResumeReasonCommand})
	command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
	if m := sentMessage(t, f); m.MessageID != "m2" {
		t.Fatalf("the adapter got %+v first", m)
	}
	evs := r.waitStatusAfter(event.KindTurnStarted, 2)
	want := []event.EventKind{event.KindPlanResolved, event.KindSessionStatus, event.KindMessageDequeued,
		event.KindMessageUser, event.KindTurnStarted, event.KindSessionStatus}
	if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
		t.Errorf("the reply logged %v, want %v", got, want)
	}
	if res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved); len(res) != 1 ||
		res[0].Decision != event.PlanDecisionApproved || res[0].Mode != event.PermissionModePlan {
		t.Errorf("plan.resolved %+v", res)
	}
	if h := r.h.Hello(0); !h.Busy || h.Status != event.SessionStatusWorking {
		t.Errorf("hello %+v, want the queued message's turn open", h)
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

// A turn of the owner's or the provider's that starts while the plan is open closes it as expired before its
// turn.started; the owner's answer then finds nothing pending.
func TestLatePlan_anotherTurnExpiresIt(t *testing.T) {
	for name, tc := range map[string]struct {
		begin func(t *testing.T, r *rig, f *fakeAdapter)
		want  []event.EventKind
	}{
		"the owner's message": {func(t *testing.T, r *rig, _ *fakeAdapter) { command(t, r, send(t, "m2", "else")) },
			[]event.EventKind{event.KindMessageUser, event.KindPlanResolved, event.KindTurnStarted}},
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

// pumped waits until the host's Pump is past its startup drain: it takes drafts only after it.
func pumped(t *testing.T, r *rig, f *fakeAdapter) {
	t.Helper()
	n := count(r.events(), event.KindAssistantText)
	f.out <- draft(event.KindAssistantText, event.AssistantText{BlockID: "pumped", Text: "up"})
	r.waitKind(event.KindAssistantText, n+1)
}

// from is a message.send of another session's.
func from(t *testing.T, id string, origin event.MessageOrigin) event.Command {
	t.Helper()
	return cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: "from " + id, Origin: origin,
		FromSession: "s9", WhenBusy: event.WhenBusyInterrupt})
}

// What is not the owner's does not cost the owner the plan: a message of another session and a started session's
// report, sent to a session whose plan waits with no turn open, are queued and start no turn. The owner's answer
// then runs its turn, and the queue drains behind it.
func TestLatePlan_othersWaitBehindIt(t *testing.T) {
	for name, c := range map[string]func(t *testing.T) event.Command{
		"a peer's message":     func(t *testing.T) event.Command { return from(t, "x1", event.MessageOriginPeerSession) },
		"the parent's message": func(t *testing.T) event.Command { return from(t, "x1", event.MessageOriginParentSession) },
		"a report": func(t *testing.T) event.Command {
			return report(t, "x1", "c1", event.ReportOutcomeDone, "one", "a")
		},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			r, f := life(t, stoppedWithPlan(t, sp), sp)
			command(t, r, c(t))
			if !r.h.Queued("x1") {
				t.Fatal("not queued")
			}
			pumped(t, r, f)
			nothingSent(t, r, f)
			evs := r.events()
			if n, q := count(evs, event.KindPlanResolved), count(evs, event.KindMessageQueued); n != 0 || q != 1 {
				t.Fatalf("%d plan.resolved, %d message.queued, want the plan open and the message queued: %v", n, q,
					kinds(evs))
			}
			if h := r.h.Hello(0); h.Status != event.SessionStatusPlan || h.Busy {
				t.Fatalf("hello %+v, want plan and no turn", h)
			}
			// The plan outlives another stop with the queue behind it.
			shutdown(t, r, f, event.ShutdownReasonStop)
			r, f = life(t, r.path, sp)
			pumped(t, r, f)
			command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
			if m := nextSend(t, f); m.Origin != event.MessageOriginPlanReply {
				t.Fatalf("the adapter got %+v first", m)
			}
			endTurn(f, event.TurnOutcomeCompleted)
			if m := sentMessage(t, f); m.MessageID != "x1" {
				t.Errorf("the adapter got %+v next", m)
			}
			evs = r.waitKind(event.KindTurnStarted, 3)
			if res := payloads[event.PlanResolved](t, evs, event.KindPlanResolved); len(res) != 1 ||
				res[0].Decision != event.PlanDecisionApproved {
				t.Errorf("plan.resolved %+v", res)
			}
		})
	}
}

// A message queued behind the open plan survives the stop with it, and no host drains it ahead of the plan, whatever
// it was started for: the answer's turn runs first, then the queued message. The owner's own act moves the queue and
// expires the plan: a queued message sent now, or a new message, which runs behind the older ones.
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
		pumped(t, r, f)
		nothingSent(t, r, f)
		if evs := r.events(); count(evs, event.KindPlanResolved) != 0 || count(evs, event.KindTurnStarted) != 1 {
			t.Fatalf("the start drained the queue ahead of the plan: %v", kinds(evs))
		}
		command(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
		if m := nextSend(t, f); m.Origin != event.MessageOriginPlanReply {
			t.Fatalf("the adapter got %+v first", m)
		}
		endTurn(f, event.TurnOutcomeCompleted)
		if m := sentMessage(t, f); m.MessageID != "m2" {
			t.Errorf("the adapter got %+v next", m)
		}
	})
	expired := func(t *testing.T, r *rig) {
		t.Helper()
		if res := payloads[event.PlanResolved](t, r.events(), event.KindPlanResolved); len(res) != 1 ||
			res[0].Decision != event.PlanDecisionExpired {
			t.Errorf("plan.resolved %+v", res)
		}
		notPending(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
	}
	t.Run("sent now", func(t *testing.T) {
		r, f := life(t, queuedBehind(t), planSpec(""))
		pumped(t, r, f)
		command(t, r, cmd(t, "now", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "m2"}))
		if m := sentMessage(t, f); m.MessageID != "m2" {
			t.Fatalf("the adapter got %+v", m)
		}
		evs := r.waitStatusAfter(event.KindTurnStarted, 2)
		want := []event.EventKind{event.KindMessageQueued, event.KindPlanResolved, event.KindMessageDequeued,
			event.KindMessageUser, event.KindTurnStarted, event.KindSessionStatus}
		if got := since(evs, event.KindAssistantText); !slices.Equal(got, want) {
			t.Errorf("send now logged %v, want %v", got, want)
		}
		expired(t, r)
	})
	t.Run("the owner's next message", func(t *testing.T) {
		r, f := life(t, queuedBehind(t), planSpec(""))
		pumped(t, r, f)
		command(t, r, send(t, "m3", "and this"))
		if m := sentMessage(t, f); m.MessageID != "m2" {
			t.Fatalf("the adapter got %+v first", m)
		}
		evs := r.waitStatusAfter(event.KindTurnStarted, 2)
		want := []event.EventKind{event.KindMessageQueued, event.KindPlanResolved, event.KindMessageDequeued,
			event.KindMessageUser, event.KindTurnStarted, event.KindSessionStatus}
		if got := since(evs, event.KindAssistantText); !slices.Equal(got, want) {
			t.Errorf("the message logged %v, want %v", got, want)
		}
		expired(t, r)
		endTurn(f, event.TurnOutcomeCompleted)
		if m := sentMessage(t, f); m.MessageID != "m3" {
			t.Errorf("the adapter got %+v next", m)
		}
	})
}

// cutAfter is the log of a session whose host died right behind the owner's answer to the late plan "pl": the
// plan.resolved under the reply's command id is its last event.
func cutAfter(t *testing.T, sp Spec, res event.PlanResolved) string {
	t.Helper()
	path := stoppedWithPlan(t, sp)
	e := ev(t, event.KindPlanResolved, "", res)
	e.Cmd = "reply-pl"
	writeLog(t, path, e)
	return path
}

// told counts the logged messages of the answer to a late plan.
func told(t *testing.T, evs []event.Event) (n int, text string) {
	t.Helper()
	for _, u := range payloads[event.UserMessage](t, evs, event.KindMessageUser) {
		if u.Origin == event.MessageOriginPlanReply {
			n, text = n+1, u.Text
		}
	}
	return n, text
}

// A host that died behind the answer's plan.resolved left the agent untold, and the reply's command is seen: a retry
// could never tell it. The next host does, once, whatever it was started for, in the approved mode and with no mode
// change of its own; the retry stays a duplicate, and a third life tells nothing again.
func TestLatePlan_answerLoggedTurnOwed(t *testing.T) {
	for name, tc := range map[string]struct {
		res    event.PlanResolved
		reason event.ResumeReason
		text   string
		mode   event.PermissionMode
	}{
		"approved, started held": {event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionApproved,
			Mode: event.PermissionModeAuto}, event.ResumeReasonCommand, planApproved, event.PermissionModeAuto},
		"rejected": {event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionRejected, Feedback: "smaller"},
			"", "The owner sent the plan back: smaller", event.PermissionModePlan},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			path := cutAfter(t, sp, tc.res)
			f := newFake()
			r := startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f, ResumeReason: tc.reason})
			if m := sentMessage(t, f); m.Origin != event.MessageOriginPlanReply || m.Text != tc.text ||
				m.MessageID != "reply-pl" {
				t.Fatalf("the adapter got %+v first", m)
			}
			evs := r.waitStatusAfter(event.KindTurnStarted, 2)
			want := []event.EventKind{event.KindMessageUser, event.KindTurnStarted, event.KindSessionStatus}
			if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
				t.Errorf("the start logged %v, want %v", got, want)
			}
			if e := last(t, evs, event.KindMessageUser); e.Cmd != "reply-pl" || e.Turn != "t-2" {
				t.Errorf("message.user under command %q in turn %q", e.Cmd, e.Turn)
			}
			if st := r.h.AgentState(); st.Mode != tc.mode {
				t.Errorf("agent mode %s, want %s", st.Mode, tc.mode)
			}
			if dup, err := r.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !dup || err != nil {
				t.Errorf("retry: duplicate %v, %v", dup, err)
			}
			nothingSent(t, r, f)
			endTurn(f, event.TurnOutcomeCompleted)
			r.waitStatusAfter(event.KindTurnEnded, 2)
			r.stop()
			r, f = life(t, path, sp)
			pumped(t, r, f)
			nothingSent(t, r, f)
			evs = r.events()
			if n, _ := told(t, evs); n != 1 || count(evs, event.KindTurnStarted) != 2 ||
				count(evs, event.KindPlanResolved) != 1 {
				t.Errorf("after a third life: %d messages of the reply, log %v", n, kinds(evs))
			}
		})
	}
}

// The retry of the reply may reach the next host before its Pump runs: the owed turn starts ahead of the duplicate's
// answer, so whoever asks the host right after (Flow, deciding whether to stop it again) finds the turn open.
func TestLatePlan_retryAheadOfThePump(t *testing.T) {
	sp := planSpec("")
	path := cutAfter(t, sp, event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionApproved,
		Mode: event.PermissionModeAuto})
	f := newFake()
	h, err := New(Config{Spec: sp, LogPath: path, Adapter: f, Version: "test", Root: t.TempDir(),
		Log: slog.New(slog.DiscardHandler), ResumeReason: event.ResumeReasonCommand})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if dup, err := h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !dup || err != nil {
		t.Fatalf("retry: duplicate %v, %v", dup, err)
	}
	if hello := h.Hello(0); !hello.Busy || hello.Status != event.SessionStatusWorking {
		t.Errorf("hello %+v, want the owed turn open", hello)
	}
	if m := sentMessage(t, f); m.Origin != event.MessageOriginPlanReply {
		t.Errorf("the adapter got %+v", m)
	}
}

// An approval that leaves plan in force owes no turn, only the status: the next host writes it, once.
func TestLatePlan_answerLoggedStatusOwed(t *testing.T) {
	sp := planSpec(event.PermissionModePlan)
	res := event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionApproved, Mode: event.PermissionModePlan}
	path := cutAfter(t, sp, res)
	f := newFake()
	r := startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f, ResumeReason: event.ResumeReasonCommand})
	pumped(t, r, f)
	nothingSent(t, r, f)
	evs := r.events()
	if s := lastStatus(t, evs); s != event.SessionStatusDone {
		t.Errorf("status %s, want done", s)
	}
	if n, _ := told(t, evs); n != 0 || count(evs, event.KindTurnStarted) != 1 {
		t.Errorf("%d messages of the reply, log %v, want no turn", n, kinds(evs))
	}
	if dup, err := r.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !dup || err != nil {
		t.Errorf("retry: duplicate %v, %v", dup, err)
	}
	statuses := count(evs, event.KindSessionStatus)
	r.stop()
	r, f = life(t, path, sp)
	pumped(t, r, f)
	nothingSent(t, r, f)
	if n := count(r.events(), event.KindSessionStatus); n != statuses {
		t.Errorf("%d session.status after the next life, want %d", n, statuses)
	}
}

// A host that died behind the expiry a starting turn wrote left the status at plan with no plan open: the next host
// says done, and the plan's answer is not pending.
func TestLatePlan_expiredWithNoStatusBehindIt(t *testing.T) {
	sp := planSpec("")
	path := stoppedWithPlan(t, sp)
	writeLog(t, path, ev(t, event.KindPlanResolved, "", event.PlanResolved{RequestID: "pl",
		Decision: event.PlanDecisionExpired}))
	r, _ := life(t, path, sp)
	if h := r.h.Hello(0); h.Status != event.SessionStatusDone || h.Busy ||
		lastStatus(t, r.events()) != event.SessionStatusDone {
		t.Errorf("hello %+v, want done and no turn", h)
	}
	notPending(t, r, planReply(t, event.PlanReplyDecisionApproved, ""))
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
