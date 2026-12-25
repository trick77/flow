package claude

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/mcp"
)

// The chat's role text names where the projects' history lies and where Flow's own docs are, that Flow's own state
// is answered from the deferred `flow` tools, how to search both worlds, the form its findings reference a session
// in, and that the owner's language wins over the question's; never a model name.
func TestChatRole(t *testing.T) {
	t.Parallel()
	text := ChatRole()
	for _, want := range []string{
		".history",
		layout.FlowDocs,
		layout.ProjectsFile,
		layout.Work,
		"Answer in the language the Preferences section sets; when it sets none, in the language of the question.",
		"path:line",
		"diagram-design",
		"![what it shows](name.svg)",
		"ToolSearch",
		"`flow` tools",
		"`propose_action`, one call per action",
		"Never claim it is done.",
		"use the filter (project, status, settled, idleDays)",
		"Done shelf: `settled: true`",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ChatRole lacks %q:\n%s", want, text)
		}
	}
}

// The orchestrator role: its text, one definition per known agent with the spec's model and effort and the role's
// tools, an unknown agent skipped, and the policy for every other subagent. Any other role adds nothing.
func TestRole(t *testing.T) {
	t.Parallel()
	prompt, defs, policy := Role(RoleOrchestrator, []flowdproto.AgentSpec{
		{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortHigh},
		{Name: "summarizer", Model: "claude-haiku-5-5"},
	}, false)
	if !strings.HasPrefix(prompt, "## Orchestrated session") {
		t.Errorf("prompt %q", prompt)
	}
	if len(defs) != 2 {
		t.Fatalf("definitions %+v, want Explore and implementer", defs)
	}
	ex, im := defs["Explore"], defs["implementer"]
	if ex.Model != "claude-sonnet-5-5" || ex.Effort != event.EffortMedium ||
		!slices.Equal(ex.Tools, []string{"Read", "Grep", "Glob", "Bash"}) ||
		!slices.Equal(ex.DisallowedTools, []string{"mcp__flow__end_session", "mcp__flow__deploy",
			"mcp__flow__deploy_status"}) {
		t.Errorf("Explore %+v", ex)
	}
	if im.Model != "claude-opus-5-5" || im.Effort != event.EffortHigh || im.Tools != nil ||
		!slices.Equal(im.DisallowedTools, []string{"Agent", "Task", "mcp__flow__end_session", "mcp__flow__deploy",
			"mcp__flow__deploy_status"}) {
		t.Errorf("implementer %+v", im)
	}
	if policy == nil || !slices.Equal(policy.Inherit, []string{"Plan"}) || policy.Model != "opus" ||
		policy.Effort != "" {
		t.Errorf("policy %+v", policy)
	}
	if p, d, pol := Role("standard", []flowdproto.AgentSpec{{Name: "Explore", Model: "m"}}, true); p != "" || d != nil ||
		pol != nil {
		t.Errorf("standard role: %q %+v %+v", p, d, pol)
	}
}

// Only the lead ends sessions, deploys and reads deploys: no subagent gets end_session, deploy or deploy_status.
func TestRole_onlyLeadEnds(t *testing.T) {
	t.Parallel()
	for name, a := range orchestratorAgents {
		none := a.tools != nil && len(a.tools) == 0
		if !none && !slices.Contains(a.disallowedTools, "mcp__flow__end_session") {
			t.Errorf("%s may end sessions: %v", name, a.disallowedTools)
		}
		if !none && !slices.Contains(a.disallowedTools, "mcp__flow__deploy") {
			t.Errorf("%s may deploy: %v", name, a.disallowedTools)
		}
		if !none && !slices.Contains(a.disallowedTools, "mcp__flow__deploy_status") {
			t.Errorf("%s may read deploys: %v", name, a.disallowedTools)
		}
	}
}

// The parameters wait_for_sessions and create_session do not take are in no role text: a call naming one fails.
func TestRole_noRemovedParameters(t *testing.T) {
	t.Parallel()
	spec, _ := SpecRole()
	texts := map[string]string{"sessions": orchestratorSessionsPrompt, "sessions from a spec": orchestratorSessionsSpecPrompt,
		"subagents": orchestratorPrompt, "subagents from a spec": orchestratorSpecPrompt, "spec": spec}
	for name, text := range texts {
		for _, gone := range []string{"timeout_seconds", "`provider`"} {
			if strings.Contains(text, gone) {
				t.Errorf("%s: names %s", name, gone)
			}
		}
	}
}

// A spec session: its text with the rules of its plan check, and mock-writer alone, which writes in plan through its
// own mode and can neither run commands, start subagents, end sessions nor deploy.
func TestSpecRole(t *testing.T) {
	t.Parallel()
	prompt, defs := SpecRole()
	for _, want := range []string{"## Spec session", "never build it", "Never commit, push, merge, tag or open a pull request",
		"`role: plan-reviewer`", "`wait_for_sessions`", "the owner's request and answers word for word, the whole plan",
		"Flow ends them once the owner approves", "ONE `create_session`", "`wait_for_sessions` with ALL of them",
		"an objection raised twice counts once", "that answer stands", "`send_message` to EACH session of the round, " +
			"all as parallel calls in one message", "no second `create_session` with `role` while it is open",
		"Start no other session, except a handoff (`kind`) when the owner asks for one in this turn",
		"`mock-writer`", "in `.scratch/mock/` of the worktrees' parent directory, never in a worktree", "Approved: end your turn",
		"A mock needs no plan and no `ExitPlanMode`", "a new `mock-writer` run, never `SendMessage` to the last one",
		"then put its `preview` address in your answer", "no `ExitPlanMode` before the owner's answer",
		"A session forked from this one to build the approved plan is told so by a `[Flow: …]` note: these rules " +
			"then no longer hold there."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(prompt, "`end_session`") {
		t.Error("prompt names end_session, which a spec session is not offered")
	}
	if len(defs) != 1 {
		t.Fatalf("definitions %+v, want mock-writer alone", defs)
	}
	m, ok := defs["mock-writer"]
	if !ok || m.Model != "inherit" || m.PermissionMode != "acceptEdits" || m.Effort != "" ||
		!slices.Equal(m.Tools, []string{"Read", "Glob", "Grep", "Write", "Edit"}) ||
		!slices.Equal(m.DisallowedTools, []string{"mcp__flow__end_session", "mcp__flow__deploy",
			"mcp__flow__deploy_status"}) ||
		!strings.Contains(m.Prompt, "FILES:") || m.Description == "" {
		t.Errorf("mock-writer %+v", m)
	}
}

// A spec session's start: SpecRole over any role, the guard flag, and the deploy tool and rule a build session has
// (the same tool list and system prompt tail, for the fork's prompt cache); a standard session has no spec part.
// Neither carries the chat switch: a chat alone has it.
func TestNewStartSpec_spec(t *testing.T) {
	t.Parallel()
	s := Session{ID: "s1", MCPCommand: "/flowd", Deploy: true, Spec: true}
	got := NewStartSpec(s, adapterkit.AgentState{})
	prompt, defs := SpecRole()
	if !got.SpecSession || got.RolePrompt != prompt || !reflect.DeepEqual(got.Agents, defs) || got.SubagentPolicy != nil {
		t.Errorf("start %+v", got)
	}
	env := got.MCPServers["flow"].Env
	if env[mcp.DeployVar] == "" || env[mcp.LeadVar] != "" || env[mcp.ChildVar] != "" {
		t.Errorf("tool server env %v", env)
	}
	if _, chat := env[mcp.ChatVar]; chat {
		t.Errorf("spec session's tool server carries the chat switch: %v", env)
	}
	if !strings.HasSuffix(got.AppendSystemPrompt, adapterkit.DeployRule) {
		t.Errorf("no deploy rule: %q", got.AppendSystemPrompt)
	}
	s.Spec = false
	got = NewStartSpec(s, adapterkit.AgentState{})
	if got.SpecSession || got.RolePrompt != "" || got.Agents != nil || got.MCPServers["flow"].Env[mcp.DeployVar] == "" {
		t.Errorf("build session %+v", got)
	}
	if _, chat := got.MCPServers["flow"].Env[mcp.ChatVar]; chat {
		t.Errorf("build session's tool server carries the chat switch: %v", got.MCPServers["flow"].Env)
	}
}

// A build forked from a spec session starts with every part of the request prefix the spec session has (role text and
// mock-writer, the worktree note of the spec's worktrees, flow note and deploy rule, owner prompt, settings layer,
// tool server switches, model, additional directories), or its first request does not read the spec session's
// prompt cache. Not the spec guard, the mode or the id; forkOf only on its first start, the role text on every one.
func TestNewStartSpec_forkSharesTheSpecPrefix(t *testing.T) {
	t.Parallel()
	wts := []event.WorktreeAdded{
		{Repo: "trick77/flow", Branch: "flow/login", Path: "/p/sessions/login/flow", BaseRef: "origin/master"},
		{Repo: "trick77/ship", Branch: "flow/login", Path: "/p/sessions/login/ship", BaseRef: "origin/master"},
	}
	common := Session{Cwd: "/p/sessions/login", ClaudeAuth: event.ClaudeAuthSubscriptionToken,
		ClaudeExecutable: "/usr/local/bin/claude", SettingsPath: "/etc/flow/claude-settings.json", Version: "1.2.3",
		MCPCommand: "/opt/flow/bin/flowd", ProjectID: "p1", OwnerPrompt: "Answer in German.", Deploy: true,
		AttachmentsDir: "/a", AdmitSocket: "/run/flowd.sock", NoteDirs: []string{"/p/.history"},
		MCPServers: []RemoteMCP{
			{Name: "github", URL: "https://api.githubcopilot.com/mcp/", Headers: map[string]string{"Authorization": "Bearer x"}},
			{Name: "docs", URL: "https://docs.example.com/mcp"},
		}}
	spec := common
	spec.ID, spec.MCPToken, spec.Spec = "spec1", "token-spec", true
	fork := common
	fork.ID, fork.MCPToken, fork.FromSpec, fork.ForkOf, fork.Shared = "fork1", "token-fork", true, "spec1", wts
	model := "claude-opus-5-5"
	s := NewStartSpec(spec, adapterkit.AgentState{Resume: true, Model: model, Mode: event.PermissionModePlan,
		ModeCap: event.PermissionModePlan, Worktrees: wts})
	f := NewStartSpec(fork, adapterkit.AgentState{Model: model, Mode: event.PermissionModeAuto})
	if s.AppendSystemPrompt == "" || !strings.Contains(s.AppendSystemPrompt, "/p/sessions/login/ship") {
		t.Fatalf("spec session's append %q: no worktree note", s.AppendSystemPrompt)
	}
	for _, c := range []struct {
		field     string
		spec, got any
	}{
		{"rolePrompt", s.RolePrompt, f.RolePrompt},
		{"agents", s.Agents, f.Agents},
		{"subagentPolicy", s.SubagentPolicy, f.SubagentPolicy},
		{"appendSystemPrompt", s.AppendSystemPrompt, f.AppendSystemPrompt},
		{"ownerPrompt", s.OwnerPrompt, f.OwnerPrompt},
		{"settings", string(s.Settings), string(f.Settings)},
		{"model", s.Model, f.Model},
		{"effort", s.Effort, f.Effort},
		{"cwd", s.Cwd, f.Cwd},
		{"additionalDirectories", s.AdditionalDirectories, f.AdditionalDirectories},
		{"settingsPath", s.SettingsPath, f.SettingsPath},
		{"claudeExecutable", s.ClaudeExecutable, f.ClaudeExecutable},
	} {
		if !reflect.DeepEqual(c.spec, c.got) {
			t.Errorf("%s: spec session %v, fork %v", c.field, c.spec, c.got)
		}
	}
	// The tool list: the same servers, flow with the same switches; only the session's own identity in flow's env
	// differs.
	switches := func(servers map[string]MCPServer) map[string]MCPServer {
		out := maps.Clone(servers)
		if fl, ok := out["flow"]; ok {
			env := map[string]string{}
			for _, k := range []string{mcp.DeployVar, mcp.LeadVar, mcp.ChildVar, mcp.ReportVar, mcp.PlanVar} {
				env[k] = fl.Env[k]
			}
			fl.Env = env
			out["flow"] = fl
		}
		return out
	}
	if len(s.MCPServers) != 3 || !reflect.DeepEqual(switches(s.MCPServers), switches(f.MCPServers)) ||
		s.MCPServers["flow"].Env[mcp.DeployVar] == "" || s.MCPServers["github"].Type != "http" {
		t.Errorf("tool servers: spec session %+v, fork %+v", s.MCPServers, f.MCPServers)
	}
	if !s.SpecSession || f.SpecSession {
		t.Errorf("spec guard: spec session %v, fork %v", s.SpecSession, f.SpecSession)
	}
	if f.ForkOf != "spec1" || f.Resume || f.SessionID != "fork1" || f.Mode != event.PermissionModeAuto || f.ModeCap != "" {
		t.Errorf("fork's first start %+v", f)
	}
	// The SDK's totals continue from the forked transcript's: the prior ones go with the first start too.
	if f.PriorCostUSD == nil {
		t.Error("fork's first start: no prior cost")
	}
	// Its later starts resume its own conversation, with the same role text.
	later := NewStartSpec(fork, adapterkit.AgentState{Resume: true, Model: model, Mode: event.PermissionModeAuto})
	if later.ForkOf != "" || later.RolePrompt != s.RolePrompt || later.AppendSystemPrompt != s.AppendSystemPrompt {
		t.Errorf("fork's later start: forkOf %q, role or note differs", later.ForkOf)
	}
	// A resume whose cache cannot be warm any more runs on a standard session's role: no spec text, no mock-writer.
	cold := NewStartSpec(fork, adapterkit.AgentState{Resume: true, CacheCold: true, Model: model,
		Mode: event.PermissionModeAuto})
	standard := common
	standard.ID, standard.MCPToken, standard.FromSpec = "b1", "token-b", true
	want := NewStartSpec(standard, adapterkit.AgentState{Resume: true, Model: model, Mode: event.PermissionModeAuto})
	if cold.ForkOf != "" || cold.RolePrompt != want.RolePrompt || !reflect.DeepEqual(cold.Agents, want.Agents) ||
		cold.SubagentPolicy != nil || cold.SpecSession {
		t.Errorf("fork's cold resume: role %q, agents %v", cold.RolePrompt, cold.Agents)
	}
	// CacheCold alone does nothing on a first start: forking is all it is for.
	if first := NewStartSpec(fork, adapterkit.AgentState{CacheCold: true, Model: model}); first.ForkOf != "spec1" ||
		first.RolePrompt != s.RolePrompt {
		t.Errorf("fork's first start with CacheCold: forkOf %q", first.ForkOf)
	}
}

// An orchestrator fork keeps its own role text, subagents and policy at every start, cold resume or not: its request
// can never hit the spec session's prompt cache. Only its first start forks the conversation.
func TestNewStartSpec_orchestratorForkKeepsItsRole(t *testing.T) {
	t.Parallel()
	wts := []event.WorktreeAdded{
		{Repo: "trick77/flow", Branch: "flow/login", Path: "/p/sessions/login/flow", BaseRef: "origin/master"},
		{Repo: "trick77/ship", Branch: "flow/login", Path: "/p/sessions/login/ship", BaseRef: "origin/master"},
	}
	agents := []flowdproto.AgentSpec{
		{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortLow},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortHigh},
		{Name: "plan-reviewer", Model: "claude-haiku-5-5", Effort: event.EffortMedium},
	}
	wantPrompt, wantDefs, wantPolicy := Role(RoleOrchestrator, agents, true)
	specPrompt, specDefs := SpecRole()
	if wantPolicy == nil {
		t.Fatal("Role returned no subagent policy")
	}
	fork := Session{ID: "fork1", Cwd: "/p/sessions/login", Role: RoleOrchestrator, Agents: agents, FromSpec: true,
		ForkOf: "spec1", Shared: wts, MCPCommand: "/opt/flow/bin/flowd", MCPToken: "token", ProjectID: "p1"}
	model := "claude-opus-5-5"
	for _, tc := range []struct {
		name string
		st   adapterkit.AgentState
		want string
	}{
		{"first start", adapterkit.AgentState{Model: model, Mode: event.PermissionModeAuto}, "spec1"},
		{"warm resume", adapterkit.AgentState{Resume: true, Model: model, Mode: event.PermissionModeAuto}, ""},
		{"cold resume", adapterkit.AgentState{Resume: true, CacheCold: true, Model: model, Mode: event.PermissionModeAuto}, ""},
	} {
		got := NewStartSpec(fork, tc.st)
		if got.RolePrompt != wantPrompt || got.RolePrompt == specPrompt ||
			!reflect.DeepEqual(got.Agents, wantDefs) || reflect.DeepEqual(got.Agents, specDefs) ||
			!reflect.DeepEqual(got.SubagentPolicy, wantPolicy) || got.SubagentPolicy == nil ||
			got.SpecSession || got.ForkOf != tc.want {
			t.Errorf("%s: forkOf %q, spec %v, role matches role %v, role matches spec %v, agents %v, policy %+v",
				tc.name, got.ForkOf, got.SpecSession, got.RolePrompt == wantPrompt, got.RolePrompt == specPrompt,
				got.Agents, got.SubagentPolicy)
		}
	}
}

// The text from a spec names the forked case and the spec file in both orchestrator texts.
func TestRole_fromSpecIntroForkAndSpecFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text string }{
		{"subagent", orchestratorSpecPrompt},
		{"sessions", orchestratorSessionsSpecPrompt},
	} {
		for _, want := range []string{"IS the plan", "session forked from the spec session", "plan approved above",
			"`" + SpecFile + "`"} {
			if !strings.Contains(tc.text, want) {
				t.Errorf("%s lacks %q", tc.name, want)
			}
		}
	}
}

// The start of an orchestrator from a spec carries the text without planning; without the flag the planning one.
func TestNewStartSpec_fromSpec(t *testing.T) {
	t.Parallel()
	s := Session{ID: "s1", Role: RoleOrchestrator, FromSpec: true}
	if got := NewStartSpec(s, adapterkit.AgentState{}); got.RolePrompt != orchestratorSessionsSpecPrompt {
		t.Errorf("from a spec: prompt %q", got.RolePrompt)
	}
	s.FromSpec = false
	if got := NewStartSpec(s, adapterkit.AgentState{}); got.RolePrompt != orchestratorSessionsPrompt {
		t.Errorf("not from a spec: prompt %q", got.RolePrompt)
	}
}

// An orchestrator whose plan reviewers are sessions checks with one create that starts every reviewer, waits for all,
// lets an answer stand when another reviewer failed and ends each.
func TestRole_sessionsPlanCheckRound(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"ONE `create_session` with `role: plan-reviewer`", "`wait_for_sessions` on ALL its ids",
		"An objection twice counts once", "Answers stand; `send_message` the rest once",
		"none: `end_session` each, one retry, then ask the owner", "Then `end_session` each"} {
		if !strings.Contains(orchestratorSessionsPrompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(orchestratorPrompt, "ONE `create_session`") {
		t.Error("the subagent orchestrator's plan check names a review round")
	}
}

// Every orchestrator text tells when to deploy: a release the owner asked for, after its run passed, each deployable
// target of the released image in turn; a deploy alone on the owner's word.
func TestRole_deployRules(t *testing.T) {
	t.Parallel()
	wanted := []string{"is deployed too, without asking again", "a deploy without a release only on the owner's word",
		"`gh run watch`", "a failed one deploys nothing", "`deploy_status` shows what runs where", "one after another",
		"every deployable target of the released image", "name the others"}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "m"}}, nil} {
		for _, fromSpec := range []bool{false, true} {
			prompt, _, _ := Role(RoleOrchestrator, agents, fromSpec)
			for _, want := range wanted {
				if !strings.Contains(prompt, want) {
					t.Errorf("agents %v, from a spec %v: prompt lacks %q", agents, fromSpec, want)
				}
			}
		}
	}
}

// Every orchestrator text ends a finished task with the same short answer: release notes (the state of the
// work while it is not merged), own decisions, open points, the acceptance check's leftovers among the open ones,
// nothing after it. An offer the owner passed over does not come back: a build carried its spec session's through
// every wrap-up.
func TestRole_wrapUp(t *testing.T) {
	t.Parallel()
	wanted := []string{"when you call a task that changed code done",
		"only once the change is on the default branch, before that State instead (",
		"Merged later → the wrap-up again, now with the release notes.",
		"any deploy, release or merge the owner wanted has passed", "a failed one is not done",
		"your last answer is three short blocks", "no file or commit detail; at most 5)", "Release notes (",
		"Decisions (what you decided on your own, with the reason; at most 5)", "Open (what is left", "changed, not_checked and extras, follow-ups), every item, as a statement, never a question.",
		"An offer beside the task (to remember something) the owner passed over, in the spec session too, is a no: never repeat it;",
		"a question about the work itself you need answered goes to the question tool.",
		"Nothing after it.", "An answer to a question is no wrap-up."}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "m"}}, nil} {
		for _, fromSpec := range []bool{false, true} {
			prompt, _, _ := Role(RoleOrchestrator, agents, fromSpec)
			for _, want := range wanted {
				if !strings.Contains(prompt, want) {
					t.Errorf("agents %v, from a spec %v: prompt lacks %q", agents, fromSpec, want)
				}
			}
		}
	}
}

// Every orchestrator text starts the units of a wave together, without a table those on disjoint files: an
// allowance alone left them running one by one. A hotspot left for after the last wave is regenerated before every
// full check and after a fix to its source, as a commit of its own.
func TestRole_independentUnitsTogether(t *testing.T) {
	t.Parallel()
	wanted := []string{"- The units of one wave run at once (the plan's table; no table: units on disjoint files",
		"that need nothing of each other), ", regenRule,
		"A file left for after the last wave: you regenerate it yourself (one command, no code)",
		"before every full check", "again when a later fix changes its source",
		"once the last wave has reported it is a commit of its own, never a unit's."}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "m"}}, nil} {
		for _, fromSpec := range []bool{false, true} {
			prompt, _, _ := Role(RoleOrchestrator, agents, fromSpec)
			for _, want := range wanted {
				if !strings.Contains(prompt, want) {
					t.Errorf("agents %v, from a spec %v: prompt lacks %q", agents, fromSpec, want)
				}
			}
			if strings.Contains(prompt, "the plan says which needs which") {
				t.Errorf("agents %v, from a spec %v: the old wording", agents, fromSpec)
			}
		}
	}
}

// A session from an approved spec: its spec is the plan. Its text has no planning or plan check and says to stop on a
// spec that does not hold; everything from the units on is the planning text's word for word, and no plan-reviewer
// subagent is defined. Without the flag the planning text, as before.
func TestRole_fromSpec(t *testing.T) {
	t.Parallel()
	explore := flowdproto.AgentSpec{Name: "Explore", Model: "e"}
	reviewer := flowdproto.AgentSpec{Name: "plan-reviewer", Model: "p"}
	implementer := flowdproto.AgentSpec{Name: "implementer", Model: "i"}
	planOnly := []string{"- Plan: you write and revise it", "- Plan check:", "the whole plan", "you plan, brief",
		"- Units: a plan of more than one unit", unitsRule, "the plan names it and its command below the table",
		"or after it when it needs the units' code"}
	specOnly := []string{"IS the plan", "Never plan again: no `ExitPlanMode`, no plan proposal, no plan check",
		"Brief its units from it at once, the waves as its unit table has them.",
		"Mock files: `.scratch/mock/` in the worktree's parent directory.",
		"then its `preview` address in your answer and, below it, your question", "A change of scope: stop and tell the owner to revise the spec",
		"never resolve one silently"}
	for _, tc := range []struct {
		agents      []flowdproto.AgentSpec
		planned     string
		work        string
		defs, specs int
	}{
		{[]flowdproto.AgentSpec{explore, implementer, reviewer}, orchestratorPrompt, subagentsWork, 3, 2},
		{[]flowdproto.AgentSpec{explore, reviewer}, orchestratorSessionsPrompt, sessionsWork, 1, 1},
	} {
		old, oldDefs, _ := Role(RoleOrchestrator, tc.agents, false)
		got, defs, _ := Role(RoleOrchestrator, tc.agents, true)
		if old != tc.planned || len(oldDefs) != tc.defs {
			t.Errorf("not from a spec: %d definitions, prompt %q", len(oldDefs), old)
		}
		if !strings.HasSuffix(old, tc.work) || !strings.HasSuffix(got, tc.work) ||
			!strings.HasPrefix(got, "## Orchestrated session") {
			t.Errorf("from a spec: the work part differs: %q", got)
		}
		if _, ok := defs["plan-reviewer"]; ok || len(defs) != tc.specs {
			t.Errorf("from a spec: definitions %+v", defs)
		}
		for _, s := range planOnly {
			if strings.Contains(got, s) || !strings.Contains(old, s) {
				t.Errorf("%q: in the spec text or missing from the planning one", s)
			}
		}
		for _, s := range specOnly {
			if !strings.Contains(got, s) {
				t.Errorf("spec text lacks %q", s)
			}
		}
		if len(got) > len(old) {
			t.Errorf("spec text %d chars, longer than the planning one (%d)", len(got), len(old))
		}
	}
}

// A build from a spec has the acceptance-reviewer and the rule when to call it, whoever implements; any other
// orchestrator, and one whose server names no such agent, has neither. It reads only.
func TestRole_acceptance(t *testing.T) {
	t.Parallel()
	accept := flowdproto.AgentSpec{Name: AcceptanceReviewer, Model: "a"}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "i"}, accept}, {accept}} {
		prompt, defs, _ := Role(RoleOrchestrator, agents, true)
		if d, ok := defs[AcceptanceReviewer]; !ok || d.Model != "a" || slices.Contains(d.Tools, "Write") ||
			slices.Contains(d.Tools, "Edit") || !strings.HasSuffix(prompt, "\n"+acceptanceRules) {
			t.Errorf("agents %v: definition %+v, prompt %q", agents, d, prompt)
		}
		planned, defs, _ := Role(RoleOrchestrator, agents, false)
		if _, ok := defs[AcceptanceReviewer]; ok || strings.Contains(planned, AcceptanceReviewer) {
			t.Errorf("agents %v: an acceptance check without a spec", agents)
		}
		if prompt, _, _ := Role(RoleOrchestrator, agents[:len(agents)-1], true); strings.Contains(prompt, AcceptanceReviewer) {
			t.Error("the rule without the subagent")
		}
	}
	if prompt, _ := SpecRole(); !strings.Contains(prompt, "`## Acceptance criteria`") || !strings.Contains(prompt, "- AC-<n>:") {
		t.Error("the spec session is not told to write criteria")
	}
	if prompt, _ := SpecRole(); !strings.Contains(prompt, "them, so no line about how it is built. A revised plan keeps "+
		"the numbers of the criteria it keeps.\n"+unitsRule) {
		t.Error("the spec session is not told to list its units in waves")
	}
	for _, want := range []string{"the plan names it and its command below the table",
		"or after it when it needs the units' code"} {
		if prompt, _ := SpecRole(); !strings.Contains(prompt, want) {
			t.Errorf("spec session lacks %q", want)
		}
	}
}

// A spec names what its build waits for, and the build checks it before it briefs anyone: a build once began the units
// it held for independent while the pull request its plan waited for was open. Every orchestrator counts a check as
// passed by its exit code alone.
func TestRole_preconditionAndChecks(t *testing.T) {
	t.Parallel()
	if prompt, _ := SpecRole(); !strings.Contains(prompt, "`## Precondition`") {
		t.Error("the spec session is not told to name what the build waits for")
	}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "m"}}, nil} {
		for _, fromSpec := range []bool{false, true} {
			prompt, _, _ := Role(RoleOrchestrator, agents, fromSpec)
			if got := strings.Contains(prompt, "`## Precondition` section → check it before the first brief"); got != fromSpec {
				t.Errorf("agents %v, from a spec %v: precondition rule %v", agents, fromSpec, got)
			}
			if !strings.Contains(prompt, checkRule) {
				t.Errorf("agents %v, from a spec %v: prompt lacks %q", agents, fromSpec, checkRule)
			}
		}
	}
}

// Agents without an implementer (a composition that implements by started sessions): the sessions text and no plan
// reviewer subagent, even if sent; with one, both subagents and the subagent text.
func TestRole_composition(t *testing.T) {
	t.Parallel()
	explore := flowdproto.AgentSpec{Name: "Explore", Model: "e", Effort: event.EffortLow}
	reviewer := flowdproto.AgentSpec{Name: "plan-reviewer", Model: "p", Effort: event.EffortMedium}
	all := []flowdproto.AgentSpec{explore, {Name: "implementer", Model: "i", Effort: event.EffortHigh}, reviewer}
	subPrompt, wantDefs, wantPolicy := Role(RoleOrchestrator, all, false)
	if len(wantDefs) != 3 || !strings.Contains(subPrompt, "the `implementer` subagent writes code") ||
		strings.Contains(subPrompt, "YOUR worktree") {
		t.Errorf("with an implementer: definitions %+v, prompt %q", wantDefs, subPrompt)
	}
	prompt, defs, policy := Role(RoleOrchestrator, []flowdproto.AgentSpec{explore, reviewer}, false)
	if len(defs) != 1 || !reflect.DeepEqual(defs["Explore"], wantDefs["Explore"]) ||
		!reflect.DeepEqual(policy, wantPolicy) {
		t.Errorf("definitions %+v, policy %+v", defs, policy)
	}
	if strings.Contains(prompt, "implementer") || !strings.Contains(prompt, "YOUR worktree") {
		t.Errorf("prompt %q", prompt)
	}
}

// The code review runs in the code-reviewer subagent, on its model, in every shape of the role; a server that names
// no such agent leaves the skill to the orchestrator.
func TestRole_codeReviewer(t *testing.T) {
	t.Parallel()
	review := flowdproto.AgentSpec{Name: CodeReviewer, Model: "r"}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "i"}, review}, {review}} {
		for _, fromSpec := range []bool{true, false} {
			prompt, defs, _ := Role(RoleOrchestrator, agents, fromSpec)
			d, ok := defs[CodeReviewer]
			if !ok || d.Model != "r" || d.Tools != nil || !slices.Contains(d.DisallowedTools, "Edit") ||
				!slices.Contains(d.DisallowedTools, endSessionTool) {
				t.Errorf("agents %v: definition %+v", agents, d)
			}
			if !strings.Contains(prompt, reviewByAgent) || strings.Contains(prompt, reviewBySkill) {
				t.Errorf("agents %v, from spec %v: the rule does not name the subagent", agents, fromSpec)
			}
			for _, want := range []string{"ONE more review of the whole diff at level medium",
				"The diff changes `REVIEW.md` or `AGENTS.md` → tell the owner"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("agents %v, from spec %v: the text lacks %q", agents, fromSpec, want)
				}
			}
			old, _, _ := Role(RoleOrchestrator, agents[:len(agents)-1], fromSpec)
			if strings.Contains(old, CodeReviewer) || !strings.Contains(old, reviewBySkill) {
				t.Errorf("agents %v, from spec %v: the subagent named without its definition", agents, fromSpec)
			}
		}
	}
}
