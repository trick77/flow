package opencode

import "github.com/trick77/flow/internal/event"

// agentFor is the OpenCode agent a mode runs: plan has its own agent, which decides what it may touch; every other
// mode runs the session's agent, since OpenCode has no agent per permission level.
func agentFor(mode event.PermissionMode, agent string) string {
	if mode == event.PermissionModePlan {
		return "plan"
	}
	if agent == "" {
		return "build"
	}
	return agent
}

// rulesFor translates a mode into OpenCode's rules. OpenCode's default allows everything, so Flow has to send the
// ask rules; of two rules that match the later one wins, which is why the auto mode's allows follow its ask. No mode
// returns an empty list: every list ends with the subagent deny, and full access adds no ask rule of its own. auto has
// no classifier in OpenCode and is accept_edits plus read-only shell commands (provisional, docs/architecture.md);
// read-only means no option of the command can write or run another command, which is why rg stays out (its --pre
// runs a program per file), and why every pattern has a space before its *: "ls*" would allow lsblk too. How
// OpenCode matches a pattern against a chained or redirected command line is not measured (provisional).
func rulesFor(mode event.PermissionMode) []Rule {
	rules := []Rule{}
	switch mode {
	case event.PermissionModePlan:
		// The plan agent decides what it may touch; ask rules on top of it would only narrow its plan.
	case event.PermissionModeAsk:
		rules = append(rules, ask("shell"), ask("edit"))
	case event.PermissionModeAcceptEdits:
		rules = append(rules, ask("shell"))
	case event.PermissionModeAuto:
		rules = append(rules, ask("shell"))
		for _, cmd := range []string{"ls", "ls *", "cat *", "head *", "tail *", "wc *", "pwd", "git status",
			"git status *", "grep *"} {
			rules = append(rules, Rule{Action: "shell", Resource: cmd, Effect: "allow"})
		}
	case event.PermissionModeFullAccess:
		// No ask rules of its own: everything runs. The list still ends with the subagent deny.
	}
	return append(rules, noSubagent()...)
}

// ask is a rule that asks the owner before the action runs, whatever resource it names.
func ask(action string) Rule {
	return Rule{Action: action, Resource: "*", Effect: "ask"}
}

// noSubagent denies OpenCode's subagent tool in every mode: `subagent`, and `task`, the name it had in other
// versions. `task` is a guard for server versions that were not measured: opencode serve 2.4.1 has no such action, and
// a rule whose action no tool asserts matches nothing. The tool always runs in the background: it returns at once, the
// session's execution ends, and the server runs the session again by itself when the subagent is done. Flow's turn
// model has no turn the provider starts, so that second execution's answer would be dropped, and the subagent's steps
// would be missing from the turn's usage and cost. Denied on the session, the server does not offer the tool at all:
// asked to delegate, the model says no subagent tool is available and does the work itself, in one execution. Lift
// this only together with turns the provider starts. It ends every list, so no earlier rule of a mode can allow the
// action again.
func noSubagent() []Rule {
	return []Rule{
		{Action: "subagent", Resource: "*", Effect: "deny"},
		{Action: "task", Resource: "*", Effect: "deny"},
	}
}

// variants are the models known to take a variant, by "providerID/modelID". The owner's decision is DeepSeek at high;
// a model whose variants are not known here must not be sent one it may not have, so it gets none (the provider's
// default).
var variants = map[string]string{
	"deepseek/deepseek-flash": "high",
}

// variantFor is the variant a model runs at: the one variants names for it, "" (the provider's default) otherwise.
func variantFor(m Model) string {
	return variants[m.ProviderID+"/"+m.ID]
}
