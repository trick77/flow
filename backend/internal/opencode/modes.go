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
// ask rules; of two rules that match the later one wins, which is why the auto mode's allows follow its ask. auto has
// no classifier in OpenCode and is accept_edits plus read-only shell commands (provisional, docs/architecture.md);
// read-only means no option of the command can write or run another command, which is why rg stays out (its --pre
// runs a program per file), and why every pattern has a space before its *: "ls*" would allow lsblk too. How
// OpenCode matches a pattern against a chained or redirected command line is not measured (provisional).
func rulesFor(mode event.PermissionMode) []Rule {
	rules := []Rule{}
	switch mode {
	case event.PermissionModePlan:
		// The plan agent decides what it may touch; rules on top of it would only narrow its plan.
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
		// No rules: an empty list is OpenCode's default of allowing everything.
	}
	return rules
}

// ask is a rule that asks the owner before the action runs, whatever resource it names.
func ask(action string) Rule {
	return Rule{Action: action, Resource: "*", Effect: "ask"}
}

// variantFor is the model variant an effort runs at. The variants are the model's own and deepseek-flash has no
// medium, so medium runs as low (provisional, docs/architecture.md); "" is the model's default.
func variantFor(e event.Effort) string {
	switch e {
	case event.EffortLow, event.EffortMedium:
		return "low"
	case event.EffortHigh, event.EffortXhigh:
		return "high"
	case event.EffortMax:
		return "max"
	default:
		return ""
	}
}
