package host

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/ship/kit/waittest"
)

// specSession is a spec session's host spec: plan, capped at plan; course is on unless the replay plays it.
func specSession() Spec {
	s := spec()
	s.Session.Replay, s.Session.ProjectID, s.Session.Spec = false, "p1", true
	s.Session.Mode, s.Session.ModeCap = event.PermissionModePlan, event.PermissionModePlan
	return s
}

// nextCmd is the next command of kind the adapter gets, other commands skipped.
func nextCmd(t *testing.T, f *fakeAdapter, kind event.CommandKind) event.Command {
	t.Helper()
	for {
		if c := waittest.Recv(t, "a "+string(kind)+" at the adapter", f.got); c.Kind == kind {
			return c
		}
	}
}

// proposed runs a turn up to a plan waiting for the owner.
func proposed(t *testing.T, r *rig, f *fakeAdapter, n int) {
	t.Helper()
	f.out <- draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "1. Build it"})
	r.waitKind(event.KindPlanProposed, n)
}

// An approval naming a build mode continues a spec session: the cap is lifted under SpecContinueCmd before the
// approval is logged, and the adapter hears the lift before the plan.reply, which keeps the mode. An approval without a
// mode keeps the spec in plan, with no lift.
func TestContinue_atTheApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode event.PermissionMode
		want event.PermissionMode
		lift bool
	}{
		{"with a build mode", event.PermissionModeAuto, event.PermissionModeAuto, true},
		{"without a mode", "", event.PermissionModePlan, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			r := startCfg(t, Config{Spec: specSession(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"),
				Adapter: f})
			if _, err := r.h.Command(send(t, "m1", "Spec it")); err != nil {
				t.Fatal(err)
			}
			nextSend(t, f)
			proposed(t, r, f, 1)
			if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
				Decision: event.PlanReplyDecisionApproved, Mode: tc.mode})); err != nil {
				t.Fatal(err)
			}
			first := waittest.Recv(t, "the first command after the reply", f.got)
			if tc.lift {
				var set event.SettingsSet
				_ = json.Unmarshal(first.Data, &set)
				if first.Kind != event.CmdSettingsSet || first.ID != flowdproto.SpecContinueCmd ||
					set.ModeCap != event.PermissionModeAuto {
					t.Fatalf("adapter got %+v first, want the lift", first)
				}
				first = nextCmd(t, f, event.CmdPlanReply)
			}
			var reply event.PlanReply
			_ = json.Unmarshal(first.Data, &reply)
			if first.Kind != event.CmdPlanReply || reply.Mode != tc.want {
				t.Fatalf("adapter got %+v, want plan.reply in %s", first, tc.want)
			}
			evs := r.waitKind(event.KindPlanResolved, 1)
			lifted := slices.IndexFunc(evs, func(e event.Event) bool {
				return e.Kind == event.KindSessionSettings && e.Cmd == flowdproto.SpecContinueCmd
			})
			resolved := slices.IndexFunc(evs, func(e event.Event) bool { return e.Kind == event.KindPlanResolved })
			if (lifted >= 0) != tc.lift || (tc.lift && lifted > resolved) {
				t.Fatalf("log %v: lift at %d, approval at %d", kinds(evs), lifted, resolved)
			}
			if st := r.h.AgentState(); st.Mode != tc.want {
				t.Errorf("agent state %+v, want mode %s", st, tc.want)
			}
		})
	}
}

// A continue after the approval (the owner's mode change) is told to the agent with the owner's next message, once,
// also when the host restarted in between: the log says it was not told yet.
func TestContinue_noteWithTheNextMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: specSession(), LogPath: path, Adapter: f})
	if _, err := r.h.Command(send(t, "m1", "Spec it")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	proposed(t, r, f, 1)
	if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved})); err != nil {
		t.Fatal(err)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	if _, err := r.h.Command(cmd(t, flowdproto.SpecContinueCmd, event.CmdSettingsSet, event.SettingsSet{
		Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindSessionSettings, 1)
	r.stop()

	f = newFake()
	s := specSession()
	s.Session.SpecContinued = true
	// The held lift a continued session's spec carries: the log has it, so it is skipped.
	s.Session.Settings = []flowdproto.HeldSettings{{ID: flowdproto.SpecContinueCmd,
		Set: event.SettingsSet{ModeCap: event.PermissionModeAuto}}}
	r = startCfg(t, Config{Spec: s, LogPath: path, Adapter: f, Root: r.root})
	if n := len(payloads[event.SessionSettings](t, r.events(), event.KindSessionSettings)); n != 1 {
		t.Errorf("%d session.settings, want the one lift", n)
	}
	if st := r.h.AgentState(); st.Mode != event.PermissionModeAuto || st.ModeCap != event.PermissionModeAuto {
		t.Errorf("agent state %+v after the restart", st)
	}
	if _, err := r.h.Command(send(t, "m2", "Build it")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != continueNoteText+"\nBuild it" {
		t.Errorf("adapter got %q", m.Text)
	}
	if u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 2), event.KindMessageUser); u[1].Text !=
		"Build it" {
		t.Errorf("message.user %+v, want the owner's text as typed", u[1])
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)
	if _, err := r.h.Command(send(t, "m3", "More")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != "More" {
		t.Errorf("adapter got %q, want no note a second time", m.Text)
	}
}

// A spec session continued while its host was down gets the lift from its spec's held entry before the agent starts.
func TestContinue_heldWhileDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := startCfg(t, Config{Spec: specSession(), LogPath: path, Adapter: newFake()})
	r.stop()
	s := specSession()
	s.Session.SpecContinued, s.Session.ModeCap = true, event.PermissionModeAuto
	s.Session.Settings = []flowdproto.HeldSettings{{ID: flowdproto.SpecContinueCmd,
		Set: event.SettingsSet{Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto}}}
	f := newFake()
	r = startCfg(t, Config{Spec: s, LogPath: path, Adapter: f, Root: r.root})
	st := payloads[event.SessionSettings](t, r.events(), event.KindSessionSettings)
	if len(st) != 1 || st[0].ModeCap != event.PermissionModeAuto || st[0].Mode != event.PermissionModeAuto {
		t.Fatalf("session.settings %+v, want the held lift", st)
	}
	if _, err := r.h.Command(send(t, "m1", "Build it")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); !strings.HasPrefix(m.Text, continueNoteText) {
		t.Errorf("adapter got %q, want the note first", m.Text)
	}
}

// The spec's course stays as it was at the continue and its approval: the build work after it (a page written, git
// commit and push, an implementer subagent, a new plan) neither reopens nor adds a step, also over a restart.
func TestContinue_courseStays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: specSession(), LogPath: path, Adapter: f})
	if _, err := r.h.Command(send(t, "m1", "Spec it")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	proposed(t, r, f, 1)
	if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindPlanResolved, 1)
	// The approval's course: written right after the plan.resolved, under the same lock.
	evs := r.events()
	at := slices.IndexFunc(evs, func(e event.Event) bool { return e.Kind == event.KindPlanResolved })
	frozen := lastCourse(t, evs[at:])
	if i := slices.IndexFunc(frozen.Steps, func(s event.CourseStep) bool {
		return s.ID == event.CourseStepIdPlan
	}); i < 0 || frozen.Steps[i].State != event.CourseStateDone {
		t.Fatalf("course at the approval %+v, want the plan done", frozen.Steps)
	}
	updates := len(payloads[event.CourseUpdated](t, evs, event.KindCourseUpdated))

	build := []event.ToolStarted{
		{ToolID: "w1", Name: "Write", Kind: event.ToolKindWrite, Path: "web/index.html"},
		{ToolID: "w2", Name: "Write", Kind: event.ToolKindWrite, Path: "web/app.css"},
		{ToolID: "b1", Name: "Bash", Kind: event.ToolKindBash, Command: "git commit -am build"},
		{ToolID: "b2", Name: "Bash", Kind: event.ToolKindBash, Command: "git push origin flow/demo"},
		{ToolID: "a1", Name: "Agent", Kind: event.ToolKindSubagent, AgentType: "implementer", Description: "unit"},
		{ToolID: "a2", Name: "Agent", Kind: event.ToolKindSubagent, AgentType: "plan-reviewer", Description: "check"},
		{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
			Input: json.RawMessage(`{"title":"t","prompt":"p"}`)},
	}
	for _, ts := range build {
		f.out <- draft(event.KindToolStarted, ts)
		f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: ts.ToolID, Status: event.ToolStatusOk})
	}
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	proposed(t, r, f, 2)
	if _, err := r.h.Command(cmd(t, "pl2", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved})); err != nil {
		t.Fatal(err)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	evs = r.waitKind(event.KindTurnEnded, 1)
	if n := len(payloads[event.CourseUpdated](t, evs, event.KindCourseUpdated)); n != updates {
		t.Errorf("%d course.updated after the build work, want the %d before it: %+v", n, updates,
			lastCourse(t, evs).Steps)
	}
	r.stop()

	r = startCfg(t, Config{Spec: specSession(), LogPath: path, Adapter: newFake(), Root: r.root})
	if _, err := r.h.Command(send(t, "m2", "Go on")); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindMessageUser, 2)
	if n := len(payloads[event.CourseUpdated](t, evs, event.KindCourseUpdated)); n != updates {
		t.Errorf("%d course.updated after the restart, want %d", n, updates)
	}
}

// Continue here starts the building with an owner's message that holds no text: the agent gets the continue's note
// alone, and a later one with no text (the note given) the plain order to build.
func TestContinue_startWithNoText(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{Spec: specSession(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(send(t, "m1", "Spec it")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	proposed(t, r, f, 1)
	if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
		Decision: event.PlanReplyDecisionApproved})); err != nil {
		t.Fatal(err)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	if _, err := r.h.Command(cmd(t, flowdproto.SpecContinueCmd, event.CmdSettingsSet, event.SettingsSet{
		Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindSessionSettings, 1)
	if _, err := r.h.Command(send(t, "b1", "")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != continueNoteText {
		t.Errorf("adapter got %q", m.Text)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)
	if _, err := r.h.Command(send(t, "b2", "")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != emptyText {
		t.Errorf("adapter got %q, want the plain order", m.Text)
	}
}
