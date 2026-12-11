package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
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

// The plan reviewer has no tools at all, with model and effort from the spec.
func TestRole_planReviewer(t *testing.T) {
	t.Parallel()
	_, defs, _ := Role(RoleOrchestrator, "orchestrated", []flowdproto.AgentSpec{
		{Name: "plan-reviewer", Model: "p", Effort: event.EffortMedium}})
	want := Agent{Description: "Checks a finished plan once, from its text alone, no tools. Reports OBJECTIONS: n.",
		Prompt: adapterkit.PlanReviewerPrompt, Model: "p", Effort: event.EffortMedium, Tools: []string{}}
	if len(defs) != 1 || !reflect.DeepEqual(defs["plan-reviewer"], want) {
		t.Errorf("definitions %+v, want %+v", defs, want)
	}
}

// No tools and all tools differ on the wire: an empty list is sent, a nil one is left out.
func TestAgent_tools(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tools []string
		want  string
	}{
		{nil, `{"description":"","prompt":"","model":""}`},
		{[]string{}, `{"description":"","prompt":"","model":"","tools":[]}`},
	} {
		b, err := json.Marshal(Agent{Tools: tc.tools})
		if err != nil || string(b) != tc.want {
			t.Errorf("tools %#v: %s, %v; want %s", tc.tools, b, err, tc.want)
		}
	}
}

// Only the lead ends sessions: no subagent gets end_session.
func TestRole_onlyLeadEnds(t *testing.T) {
	t.Parallel()
	for name, a := range orchestratorAgents {
		none := a.tools != nil && len(a.tools) == 0
		if !none && !slices.Contains(a.disallowedTools, "mcp__flow__end_session") {
			t.Errorf("%s may end sessions: %v", name, a.disallowedTools)
		}
	}
}

// The composition decides who implements and who checks the plan: started sessions (neither subagent, even if sent) for
// orchestrated-opencode, subagents for every other, an unknown one included.
func TestRole_composition(t *testing.T) {
	t.Parallel()
	agents := []flowdproto.AgentSpec{{Name: "Explore", Model: "e", Effort: event.EffortLow},
		{Name: "implementer", Model: "i", Effort: event.EffortHigh},
		{Name: "plan-reviewer", Model: "p", Effort: event.EffortMedium}}
	_, wantDefs, wantPolicy := Role(RoleOrchestrator, "", agents)
	for _, comp := range []string{"", "orchestrated", "from-a-newer-server"} {
		prompt, defs, policy := Role(RoleOrchestrator, comp, agents)
		// The digest pins the text byte for byte: it is assembled from parts the other text shares.
		sum := sha256.Sum256([]byte(prompt))
		if got := hex.EncodeToString(sum[:]); got != "57f3aeda16ca29b8f6f2f766f56c83f26217b28ecbbe41555917ed07390a6a63" {
			t.Errorf("composition %q: prompt changed (%s): %q", comp, got, prompt)
		}
		if len(defs) != 3 || !reflect.DeepEqual(defs, wantDefs) || !reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("composition %q: %+v %+v", comp, defs, policy)
		}
	}

	for _, sent := range [][]flowdproto.AgentSpec{agents[:1], agents} {
		prompt, defs, policy := Role(RoleOrchestrator, "orchestrated-opencode", sent)
		if len(defs) != 1 || !reflect.DeepEqual(defs["Explore"], wantDefs["Explore"]) ||
			!reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("sent %+v: %+v %+v", sent, defs, policy)
		}
		if strings.Contains(prompt, "implementer") || strings.Contains(prompt, "`plan-reviewer` subagent") ||
			strings.HasSuffix(prompt, "\n") {
			t.Errorf("prompt %q", prompt)
		}
		for _, want := range []string{"## Orchestrated session\n", "`Explore` subagent", "never the `Plan` subagent",
			"A brief has: Goal", "YOUR worktree", "`provider`, `model` or `repos`", "`git rev-parse HEAD`",
			"`wait_for_sessions`", "`end_session`", "no session you started is left open", "run the Check yourself", "disjoint files", "`send_message`", "provider_unavailable",
			"`run_in_background`", "`role: plan-reviewer` (allowed in plan mode)", "in a message of its own",
			"`timeout_seconds: 600`", "No `ExitPlanMode` unchecked", "no second check", "`code-review` skill",
			"Do not read the whole diff"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt without %q: %q", want, prompt)
			}
		}
	}
}
