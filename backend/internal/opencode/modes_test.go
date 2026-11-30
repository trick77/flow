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
	// deny is what every mode's list ends with, whatever else the mode allows.
	deny := []Rule{
		{Action: "subagent", Resource: "*", Effect: "deny"},
		{Action: "task", Resource: "*", Effect: "deny"},
	}
	askRules := []Rule{{Action: "shell", Resource: "*", Effect: "ask"}}
	for _, tc := range []struct {
		mode event.PermissionMode
		want []Rule
	}{
		{event.PermissionModePlan, slices.Clone(deny)},
		{event.PermissionModeAsk, append([]Rule{
			{Action: "shell", Resource: "*", Effect: "ask"},
			{Action: "edit", Resource: "*", Effect: "ask"},
		}, deny...)},
		{event.PermissionModeAcceptEdits, append(slices.Clone(askRules), deny...)},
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
			deny[0], deny[1],
		)},
		{event.PermissionModeFullAccess, slices.Clone(deny)},
		{"", slices.Clone(deny)},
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
	// Every mode's list ends with the subagent deny, and no rule after it can allow the action again.
	for _, mode := range []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAsk,
		event.PermissionModeAcceptEdits, event.PermissionModeAuto, event.PermissionModeFullAccess, ""} {
		got := rulesFor(mode)
		if len(got) < len(deny) || !slices.Equal(got[len(got)-len(deny):], deny) {
			t.Errorf("rulesFor(%q) = %v, want the subagent deny at the end", mode, got)
		}
	}
	// Of two rules that match, OpenCode applies the later one, so the auto mode's allows must come after the ask.
	auto := rulesFor(event.PermissionModeAuto)
	allows := auto[1 : len(auto)-len(deny)]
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
