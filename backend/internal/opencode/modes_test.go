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
	irreversible := WantIrreversibleDenies()
	for _, tc := range []struct {
		mode event.PermissionMode
		want []Rule
	}{
		{event.PermissionModePlan, slices.Concat([]Rule{{Action: "edit", Resource: "*", Effect: "deny"}}, irreversible,
			[]Rule{secretAsk, planAsk})},
		{event.PermissionModeAuto, slices.Concat(irreversible, []Rule{secretAsk, planDeny})},
		{"", slices.Concat(irreversible, []Rule{secretAsk, planDeny})},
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
	if want := slices.Concat([]Rule{{Action: "edit", Resource: "*", Effect: "deny"}}, WantIrreversibleDenies(),
		[]Rule{secretAsk, planAsk}); !slices.Equal(plan, want) {
		t.Errorf("plan's rules = %v, want %v", plan, want)
	}
}

// Every list of rules Flow sends ends with the irreversible git denies, then the secret ask and the plan rule, since
// OpenCode lets the later of two matching rules win: the session's asks for a plan in plan mode alone, a child's
// never. The actions are the flow tool server's, built from the name the server is registered under.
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
			irreversible := WantIrreversibleDenies()
			if got, want := rulesFor(mode), slices.Concat(own, irreversible, []Rule{secretAsk, plan}); !slices.Equal(got, want) {
				t.Errorf("rulesFor(%q) = %v, want %v", mode, got, want)
			}
			if got, want := childRulesFor(mode), slices.Concat(own, irreversible, []Rule{secretAsk, planDeny}); !slices.Equal(got, want) {
				t.Errorf("childRulesFor(%q) = %v, want %v", mode, got, want)
			}
		})
	}
}

// An implementer's list is the mode's own rules, then the git denies, then the irreversible denies, then the secret
// ask and the plan deny: a git deny before a mode's shell ask would lose to it.
func TestImplementerRulesFor(t *testing.T) {
	t.Parallel()
	denies := implementerDenies()
	for _, mode := range allModes {
		want := slices.Concat(modeRules(mode), denies, WantIrreversibleDenies(), []Rule{secretAsk, planDeny})
		if got := implementerRulesFor(mode); !slices.Equal(got, want) {
			t.Errorf("implementerRulesFor(%q) = %v, want %v", mode, got, want)
		}
	}
	if want := WantImplementerDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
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

// What cannot be taken back is denied in every list, after every shell rule that allows or asks: a later one would
// win over the deny.
func TestIrreversibleDenies(t *testing.T) {
	t.Parallel()
	denies := irreversibleDenies()
	if want := len(irreversibleGit) * len(irreversibleGitForms); len(denies) != want {
		t.Errorf("%d denies, want %d", len(denies), want)
	}
	for _, r := range denies {
		if r.Action != "shell" || r.Effect != "deny" {
			t.Errorf("rule %+v, want a shell deny", r)
		}
	}
	for _, resource := range []string{"git reset --hard*", "git -C * stash clear*", "git stash pop",
		"git --no-pager checkout -- .", "git restore ."} {
		if !slices.Contains(denies, Rule{Action: "shell", Resource: resource, Effect: "deny"}) {
			t.Errorf("no deny of %q in %v", resource, denies)
		}
	}
	if want := WantIrreversibleDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
	for _, mode := range allModes {
		for name, rules := range map[string][]Rule{
			"rulesFor":            rulesFor(mode),
			"childRulesFor":       childRulesFor(mode),
			"implementerRulesFor": implementerRulesFor(mode),
		} {
			first := slices.Index(rules, denies[0])
			if first < 0 || len(rules) < first+len(denies) || !slices.Equal(rules[first:first+len(denies)], denies) {
				t.Errorf("%s(%q) = %v, want the irreversible denies in it", name, mode, rules)
				continue
			}
			for _, r := range rules[first+len(denies):] {
				if r.Action == "shell" && r.Effect != "deny" {
					t.Errorf("%s(%q) has %+v after the irreversible denies", name, mode, r)
				}
			}
		}
	}
}

// WantIrreversibleDenies are the irreversible git denies every list must carry, for the external tests too.
func WantIrreversibleDenies() []Rule {
	var rules []Rule
	for _, c := range []string{"reset --hard*", "clean -f*", "clean -df*", "clean -xf*", "clean -dxf*", "clean -xdf*",
		"clean -Xf*", "clean -dXf*", "clean --force*", "stash clear*", "stash pop", "stash pop -q", "stash pop --quiet",
		"stash drop", "stash drop -q", "stash drop --quiet", "checkout -- .", "checkout .", "restore .", "restore -- ."} {
		for _, pattern := range []string{"git " + c, "git -C * " + c, "git -c * " + c, "git --no-pager " + c} {
			rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
		}
	}
	return rules
}

// DeepSeek Flash runs at the variant the effort names, at its provider's default for default and for an effort it has
// no variant for; every model whose variants are not known here at its provider's default.
func TestVariantFor(t *testing.T) {
	t.Parallel()
	flash := Model{ID: "deepseek-flash", ProviderID: "deepseek"}
	for effort, want := range map[event.Effort]string{
		"":                  "",
		event.EffortDefault: "",
		event.EffortLow:     "low",
		event.EffortMedium:  "",
		event.EffortHigh:    "high",
		event.EffortXhigh:   "",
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
