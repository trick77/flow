package flowdfake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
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
	send(t, f, cmd(t, "wrong", event.CmdPermissionReply, event.PermissionReply{RequestID: "nope", Decision: event.ReplyDecisionDeny}))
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
	msg := func(id, text string, busy event.WhenBusy) {
		send(t, f, cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
			Origin: event.MessageOriginUser, WhenBusy: busy}))
	}
	msg("a", "ask", "")
	send(t, f, cmd(t, "qa", event.CmdQuestionReply, event.QuestionReply{RequestID: "q1", Text: "yes"}))
	msg("b", "plan", "")
	send(t, f, cmd(t, "pa", event.CmdPlanReply, event.PlanReply{RequestID: "pl1", Decision: event.PlanReplyDecisionApproved}))
	msg("c", "ask", "")
	send(t, f, cmd(t, "int", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	msg("d", "plan", "")
	msg("e", "x", event.WhenBusyInterrupt)
	msg("f", "ask", "")
	send(t, f, cmd(t, "now", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "f"}))
	send(t, f, cmd(t, "now2", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "missing"}))
	send(t, f, cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
	msg("g", "x", "")
	if err := f.StopSession(context.Background(), sid, true); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(kinds(t, f), " ")
	for _, want := range []string{
		"question.asked status:question question.resolved status:working turn.ended status:done",
		"plan.proposed status:plan plan.resolved status:working turn.ended",
		"question.asked status:question question.resolved turn.ended status:done",
		"plan.proposed status:plan plan.resolved turn.ended status:done message.user",
		"permission.requested status:approval message.queued permission.resolved turn.ended status:done message.dequeued message.user",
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

// A declined reply resolves the question as declined and the turn goes on.
func TestQuestionDeclined(t *testing.T) {
	f := newSession(t)
	f.Script = func(string) []event.EventDraft {
		return []event.EventDraft{draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1"})}
	}
	send(t, f, cmd(t, "a", event.CmdMessageSend, event.MessageSend{MessageID: "a", Text: "ask",
		Origin: event.MessageOriginUser}))
	send(t, f, cmd(t, "qd", event.CmdQuestionReply, event.QuestionReply{RequestID: "q1", Declined: true}))
	got := strings.Join(kinds(t, f), " ")
	if want := "question.asked status:question question.resolved status:working turn.ended status:done"; !strings.Contains(got, want) {
		t.Errorf("log lacks %q:\n%s", want, got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, _ := f.Session(ctx, sid)
	var resolved *event.QuestionResolved
	for e, err := range f.Events(ctx, sid, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind == event.KindQuestionResolved {
			p, _ := e.Payload()
			resolved = p.(*event.QuestionResolved)
		}
		if e.Seq == st.LastSeq {
			break
		}
	}
	if resolved == nil || resolved.Outcome != event.QuestionOutcomeDeclined || len(resolved.Answers) != 0 ||
		resolved.Text != "" {
		t.Errorf("question.resolved %+v, want declined", resolved)
	}
}

// An archive whose cleanup fails stops the host and keeps the worktrees; once it works again, they go.
func TestArchiveCleanupFails(t *testing.T) {
	f := newSession(t)
	ctx := context.Background()
	f.SetCleanupFails(sid, true)
	if err := f.StopSession(ctx, sid, true); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("archive = %v, want ErrCleanupIncomplete", err)
	}
	if st, _ := f.Session(ctx, sid); st.Unit != flowdproto.UnitInactive || len(st.Worktrees) != 1 {
		t.Errorf("after the failed archive: %+v", st)
	}
	f.SetCleanupFails(sid, false)
	if err := f.StopSession(ctx, sid, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Session(ctx, sid); len(st.Worktrees) != 0 {
		t.Errorf("worktrees kept: %+v", st.Worktrees)
	}
}

// A host names the release it started from: flowd's at its start, another one set for a host an earlier flowd
// started, none once stopped, flowd's again after the next start.
func TestHostRelease(t *testing.T) {
	f := New()
	f.SetRelease("r1")
	ctx := context.Background()
	spec := flowdproto.SessionSpec{ID: sid, Name: "flaky", Provider: event.ProviderClaude}
	release := func() string {
		t.Helper()
		st, err := f.Session(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		return st.Release
	}
	if _, err := f.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if r := release(); r != "r1" {
		t.Errorf("started: %q", r)
	}
	f.SetRelease("r2")
	if r := release(); r != "r1" {
		t.Errorf("running across an upgrade: %q", r)
	}
	f.SetHostRelease(sid, "r0")
	if r := release(); r != "r0" {
		t.Errorf("set: %q", r)
	}
	f.SetHostRelease("unknown", "r0") // left alone
	f.SetUserRuns("unknown", 1)
	f.SetUserRuns(sid, 2)
	if st, _ := f.Session(ctx, sid); st.UserRuns != 2 {
		t.Errorf("user runs %d", st.UserRuns)
	}
	if err := f.StopSession(ctx, sid, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Session(ctx, sid); st.Release != "" || st.UserRuns != 0 {
		t.Errorf("stopped: %+v", st)
	}
	if _, err := f.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if r := release(); r != "r2" {
		t.Errorf("restarted: %q", r)
	}
}

// DropSessionLog refuses while the host runs, after a stop without remove (the claim is still held) and while the
// archive is left incomplete; after the archive it removes the session, which then answers ErrNotFound, as does a
// repeat and a session never known. Every call is recorded.
func TestDropSessionLog(t *testing.T) {
	f := newSession(t)
	ctx := context.Background()
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("drop with the host running = %v, want ErrCleanupIncomplete", err)
	}
	if err := f.StopSession(ctx, sid, false); err != nil {
		t.Fatal(err)
	}
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("drop after a stop without remove = %v, want ErrCleanupIncomplete", err)
	}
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
	if _, err := f.Session(ctx, sid); err != nil {
		t.Fatalf("session after the archive: %v", err)
	}
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Session(ctx, sid); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("session after the drop = %v, want ErrNotFound", err)
	}
	if err := f.DropSessionLog(ctx, sid, flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("repeat = %v, want ErrNotFound", err)
	}
	if err := f.DropSessionLog(ctx, "never-known", flowdproto.SessionHistory{}); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session = %v, want ErrNotFound", err)
	}
	if got := f.SessionLogDrops(); len(got) != 6 {
		t.Errorf("recorded drops: %v", got)
	}
}

// A stop of the background work leaves the open turn running, as the host does; a plain stop then ends it.
func TestBackgroundStopLeavesTheTurn(t *testing.T) {
	f := newSession(t)
	f.Script = func(string) []event.EventDraft {
		return []event.EventDraft{draft(t, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1"})}
	}
	send(t, f, cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "x",
		Origin: event.MessageOriginUser}))
	send(t, f, cmd(t, "bg", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true}))
	if got := strings.Join(kinds(t, f), " "); strings.Contains(got, "turn.ended") {
		t.Fatalf("a background stop ended the turn:\n%s", got)
	}
	send(t, f, cmd(t, "int", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	if got := strings.Join(kinds(t, f), " "); !strings.HasSuffix(got, "turn.ended status:done") {
		t.Errorf("the plain stop did not end the turn:\n%s", got)
	}
}

func TestInjectedCommands(t *testing.T) {
	f := newSession(t)
	for i, c := range []event.Command{
		cmd(t, "1", event.CmdSettingsSet, event.SettingsSet{Mode: event.PermissionModeAuto}),
		cmd(t, "2", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "t1", Position: 2}),
		cmd(t, "3", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", WaitedMs: 5}),
		cmd(t, "4", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "t2", Position: 1}),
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
	got := strings.Join(kinds(t, f), " ")
	// Outside a turn a held call leaves the status alone, as the host does.
	want := "session.started worktree.added session.settings gate.queued gate.started gate.queued child.started " +
		"message.user child.reported turn.started status:working assistant.text turn.ended status:done " +
		"session.reported worktree.added pull_requests.updated"
	if got != want {
		t.Errorf("log:\n got %s\nwant %s", got, want)
	}
	if _, err := f.Command(context.Background(), event.Command{V: 1, ID: "x", Session: sid, Kind: "nope"}); err == nil {
		t.Error("an unknown command kind was accepted")
	}
	if _, err := f.Command(context.Background(), event.Command{ID: "x", Session: "missing"}); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("command to a missing session: %v", err)
	}
}

// A report during a turn waits in the queue, refuses removal and send-now, and is delivered at the turn's end
// together with the report behind it: each dequeued, then one turn whose message comes before the cards.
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
	send(t, f, cmd(t, "r2", event.CmdChildReport, event.ChildReport{Session: "c2", Outcome: event.ReportOutcomeNeedsUser,
		Title: "ask"}))
	for _, c := range []event.Command{
		cmd(t, "x1", event.CmdMessageRemove, event.MessageRemove{MessageID: "r1"}),
		cmd(t, "x2", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "r1"}),
	} {
		if _, err := f.Command(context.Background(), c); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%s on a report: %v", c.Kind, err)
		}
	}
	if r := send(t, f, cmd(t, "r1", event.CmdChildReport, event.ChildReport{Session: "c1"})); !r.Duplicate || !r.Queued {
		t.Errorf("repeated report: %+v", r)
	}
	send(t, f, cmd(t, "p1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1",
		Decision: event.ReplyDecisionAllowOnce}))
	got := strings.Join(kinds(t, f), " ")
	want := "session.started worktree.added message.user turn.started status:working permission.requested " +
		"status:approval message.queued message.queued permission.resolved status:working turn.ended status:done " +
		"message.dequeued message.dequeued message.user child.reported child.reported turn.started status:working " +
		"turn.ended status:done"
	if got != want {
		t.Errorf("log:\n got %s\nwant %s", got, want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for e, err := range f.Events(ctx, sid, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind != event.KindMessageUser {
			continue
		}
		p, _ := e.Payload()
		if u := p.(*event.UserMessage); u.Origin == event.MessageOriginChildReport {
			if u.MessageID != "r1" || u.FromSession != "" || u.Text != "\"fix it\" (done)\nall green\n\n\"ask\" (needs_user)" {
				t.Errorf("report turn %+v", u)
			}
			break
		}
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

	// As the host: a call held while the request is open puts the turn back to queued once it is answered, and to
	// working once that call finished.
	f = newSession(t)
	f.Script = Replay(rec)
	send(t, f, cmd(t, "m", event.CmdMessageSend, event.MessageSend{MessageID: "m", Text: "go", Origin: event.MessageOriginUser}))
	send(t, f, cmd(t, "g", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "toolu_d6",
		Position: 1}))
	send(t, f, cmd(t, "p", event.CmdPermissionReply, event.PermissionReply{RequestID: "perm-d1", Decision: event.ReplyDecisionAllowOnce}))
	got = strings.Join(kinds(t, f), " ")
	if !strings.HasSuffix(got, "status:approval gate.queued permission.resolved status:queued tool.started gate.queued "+
		"gate.started tool.finished status:working assistant.text files.changed turn.ended status:done") {
		t.Errorf("demo log with a call held: %s", got)
	}
}

func TestReplayAndEcho(t *testing.T) {
	f := newSession(t)
	rec := []event.Event{
		{Kind: event.KindTurnStarted},
		{Kind: event.KindAssistantText, Data: json.RawMessage(`{"blockId":"b","text":"hi"}`)},
		{Kind: event.KindTurnEnded},
	}
	f.Script = Replay(rec)
	send(t, f, cmd(t, "m", event.CmdMessageSend, event.MessageSend{MessageID: "m", Text: "x", Origin: event.MessageOriginUser}))
	if got := strings.Join(kinds(t, f), " "); !strings.Contains(got, "turn.started status:working assistant.text turn.ended") {
		t.Errorf("replay log: %s", got)
	}
	if d := Echo("hi"); len(d) != 1 || d[0].Kind != event.KindAssistantText {
		t.Errorf("Echo = %+v", d)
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
	if _, err := f.StartJob(ctx, flowdproto.JobSpec{ID: "j2", Kind: flowdproto.JobSetup, Repo: "dev/ship"}); !errors.Is(err,
		flowdproto.ErrInvalid) {
		t.Errorf("a setup job without a script: %v", err)
	}
	f.SetSetupBlob("dev/ship", "0123456789abcdef0123456789abcdef01234567")
	if _, err := f.StartJob(ctx, flowdproto.JobSpec{ID: layout.SetupJobID("p", "ship", "fedcba987654", 0),
		Kind: flowdproto.JobSetup, Repo: "dev/ship"}); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("a setup job of another script: %v", err)
	}
	j2 := layout.SetupJobID("p", "ship", "0123456789ab", 0)
	_, _ = f.StartJob(ctx, flowdproto.JobSpec{ID: j2, Kind: flowdproto.JobSetup, Repo: "dev/ship"})
	if again, _ := f.StartJob(ctx, flowdproto.JobSpec{ID: j2}); again.ExitCode != 2 || again.Commit != "" {
		t.Errorf("a repeated start = %+v, want the first job", again)
	}
	if st, _ := f.Job(ctx, j2); st.ExitCode != 2 || st.Kind != flowdproto.JobSetup {
		t.Errorf("job = %+v", st)
	}
	lines, err := f.JobLog(ctx, j2, 1)
	if err != nil || len(lines) != 1 || lines[0].N != 2 || lines[0].Text != "failed" {
		t.Errorf("log after 1 = %+v, %v", lines, err)
	}
	if _, err := f.Job(ctx, "x"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("missing job: %v", err)
	}
	if _, err := f.JobLog(ctx, "x", 0); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("missing job log: %v", err)
	}
	f.JobScript = New().JobScript
	if _, err := f.StartJob(ctx, flowdproto.JobSpec{ID: layout.CleanupJobID("demo-abc123", 1),
		Kind: flowdproto.JobProjectCleanup, ProjectDir: "other-abc123"}); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("a cleanup of another project dir: %v", err)
	}
	cleanup := flowdproto.JobSpec{ID: layout.CleanupJobID("demo-abc123", 1), Kind: flowdproto.JobProjectCleanup,
		ProjectDir: "demo-abc123", SessionIDs: []string{"s1", "s2"}}
	if st, err := f.StartJob(ctx, cleanup); err != nil || !st.Done || st.ExitCode != 0 ||
		st.Kind != flowdproto.JobProjectCleanup {
		t.Errorf("cleanup = %+v, %v", st, err)
	}
	specs := f.JobSpecs()
	if last := specs[len(specs)-1]; last.ID != cleanup.ID || strings.Join(last.SessionIDs, ",") != "s1,s2" {
		t.Errorf("recorded spec %+v", last)
	}
	rec := layout.CleanupRecord("removal-1")
	for _, bad := range []flowdproto.JobSpec{
		{ID: layout.RepoCleanupJobID("demo-abc123", "toolkit", rec, 1), Kind: flowdproto.JobRepoCleanup,
			ProjectDir: "demo-abc123", Repo: "dev/ship"},
		{ID: layout.RepoCleanupJobID("demo-abc123", "ship", rec, 1), Kind: flowdproto.JobRepoCleanup,
			ProjectDir: "other-abc123", Repo: "dev/ship"},
		{ID: layout.CleanupJobID("demo-abc123", 2), Kind: flowdproto.JobRepoCleanup, ProjectDir: "demo-abc123",
			Repo: "dev/ship"},
		{ID: layout.RepoCleanupJobID("demo-abc123", "ship", rec, 1), Kind: flowdproto.JobRepoCleanup,
			ProjectDir: "demo-abc123", Repo: "ship"},
	} {
		if _, err := f.StartJob(ctx, bad); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("repository cleanup %+v: %v", bad, err)
		}
	}
	repoCleanup := flowdproto.JobSpec{ID: layout.RepoCleanupJobID("demo-abc123", "ship", rec, 1),
		Kind: flowdproto.JobRepoCleanup, ProjectDir: "demo-abc123", Repo: "dev/Ship", SessionIDs: []string{"s3"}}
	if st, err := f.StartJob(ctx, repoCleanup); err != nil || !st.Done || st.ExitCode != 0 ||
		st.Kind != flowdproto.JobRepoCleanup {
		t.Errorf("repository cleanup = %+v, %v", st, err)
	}
	specs = f.JobSpecs()
	if last := specs[len(specs)-1]; last.ID != repoCleanup.ID || last.Repo != "dev/Ship" ||
		strings.Join(last.SessionIDs, ",") != "s3" {
		t.Errorf("recorded spec %+v", last)
	}
	// A later removal of the same repository is a job of its own, not the earlier one reported.
	later := repoCleanup
	later.ID = layout.RepoCleanupJobID("demo-abc123", "ship", layout.CleanupRecord("removal-2"), 1)
	if _, err := f.StartJob(ctx, later); err != nil {
		t.Fatal(err)
	}
	if specs = f.JobSpecs(); specs[len(specs)-1].ID != later.ID {
		t.Errorf("a later removal was not started: %+v", specs[len(specs)-1])
	}
}

func TestJournal(t *testing.T) {
	f := New()
	ctx := context.Background()
	f.SetJournal("session:s1", []string{"a", "b", "c"})
	got, err := f.Journal(ctx, flowdproto.JournalQuery{Unit: "session:s1"})
	if err != nil || strings.Join(got, ",") != "a,b,c" {
		t.Errorf("journal = %q, %v", got, err)
	}
	if got, _ := f.Journal(ctx, flowdproto.JournalQuery{Unit: "session:s1", Lines: 2}); strings.Join(got, ",") != "b,c" {
		t.Errorf("newest 2 = %q", got)
	}
	if got, err := f.Journal(ctx, flowdproto.JournalQuery{Unit: "flowd"}); err != nil || len(got) != 0 {
		t.Errorf("unset unit = %q, %v", got, err)
	}
	for _, u := range []string{"sshd", "session:../x", ""} {
		if _, err := f.Journal(ctx, flowdproto.JournalQuery{Unit: u}); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("unit %q: %v, want ErrInvalid", u, err)
		}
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
		p, _ := e.Payload()
		if c, ok := p.(*event.StreamCaughtUp); e.Kind != event.KindStreamCaughtUp || !ok || c.Seq != 2 || e.Seq != 0 {
			t.Errorf("first event = %+v, want stream.caught_up at 2", e)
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
	for _, err := range f.Events(context.Background(), "missing", 0) {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("events of a missing session: %v", err)
		}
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
		if r.ID != "c1" || r.Created.IsZero() {
			t.Fatalf("control request = %+v", r)
		}
		_ = f.ReplyControl(ctx, flowdproto.ControlReply{ID: "c1", Data: json.RawMessage(`[]`)})
		_ = f.ReplyControl(ctx, flowdproto.ControlReply{ID: "c1", Error: "ignored"})
		break
	}
	if r := <-reply; string(r.Data) != "[]" || r.Error != "" {
		t.Errorf("reply = %+v", r)
	}
	short, stop := context.WithCancel(context.Background())
	stop()
	if _, err := f.Request(short, flowdproto.ControlRequest{ID: "c2"}); !errors.Is(err, context.Canceled) {
		t.Errorf("request with a dead context: %v", err)
	}
	for range f.Control(short) {
		t.Error("control yielded after its context ended")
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
	if _, err := f.EnsureTerminal(ctx, flowdproto.TerminalSpec{ID: "t1", Dir: "/home/flow"}); err != nil {
		t.Fatal(err)
	}
	h, _ := f.Hello(ctx)
	if !flowdproto.Compatible(h) || !h.ClaudeSignedIn || h.EnvRevision != 2 {
		t.Errorf("hello = %+v", h)
	}
	if ss, ts := f.SessionStates(), f.TerminalStates(); len(ss) != 1 || len(ts) != 1 {
		t.Errorf("sessions = %+v, terminals = %+v", ss, ts)
	}
	f.SetDiff(sid, "dev/loom", apitypes.Diff{Repo: "dev/loom"})
	if d, err := f.Diff(ctx, sid, "dev/loom"); err != nil || d.Repo != "dev/loom" {
		t.Errorf("diff = %+v, %v", d, err)
	}
	for name, err := range map[string]error{
		"diff":      func() error { _, err := f.Diff(ctx, sid, "x"); return err }(),
		"session":   func() error { _, err := f.Session(ctx, "x"); return err }(),
		"stop":      f.StopSession(ctx, "x", false),
		"attach":    func() error { _, err := f.AttachTerminal(ctx, "x", flowdproto.TerminalSize{}); return err }(),
		"terminals": nil,
	} {
		if name != "terminals" && !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("%s of a missing target: %v", name, err)
		}
	}
	conn, err := f.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = conn.Write([]byte("ls\n")); _ = conn.Close() }()
	if b, _ := io.ReadAll(conn); string(b) != "ls\n" || conn.Resize(80, 24) != nil {
		t.Errorf("terminal echoed %q", b)
	}
	_ = f.CloseTerminal(ctx, "t1")
	rec := httptest.NewRecorder()
	f.Port(5173).ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Body.String() != "preview of port 5173" {
		t.Errorf("port page = %q", rec.Body.String())
	}
	files := f.Files("s1")
	f.SetFiles("s1", map[string]string{"repo/index.html": "<p>mock</p>", "repo/blob": "x"})
	for p, want := range map[string]struct {
		code        int
		ctype, body string
	}{
		"/repo/index.html": {http.StatusOK, "text/html; charset=utf-8", "<p>mock</p>"},
		"/repo/blob":       {http.StatusOK, "application/octet-stream", "x"},
		"/repo/missing":    {code: http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		files.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != want.code || want.code == http.StatusOK &&
			(rec.Header().Get("Content-Type") != want.ctype || rec.Body.String() != want.body) {
			t.Errorf("%s: %d %q %q", p, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
	f.SetFiles("s1", nil)
	rec = httptest.NewRecorder()
	files.ServeHTTP(rec, httptest.NewRequest("GET", "/repo/index.html", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("forgotten files: %d", rec.Code)
	}
}
