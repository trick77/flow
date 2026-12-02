package opencode

import (
	"slices"
	"strings"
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
		{event.PermissionModePlan, []Rule{
			{Action: "subagent", Resource: "*", Effect: "deny"},
			{Action: "task", Resource: "*", Effect: "deny"},
		}},
		{event.PermissionModeAsk, []Rule{
			{Action: "shell", Resource: "*", Effect: "ask"},
			{Action: "edit", Resource: "*", Effect: "ask"},
		}},
		{event.PermissionModeAcceptEdits, slices.Clone(askRules)},
		{event.PermissionModeAuto, append(slices.Clone(askRules),
			Rule{Action: "shell", Resource: "ls", Effect: "allow"},
			Rule{Action: "shell", Resource: "ls *", Effect: "allow"},
			Rule{Action: "shell", Resource: "cat *", Effect: "allow"},
			Rule{Action: "shell", Resource: "head *", Effect: "allow"},
			Rule{Action: "shell", Resource: "tail *", Effect: "allow"},
			Rule{Action: "shell", Resource: "wc *", Effect: "allow"},
			Rule{Action: "shell", Resource: "pwd", Effect: "allow"},
			Rule{Action: "shell", Resource: "git status", Effect: "allow"},
			Rule{Action: "shell", Resource: "git status *", Effect: "allow"},
			Rule{Action: "shell", Resource: "grep *", Effect: "allow"},
		)},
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
	// Of two rules that match, OpenCode applies the later one, so the auto mode's allows must come after the ask.
	auto := rulesFor(event.PermissionModeAuto)
	allows := auto[1:]
	if auto[0].Effect != "ask" {
		t.Errorf("auto's first rule is %v, want the ask", auto[0])
	}
	for _, r := range allows {
		if r.Effect != "allow" {
			t.Errorf("auto's rule %v is not an allow after the ask", r)
		}
	}
	// A command with an option that writes stays out of the auto mode: find (-delete, -exec), and the git commands
	// that take --output=<file>.
	for _, r := range auto {
		for _, banned := range []string{"find", "git diff", "git log", "git show"} {
			if strings.HasPrefix(r.Resource, banned) {
				t.Errorf("auto allows %q, which can write", r.Resource)
			}
		}
	}
	// rg stays out though it only reads: its --pre runs a program per file.
	for _, r := range auto {
		if strings.HasPrefix(r.Resource, "rg") {
			t.Errorf("auto allows %q, whose --pre runs a program", r.Resource)
		}
	}
	// A pattern's * must not swallow a longer command name: "ls*" would allow lsblk as well.
	for _, r := range allows {
		if i := strings.Index(r.Resource, "*"); i >= 0 && r.Resource[i-1] != ' ' {
			t.Errorf("auto allows %q, whose pattern needs a space before the *", r.Resource)
		}
	}
}

// The subagent tool runs in every mode but plan: Flow carries a subagent's work in a turn the provider starts, and a
// child session inherits the parent's rules, so no other mode denies `subagent`, or `task`, the name it had in other
// versions. Plan denies both: a child runs its own agent with plan's empty rules, which could not be shown read-only.
func TestRulesForSubagent(t *testing.T) {
	for _, mode := range []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAsk,
		event.PermissionModeAcceptEdits, event.PermissionModeAuto, event.PermissionModeFullAccess, ""} {
		denied := map[string]bool{}
		for _, r := range rulesFor(mode) {
			if (r.Action == "subagent" || r.Action == "task") && r.Effect == "deny" {
				denied[r.Action] = true
			}
		}
		plan := mode == event.PermissionModePlan
		if denied["subagent"] != plan || denied["task"] != plan {
			t.Errorf("rulesFor(%q) denies %v, want both denied in plan alone", mode, denied)
		}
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
