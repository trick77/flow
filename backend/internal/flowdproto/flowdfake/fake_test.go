package flowdfake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

const sid = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"

func draft(t *testing.T, kind event.EventKind, payload any) event.EventDraft {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return event.EventDraft{Kind: kind, Data: b}
}

func cmd(t *testing.T, id string, kind event.CommandKind, payload any) event.Command {
	t.Helper()
	c, err := event.NewCommand(id, sid, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func send(t *testing.T, f *Fake, c event.Command) flowdproto.CommandResult {
	t.Helper()
	r, err := f.Command(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func kinds(t *testing.T, f *Fake) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _ := f.Session(ctx, sid)
	var out []string
	for e, err := range f.Events(ctx, sid, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind != event.KindSessionStatus {
			out = append(out, string(e.Kind))
		} else {
			p, _ := e.Payload()
			out = append(out, "status:"+string(p.(*event.SessionStatusChanged).Status))
		}
		if e.Seq == st.LastSeq {
			break
		}
	}
	return out
}

func newSession(t *testing.T) *Fake {
	t.Helper()
	f := New()
	f.Now = func() time.Time { return time.Date(2026, 11, 26, 14, 0, 0, 0, time.UTC) }
	st, err := f.EnsureSession(context.Background(), flowdproto.SessionSpec{ID: sid, Name: "flaky", Provider: event.ProviderClaude,
		Model: "m", Mode: event.PermissionModeAuto, Worktrees: []flowdproto.WorktreeSpec{{Repo: "dev/riptide",
			Branch: "fix/x", BaseRef: "origin/master"}}})
	if err != nil || st.Unit != flowdproto.UnitActive || len(st.Worktrees) != 1 {
		t.Fatalf("EnsureSession = %+v, %v", st, err)
	}
	return f
}

// A chat runs in its own directory (layout.ChatDir of its id): no project, no worktrees.
func TestEnsureSession_chatDir(t *testing.T) {
	f := New()
	st, err := f.EnsureSession(context.Background(), flowdproto.SessionSpec{ID: "c1", Name: "c1", Chat: true,
		Provider: event.ProviderClaude, Model: "m", Mode: event.PermissionModeAuto})
	if err != nil || st.Dir != layout.ChatDir("c1") || len(st.Worktrees) != 0 {
		t.Fatalf("EnsureSession = %+v, %v", st, err)
	}
}

// As the host: the owner's go through deploy only where the deploy tool is offered and the project has a target.
func TestGoThroughDeploy(t *testing.T) {
	for _, c := range []struct {
		deploy, target, ok bool
	}{{false, false, false}, {true, false, false}, {true, true, true}} {
		f := New()
		if _, err := f.EnsureSession(context.Background(), flowdproto.SessionSpec{ID: sid, Name: "s",
			Provider: event.ProviderClaude, Model: "m", Mode: event.PermissionModeAuto, Deploy: c.deploy,
			DeployTarget: c.target}); err != nil {
			t.Fatal(err)
		}
		_, err := f.Command(context.Background(), cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
			Text: "deploy it", Origin: event.MessageOriginUser, Go: &event.CourseGo{Through: event.CourseGoThroughDeploy}}))
		if c.ok != (err == nil) || (err != nil && !errors.Is(err, flowdproto.ErrInvalid)) {
			t.Errorf("deploy %v, target %v: %v", c.deploy, c.target, err)
		}
	}
}

func TestTurnWithPermissionAndQueue(t *testing.T) {
	f := newSession(t)
	f.Script = func(string) []event.EventDraft {
		return []event.EventDraft{
			draft(t, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
				Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto}),
			draft(t, event.KindAssistantTextDelta, event.AssistantTextDelta{BlockID: "b", Text: "x"}),
			draft(t, event.KindAssistantText, event.AssistantText{BlockID: "b", Text: "done"}),
		}
	}
	send(t, f, cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go", Origin: event.MessageOriginUser}))
	if r := send(t, f, cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})); !r.Duplicate {
		t.Error("a repeated command id was applied again")
	}
	send(t, f, cmd(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "then", Origin: event.MessageOriginUser}))
	send(t, f, cmd(t, "m3", event.CmdMessageSend, event.MessageSend{MessageID: "m3", Text: "drop", Origin: event.MessageOriginUser}))
	send(t, f, cmd(t, "r3", event.CmdMessageRemove, event.MessageRemove{MessageID: "m3"}))
	send(t, f, cmd(t, "p1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1", Decision: event.ReplyDecisionAllowOnce}))
	got := strings.Join(kinds(t, f), " ")
	want := "session.started worktree.added message.user turn.started status:working permission.requested " +
		"status:approval message.queued message.queued message.dequeued permission.resolved status:working " +
		"assistant.text turn.ended status:done message.dequeued message.user turn.started status:working " +
		"permission.requested status:approval"
	if got != want {
		t.Errorf("log:\n got %s\nwant %s", got, want)
	}
}

func TestQuestionPlanInterruptAndStop(t *testing.T) {
	f := newSession(t)
	f.Script = func(text string) []event.EventDraft {
		switch text {
		case "ask":
			return []event.EventDraft{draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1"})}
		case "plan":
			return []event.EventDraft{draft(t, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "# p"})}
		}
		return []event.EventDraft{draft(t, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p9"})}
	}
	msg := func(id, text string) {
		send(t, f, cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
			Origin: event.MessageOriginUser}))
	}
	msg("a", "ask")
	send(t, f, cmd(t, "qa", event.CmdQuestionReply, event.QuestionReply{RequestID: "q1", Text: "yes"}))
	msg("b", "plan")
	send(t, f, cmd(t, "pa", event.CmdPlanReply, event.PlanReply{RequestID: "pl1", Decision: event.PlanReplyDecisionApproved}))
	msg("c", "x")
	send(t, f, cmd(t, "int", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	msg("d", "x")
	if err := f.StopSession(context.Background(), sid, true); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(kinds(t, f), " ")
	for _, want := range []string{
		"question.asked status:question question.resolved status:working turn.ended status:done",
		"plan.proposed status:plan plan.resolved status:working turn.ended",
		"permission.requested status:approval permission.resolved turn.ended status:done",
		"permission.resolved turn.ended status:failed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	st, _ := f.Session(context.Background(), sid)
	if st.Unit != flowdproto.UnitInactive || st.Worktrees != nil || st.Status != event.SessionStatusFailed {
		t.Errorf("after stop: %+v", st)
	}
	st, _ = f.EnsureSession(context.Background(), flowdproto.SessionSpec{ID: sid})
	if st.Unit != flowdproto.UnitActive || !strings.HasSuffix(strings.Join(kinds(t, f), " "), "session.resumed") {
		t.Errorf("resume: %+v", st)
	}
}

// A plain stop leaves a turn's open plan open: the turn ends, the status stays plan, and the reply, with no turn
// open, resolves it and starts a turn of origin plan_reply. A turn that starts first expires it, an archive too, and
// a reply to a plan not open is not pending.
func TestPlanSurvivesAPlainStop(t *testing.T) {
	ctx := context.Background()
	plan := func(t *testing.T) *Fake {
		t.Helper()
		f := newSession(t)
		f.Script = func(text string) []event.EventDraft {
			if text != "plan" {
				return nil
			}
			return []event.EventDraft{draft(t, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "# p"})}
		}
		send(t, f, cmd(t, "a", event.CmdMessageSend, event.MessageSend{MessageID: "a", Text: "plan",
			Origin: event.MessageOriginUser}))
		return f
	}
	stopped := func(t *testing.T) *Fake {
		t.Helper()
		f := plan(t)
		if err := f.StopSession(ctx, sid, false); err != nil {
			t.Fatal(err)
		}
		if st, _ := f.Session(ctx, sid); st.Unit != flowdproto.UnitInactive || st.Status != event.SessionStatusPlan {
			t.Fatalf("after the stop: %+v", st)
		}
		if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: sid, ResumeReason: event.ResumeReasonCommand}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	const open = "plan.proposed status:plan turn.ended session.resumed"
	ends := func(t *testing.T, f *Fake, want string) {
		t.Helper()
		if got := strings.Join(kinds(t, f), " "); !strings.HasSuffix(got, want) {
			t.Errorf("log:\n got %s\nwant it to end in %s", got, want)
		}
	}
	reply := event.PlanReply{RequestID: "pl1", Decision: event.PlanReplyDecisionApproved}
	t.Run("approve", func(t *testing.T) {
		f := stopped(t)
		ends(t, f, open)
		send(t, f, cmd(t, "r", event.CmdPlanReply, reply))
		ends(t, f, open+" plan.resolved message.user turn.started status:working turn.ended status:done")
		var msg event.UserMessage
		var resolved event.PlanResolved
		for e, err := range f.Events(ctx, sid, 0) {
			if err != nil || e.Kind == event.KindStreamCaughtUp {
				break
			}
			switch e.Kind {
			case event.KindMessageUser:
				_ = json.Unmarshal(e.Data, &msg)
			case event.KindPlanResolved:
				_ = json.Unmarshal(e.Data, &resolved)
			}
		}
		if msg.Origin != event.MessageOriginPlanReply || msg.Text != PlanReplyText ||
			resolved.Decision != event.PlanDecisionApproved || resolved.Mode != event.PermissionModeAuto {
			t.Errorf("message %+v, resolved %+v", msg, resolved)
		}
	})
	t.Run("reply to another plan", func(t *testing.T) {
		f := stopped(t)
		_, err := f.Command(ctx, cmd(t, "r", event.CmdPlanReply, event.PlanReply{RequestID: "other",
			Decision: event.PlanReplyDecisionApproved}))
		if !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply to a plan not open: %v", err)
		}
		ends(t, f, open)
	})
	t.Run("a message first", func(t *testing.T) {
		f := stopped(t)
		send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginUser}))
		ends(t, f, open+" message.user plan.resolved turn.started status:working turn.ended status:done")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdPlanReply, reply)); !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply after the plan expired: %v", err)
		}
	})
	t.Run("archive", func(t *testing.T) {
		f := stopped(t)
		if err := f.StopSession(ctx, sid, true); err != nil {
			t.Fatal(err)
		}
		ends(t, f, open+" plan.resolved status:done")
	})
	t.Run("archive with no host running", func(t *testing.T) {
		f := plan(t)
		if err := f.StopSession(ctx, sid, false); err != nil {
			t.Fatal(err)
		}
		if err := f.StopSession(ctx, sid, true); err != nil {
			t.Fatal(err)
		}
		ends(t, f, "plan.proposed status:plan turn.ended") // nobody was there to write
	})
	t.Run("another session's message and a report wait behind it", func(t *testing.T) {
		f := stopped(t)
		r := send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginPeerSession, FromSession: "other", WhenBusy: event.WhenBusyInterrupt}))
		if !r.Queued {
			t.Error("the peer's message is not queued")
		}
		send(t, f, cmd(t, "c", event.CmdChildReport, event.ChildReport{Session: "kid", Title: "k",
			Outcome: event.ReportOutcomeDone, Summary: "s"}))
		ends(t, f, open+" message.queued message.queued")
		if st, _ := f.Session(ctx, sid); st.Status != event.SessionStatusPlan || st.Busy {
			t.Errorf("state %+v, want plan and no turn", st)
		}
		send(t, f, cmd(t, "r", event.CmdPlanReply, reply))
		ends(t, f, open+" message.queued message.queued plan.resolved message.user turn.started status:working "+
			"turn.ended status:done message.dequeued message.user turn.started status:working turn.ended status:done "+
			"message.dequeued message.user child.reported turn.started status:working turn.ended status:done")
	})
	t.Run("the owner's message behind a queued one", func(t *testing.T) {
		f := stopped(t)
		send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginParentSession}))
		send(t, f, cmd(t, "c", event.CmdMessageSend, event.MessageSend{MessageID: "c", Text: "y",
			Origin: event.MessageOriginUser}))
		ends(t, f, open+" message.queued message.queued plan.resolved message.dequeued message.user turn.started "+
			"status:working turn.ended status:done message.dequeued message.user turn.started status:working "+
			"turn.ended status:done")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdPlanReply, reply)); !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply after the plan expired: %v", err)
		}
	})
	t.Run("a lost reply was taken", func(t *testing.T) {
		f := stopped(t)
		f.LoseReply("r")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdPlanReply, reply)); !errors.Is(err, flowdproto.ErrUnavailable) {
			t.Fatalf("the lost reply: %v", err)
		}
		ends(t, f, open+" plan.resolved message.user turn.started status:working turn.ended status:done")
		if r := send(t, f, cmd(t, "r", event.CmdPlanReply, reply)); !r.Duplicate {
			t.Error("the retry is no duplicate")
		}
	})
	t.Run("archive of the open turn", func(t *testing.T) {
		f := plan(t)
		if err := f.StopSession(ctx, sid, true); err != nil {
			t.Fatal(err)
		}
		ends(t, f, "plan.proposed status:plan plan.resolved turn.ended status:failed")
	})
	t.Run("host.shutdown stop", func(t *testing.T) {
		f := plan(t)
		send(t, f, cmd(t, "s", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
		ends(t, f, "plan.proposed status:plan turn.ended")
	})
	t.Run("capped at plan", func(t *testing.T) {
		f := New()
		if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: sid, Name: "spec", Provider: event.ProviderClaude,
			Model: "m", Mode: event.PermissionModePlan, ModeCap: event.PermissionModePlan}); err != nil {
			t.Fatal(err)
		}
		f.Script = func(string) []event.EventDraft {
			return []event.EventDraft{draft(t, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "# p"})}
		}
		send(t, f, cmd(t, "a", event.CmdMessageSend, event.MessageSend{MessageID: "a", Text: "plan",
			Origin: event.MessageOriginUser}))
		// Queued behind the plan: the approval only resolves, and the queue moves again.
		send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "plan",
			Origin: event.MessageOriginUser}))
		send(t, f, cmd(t, "s", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
		send(t, f, cmd(t, "r", event.CmdPlanReply, reply))
		ends(t, f, "turn.ended plan.resolved status:done message.dequeued message.user turn.started status:working "+
			"plan.proposed status:plan")
		if st, _ := f.Session(ctx, sid); !st.Busy {
			t.Errorf("state %+v, want the queued message's turn open", st)
		}
	})
}

// A plain stop leaves a turn's open question open: the turn ends, the status stays question, and the reply, with no
// turn open, resolves it and starts a turn of origin question_reply (what the owner answered, named by the question
// and the option they chose, or the decline's line). A turn that starts first expires it, an archive too, and a
// reply to a question not open is not pending.
func TestQuestionSurvivesAPlainStop(t *testing.T) {
	ctx := context.Background()
	question := func(t *testing.T) *Fake {
		t.Helper()
		f := newSession(t)
		f.Script = func(text string) []event.EventDraft {
			if text != "ask" {
				return nil
			}
			return []event.EventDraft{draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1",
				Questions: []event.Question{{ID: "q0", Text: "Which one?", Options: []event.QuestionOption{
					{ID: "o1", Label: "Option A"}, {ID: "o2", Label: "Option B"}}}}})}
		}
		send(t, f, cmd(t, "a", event.CmdMessageSend, event.MessageSend{MessageID: "a", Text: "ask",
			Origin: event.MessageOriginUser}))
		return f
	}
	stopped := func(t *testing.T) *Fake {
		t.Helper()
		f := question(t)
		if err := f.StopSession(ctx, sid, false); err != nil {
			t.Fatal(err)
		}
		if st, _ := f.Session(ctx, sid); st.Unit != flowdproto.UnitInactive || st.Status != event.SessionStatusQuestion {
			t.Fatalf("after the stop: %+v", st)
		}
		if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: sid,
			ResumeReason: event.ResumeReasonCommand}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	const open = "question.asked status:question turn.ended session.resumed"
	ends := func(t *testing.T, f *Fake, want string) {
		t.Helper()
		if got := strings.Join(kinds(t, f), " "); !strings.HasSuffix(got, want) {
			t.Errorf("log:\n got %s\nwant it to end in %s", got, want)
		}
	}
	told := func(t *testing.T, f *Fake) (event.UserMessage, event.QuestionResolved) {
		t.Helper()
		var msg event.UserMessage
		var resolved event.QuestionResolved
		for e, err := range f.Events(ctx, sid, 0) {
			if err != nil || e.Kind == event.KindStreamCaughtUp {
				break
			}
			switch e.Kind {
			case event.KindMessageUser:
				_ = json.Unmarshal(e.Data, &msg)
			case event.KindQuestionResolved:
				_ = json.Unmarshal(e.Data, &resolved)
			}
		}
		return msg, resolved
	}
	answer := event.QuestionReply{RequestID: "q1", Answers: []event.Answer{{QuestionID: "q0",
		OptionIds: []string{"o2"}}}}
	t.Run("answer", func(t *testing.T) {
		f := stopped(t)
		ends(t, f, open)
		send(t, f, cmd(t, "r", event.CmdQuestionReply, answer))
		ends(t, f, open+" question.resolved message.user turn.started status:working turn.ended status:done")
		msg, resolved := told(t, f)
		if msg.Origin != event.MessageOriginQuestionReply ||
			msg.Text != "The owner answered your question.\nWhich one?: Option B" ||
			resolved.Outcome != event.QuestionOutcomeAnswered {
			t.Errorf("message %+v, resolved %+v", msg, resolved)
		}
	})
	t.Run("decline", func(t *testing.T) {
		f := stopped(t)
		send(t, f, cmd(t, "r", event.CmdQuestionReply, event.QuestionReply{RequestID: "q1", Declined: true}))
		ends(t, f, open+" question.resolved message.user turn.started status:working turn.ended status:done")
		msg, resolved := told(t, f)
		if msg.Origin != event.MessageOriginQuestionReply ||
			msg.Text != "The owner declined to answer your question. Go on with your best judgement." ||
			resolved.Outcome != event.QuestionOutcomeDeclined {
			t.Errorf("message %+v, resolved %+v", msg, resolved)
		}
	})
	t.Run("reply to another question", func(t *testing.T) {
		f := stopped(t)
		_, err := f.Command(ctx, cmd(t, "r", event.CmdQuestionReply, event.QuestionReply{RequestID: "other",
			Declined: true}))
		if !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply to a question not open: %v", err)
		}
		ends(t, f, open)
	})
	t.Run("a message first", func(t *testing.T) {
		f := stopped(t)
		send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginUser}))
		ends(t, f, open+" message.user question.resolved turn.started status:working turn.ended status:done")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdQuestionReply, answer)); !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply after the question expired: %v", err)
		}
	})
	t.Run("archive", func(t *testing.T) {
		f := stopped(t)
		if err := f.StopSession(ctx, sid, true); err != nil {
			t.Fatal(err)
		}
		ends(t, f, open+" question.resolved status:done")
	})
	t.Run("archive with no host running", func(t *testing.T) {
		f := question(t)
		if err := f.StopSession(ctx, sid, false); err != nil {
			t.Fatal(err)
		}
		if err := f.StopSession(ctx, sid, true); err != nil {
			t.Fatal(err)
		}
		ends(t, f, "question.asked status:question turn.ended") // nobody was there to write
	})
	t.Run("another session's message and a report wait behind it", func(t *testing.T) {
		f := stopped(t)
		r := send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginPeerSession, FromSession: "other", WhenBusy: event.WhenBusyInterrupt}))
		if !r.Queued {
			t.Error("the peer's message is not queued")
		}
		send(t, f, cmd(t, "c", event.CmdChildReport, event.ChildReport{Session: "kid", Title: "k",
			Outcome: event.ReportOutcomeDone, Summary: "s"}))
		ends(t, f, open+" message.queued message.queued")
		if st, _ := f.Session(ctx, sid); st.Status != event.SessionStatusQuestion || st.Busy {
			t.Errorf("state %+v, want question and no turn", st)
		}
		send(t, f, cmd(t, "r", event.CmdQuestionReply, answer))
		ends(t, f, open+" message.queued message.queued question.resolved message.user turn.started status:working "+
			"turn.ended status:done message.dequeued message.user turn.started status:working turn.ended status:done "+
			"message.dequeued message.user child.reported turn.started status:working turn.ended status:done")
	})
	t.Run("the owner's message behind a queued one", func(t *testing.T) {
		f := stopped(t)
		send(t, f, cmd(t, "b", event.CmdMessageSend, event.MessageSend{MessageID: "b", Text: "x",
			Origin: event.MessageOriginParentSession}))
		send(t, f, cmd(t, "c", event.CmdMessageSend, event.MessageSend{MessageID: "c", Text: "y",
			Origin: event.MessageOriginUser}))
		ends(t, f, open+" message.queued message.queued question.resolved message.dequeued message.user turn.started "+
			"status:working turn.ended status:done message.dequeued message.user turn.started status:working "+
			"turn.ended status:done")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdQuestionReply, answer)); !errors.Is(err, flowdproto.ErrNotPending) {
			t.Errorf("reply after the question expired: %v", err)
		}
	})
	t.Run("a lost reply was taken", func(t *testing.T) {
		f := stopped(t)
		f.LoseReply("r")
		if _, err := f.Command(ctx, cmd(t, "r", event.CmdQuestionReply, answer)); !errors.Is(err, flowdproto.ErrUnavailable) {
			t.Fatalf("the lost reply: %v", err)
		}
		ends(t, f, open+" question.resolved message.user turn.started status:working turn.ended status:done")
		if r := send(t, f, cmd(t, "r", event.CmdQuestionReply, answer)); !r.Duplicate {
			t.Error("the retry is no duplicate")
		}
	})
	t.Run("host.shutdown stop", func(t *testing.T) {
		f := question(t)
		send(t, f, cmd(t, "s", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
		ends(t, f, "question.asked status:question turn.ended")
	})
}

// DropSessionLog refuses while the archive is left incomplete; after the archive it removes the session.
func TestDropSessionLog(t *testing.T) {
	f := newSession(t)
	ctx := context.Background()
	f.SetCleanupFails(sid, true)
	if err := f.StopSession(ctx, sid, true); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("archive = %v, want ErrCleanupIncomplete", err)
	}
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("drop after an incomplete archive = %v, want ErrCleanupIncomplete", err)
	}
	f.SetCleanupFails(sid, false)
	if err := f.StopSession(ctx, sid, true); err != nil {
		t.Fatal(err)
	}
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Session(ctx, sid); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("session after the drop = %v, want ErrNotFound", err)
	}
}

// A report during a turn waits in the queue and is delivered at the turn's end.
func TestReportDuringATurn(t *testing.T) {
	f := newSession(t)
	f.Script = func(text string) []event.EventDraft {
		if text != "go" {
			return nil
		}
		return []event.EventDraft{draft(t, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1"})}
	}
	send(t, f, cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go",
		Origin: event.MessageOriginUser}))
	r := send(t, f, cmd(t, "r1", event.CmdChildReport, event.ChildReport{Session: "c1", Outcome: event.ReportOutcomeDone,
		Summary: "all green", Title: "fix it"}))
	if !r.Queued {
		t.Error("a report during a turn is not reported queued")
	}
	send(t, f, cmd(t, "p1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1",
		Decision: event.ReplyDecisionAllowOnce}))
	got := strings.Join(kinds(t, f), " ")
	want := "session.started worktree.added message.user turn.started status:working permission.requested " +
		"status:approval message.queued permission.resolved status:working turn.ended status:done " +
		"message.dequeued message.user child.reported turn.started status:working turn.ended status:done"
	if got != want {
		t.Errorf("log:\n got %s\nwant %s", got, want)
	}
}

// The demo recording replays as a turn that waits for the permission, then finishes as recorded.
func TestReplayDemo(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contract", "fixtures", "demo.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var rec []event.Event
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		e, err := event.ParseLine([]byte(line + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		rec = append(rec, e)
	}
	f := newSession(t)
	f.Script = Replay(rec)
	send(t, f, cmd(t, "m", event.CmdMessageSend, event.MessageSend{MessageID: "m", Text: "go", Origin: event.MessageOriginUser}))
	if st, _ := f.Session(context.Background(), sid); st.Status != event.SessionStatusApproval {
		t.Fatalf("status before the reply = %s", st.Status)
	}
	send(t, f, cmd(t, "p", event.CmdPermissionReply, event.PermissionReply{RequestID: "perm-d1", Decision: event.ReplyDecisionAllowOnce}))
	got := strings.Join(kinds(t, f), " ")
	if !strings.HasSuffix(got, "permission.resolved status:working tool.started gate.queued gate.started tool.finished "+
		"assistant.text files.changed turn.ended status:done") {
		t.Errorf("demo log: %s", got)
	}
}

func TestJobs(t *testing.T) {
	ctx := context.Background()
	f := New()
	st, err := f.StartJob(ctx, flowdproto.JobSpec{ID: "j1", Kind: flowdproto.JobConfigSync, Repo: "dev/agent-config"})
	if err != nil || !st.Done || st.Commit == "" || st.Lines != 1 {
		t.Errorf("config sync = %+v, %v", st, err)
	}
	f.JobScript = func(flowdproto.JobSpec) ([]string, int) { return []string{"go mod download", "failed"}, 2 }
	f.SetSetupBlob("dev/ship", "0123456789abcdef0123456789abcdef01234567")
	j2 := layout.SetupJobID("p", "ship", "0123456789ab", 0)
	_, _ = f.StartJob(ctx, flowdproto.JobSpec{ID: j2, Kind: flowdproto.JobSetup, Repo: "dev/ship"})
	if st, _ := f.Job(ctx, j2); st.ExitCode != 2 || st.Kind != flowdproto.JobSetup {
		t.Errorf("job = %+v", st)
	}
	lines, err := f.JobLog(ctx, j2, 1)
	if err != nil || len(lines) != 1 || lines[0].N != 2 || lines[0].Text != "failed" {
		t.Errorf("log after 1 = %+v, %v", lines, err)
	}
	f.JobScript = New().JobScript
	cleanup := flowdproto.JobSpec{ID: layout.CleanupJobID("demo-abc123", 1), Kind: flowdproto.JobProjectCleanup,
		ProjectDir: "demo-abc123", SessionIDs: []string{"s1", "s2"}}
	if st, err := f.StartJob(ctx, cleanup); err != nil || !st.Done || st.ExitCode != 0 {
		t.Errorf("cleanup = %+v, %v", st, err)
	}
	cleanup.ProjectDir = "other-abc123"
	cleanup.ID = layout.CleanupJobID("demo-abc123", 2)
	if _, err := f.StartJob(ctx, cleanup); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("a cleanup of another project dir: %v", err)
	}
}

func TestEventsFollowsAndStops(t *testing.T) {
	f := newSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan event.Event, 16)
	go func() {
		for e, err := range f.Events(ctx, sid, 2) {
			if err != nil {
				return
			}
			got <- e
		}
		close(got)
	}()
	// Nothing after seq 2 yet: the stream says so before it waits.
	select {
	case e := <-got:
		if e.Kind != event.KindStreamCaughtUp {
			t.Errorf("first event = %+v, want stream.caught_up", e)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no caught up")
	}
	send(t, f, cmd(t, "s", event.CmdSettingsSet, event.SettingsSet{Model: "x"}))
	select {
	case e := <-got:
		if e.Seq != 3 || e.Kind != event.KindSessionSettings {
			t.Errorf("first followed event = %+v", e)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no live event")
	}
	cancel()
	for range got {
	}
}

func TestControl(t *testing.T) {
	f := New()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	reply := make(chan flowdproto.ControlReply, 1)
	go func() {
		r, err := f.Request(ctx, flowdproto.ControlRequest{ID: "c1", Session: sid, Kind: flowdproto.ControlChildList})
		if err == nil {
			reply <- r
		}
	}()
	for r, err := range f.Control(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		if r.ID != "c1" {
			t.Fatalf("control request = %+v", r)
		}
		_ = f.ReplyControl(ctx, flowdproto.ControlReply{ID: "c1", Data: json.RawMessage(`[]`)})
		break
	}
	if r := <-reply; string(r.Data) != "[]" || r.Error != "" {
		t.Errorf("reply = %+v", r)
	}
}

func TestSandboxWideCalls(t *testing.T) {
	ctx := context.Background()
	f := newSession(t)
	f.SetClaudeSignedIn(true)
	_ = f.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: "dev"})
	_ = f.PutEnv(ctx, flowdproto.Env{Revision: 1, GitName: "old"})
	if f.Env().GitName != "dev" {
		t.Errorf("env = %+v, want revision 2 kept", f.Env())
	}
	if r, _ := f.EnsureRepo(ctx, flowdproto.RepoSpec{Repo: "dev/loom"}); r.Path != "/srv/flow-work/work/loom" {
		t.Errorf("repo = %+v", r)
	}
	h, _ := f.Hello(ctx)
	if !flowdproto.Compatible(h) || !h.ClaudeSignedIn || h.EnvRevision != 2 {
		t.Errorf("hello = %+v", h)
	}
	rec := httptest.NewRecorder()
	f.Port(5173).ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Body.String() != "preview of port 5173" {
		t.Errorf("port page = %q", rec.Body.String())
	}
	files := f.Files("s1")
	f.SetFiles("s1", map[string]string{"repo/index.html": "<p>mock</p>"})
	rec = httptest.NewRecorder()
	files.ServeHTTP(rec, httptest.NewRequest("GET", "/repo/index.html", nil))
	if b, _ := io.ReadAll(rec.Body); string(b) != "<p>mock</p>" {
		t.Errorf("file served %q", b)
	}
}

func TestJournal(t *testing.T) {
	f := New()
	ctx := context.Background()
	f.SetJournal("session:s1", []string{"a", "b", "c"})
	if got, _ := f.Journal(ctx, flowdproto.JournalQuery{Unit: "session:s1", Lines: 2}); strings.Join(got, ",") != "b,c" {
		t.Errorf("newest 2 = %q", got)
	}
	if got, err := f.Journal(ctx, flowdproto.JournalQuery{Unit: "flowd"}); err != nil || len(got) != 0 {
		t.Errorf("unset unit = %q, %v", got, err)
	}
	if _, err := f.Journal(ctx, flowdproto.JournalQuery{Unit: "session:../x"}); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("bad unit: %v, want ErrInvalid", err)
	}
}

func TestInjectedCommands(t *testing.T) {
	f := newSession(t)
	for i, c := range []event.Command{
		cmd(t, "1", event.CmdSettingsSet, event.SettingsSet{Mode: event.PermissionModeAuto}),
		cmd(t, "2", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "t1", Position: 2}),
		cmd(t, "3", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", WaitedMs: 5}),
		cmd(t, "5", event.CmdChildStart, event.ChildStart{Session: "c1", Title: "t", Mode: event.PermissionModeAuto}),
		cmd(t, "6", event.CmdChildReport, event.ChildReport{Session: "c1", Outcome: event.ReportOutcomeDone}),
		cmd(t, "7", event.CmdReportSent, event.ReportSent{ParentSession: "p", Outcome: event.ReportOutcomeDone}),
		cmd(t, "8", event.CmdWorktreeAdd, event.WorktreeAdd{Repo: "dev/loom", Branch: "b", Path: "/p", BaseRef: "origin/master"}),
		cmd(t, "9", event.CmdPullRequestsSet, event.PullRequestsSet{Items: []event.PullRequestItem{{Repo: "dev/loom", Order: 1, State: event.PullRequestStateOpen}}}),
	} {
		if r := send(t, f, c); r.Duplicate || r.ID != c.ID {
			t.Errorf("command %d: %+v", i, r)
		}
	}
	got := kinds(t, f)
	for _, k := range []string{"session.settings", "gate.started", "child.reported", "session.reported", "pull_requests.updated"} {
		if !slices.Contains(got, k) {
			t.Errorf("no %s in %v", k, got)
		}
	}
	if _, err := f.Command(context.Background(), event.Command{V: 1, ID: "x", Session: sid, Kind: "nope"}); err == nil {
		t.Error("an unknown command kind was accepted")
	}
}
