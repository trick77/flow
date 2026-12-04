package opencode

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func TestAgentFor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  event.PermissionMode
		agent string
		want  string
	}{
		{"plan runs the plan agent", event.PermissionModePlan, "", "plan"},
		{"plan ignores the session's agent", event.PermissionModePlan, "build", "plan"},
		{"ask runs the session's agent", event.PermissionModeAsk, "build", "build"},
		{"no agent falls back to build", event.PermissionModeAcceptEdits, "", "build"},
		{"a session agent is kept", event.PermissionModeFullAccess, "oracle", "oracle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentFor(tc.mode, tc.agent); got != tc.want {
				t.Errorf("agentFor(%s, %q) = %q, want %q", tc.mode, tc.agent, got, tc.want)
			}
		})
	}
}

func TestRulesFor(t *testing.T) {
	askRules := []Rule{{Action: "shell", Resource: "*", Effect: "ask"}}
	for _, tc := range []struct {
		mode event.PermissionMode
		want []Rule
	}{
		{event.PermissionModePlan, []Rule{{Action: "edit", Resource: "*", Effect: "deny"}}},
		{event.PermissionModeAsk, []Rule{
			{Action: "shell", Resource: "*", Effect: "ask"},
			{Action: "edit", Resource: "*", Effect: "ask"},
		}},
		{event.PermissionModeAcceptEdits, slices.Clone(askRules)},
		{event.PermissionModeAuto, []Rule{}},
		{event.PermissionModeFullAccess, []Rule{}},
		{"", []Rule{}},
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
	for _, mode := range []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAsk,
		event.PermissionModeAcceptEdits, event.PermissionModeAuto, event.PermissionModeFullAccess, ""} {
		for _, r := range rulesFor(mode) {
			if (r.Action == "subagent" || r.Action == "task") && r.Effect == "deny" {
				t.Errorf("rulesFor(%q) denies %q, want the subagent tool allowed in every mode", mode, r.Action)
			}
		}
	}
	plan := rulesFor(event.PermissionModePlan)
	if want := []Rule{{Action: "edit", Resource: "*", Effect: "deny"}}; !slices.Equal(plan, want) {
		t.Errorf("plan's rules = %v, want %v", plan, want)
	}
}

// DeepSeek Flash runs at high, whatever Flow's effort holds; every model whose variants are not known here at its
// provider's default.
func TestVariantFor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model Model
		want  string
	}{
		{"deepseek-flash", Model{ID: "deepseek-flash", ProviderID: "deepseek"}, "high"},
		{"another deepseek model", Model{ID: "deepseek-pro", ProviderID: "deepseek"}, ""},
		{"another provider", Model{ID: "claude-sonnet-4-5", ProviderID: "anthropic"}, ""},
		{"a deepseek id under another provider", Model{ID: "deepseek-flash", ProviderID: "other"}, ""},
		{"no provider", Model{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := variantFor(tc.model); got != tc.want {
				t.Errorf("variantFor(%+v) = %q, want %q", tc.model, got, tc.want)
			}
		})
	}
}
