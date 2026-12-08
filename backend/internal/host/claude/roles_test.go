package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// The orchestrator role: its text, one definition per known agent with the spec's model and effort and the role's
// tools, an unknown agent skipped, and the policy for every other subagent. Any other role adds nothing.
func TestRole(t *testing.T) {
	t.Parallel()
	prompt, defs, policy := Role(RoleOrchestrator, "", []flowdproto.AgentSpec{
		{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortHigh},
		{Name: "summarizer", Model: "claude-haiku-5-5"},
	})
	if !strings.HasPrefix(prompt, "## Orchestrated session") || strings.HasSuffix(prompt, "\n") ||
		!strings.Contains(prompt, "the `Explore` subagent") || !strings.Contains(prompt, "`create_session`") ||
		!strings.Contains(prompt, "`wait_for_sessions`") || !strings.Contains(prompt, "`end_session`") {
		t.Errorf("prompt %q", prompt)
	}
	if len(defs) != 2 {
		t.Fatalf("definitions %+v, want Explore and implementer", defs)
	}
	ex, im := defs["Explore"], defs["implementer"]
	if ex.Model != "claude-sonnet-5-5" || ex.Effort != event.EffortMedium || ex.Description == "" ||
		!strings.HasPrefix(ex.Prompt, "Read-only: no file changes") ||
		!slices.Equal(ex.Tools, []string{"Read", "Grep", "Glob", "Bash"}) ||
		!slices.Equal(ex.DisallowedTools, []string{"mcp__flow__end_session"}) {
		t.Errorf("Explore %+v", ex)
	}
	if im.Model != "claude-opus-5-5" || im.Effort != event.EffortHigh || im.Description == "" ||
		!strings.HasPrefix(im.Prompt, "You get one brief") || !strings.HasSuffix(im.Prompt, `or "none">`) ||
		im.Tools != nil || !slices.Equal(im.DisallowedTools, []string{"Agent", "Task", "mcp__flow__end_session"}) {
		t.Errorf("implementer %+v", im)
	}
	if ex.PlanGate || ex.Efforts != nil || im.PlanGate || im.Efforts != nil {
		t.Errorf("Explore %+v, implementer %+v: want neither a plan gate nor efforts of a call", ex, im)
	}
	if policy == nil || !slices.Equal(policy.Inherit, []string{"Plan"}) || policy.Model != "opus" ||
		policy.Effort != event.EffortMedium {
		t.Errorf("policy %+v", policy)
	}

	// Effort default: no effort in the definition, so Claude Code uses its own.
	_, defs, _ = Role(RoleOrchestrator, "", []flowdproto.AgentSpec{{Name: "Explore", Model: "m", Effort: event.EffortDefault}})
	b, err := json.Marshal(defs["Explore"])
	if err != nil {
		t.Fatal(err)
	}
	if defs["Explore"].Effort != "" || strings.Contains(string(b), `"effort"`) {
		t.Errorf("default effort: %s, want no effort", b)
	}

	for _, role := range []string{"", "standard"} {
		for _, comp := range []string{"", "orchestrated", "orchestrated-opencode"} {
			if p, d, pol := Role(role, comp, []flowdproto.AgentSpec{{Name: "Explore", Model: "m"}}); p != "" || d != nil ||
				pol != nil {
				t.Errorf("role %q, composition %q: %q %+v %+v", role, comp, p, d, pol)
			}
		}
	}
}

// The planning and reviewing subagents, in either composition: read-only tools, no subagents of their own, model and
// effort from the spec; the planner and its reviewer gate the plan, a call of the other two may run at medium.
func TestRole_reviewers(t *testing.T) {
	t.Parallel()
	medium := []event.Effort{event.EffortMedium}
	for _, comp := range []string{"orchestrated", "orchestrated-opencode"} {
		prompt, defs, _ := Role(RoleOrchestrator, comp, []flowdproto.AgentSpec{
			{Name: "planner", Model: "w", Effort: event.EffortLow},
			{Name: "plan-reviewer", Model: "p", Effort: event.EffortHigh},
			{Name: "reviewer", Model: "r", Effort: event.EffortXhigh},
			{Name: "review-judge", Model: "j", Effort: event.EffortMax},
		})
		if !strings.Contains(prompt, reviewRules) || !strings.Contains(prompt, "fails twice") ||
			!strings.Contains(prompt, "never `SendMessage`") || !strings.Contains(prompt, "no second review") ||
			!strings.Contains(prompt, "A rejected plan:") || !strings.Contains(prompt, "Second voice:") ||
			!strings.Contains(prompt, "allowed in plan mode") || !strings.Contains(prompt, "in a message of its own") ||
			!strings.Contains(prompt, "look at it with `get_status`") {
			t.Errorf("%s: prompt without the review rules: %q", comp, prompt)
		}
		if len(defs) != 4 {
			t.Errorf("%s: definitions %+v, want four", comp, defs)
		}
		for _, want := range []struct {
			name, model, block string
			effort             event.Effort
			planGate           bool
			efforts            []event.Effort
			json               string
		}{
			{"planner", "w", "the plan in Markdown", event.EffortLow, true, nil, `"planGate":true`},
			{"plan-reviewer", "p", "OBJECTIONS: <n>", event.EffortHigh, true, nil, `"planGate":true`},
			{"reviewer", "r", "FINDINGS: <n>", event.EffortXhigh, false, medium, `"efforts":["medium"]`},
			{"review-judge", "j", "REJECTED: <m>", event.EffortMax, false, medium, `"efforts":["medium"]`},
		} {
			d := defs[want.name]
			if d.Model != want.model || d.Effort != want.effort || d.PlanGate != want.planGate ||
				!slices.Equal(d.Efforts, want.efforts) || d.Description == "" ||
				!strings.HasPrefix(d.Prompt, "Read-only: no file changes") || !strings.Contains(d.Prompt, want.block) ||
				!slices.Equal(d.Tools, []string{"Read", "Grep", "Glob", "Bash"}) ||
				!slices.Equal(d.DisallowedTools, []string{"Agent", "Task", "mcp__flow__end_session"}) {
				t.Errorf("%s: %s %+v", comp, want.name, d)
			}
			// The session may hold several worktrees, its directory then being no repository.
			if strings.HasPrefix(want.name, "review") && !strings.Contains(d.Prompt, "git -C") {
				t.Errorf("%s: %s prompt without git -C: %q", comp, want.name, d.Prompt)
			}
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), want.json) {
				t.Errorf("%s: %s %s, want %s", comp, want.name, b, want.json)
			}
		}
	}
}

// Only the lead ends sessions: no subagent gets end_session.
func TestRole_onlyLeadEnds(t *testing.T) {
	t.Parallel()
	for name, a := range orchestratorAgents {
		if !slices.Contains(a.disallowedTools, "mcp__flow__end_session") {
			t.Errorf("%s may end sessions: %v", name, a.disallowedTools)
		}
	}
}

// The composition decides who implements: started sessions (no implementer subagent, even if one is sent) for
// orchestrated-opencode, the implementer subagent for every other, an unknown one included.
func TestRole_composition(t *testing.T) {
	t.Parallel()
	agents := []flowdproto.AgentSpec{{Name: "Explore", Model: "e", Effort: event.EffortLow},
		{Name: "implementer", Model: "i", Effort: event.EffortHigh}}
	_, wantDefs, wantPolicy := Role(RoleOrchestrator, "", agents)
	for _, comp := range []string{"", "orchestrated", "from-a-newer-server"} {
		prompt, defs, policy := Role(RoleOrchestrator, comp, agents)
		// The digest pins the text byte for byte: it is assembled from parts the other text shares.
		sum := sha256.Sum256([]byte(prompt))
		if got := hex.EncodeToString(sum[:]); got != "05d7b8a5a1be9e9da785d78ce19c1c36071413fcb1fa63b66f5e7dc268de03b4" {
			t.Errorf("composition %q: prompt changed (%s): %q", comp, got, prompt)
		}
		if len(defs) != 2 || !reflect.DeepEqual(defs, wantDefs) || !reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("composition %q: %+v %+v", comp, defs, policy)
		}
	}

	for _, sent := range [][]flowdproto.AgentSpec{agents[:1], agents} {
		prompt, defs, policy := Role(RoleOrchestrator, "orchestrated-opencode", sent)
		if len(defs) != 1 || !reflect.DeepEqual(defs["Explore"], wantDefs["Explore"]) ||
			!reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("sent %+v: %+v %+v", sent, defs, policy)
		}
		if strings.Contains(prompt, "implementer") || strings.HasSuffix(prompt, "\n") {
			t.Errorf("prompt %q", prompt)
		}
		for _, want := range []string{"## Orchestrated session\n", "`Explore` subagent", "propose a plan",
			"A brief has: Goal", "YOUR worktree", "`provider`, `model` or `repos`", "`git rev-parse HEAD`",
			"`wait_for_sessions`", "`end_session`", "no session you started is left open", "run the Check yourself", "disjoint files", "`send_message`", "provider_unavailable",
			"`run_in_background`", "`planner` subagent", "plan-reviewer", "review-judge", "LEVEL: medium"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt without %q: %q", want, prompt)
			}
		}
	}
}
