package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/hostproto"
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
	writeLog(t, path, evs...)
	r := start(t, path, newFake())
	if st := r.h.AgentState(); st.Resume || st.PriorCostUSD != 0 {
		t.Errorf("a replay turn counted as the provider's: %+v", st)
	}
	r.stop()

	evs = nil
	evs = append(evs, turn("t-1", event.TurnEnded{Outcome: "completed", CostUSD: cost(0.1)}, true)...)
	evs = append(evs, turn("t-2", event.TurnEnded{Outcome: "lost"}, false)...)
	evs = append(evs, turn("t-3", event.TurnEnded{Outcome: "completed", CostUSD: cost(0.25),
		Usage: &event.Usage{InputTokens: 1}}, false)...)
	evs = append(evs, turn("t-4", event.TurnEnded{Outcome: "interrupted"}, false)...)
	evs = append(evs, turn("t-5", event.TurnEnded{Outcome: "error", ErrorCode: "adapter_exited"}, false)...)
	evs = append(evs,
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Model: "m1", Effort: event.EffortMax,
			ModeCap: event.PermissionModeAuto}),
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan}),
		ev(t, event.KindPlanResolved, "t-4", event.PlanResolved{RequestID: "p", Decision: "approved",
			Mode: event.PermissionModeAuto}),
		ev(t, event.KindPlanResolved, "t-4", event.PlanResolved{RequestID: "q", Decision: "rejected",
			Mode: event.PermissionModePlan}))
	writeLog(t, path, evs...)

	r = start(t, path, newFake())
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
	r.waitKind(event.KindTurnEnded, 7)
	_, _ = r.h.Command(cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "m2", Mode: event.PermissionModePlan}))
	got = r.h.AgentState()
	if got.PriorCostUSD != 0.4 || got.Model != "m2" || got.Mode != event.PermissionModePlan ||
		got.Effort != event.EffortMax {
		t.Errorf("after a turn and a settings change: %+v", got)
	}
	// Back to the agent's own effort: default is a value, not "no change".
	_, _ = r.h.Command(cmd(t, "s2", event.CmdSettingsSet, event.SettingsSet{Effort: event.EffortDefault}))
	if got = r.h.AgentState(); got.Effort != event.EffortDefault || got.Model != "m2" {
		t.Errorf("after effort default: %+v", got)
	}
}

// The usage per model a resumed agent continues from is the last one a turn after the provider marker reported.
func TestAgentState_priorModelUsage(t *testing.T) {
	marker := event.Notice{Code: NoticeProviderSession, Level: "info"}
	opus := func(n int64, usd float64) event.ModelUsage {
		return event.ModelUsage{Model: "opus", InputTokens: n, OutputTokens: 2 * n, CacheReadTokens: 3 * n,
			CacheWriteTokens: 4 * n, CostUSD: cost(usd)}
	}
	free := event.ModelUsage{Model: "free", InputTokens: 5, OutputTokens: 1}
	total := func(totals ...event.ModelUsage) event.TurnEnded {
		return event.TurnEnded{Outcome: "completed", CostUSD: cost(0.1), Models: []event.ModelUsage{opus(1, 0.1)},
			ModelTotals: totals}
	}
	for _, tc := range []struct {
		name string
		// before and after the marker; a nil after leaves the marker out.
		before, after []event.TurnEnded
		want          []event.ModelUsage
	}{
		{"the last one", nil, []event.TurnEnded{total(opus(10, 0.1)), total(opus(12, 0.2), free)},
			[]event.ModelUsage{opus(12, 0.2), free}},
		{"a later turn without it", nil, []event.TurnEnded{total(opus(10, 0.1)), {Outcome: "lost"}, total()},
			[]event.ModelUsage{opus(10, 0.1)}},
		{"an earlier turn without it", nil, []event.TurnEnded{total(), total(opus(10, 0.1))},
			[]event.ModelUsage{opus(10, 0.1)}},
		{"no turn has it", nil, []event.TurnEnded{total(), total()}, nil},
		{"only before the marker", []event.TurnEnded{total(opus(10, 0.1))}, []event.TurnEnded{total()}, nil},
		{"no marker", []event.TurnEnded{total(opus(10, 0.1))}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			evs := []event.Event{ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m0",
				Mode: event.PermissionModeAuto, Cwd: "/"})}
			for i, ended := range slices.Concat(tc.before, tc.after) {
				turn := fmt.Sprintf("t-%d", i)
				evs = append(evs, ev(t, event.KindTurnStarted, turn, event.TurnStarted{MessageID: turn, Provider: "claude"}))
				if i == len(tc.before) {
					evs = append(evs, ev(t, event.KindNotice, turn, marker))
				}
				evs = append(evs, ev(t, event.KindTurnEnded, turn, ended))
			}
			writeLog(t, path, evs...)
			r := start(t, path, newFake())
			if got := r.h.AgentState().PriorModelUsage; !reflect.DeepEqual(got, tc.want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(tc.want)
				t.Errorf("PriorModelUsage = %s, want %s", g, w)
			}
		})
	}
}

// Every turn.started carries the effort the session is set to, default included (metering reads a turn's effort
// from it; an absent one would fall back to the last turn's level), and session.started the spec's.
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
	evs := r.events()
	if s := payloads[event.SessionStarted](t, evs, event.KindSessionStarted); len(s) != 1 ||
		s[0].Effort != event.EffortDefault {
		t.Errorf("session.started (a spec without an effort): %+v", s)
	}
	starts := payloads[event.TurnStarted](t, evs, event.KindTurnStarted)
	if len(starts) != 2 || starts[0].Effort != event.EffortHigh || starts[1].Effort != event.EffortDefault {
		t.Errorf("turn.started: %+v", starts)
	}
	sets := payloads[event.SessionSettings](t, evs, event.KindSessionSettings)
	if len(sets) != 2 || sets[0].Effort != event.EffortHigh || sets[1].Effort != event.EffortDefault {
		t.Errorf("session.settings: %+v", sets)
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
	if got := r.h.AgentState().Worktrees; !reflect.DeepEqual(got, want) {
		t.Errorf("running: worktrees = %+v, want %+v", got, want)
	}
	r.stop()
	r = start(t, path, newFake())
	if got := r.h.AgentState().Worktrees; !reflect.DeepEqual(got, want) {
		t.Errorf("after a restart: worktrees = %+v, want %+v", got, want)
	}
}

// session.started names the agent's working directory: the spec's Cwd, the session directory for a spec without one.
func TestSessionStarted_cwd(t *testing.T) {
	for _, tc := range []struct{ cwd, want string }{
		{"", "/home/flow/work/.sessions/demo"},
		{"/home/flow/work/.sessions/demo/toolkit", "/home/flow/work/.sessions/demo/toolkit"},
	} {
		sp := spec()
		sp.Cwd = tc.cwd
		path := filepath.Join(t.TempDir(), "events.jsonl")
		h, err := New(Config{Spec: sp, LogPath: path, Adapter: newFake(), Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		_ = h.Close()
		evs, err := eventlog.NewReader(path).Read(0, 0)
		if err != nil || len(evs) == 0 {
			t.Fatal(err)
		}
		p, err := evs[0].Payload()
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := p.(*event.SessionStarted); !ok || s.Cwd != tc.want {
			t.Errorf("cwd %q: session.started = %+v, want cwd %q", tc.cwd, p, tc.want)
		}
	}
}

// session.started is the host's own: a session that never ran a turn on the provider is started, not resumed, also
// after a host restart; neither a zeroed result nor agent output proves a session, only the provider's init does.
func TestAgentState_noProviderSessionYet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	r.stop()
	r = start(t, path, newFake())
	if st := r.h.AgentState(); st.Resume || st.PriorCostUSD != 0 || st.Model != "claude-opus-5-5" ||
		st.Mode != event.PermissionModeAuto {
		t.Errorf("fresh session after a restart: %+v", st)
	}
	f := newFake()
	r.stop()
	r = start(t, path, f)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-f.got
	f.out <- draft(event.KindNotice, event.Notice{Code: "x", Level: "warning"})
	// A zeroed result, as the sidecar maps a Claude Code start failure: usage all zero, no cost, no model.
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: "error", ErrorCode: "provider_exited",
		Usage: &event.Usage{}})
	r.waitKind(event.KindTurnEnded, 1)
	if r.h.AgentState().Resume {
		t.Error("a turn without provider output counted as a provider session")
	}
	f.out <- draft(event.KindSessionStarted, event.SessionStarted{Provider: "claude", Model: "m", Mode: "auto", Cwd: "/",
		ProviderSessionID: sid})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "late", Kind: "bash", Name: "Bash"})
	r.waitKind(event.KindToolStarted, 1)
	if r.h.AgentState().Resume {
		t.Error("an init outside a turn counted as a provider session")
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
	if !r.h.AgentState().Resume {
		t.Error("the init did not mark the session")
	}
	r.stop()
	r = start(t, path, newFake())
	if !r.h.AgentState().Resume {
		t.Error("a restarted host lost the marker")
	}
}

// A lower cap pulls the mode in force down: logged and sent to the agent with that mode, and a restarted agent
// starts with it.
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
	// A mode asked above the cap is held to it as well.
	_, _ = r.h.Command(cmd(t, "s2", event.CmdSettingsSet, event.SettingsSet{Mode: event.PermissionModeAuto}))
	<-f.got
	if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
		t.Errorf("agent state %+v", st)
	}
}

// A change held while the host was down is logged at its start under its command id, held to the cap, and the agent
// starts with it. A later start whose log holds it (the spec flowd kept) does not apply it again: that would undo a
// change made since.
func TestSettings_heldChangeAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := start(t, path, newFake())
	r.stop()
	sp := spec()
	sp.Session.ModeCap = event.PermissionModeAuto
	sp.Session.Settings = []flowdproto.HeldSettings{
		{ID: "settings-0", Set: event.SettingsSet{Mode: event.PermissionModePlan}},
		{ID: "settings-1", Set: event.SettingsSet{Model: "m2", Mode: event.PermissionModeAuto}}}
	r = startCfg(t, Config{LogPath: path, Adapter: newFake(), Spec: sp})
	if st := r.h.AgentState(); st.Model != "m2" || st.Mode != event.PermissionModeAuto {
		t.Errorf("agent starts with %+v", st)
	}
	evs := r.waitKind(event.KindSessionSettings, 2)
	last := evs[len(evs)-1]
	var logged event.SessionSettings
	_ = json.Unmarshal(last.Data, &logged)
	if evs[len(evs)-3].Kind != event.KindSessionResumed || evs[len(evs)-2].Cmd != "settings-0" ||
		last.Cmd != "settings-1" || logged.Model != "m2" || logged.Mode != event.PermissionModeAuto {
		t.Errorf("logged %v, last %+v", kinds(evs[len(evs)-3:]), logged)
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
	if n := count(r.events(), event.KindSessionSettings); n != 3 {
		t.Errorf("%d session.settings, want the two held ones and the later one", n)
	}
	r.stop()

	// A held mode above the cap is logged held to it.
	capped := spec()
	capped.Session.ModeCap = event.PermissionModePlan
	capped.Session.Settings = []flowdproto.HeldSettings{
		{ID: "settings-0", Set: event.SettingsSet{Mode: event.PermissionModeAuto}}}
	r = startCfg(t, Config{LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(), Spec: capped})
	evs = r.waitKind(event.KindSessionSettings, 1)
	logged = event.SessionSettings{}
	_ = json.Unmarshal(evs[len(evs)-1].Data, &logged)
	if evs[len(evs)-1].Cmd != "settings-0" || logged.Mode != event.PermissionModePlan {
		t.Errorf("held change logged %+v, want plan", logged)
	}
}

// AgentState holds a mode above the cap to the cap, also for a log written before the host clamped.
func TestAgentState_clampsAnOldLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeLog(t, path, ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m",
		Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto, Cwd: "/"}),
		ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModeAuto}),
		ev(t, event.KindSessionSettings, "", event.SessionSettings{ModeCap: event.PermissionModePlan}))
	r := start(t, path, newFake())
	if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
		t.Errorf("mode %s above the cap %s", st.Mode, st.ModeCap)
	}
}

// A plan approved without a mode reaches the agent with one, held to the cap: the session's mode when no longer plan,
// else the mode it entered plan from (read back from the log after a restart), else auto. Never none: Claude Code
// would leave plan for its own default, which Flow has no mode for.
func TestPlanReply_namesAMode(t *testing.T) {
	settings := func(m event.PermissionMode) event.Event {
		return ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: m})
	}
	for name, tc := range map[string]struct {
		mode, modeCap event.PermissionMode
		log           []event.Event
		want          event.PermissionMode
	}{
		"started in plan": {event.PermissionModePlan, "", nil, event.PermissionModeAuto},
		"a cap of plan":   {event.PermissionModePlan, event.PermissionModePlan, nil, event.PermissionModePlan},
		"entered plan from auto": {event.PermissionModeAuto, "", []event.Event{
			settings(event.PermissionModeAuto), settings(event.PermissionModePlan)}, event.PermissionModeAuto},
		// The restarted host's spec is the row, by then plan: the mode before plan comes from the log alone.
		"restarted in plan": {event.PermissionModePlan, "", []event.Event{
			ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m",
				Mode: event.PermissionModeAuto, Cwd: "/"}),
			settings(event.PermissionModePlan)}, event.PermissionModeAuto},
		// A log from before the removal of accept_edits: the mode before plan is unknown, auto stands in.
		"entered plan from a removed mode": {event.PermissionModePlan, "", []event.Event{
			ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m",
				Mode: "accept_edits", Cwd: "/"}),
			settings(event.PermissionModePlan)}, event.PermissionModeAuto},
		"no longer in plan": {event.PermissionModeAuto, "", []event.Event{settings(event.PermissionModePlan),
			settings(event.PermissionModeAuto)}, event.PermissionModeAuto},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			if tc.log != nil {
				writeLog(t, path, tc.log...)
			}
			sp := spec()
			sp.Session.Mode, sp.Session.ModeCap = tc.mode, tc.modeCap
			f := newFake()
			r := startCfg(t, Config{LogPath: path, Adapter: f, Spec: sp})
			if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
				t.Fatal(err)
			}
			<-f.got
			f.out <- draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "x"})
			r.waitKind(event.KindPlanProposed, 1)
			if _, err := r.h.Command(cmd(t, "pl", event.CmdPlanReply, event.PlanReply{RequestID: "pl",
				Decision: event.PlanReplyDecisionApproved})); err != nil {
				t.Fatal(err)
			}
			var got event.PlanReply
			select {
			case c := <-f.got:
				if c.Kind != event.CmdPlanReply || json.Unmarshal(c.Data, &got) != nil {
					t.Fatalf("adapter got %s %s", c.Kind, c.Data)
				}
			case <-time.After(waittest.HangGuard):
				t.Fatal("no plan reply reached the adapter")
			}
			resolved := last(t, r.waitKind(event.KindPlanResolved, 1), event.KindPlanResolved)
			var logged event.PlanResolved
			_ = json.Unmarshal(resolved.Data, &logged)
			if got.Mode != tc.want || logged.Mode != tc.want {
				t.Errorf("adapter got mode %q, log %q, want %q", got.Mode, logged.Mode, tc.want)
			}
		})
	}
}

// A log written while Flow still had the mode ask restarts the agent in the spec's mode and cap (the migrated row),
// never in ask and never in a valid mode logged before the ask: that one was stale once the ask was logged.
func TestAgentState_skipsARemovedMode(t *testing.T) {
	started := ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m", Mode: "ask",
		Cwd: "/"})
	for name, tc := range map[string]struct {
		log     []event.Event
		mode    event.PermissionMode
		modeCap event.PermissionMode
	}{
		"settings": {[]event.Event{started,
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan,
				ModeCap: event.PermissionModePlan}),
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: "ask", ModeCap: "ask"}),
		}, event.PermissionModeAuto, event.PermissionModeAuto},
		"approved plan": {[]event.Event{started,
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan}),
			ev(t, event.KindPlanResolved, "", event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionApproved,
				Mode: "ask"}),
		}, event.PermissionModeAuto, event.PermissionModeAuto},
		"a valid change after the ask": {[]event.Event{started,
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: "ask", ModeCap: "ask"}),
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan,
				ModeCap: event.PermissionModePlan}),
		}, event.PermissionModePlan, event.PermissionModePlan},
		// accept_edits and full_access went the same way as ask.
		"accept_edits and full_access": {[]event.Event{
			ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m",
				Mode: "accept_edits", ModeCap: "full_access", Cwd: "/"}),
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: event.PermissionModePlan,
				ModeCap: event.PermissionModePlan}),
			ev(t, event.KindSessionSettings, "", event.SessionSettings{Mode: "full_access", ModeCap: "full_access"}),
			ev(t, event.KindPlanResolved, "", event.PlanResolved{RequestID: "p", Decision: event.PlanDecisionApproved,
				Mode: "accept_edits"}),
		}, event.PermissionModeAuto, event.PermissionModeAuto},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeLog(t, path, tc.log...)
			sp := spec()
			sp.Session.Mode, sp.Session.ModeCap = event.PermissionModeAuto, event.PermissionModeAuto
			r := startCfg(t, Config{LogPath: path, Adapter: newFake(), Spec: sp})
			if st := r.h.AgentState(); st.Mode != tc.mode || st.ModeCap != tc.modeCap {
				t.Errorf("agent state mode %q cap %q, want %q and %q", st.Mode, st.ModeCap, tc.mode, tc.modeCap)
			}
		})
	}
}

// A settings change the log cannot hold is refused and never reaches the agent.
func TestSettings_writtenBeforeSent(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, err := r.h.Command(cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: strings.Repeat("<", event.MaxLine/5)}))
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != hostproto.CodeInvalid {
		t.Errorf("oversized settings: %v", err)
	}
	select {
	case c := <-f.got:
		t.Errorf("the agent got %s", c.Kind)
	default:
	}
}

// host.shutdown reaches the adapter in the host's own mode.
func TestShutdown_isForwarded(t *testing.T) {
	for _, whenIdle := range []bool{true, false} {
		f := newFake()
		r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
		_, _ = r.h.Command(send(t, "m1", "go"))
		<-f.got
		_, _ = r.h.Command(cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: "stop", WhenIdle: whenIdle}))
		// The host queues the command; it reaches the adapter after the interrupt, and nothing follows it.
		var got []event.CommandKind
		deadline := time.After(waittest.HangGuard)
		for len(got) == 0 || got[len(got)-1] != event.CmdHostShutdown {
			select {
			case c := <-f.got:
				got = append(got, c.Kind)
			case <-deadline:
				t.Fatalf("whenIdle=%v: adapter got %v", whenIdle, got)
			}
		}
		r.stop()
	}
}
