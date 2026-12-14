package claude

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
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
		!slices.Equal(ex.DisallowedTools, []string{"mcp__flow__end_session", "mcp__flow__deploy"}) {
		t.Errorf("Explore %+v", ex)
	}
	if im.Model != "claude-opus-5-5" || im.Effort != event.EffortHigh || im.Tools != nil ||
		!slices.Equal(im.DisallowedTools, []string{"Agent", "Task", "mcp__flow__end_session", "mcp__flow__deploy"}) {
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

// Only the lead ends sessions and deploys: no subagent gets end_session or deploy.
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
	}
}

// A spec session: its text with the rules of its plan check, and mock-writer alone, which writes in plan through its
// own mode and can neither run commands, start subagents, end sessions nor deploy.
func TestSpecRole(t *testing.T) {
	t.Parallel()
	prompt, defs := SpecRole()
	for _, want := range []string{"## Spec session", "never build it", "Never commit, push, merge, tag or open a pull request",
		"`role: plan-reviewer`", "`wait_for_sessions`", "the owner's request and answers word for word, the whole plan",
		"Flow ends it once the owner approves", "`send_message` to the SAME session", "Start no other session",
		"`mock-writer`", "Approved: end your turn"} {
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
		!slices.Equal(m.DisallowedTools, []string{"mcp__flow__end_session", "mcp__flow__deploy"}) ||
		!strings.Contains(m.Prompt, "FILES:") || m.Description == "" {
		t.Errorf("mock-writer %+v", m)
	}
}

// A spec session's start: SpecRole over any role, the guard flag, and the deploy tool and rule a build session has
// (the same tool list and system prompt tail, for the fork's prompt cache); a standard session has no spec part.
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
	if !strings.HasSuffix(got.AppendSystemPrompt, adapterkit.DeployRule) {
		t.Errorf("no deploy rule: %q", got.AppendSystemPrompt)
	}
	s.Spec = false
	got = NewStartSpec(s, adapterkit.AgentState{})
	if got.SpecSession || got.RolePrompt != "" || got.Agents != nil || got.MCPServers["flow"].Env[mcp.DeployVar] == "" {
		t.Errorf("build session %+v", got)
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

// Every orchestrator text tells when to deploy: a release the owner asked for, after its run passed, each deployable
// target of the released image in turn; a deploy alone on the owner's word.
func TestRole_deployRules(t *testing.T) {
	t.Parallel()
	wanted := []string{"is deployed too, without asking again", "a deploy without a release only on the owner's word",
		"`gh run watch`", "a failed one deploys nothing", "`deploy` without arguments", "one after another",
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

// Every orchestrator text starts independent units together: an allowance alone left them running one by one.
func TestRole_independentUnitsTogether(t *testing.T) {
	t.Parallel()
	for _, agents := range [][]flowdproto.AgentSpec{{{Name: "implementer", Model: "m"}}, nil} {
		for _, fromSpec := range []bool{false, true} {
			prompt, _, _ := Role(RoleOrchestrator, agents, fromSpec)
			if !strings.Contains(prompt, "need nothing of each other (the plan says which needs which) run at once") {
				t.Errorf("agents %v, from a spec %v: prompt %q", agents, fromSpec, prompt)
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
	planOnly := []string{"- Plan: you write and revise it", "- Plan check:", "the whole plan", "you plan, brief"}
	specOnly := []string{"IS the plan", "Never plan again: no `ExitPlanMode`, no plan proposal, no plan check",
		"Mock files it names are in your worktree", "Spec wrong or incomplete while you build: stop and tell the owner",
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
