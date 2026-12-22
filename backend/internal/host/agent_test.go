package host

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
)

// writeLog writes events (kind, turn, payload) as a previous host would have.
func writeLog(t *testing.T, path string, evs ...event.Event) {
	t.Helper()
	w, _, err := eventlog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, e := range evs {
		if _, err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
}

func ev(t *testing.T, kind event.EventKind, turn string, payload any) event.Event {
	t.Helper()
	e, err := event.New(sid, kind, time.Now(), payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Turn = turn
	return e
}

func cost(v float64) *float64 { return &v }

// The cost a resumed agent continues from is the sum of the costs the log's provider turns reported; turns without
// one (lost, zeroed, interrupted before a result) add nothing, and neither do turns before the provider marker
// (replay turns of a session from before the marker existed, which carry the recording's cost).
func TestAgentState_fromTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	turn := func(n string, ended event.TurnEnded, init bool) []event.Event {
		out := []event.Event{ev(t, event.KindTurnStarted, n, event.TurnStarted{MessageID: n, Provider: "claude"}),
			ev(t, event.KindAssistantText, n, event.AssistantText{BlockID: n + ":0", Text: "x"})}
		if init {
			out = append(out, ev(t, event.KindNotice, n, event.Notice{Code: NoticeProviderSession, Level: "info"}))
		}
		return append(out, ev(t, event.KindTurnEnded, n, ended))
	}
	evs := []event.Event{ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m0",
		Mode: event.PermissionModeAuto, Cwd: "/"})}
	evs = append(evs, turn("t-0", event.TurnEnded{Outcome: "completed", CostUSD: cost(0.7), Model: "m"}, false)...)
	evs = append(evs, turn("t-1", event.TurnEnded{Outcome: "completed", CostUSD: cost(0.1)}, true)...)
	evs = append(evs, turn("t-2", event.TurnEnded{Outcome: "lost"}, false)...)
	evs = append(evs, turn("t-3", event.TurnEnded{Outcome: "completed", CostUSD: cost(0.25),
		Usage: &event.Usage{InputTokens: 1}}, false)...)
	evs = append(evs,
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Model: "m1", Effort: event.EffortMax,
			ModeCap: event.PermissionModeAuto}),
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan}),
		ev(t, event.KindPlanResolved, "t-3", event.PlanResolved{RequestID: "p", Decision: "approved",
			Mode: event.PermissionModeAuto}))
	writeLog(t, path, evs...)

	r := start(t, path, newFake())
	got := r.h.AgentState()
	want := AgentState{Resume: true, PriorCostUSD: 0.35, Model: "m1", Effort: event.EffortMax,
		Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AgentState = %+v, want %+v", got, want)
	}

	// A turn this host ends adds its cost; a settings.set moves model and mode.
	f := newFake()
	r.stop()
	r = start(t, path, f)
	_, _ = r.h.Command(send(t, "m9", "go"))
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: "completed", CostUSD: cost(0.05)})
	r.waitKind(event.KindTurnEnded, 5)
	_, _ = r.h.Command(cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "m2", Mode: event.PermissionModePlan}))
	got = r.h.AgentState()
	if got.PriorCostUSD != 0.4 || got.Model != "m2" || got.Mode != event.PermissionModePlan ||
		got.Effort != event.EffortMax {
		t.Errorf("after a turn and a settings change: %+v", got)
	}
}

// A log from before the family aliases names a Claude release; the session resumes on the family's alias, not pinned
// to that release.
func TestAgentState_releaseResumesOnAlias(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeLog(t, path,
		ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "claude-opus-5-5",
			Mode: event.PermissionModeAuto, Cwd: "/"}),
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Model: "claude-sonnet-5-5"}))
	r := start(t, path, newFake())
	if got := r.h.AgentState().Model; got != "sonnet" {
		t.Errorf("Model = %q, want sonnet", got)
	}
}

// Every turn.started carries the effort the session is set to, default included (metering reads a turn's effort
// from it; an absent one would fall back to the last turn's level).
func TestTurnStarted_effort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	for _, c := range []event.Command{
		cmd(t, "e1", event.CmdSettingsSet, event.SettingsSet{Effort: event.EffortHigh}), send(t, "m1", "go"),
	} {
		if _, err := r.h.Command(c); err != nil {
			t.Fatal(err)
		}
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: "completed"})
	r.waitKind(event.KindTurnEnded, 1)
	for _, c := range []event.Command{
		cmd(t, "e2", event.CmdSettingsSet, event.SettingsSet{Effort: event.EffortDefault}), send(t, "m2", "again"),
	} {
		if _, err := r.h.Command(c); err != nil {
			t.Fatal(err)
		}
	}
	r.waitKind(event.KindTurnStarted, 2)
	starts := payloads[event.TurnStarted](t, r.events(), event.KindTurnStarted)
	if len(starts) != 2 || starts[0].Effort != event.EffortHigh || starts[1].Effort != event.EffortDefault {
		t.Errorf("turn.started: %+v", starts)
	}
}

// The worktrees a restarted agent is told about are the log's: the spec's (logged at the first start) and one added
// while the host ran, which the host's spec never sees; also after a restart.
func TestAgentState_worktreesFromTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	added := event.WorktreeAdd{Repo: "trick77/web", Branch: "flow/demo", Path: "/home/flow/work/.sessions/demo/web",
		BaseRef: "origin/main", BaseSHA: "def"}
	if _, err := r.h.Command(cmd(t, "w1", event.CmdWorktreeAdd, added)); err != nil {
		t.Fatal(err)
	}
	want := []event.WorktreeAdded{{Repo: "trick77/toolkit", Branch: "flow/demo",
		Path: "/home/flow/work/.sessions/demo/toolkit", BaseRef: "origin/master", BaseSHA: "abc"}, event.WorktreeAdded(added)}
	r.stop()
	r = start(t, path, newFake())
	if got := r.h.AgentState().Worktrees; !reflect.DeepEqual(got, want) {
		t.Errorf("after a restart: worktrees = %+v, want %+v", got, want)
	}
}

// The central MCP servers a restarted agent is told about are those the log's last mcp.status marked central, sorted:
// an earlier report's do not count, and neither do the servers it lists that are not central. One reported while the
// host runs counts at once.
func TestAgentState_centralMCPFromTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeLog(t, path,
		ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "opencode", Model: "m", Cwd: "/"}),
		ev(t, event.KindMCPStatus, "", event.McpStatus{Servers: []event.McpServerState{
			{Name: "old", Status: event.McpServerStatusConnected, Central: true}}}),
		ev(t, event.KindMCPStatus, "", event.McpStatus{Servers: []event.McpServerState{
			{Name: "github", Status: event.McpServerStatusConnected, Central: true},
			{Name: "flow", Status: event.McpServerStatusConnected},
			{Name: "docs", Status: event.McpServerStatusFailed, Central: true},
			{Name: "own", Status: event.McpServerStatusConnected}}}))
	f := newFake()
	r := start(t, path, f)
	if got, want := r.h.AgentState().CentralMCP, []string{"docs", "github"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after a restart: central = %v, want %v", got, want)
	}
	f.out <- draft(event.KindMCPStatus, event.McpStatus{Servers: []event.McpServerState{
		{Name: "docs", Status: event.McpServerStatusConnected, Central: true}}})
	r.waitKind(event.KindMCPStatus, 3)
	if got, want := r.h.AgentState().CentralMCP, []string{"docs"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after a report: central = %v, want %v", got, want)
	}
}

// The provider's init inside a turn (the adapter's session.started) is logged once as the resume marker, also when
// the turn is interrupted before any output, and a restarted host resumes from it.
func TestAgentState_initMarksTheProviderSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-f.got
	init := draft(event.KindSessionStarted, event.SessionStarted{Provider: "claude", Model: "m", Mode: "auto", Cwd: "/",
		ProviderSessionID: sid})
	f.out <- init
	f.out <- init // every query start reports one
	_, _ = r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: "interrupted"})
	evs := r.waitKind(event.KindTurnEnded, 1)
	if n := count(evs, event.KindNotice); n != 1 {
		t.Errorf("%d markers", n)
	}
	r.stop()
	r = start(t, path, newFake())
	if !r.h.AgentState().Resume {
		t.Error("a restarted host lost the marker")
	}
}

// A lower cap pulls the mode in force down: logged and sent to the agent with that mode; a mode asked above the cap is
// held to it as well.
func TestSettings_modeHeldToTheCap(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f) // spec mode auto
	if _, err := r.h.Command(cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{ModeCap: event.PermissionModePlan})); err != nil {
		t.Fatal(err)
	}
	c := <-f.got
	var sent event.SettingsSet
	_ = json.Unmarshal(c.Data, &sent)
	if sent.Mode != event.PermissionModePlan || sent.ModeCap != event.PermissionModePlan {
		t.Errorf("agent got %+v", sent)
	}
	evs := r.waitKind(event.KindSessionSettings, 1)
	var logged event.SessionSettings
	_ = json.Unmarshal(evs[len(evs)-1].Data, &logged)
	if logged.Mode != event.PermissionModePlan {
		t.Errorf("logged %+v", logged)
	}
	_, _ = r.h.Command(cmd(t, "s2", event.CmdSettingsSet, event.SettingsSet{Mode: event.PermissionModeAuto}))
	<-f.got
	if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
		t.Errorf("agent state %+v", st)
	}
}

// A change held while the host was down is logged at its start under its command id and the agent starts with it.
// A later start whose log holds it (the spec flowd kept) does not apply it again: that would undo a change made since.
func TestSettings_heldChangeAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	r.stop()
	sp := spec()
	sp.Session.ModeCap = event.PermissionModeAuto
	sp.Session.Settings = []flowdproto.HeldSettings{
		{ID: "settings-1", Set: event.SettingsSet{Model: "m2", Mode: event.PermissionModeAuto}}}
	r = startCfg(t, Config{LogPath: path, Adapter: newFake(), Spec: sp})
	if st := r.h.AgentState(); st.Model != "m2" || st.Mode != event.PermissionModeAuto {
		t.Errorf("agent starts with %+v", st)
	}
	evs := r.waitKind(event.KindSessionSettings, 1)
	if last := evs[len(evs)-1]; last.Cmd != "settings-1" {
		t.Errorf("logged %v", kinds(evs[len(evs)-2:]))
	}
	f := newFake()
	r.stop()
	r = startCfg(t, Config{LogPath: path, Adapter: f, Spec: sp})
	if _, err := r.h.Command(cmd(t, "s2", event.CmdSettingsSet,
		event.SettingsSet{Mode: event.PermissionModePlan})); err != nil {
		t.Fatal(err)
	}
	waittest.Recv(t, "s2 at the adapter", f.got)
	r.stop()
	r = startCfg(t, Config{LogPath: path, Adapter: newFake(), Spec: sp})
	if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
		t.Errorf("the kept spec undid a later change: %+v", st)
	}
}

// A build from a spec never runs in plan: one whose log left it in plan (a session from before the rule) starts in
// auto, logged as a correction the row mirrors. A session not from a spec keeps its plan.
func TestSettings_fromSpecLeavesPlanAtStart(t *testing.T) {
	for _, fromSpec := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		sp := spec()
		sp.Session.FromSpec = fromSpec
		f := newFake()
		r := startCfg(t, Config{LogPath: path, Adapter: f, Spec: sp})
		if _, err := r.h.Command(cmd(t, "s1", event.CmdSettingsSet,
			event.SettingsSet{Mode: event.PermissionModePlan})); err != nil {
			t.Fatal(err)
		}
		waittest.Recv(t, "s1 at the adapter", f.got)
		r.stop()
		r = startCfg(t, Config{LogPath: path, Adapter: newFake(), Spec: sp})
		want := event.PermissionModePlan
		if fromSpec {
			want = event.PermissionModeAuto
		}
		if st := r.h.AgentState(); st.Mode != want {
			t.Errorf("fromSpec %v: agent starts with %+v", fromSpec, st)
		}
		if fromSpec {
			evs := r.events()
			var logged event.SessionSettings
			_ = json.Unmarshal(evs[len(evs)-1].Data, &logged)
			if last := evs[len(evs)-1]; last.Kind != event.KindSessionSettings || logged.Mode != want {
				t.Errorf("last logged %s %+v", last.Kind, logged)
			}
		}
		r.stop()
	}
}

// A plan approved without a mode reaches the agent with one, held to the cap: the mode it entered plan from, else
// auto. Never none: Claude Code would leave plan for its own default, which Flow has no mode for. A spec session
// stays under its cap of plan whatever mode its approval names.
func TestPlanReply_namesAMode(t *testing.T) {
	for name, tc := range map[string]struct {
		mode, modeCap event.PermissionMode
		spec          bool
		reply         event.PermissionMode
		want          event.PermissionMode
	}{
		"started in plan": {event.PermissionModePlan, "", false, "", event.PermissionModeAuto},
		"a cap of plan":   {event.PermissionModePlan, event.PermissionModePlan, false, "", event.PermissionModePlan},
		"a spec session, a build mode named": {event.PermissionModePlan, event.PermissionModePlan, true,
			event.PermissionModeAuto, event.PermissionModePlan},
	} {
		t.Run(name, func(t *testing.T) {
			sp := spec()
			sp.Session.Mode, sp.Session.ModeCap, sp.Session.Spec = tc.mode, tc.modeCap, tc.spec
			f := newFake()
			r := startCfg(t, Config{LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Spec: sp})
			if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
				t.Fatal(err)
			}
			<-f.got
			f.out <- draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "x"})
			r.waitKind(event.KindPlanProposed, 1)
			if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
				Decision: event.PlanReplyDecisionApproved, Mode: tc.reply})); err != nil {
				t.Fatal(err)
			}
			c := waittest.Recv(t, "the plan reply", f.got)
			var got event.PlanReply
			if c.Kind != event.CmdPlanReply || json.Unmarshal(c.Data, &got) != nil {
				t.Fatalf("adapter got %s %s", c.Kind, c.Data)
			}
			resolved := last(t, r.waitKind(event.KindPlanResolved, 1), event.KindPlanResolved)
			var logged event.PlanResolved
			_ = json.Unmarshal(resolved.Data, &logged)
			if got.Mode != tc.want || logged.Mode != tc.want {
				t.Errorf("adapter got mode %q, log %q, want %q", got.Mode, logged.Mode, tc.want)
			}
			if st := r.h.AgentState(); st.ModeCap != tc.modeCap {
				t.Errorf("cap %q after the approval, want %q", st.ModeCap, tc.modeCap)
			}
		})
	}
}

// host.shutdown reaches the adapter.
func TestShutdown_isForwarded(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-f.got
	_, _ = r.h.Command(cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: "stop"}))
	// The host queues the command; it reaches the adapter after the interrupt.
	var got []event.CommandKind
	for len(got) == 0 || got[len(got)-1] != event.CmdHostShutdown {
		got = append(got, waittest.Recv(t, "a command for the adapter", f.got).Kind)
	}
}
