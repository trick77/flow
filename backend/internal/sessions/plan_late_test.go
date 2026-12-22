package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// logKept is a flowd that keeps an archived session's log, so a test reads how the archive left it.
type logKept struct{ flowdproto.API }

func (logKept) DropSessionLog(context.Context, string, flowdproto.SessionHistory) error { return nil }

// keptLogs hands out the rig's flowd as logKept.
type keptLogs struct{ *fakeSandboxes }

func (k keptLogs) Ensure(ctx context.Context) (flowdproto.API, error) {
	api, err := k.fakeSandboxes.Ensure(ctx)
	if err != nil {
		return nil, err
	}
	return logKept{api}, nil
}

func (k keptLogs) Warm(ctx context.Context) (flowdproto.API, error) {
	api, err := k.fakeSandboxes.Warm(ctx)
	if err != nil {
		return nil, err
	}
	return logKept{api}, nil
}

func keepLogs(r *rig) { r.svc.Sandboxes = keptLogs{r.sb} }

// archivedClosed checks an archived session that waited on a plan: the row done and waiting for nothing, the log
// ending in the plan expired by a host started for it.
func archivedClosed(t *testing.T, r *rig, id string) {
	t.Helper()
	se := row(t, r, id)
	if se.ArchivedAt == nil || se.Status != "done" || se.WaitingFor != "" {
		t.Errorf("row: archived %v status %q waiting for %q", se.ArchivedAt, se.Status, se.WaitingFor)
	}
	log := planLog(t, r, id)
	if got := strings.Join(log[max(len(log)-5, 0):], " "); got !=
		"turn.ended:interrupted session.resumed:command plan.resolved:expired session.status:done stream.caught_up" {
		t.Errorf("log's end: %s", got)
	}
	if n := count(log, "plan.resolved:expired"); n != 1 {
		t.Errorf("%d plan.resolved expired, want 1: %v", n, log)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the host started to close the plan still runs")
	}
}

// The default archive stops the host plainly before its loss check, which leaves a plan open, and its remove stop
// then finds no host: the archive starts one, held, so the plan is expired in the log, and sets the row. The same
// for a session an idle stop left waiting on its plan.
func TestArchive_closesThePlan(t *testing.T) {
	t.Run("running, waiting on the plan", func(t *testing.T) {
		r, _, _, id := planRig(t, keepLogs)
		if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedClosed(t, r, id)
	})
	t.Run("stopped idle before", func(t *testing.T) {
		r, clock, _, id := planRig(t, keepLogs)
		idleStopPlan(t, r, clock, id)
		if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedClosed(t, r, id)
	})
	t.Run("stopped idle before, the owner's drop", func(t *testing.T) {
		r, clock, _, id := planRig(t, keepLogs)
		idleStopPlan(t, r, clock, id)
		if err := r.svc.Archive(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedClosed(t, r, id)
	})
}

// In a stopped sandbox no host can close the plan and none is started for it: Flow sets the row itself, and the log
// stays as the stop left it.
func TestArchive_closesThePlanInAStoppedSandbox(t *testing.T) {
	r := newRig(t)
	r.sb.api.Script = planScript
	id := newSession(t, r)
	ctx := t.Context()
	if _, err := r.svc.Command(ctx, id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "plan",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if err := r.sb.api.StopSession(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	// As the mirror leaves the row of a session whose plan a stop left open.
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{Status: "plan", WaitingFor: "Move the API",
		SetWaitingFor: true}); err != nil {
		t.Fatal(err)
	}
	log := planLog(t, r, id)
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := r.sb.ensures.Load(); n != ensures {
		t.Errorf("the archive started the sandbox (%d ensures)", n-ensures)
	}
	if se := row(t, r, id); se.ArchivedAt == nil || !se.CleanupPending || se.Status != "done" || se.WaitingFor != "" {
		t.Errorf("row: archived %v pending %v status %q waiting for %q", se.ArchivedAt, se.CleanupPending, se.Status,
			se.WaitingFor)
	}
	if got := planLog(t, r, id); !slices.Equal(got, log) {
		t.Errorf("the archive wrote to the log:\n got %v\nwant %v", got, log)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the archive started a host")
	}
}

// A started session that waits on a plan is archived with the session that started it: stopped plainly first, then
// its plan is closed as the parent's would be, and its row set without a report to the parent.
func TestArchive_closesAStartedSessionsPlan(t *testing.T) {
	r, parent := childRig(t, parentAuto, func(s *Service) {
		sb := s.Sandboxes.(*fakeSandboxes)
		sb.api.Script = func(text string) []event.EventDraft {
			if strings.Contains(text, "propose it") {
				return planScript("plan")
			}
			return planScript(text)
		}
		s.Sandboxes = keptLogs{sb}
	})
	c := startChild(t, r, "c1", parent, flowdproto.ChildCreate{Title: "kid", Prompt: "propose it"})
	waittest.For(t, "the started session waiting on its plan", func() bool {
		se := row(t, r, c.ID)
		return se.Status == "plan" && se.TurnStartedAt != nil
	})
	if err := r.svc.ArchiveUnlessLoss(t.Context(), parent); err != nil {
		t.Fatal(err)
	}
	if row(t, r, parent).ArchivedAt == nil {
		t.Fatal("the parent is not archived")
	}
	archivedClosed(t, r, c.ID)
}

// A session ended while it waits on a plan leaves no plan open in its log, its worktrees kept.
func TestEnd_closesThePlan(t *testing.T) {
	r, parent := childRig(t, parentAuto, func(s *Service) {
		s.Sandboxes.(*fakeSandboxes).api.Script = func(string) []event.EventDraft { return planScript("plan") }
	})
	c := startChild(t, r, "c1", parent, flowdproto.ChildCreate{Title: "kid", Prompt: "propose it"})
	waittest.For(t, "the started session waiting on its plan", func() bool {
		se := row(t, r, c.ID)
		return se.Status == "plan" && se.TurnStartedAt != nil
	})
	if _, err := r.svc.endUnlessLoss(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, c.ID); se.EndedAt == nil || se.Status != "done" || se.WaitingFor != "" {
		t.Errorf("row %+v", se)
	}
	log := planLog(t, r, c.ID)
	if n := count(log, "plan.resolved:expired"); n != 1 || log[len(log)-2] != "session.status:done" {
		t.Errorf("log %v", log)
	}
	if hostUnit(t, r, c.ID) == flowdproto.UnitActive {
		t.Error("the host started to close the plan still runs")
	}
	if st, err := r.sb.api.Session(t.Context(), c.ID); err != nil || len(st.Worktrees) == 0 {
		t.Errorf("worktrees %+v, %v", st.Worktrees, err)
	}
}

// A spec session (capped at plan) with a message queued behind its plan, stopped idle: the approval only resolves,
// which sets the queue moving again. The queued message runs as a turn, and the host Flow started for the reply is
// not stopped under it.
func TestReplyPlan_cappedAtPlanDrainsTheQueue(t *testing.T) {
	r := newRig(t)
	clock := &testClock{t: time.Now()}
	r.svc.Now, r.sb.api.Now = clock.now, clock.now
	r.svc.IdleStopAfter = time.Hour
	r.sb.api.Script = planScript
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"opus","mode":"plan",
		"kind":"spec","title":"s"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	for _, text := range []string{"plan", "ask"} {
		res, err := r.svc.Command(t.Context(), id, "m-"+text, event.CmdMessageSend, event.MessageSend{
			MessageID: "m-" + text, Text: text, Origin: event.MessageOriginUser})
		if err != nil {
			t.Fatal(err)
		}
		if text == "plan" {
			waittest.For(t, "the row waiting on the plan", func() bool { return row(t, r, id).Status == "plan" })
		} else if !res.Queued {
			t.Fatal("the second message is not queued behind the plan")
		}
	}
	mirrored(t, r, id) // an event mirrored after the clock moved counts as activity
	idleStopPlan(t, r, clock, id)
	before := len(planLog(t, r, id))
	ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the queued message's turn waiting on its question", func() bool {
		return row(t, r, id).Status == "question"
	})
	mirrored(t, r, id)
	if got := strings.Join(planLog(t, r, id)[before-1:], " "); got !=
		"session.resumed:command plan.resolved:approved session.status:done message.dequeued message.user:user "+
			"turn.started session.status:working question.asked session.status:question stream.caught_up" {
		t.Errorf("log after the reply: %s", got)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Errorf("host after the reply: %s, want it running for the queued message's turn", u)
	}
	if se := row(t, r, id); se.TurnStartedAt == nil || se.SpecApprovedAt == nil {
		t.Errorf("row: turn %v approved %v", se.TurnStartedAt, se.SpecApprovedAt)
	}
}

// A message of another session to a session whose plan an idle stop left open starts its host and is queued there:
// the plan stays open and the row still waits for it. The owner's approval then runs its turn, and the message runs
// behind it.
func TestReplyPlan_anotherSessionsMessageWaitsBehindThePlan(t *testing.T) {
	r, clock, _, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	res, err := r.svc.Command(t.Context(), id, "x1", event.CmdMessageSend, event.MessageSend{MessageID: "x1",
		Text: "from a peer", Origin: event.MessageOriginPeerSession, FromSession: "other"})
	if err != nil || !res.Queued {
		t.Fatalf("the peer's message: queued %v, %v", res.Queued, err)
	}
	mirrored(t, r, id)
	if log := planLog(t, r, id); count(log, "message.queued") != 1 || count(log, "turn.started") != 1 ||
		slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "plan.resolved") }) {
		t.Fatalf("log after the peer's message: %v", log)
	}
	if se := row(t, r, id); se.Status != "plan" || se.WaitingFor != "Move the API" || se.TurnStartedAt != nil {
		t.Errorf("row after the peer's message: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
	}
	ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the peer's message to have run", func() bool {
		return count(planLog(t, r, id), "turn.ended:completed") == 2
	})
	log := planLog(t, r, id)
	approved, reply, peer := slices.Index(log, "plan.resolved:approved"), slices.Index(log, "message.user:plan_reply"),
		slices.Index(log, "message.user:peer_session")
	if approved < 0 || reply < approved || peer < reply || count(log, "plan.resolved:expired") != 0 {
		t.Errorf("log: %v", log)
	}
}

// A reply whose answer is lost on the way was taken: sent once more it is a duplicate, the owner sees no error, and the
// host Flow started for it is left running, with the turn the approval started. The owner's second click is a duplicate
// too and changes nothing.
func TestReplyPlan_lostAnswerLeavesTheHost(t *testing.T) {
	r, clock, _, id := planRig(t)
	idleStopPlan(t, r, clock, id)
	r.sb.api.LoseReply("reply-pl1")
	reply := event.PlanReply{RequestID: "pl1", Decision: event.PlanReplyDecisionApproved}
	if ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", reply); err != nil || !ran {
		t.Errorf("a reply whose answer is lost: ran %v, %v", ran, err)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Fatalf("host after the lost answer: %s, want it left running", u)
	}
	waittest.For(t, "the turn the approval started to end", func() bool { return row(t, r, id).Status == "done" })
	if ran, err := r.svc.ReplyPlan(t.Context(), id, "pl1", reply); err != nil || !ran {
		t.Errorf("second reply: ran %v, %v", ran, err)
	}
	mirrored(t, r, id)
	log := planLog(t, r, id)
	if count(log, "plan.resolved:approved") != 1 || count(log, "message.user:plan_reply") != 1 ||
		count(log, "turn.ended:completed") != 1 || count(log, "session.resumed:command") != 1 {
		t.Errorf("log: %v", log)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Errorf("host after the second reply: %s", u)
	}
}

// stateAPI is a flowd that answers Session with st or err.
type stateAPI struct {
	flowdproto.API
	st  flowdproto.SessionState
	err error
}

func (a stateAPI) Session(context.Context, string) (flowdproto.SessionState, error) {
	return a.st, a.err
}

// Whether the host started for a plan reply is stopped again follows the host's answer and what it does now.
func TestPlanReplyStops(t *testing.T) {
	busy := flowdproto.SessionState{Hello: true, Busy: true, Status: event.SessionStatusPlan}
	open := flowdproto.SessionState{Hello: true, Status: event.SessionStatusPlan} // the plan, with no turn
	done := flowdproto.SessionState{Hello: true, Status: event.SessionStatusDone}
	old := flowdproto.SessionState{Hello: true, Status: event.SessionStatusWorking} // a host that reports no Busy
	dup := flowdproto.CommandResult{Duplicate: true}
	refusal := fmt.Errorf("%w: pl1", flowdproto.ErrNotPending)
	for name, tc := range map[string]struct {
		st        flowdproto.SessionState
		stErr     error
		stopAfter bool
		res       flowdproto.CommandResult
		err       error
		want      bool
	}{
		"taken, a turn of its own":                   {st: done, want: false},
		"only resolves, nothing queued":              {st: done, stopAfter: true, want: true},
		"only resolves, the queue runs":              {st: busy, stopAfter: true, want: false},
		"duplicate, nothing runs":                    {st: done, res: dup, want: true},
		"duplicate, the owed turn runs":              {st: busy, res: dup, want: false},
		"duplicate, an older host's turn runs":       {st: old, res: dup, want: false},
		"refused, the plan still open":               {st: open, err: refusal, want: true},
		"refused as invalid":                         {st: done, err: flowdproto.ErrInvalid, want: true},
		"refused, a turn runs":                       {st: busy, err: refusal, want: false},
		"no answer":                                  {st: done, stopAfter: true, err: flowdproto.ErrUnavailable, want: false},
		"no answer, ctx":                             {st: done, stopAfter: true, err: context.Canceled, want: false},
		"duplicate, the host cannot be asked":        {stErr: flowdproto.ErrUnavailable, res: dup, want: false},
		"only resolves, the host cannot be asked":    {stErr: errors.New("x"), stopAfter: true, want: false},
		"refused, stopped whatever the caller asked": {st: done, stopAfter: false, err: refusal, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			got := replyStops(t.Context(), stateAPI{st: tc.st, err: tc.stErr}, "s1", tc.stopAfter, tc.res, tc.err)
			if got != tc.want {
				t.Errorf("stops %v, want %v", got, tc.want)
			}
		})
	}
}
