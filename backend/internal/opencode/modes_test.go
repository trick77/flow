package opencode

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func TestAgentFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  event.PermissionMode
		agent string
		want  string
	}{
		{"plan runs the plan agent", event.PermissionModePlan, "", "plan"},
		{"plan ignores the session's agent", event.PermissionModePlan, "build", "plan"},
		{"auto runs the session's agent", event.PermissionModeAuto, "build", "build"},
		{"no agent falls back to build", event.PermissionModeAuto, "", "build"},
		{"a session agent is kept", event.PermissionModeAuto, "oracle", "oracle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentFor(tc.mode, tc.agent); got != tc.want {
				t.Errorf("agentFor(%s, %q) = %q, want %q", tc.mode, tc.agent, got, tc.want)
			}
		})
	}
}

// secretAsk, then planAsk or planDeny, are the rules every list ends with.
var (
	secretAsk = Rule{Action: "flow_request_secret", Resource: "*", Effect: "ask"}
	planAsk   = Rule{Action: "flow_propose_plan", Resource: "*", Effect: "ask"}
	planDeny  = Rule{Action: "flow_propose_plan", Resource: "*", Effect: "deny"}
)

// allModes is every mode, the empty one included.
var allModes = []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAuto, ""}

func TestRulesFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode event.PermissionMode
		want []Rule
	}{
		{event.PermissionModePlan, []Rule{{Action: "edit", Resource: "*", Effect: "deny"}, secretAsk, planAsk}},
		{event.PermissionModeAuto, []Rule{secretAsk, planDeny}},
		{"", []Rule{secretAsk, planDeny}},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			got := rulesFor(tc.mode)
			if got == nil {
				t.Fatal("rules are nil; the create needs a list")
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rulesFor(%q) = %v, want %v", tc.mode, got, tc.want)
			}
		})
	}
}

// The subagent tool runs in every mode, plan included: Flow carries a subagent's work in a turn the provider starts,
// and a child session inherits the parent's rules, so no mode denies `subagent`, or `task`, the name it had in other
// versions. Plan denies file changes instead, which its child inherits.
func TestRulesForSubagent(t *testing.T) {
	t.Parallel()
	for _, mode := range allModes {
		for _, r := range rulesFor(mode) {
			if (r.Action == "subagent" || r.Action == "task") && r.Effect == "deny" {
				t.Errorf("rulesFor(%q) denies %q, want the subagent tool allowed in every mode", mode, r.Action)
			}
		}
	}
	plan := rulesFor(event.PermissionModePlan)
	if want := []Rule{{Action: "edit", Resource: "*", Effect: "deny"}, secretAsk, planAsk}; !slices.Equal(plan, want) {
		t.Errorf("plan's rules = %v, want %v", plan, want)
	}
}

// Every list of rules Flow sends ends with the secret ask and the plan rule, since OpenCode lets the later of two
// matching rules win: the session's asks for a plan in plan mode alone, a child's never. The actions are the flow tool
// server's, built from the name the server is registered under.
func TestRulesEndWithFlowTools(t *testing.T) {
	t.Parallel()
	if secretAction != secretAsk.Action || planAction != planAsk.Action {
		t.Fatalf("actions %q and %q, want %q and %q", secretAction, planAction, secretAsk.Action, planAsk.Action)
	}
	for _, mode := range allModes {
		t.Run(string(mode), func(t *testing.T) {
			plan := planDeny
			if mode == event.PermissionModePlan {
				plan = planAsk
			}
			own := modeRules(mode)
			for _, r := range own {
				if r.Action == secretAction || r.Action == planAction {
					t.Errorf("modeRules(%q) = %v, want no flow tool's rule", mode, own)
				}
			}
			if got, want := rulesFor(mode), slices.Concat(own, []Rule{secretAsk, plan}); !slices.Equal(got, want) {
				t.Errorf("rulesFor(%q) = %v, want %v", mode, got, want)
			}
			if got, want := childRulesFor(mode), slices.Concat(own, []Rule{secretAsk, planDeny}); !slices.Equal(got, want) {
				t.Errorf("childRulesFor(%q) = %v, want %v", mode, got, want)
			}
		})
	}
}

// An implementer's list is the mode's own rules, then the git denies, then the secret ask and the plan deny: a git deny
// before a mode's shell ask would lose to it.
func TestImplementerRulesFor(t *testing.T) {
	t.Parallel()
	denies := implementerDenies()
	for _, mode := range allModes {
		want := append(append(modeRules(mode), denies...), secretAsk, planDeny)
		if got := implementerRulesFor(mode); !slices.Equal(got, want) {
			t.Errorf("implementerRulesFor(%q) = %v, want %v", mode, got, want)
		}
	}
	if want := WantImplementerDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
}

// A spec session runs agent build in every mode, plan included: the plan agent cannot write a mock.
func TestSpecAgent(t *testing.T) {
	t.Parallel()
	if got := specAgent(""); got != "build" {
		t.Errorf("specAgent(\"\") = %q, want build", got)
	}
	if got := specAgent("oracle"); got != "oracle" {
		t.Errorf("specAgent(oracle) = %q, want the session's agent", got)
	}
}

// A spec session's list is auto's own rules (none: edit and write stay allowed), then the git denies, then the secret
// ask and the plan rule as a plain session has it: ask in plan mode, which its cap holds it in. Its subagents get the
// same denies and the plan deny. A plain plan session keeps its agent and its edit deny.
func TestSpecRulesFor(t *testing.T) {
	t.Parallel()
	denies := specDenies()
	for _, r := range denies {
		if r.Action != "shell" || r.Effect != "deny" {
			t.Errorf("spec deny %+v, want a shell deny", r)
		}
	}
	for _, mode := range allModes {
		plan := planDeny
		if mode == event.PermissionModePlan {
			plan = planAsk
		}
		got := specRulesFor(mode)
		if want := append(slices.Clone(denies), secretAsk, plan); !slices.Equal(got, want) {
			t.Errorf("specRulesFor(%q) = %v, want %v", mode, got, want)
		}
		for _, r := range got {
			if r.Action == "edit" || r.Action == "write" || r.Action == "*" {
				t.Errorf("specRulesFor(%q) has %+v, want file changes allowed", mode, r)
			}
		}
	}
	if got, want := specChildRules(), append(slices.Clone(denies), secretAsk, planDeny); !slices.Equal(got, want) {
		t.Errorf("specChildRules() = %v, want %v", got, want)
	}
	if want := WantSpecDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
	if got := agentFor(event.PermissionModePlan, ""); got != "plan" {
		t.Errorf("a plain plan session's agent %q, want plan", got)
	}
	if got := rulesFor(event.PermissionModePlan); !slices.Contains(got, Rule{Action: "edit", Resource: "*", Effect: "deny"}) {
		t.Errorf("a plain plan session's rules %v, want edit denied", got)
	}
}

// WantSpecDenies are the denies a spec session must get, for the external tests too: every git deny of an implementer,
// in every form, and tag beside them, then gh pr and gh release.
func WantSpecDenies() []Rule {
	rules := WantImplementerDenies()
	for _, pattern := range []string{"git tag *", "git -C * tag *", "git -c * tag *", "git --no-pager tag *"} {
		rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
	}
	for _, pattern := range []string{"gh pr *", "gh release *"} {
		rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
	}
	return rules
}

// WantImplementerDenies are the git denies an implementer must get, for the external tests too.
func WantImplementerDenies() []Rule {
	var rules []Rule
	for _, c := range []string{"commit", "push", "stash", "reset", "restore", "checkout", "switch", "rebase", "merge",
		"cherry-pick", "revert", "am", "apply", "clean", "pull", "rm", "mv", "config", "worktree", "branch -d",
		"branch -D", "branch -f", "branch -m", "branch -M", "bisect", "read-tree", "checkout-index", "update-ref"} {
		for _, pattern := range []string{"git " + c + " *", "git -C * " + c + " *", "git -c * " + c + " *",
			"git --no-pager " + c + " *"} {
			rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
		}
	}
	return rules
}

// DeepSeek Flash runs at the variant the effort names, at high for an effort it has no variant for; every model whose
// variants are not known here at its provider's default.
func TestVariantFor(t *testing.T) {
	t.Parallel()
	flash := Model{ID: "deepseek-flash", ProviderID: "deepseek"}
	for effort, want := range map[event.Effort]string{
		"":                  "high",
		event.EffortDefault: "high",
		event.EffortLow:     "low",
		event.EffortMedium:  "high",
		event.EffortHigh:    "high",
		event.EffortXhigh:   "high",
		event.EffortMax:     "max",
	} {
		if got := variantFor(flash, effort); got != want {
			t.Errorf("variantFor(%+v, %q) = %q, want %q", flash, effort, got, want)
		}
	}
	for _, m := range []Model{
		{ID: "deepseek-pro", ProviderID: "deepseek"},
		{ID: "claude-sonnet-4-5", ProviderID: "anthropic"},
		{ID: "deepseek-flash", ProviderID: "other"},
		{ID: "mimo-v2.6-pro", ProviderID: "xiaomi-token-plan-sgp"},
		{},
	} {
		for _, effort := range append([]event.Effort{""}, event.EffortValues...) {
			if got := variantFor(m, effort); got != "" {
				t.Errorf("variantFor(%+v, %q) = %q, want none", m, effort, got)
			}
		}
	}
	// MiMo has no variants in OpenCode: whatever the effort, the provider's default.
	for _, effort := range append([]event.Effort{""}, event.EffortValues...) {
		if got := Variant("xiaomi-token-plan-sgp/mimo-v2.6-pro", effort); got != "" {
			t.Errorf("Variant(mimo, %q) = %q, want none", effort, got)
		}
	}
}
