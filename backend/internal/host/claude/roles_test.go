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
		policy.Effort != event.EffortMedium {
		t.Errorf("policy %+v", policy)
	}
	if p, d, pol := Role("standard", []flowdproto.AgentSpec{{Name: "Explore", Model: "m"}}, true); p != "" || d != nil ||
		pol != nil {
		t.Errorf("standard role: %q %+v %+v", p, d, pol)
	}
}

// The chat proposes a new session instead of refusing it, and looks for past work with its search first, in
// the projects' indexes when that is off.
func TestChatRole_proposesSessions(t *testing.T) {
	t.Parallel()
	if r := ChatRole(); !strings.Contains(r, "`session_create`") ||
		strings.Contains(r, "to start a session: say that this chat cannot") {
		t.Errorf("chat role %q", r)
	}
	if r := ChatRole(); !strings.Contains(r, layout.HistoryIndex("<project>")+" lists them") ||
		!strings.Contains(r, "first `search_history`") || !strings.Contains(r, "grep every project's INDEX.md") {
		t.Errorf("chat role does not send to the search and the history index: %q", r)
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

// A spec session has mock-writer alone, which writes in plan through its own mode and can neither run commands, start
// subagents, end sessions nor deploy.
func TestSpecRole(t *testing.T) {
	t.Parallel()
	_, defs := SpecRole()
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
		{Name: AcceptanceReviewer, Model: "claude-haiku-5-5", Effort: event.EffortMedium},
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

// The server chooses the subagents, the host defines each known one it is given, whoever implements and whether or not
// the session is from a spec.
func TestRole_definesWhatItIsGiven(t *testing.T) {
	t.Parallel()
	for name := range orchestratorAgents {
		for _, fromSpec := range []bool{true, false} {
			_, defs, _ := Role(RoleOrchestrator, []flowdproto.AgentSpec{{Name: name, Model: "m"}}, fromSpec)
			if d, ok := defs[name]; !ok || d.Model != "m" || len(defs) != 1 {
				t.Errorf("%s, from spec %v: definitions %+v", name, fromSpec, defs)
			}
		}
	}
}

// A session from an approved spec runs on the from-spec text, which ends in the planning text's work part and is no
// longer than it. Without the flag the planning text, as before.
func TestRole_fromSpec(t *testing.T) {
	t.Parallel()
	explore := flowdproto.AgentSpec{Name: "Explore", Model: "e"}
	implementer := flowdproto.AgentSpec{Name: "implementer", Model: "i"}
	for _, tc := range []struct {
		agents              []flowdproto.AgentSpec
		planned, spec, work string
	}{
		{[]flowdproto.AgentSpec{explore, implementer}, orchestratorPrompt, orchestratorSpecPrompt, subagentsWork},
		{[]flowdproto.AgentSpec{explore}, orchestratorSessionsPrompt, orchestratorSessionsSpecPrompt, sessionsWork},
	} {
		old, _, _ := Role(RoleOrchestrator, tc.agents, false)
		got, _, _ := Role(RoleOrchestrator, tc.agents, true)
		if old != tc.planned {
			t.Errorf("not from a spec: prompt %q", old)
		}
		if !strings.HasSuffix(old, tc.work) || !strings.HasSuffix(got, tc.work) ||
			!strings.HasPrefix(got, "## Orchestrated session") {
			t.Errorf("from a spec: the work part differs: %q", got)
		}
		if got != tc.spec {
			t.Errorf("from a spec: prompt %q", got)
		}
		if len(got) > len(old) {
			t.Errorf("spec text %d chars, longer than the planning one (%d)", len(got), len(old))
		}
	}
}

// A build given the acceptance-reviewer has the rule when to call it, whoever implements; one whose server names no
// such agent has neither. It edits nothing: Write is for its scripts.
func TestRole_acceptance(t *testing.T) {
	t.Parallel()
	accept := flowdproto.AgentSpec{Name: AcceptanceReviewer, Model: "a"}
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "i"}, accept}, {accept}} {
		prompt, defs, _ := Role(RoleOrchestrator, agents, true)
		if d, ok := defs[AcceptanceReviewer]; !ok || d.Model != "a" || slices.Contains(d.Tools, "Edit") || !strings.HasSuffix(prompt, "\n"+acceptanceRules) {
			t.Errorf("agents %v: definition %+v, prompt %q", agents, d, prompt)
		}
		for _, fromSpec := range []bool{true, false} {
			if prompt, _, _ := Role(RoleOrchestrator, agents[:len(agents)-1], fromSpec); strings.Contains(prompt, AcceptanceReviewer) {
				t.Errorf("from spec %v: the rule without the subagent", fromSpec)
			}
		}
	}
	if prompt, _ := SpecRole(); !strings.Contains(prompt, "`## Acceptance criteria`") || !strings.Contains(prompt, "- AC-<n>:") {
		t.Error("the spec session is not told to write criteria")
	}
}

// A spec names what its build waits for under the heading the host reads it from.
func TestRole_preconditionAndChecks(t *testing.T) {
	t.Parallel()
	if prompt, _ := SpecRole(); !strings.Contains(prompt, "`## Precondition`") {
		t.Error("the spec session is not told to name what the build waits for")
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
			old, _, _ := Role(RoleOrchestrator, agents[:len(agents)-1], fromSpec)
			if strings.Contains(old, CodeReviewer) || !strings.Contains(old, reviewBySkill) {
				t.Errorf("agents %v, from spec %v: the subagent named without its definition", agents, fromSpec)
			}
		}
	}
}
