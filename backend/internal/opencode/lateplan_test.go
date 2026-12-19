package opencode_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// earlierPlan is the log of a session in plan mode whose turn proposed the plan per_plan and got no answer: ended, the
// host stopped idle with it; not ended, the host died.
func earlierPlan(t *testing.T, ended bool) []event.Event {
	t.Helper()
	ev := func(kind event.EventKind, turn string, payload any) event.Event {
		e, err := event.New(sid, kind, time.Now(), payload)
		if err != nil {
			t.Fatal(err)
		}
		e.Turn = turn
		return e
	}
	evs := []event.Event{
		ev(event.KindSessionStarted, "", event.SessionStarted{Provider: event.ProviderOpencode, Model: model,
			Mode: event.PermissionModePlan, Cwd: "/"}),
		ev(event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m0", Text: "plan it",
			Origin: event.MessageOriginUser}),
		ev(event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "m0", Provider: event.ProviderOpencode}),
		ev(event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusWorking}),
		ev(event.KindPlanProposed, "t-1", event.PlanProposed{RequestID: "per_plan", Plan: "# Plan\n1. do it"}),
		ev(event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusPlan}),
	}
	if ended {
		evs = append(evs, ev(event.KindTurnEnded, "t-1", event.TurnEnded{Outcome: event.TurnOutcomeInterrupted}))
	}
	return evs
}

func approveLate(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.h.Command(command(t, "reply-per_plan", event.CmdPlanReply, event.PlanReply{RequestID: "per_plan",
		Decision: event.PlanReplyDecisionApproved})); err != nil {
		t.Fatal(err)
	}
}

// onePlanApproved checks that the log holds the earlier plan alone, approved into auto.
func onePlanApproved(t *testing.T, r *rig) {
	t.Helper()
	evs := r.events()
	var res event.PlanResolved
	turnEvent(t, evs, event.KindPlanResolved, &res)
	if n, m := count(evs, event.KindPlanProposed), count(evs, event.KindPlanResolved); n != 1 || m != 1 ||
		res.Decision != event.PlanDecisionApproved || res.Mode != event.PermissionModeAuto {
		t.Errorf("%d plan.proposed, %d plan.resolved, the last %+v", n, m, res)
	}
}

// The owner approves a plan after the idle stop ended its turn: the next host's adapter is started in plan, gets the
// mode change and then Flow's message, and posts it with auto's rules and agent in force. No prompt is answered: the
// stop's interrupt ended the plan's call.
func TestLatePlan_approvedAfterAStop(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan, mcpCommand: flowdMCP, earlier: earlierPlan(t, true)})
	approveLate(t, r)
	waitFor(t, "the prompt", func() bool { return f.promptCount() >= 1 })
	f.mu.Lock()
	text := f.prompts[0].text
	f.mu.Unlock()
	if text != "The owner approved the plan. Implement it." {
		t.Errorf("prompt %q", text)
	}
	order := f.requests()
	if agent, prompt := slices.Index(order, "agent"), slices.Index(order, "prompt"); agent < 0 || agent > prompt {
		t.Errorf("requests %v, want the agent set before the prompt", order)
	}
	if lists, agents := f.ruleLists(), f.agentCalls(); len(lists) == 0 ||
		!slices.Equal(lists[len(lists)-1], autoRules) || agents[len(agents)-1] != "build" {
		t.Errorf("rules %+v, agents %v, want auto's", lists, agents)
	}
	if d, _ := f.permissionReplies(); len(d) != 0 {
		t.Errorf("permission replies %v, want none", d)
	}
	r.waitKind(event.KindTurnStarted, 2)
	onePlanApproved(t, r)
}

// The host died with the plan open and the server still holds the plan's call. The owner's approval starts the turn
// before the adapter takes the run up: the old call is rejected unseen, with what the moment it is found at says
// (expired before the message is posted, outside a turn while the message waits behind the run the call blocks, to
// implement once the turn is live), and a plan the agent then proposes again is told to implement, since the session
// has left plan mode. No second plan is shown.
func TestLatePlan_approvedAfterAHostDied(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
	// The turn is the frames below alone: the recorded turn a prompt plays otherwise would end it, racing the second
	// call, which then finds no turn open.
	f.onPrompt = func(int, string) {}
	r, _ := buildRig(t, opts{serve: f, mode: event.PermissionModePlan, mcpCommand: flowdMCP,
		earlier: earlierPlan(t, false)})
	approveLate(t, r) // before the adapter runs: the turn is the reply's, not one the adapter announces
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- r.h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	waitFor(t, "the connect and the prompt", func() bool { return f.connectedCount() >= 1 && f.promptCount() >= 1 })
	f.closeStreams()
	waitFor(t, "the old call's answer", func() bool { d, _ := f.permissionReplies(); return len(d) >= 1 })
	// The frames go out on the stream after the break: one pushed before the reconnect is lost.
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() >= 2 })
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": f.promptIDs()[0]}))
	again := planPrompt(f.sid)
	again["id"] = "per_again"
	f.push(jsonFrame("permission.asked", again))
	waitFor(t, "the second call's answer", func() bool { d, _ := f.permissionReplies(); return len(d) >= 2 })
	d, m := f.permissionReplies()
	if !slices.Equal(d, []string{"reject", "reject"}) ||
		m[1] != "The plan is approved and the session has left plan mode: implement it." {
		t.Errorf("replies %v %q", d, m)
	}
	if !slices.Contains([]string{"The plan request expired: propose the plan again.",
		"No turn is open for a plan request. End your turn.",
		"The plan is approved and the session has left plan mode: implement it."}, m[0]) {
		t.Errorf("the old call heard %q", m[0])
	}
	onePlanApproved(t, r)
}
