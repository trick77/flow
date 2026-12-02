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
// returns nil: full access returns an empty list, which the PATCH needs to clear an earlier mode's rules. No mode
// denies the subagent tool: a child session inherits the parent session's rules (measured, opencode serve 2.4.2: a
// parent's `shell: ask` made the child ask), so no rule needs a copy for the child, and plan's edit deny holds for a
// child of plan as well (planRules). A child keeps what it inherited at its creation, so a mode change sends its rules
// to every running child too, and a change to plan stops the running children instead (modeToChildren). auto has no
// classifier in OpenCode and is accept_edits plus read-only shell commands (provisional, docs/architecture.md);
// read-only means no option of the command can write or run another command, which is why rg stays out (its --pre runs
// a program per file), and why every pattern has a space before its *: "ls*" would allow lsblk too. How OpenCode
// matches a pattern against a chained or redirected command line is not measured (provisional).
func rulesFor(mode event.PermissionMode) []Rule {
	rules := []Rule{}
	switch mode {
	case event.PermissionModePlan:
		// The plan agent decides what it may touch; the edit deny is for its children, which run another agent, and ask
		// rules on top of it would only narrow its plan.
		rules = append(rules, planRules()...)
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
		// No ask rules of its own: everything runs.
	}
	return rules
}

// planRules deny file changes in plan, so that plan can start subagents: reading is part of planning. A child session
// runs its own agent (`general`), not `plan`, and inherits the session's rules. Measured, opencode serve 2.4.2: the
// edit deny removes the tools `edit` and `write` from the plan agent and from its child; the child keeps `read`,
// `glob`, `grep`, `shell`, `webfetch` and `websearch`, and read a file and ran a shell command. Without the rule the
// plan agent has `edit` and `write`, but `write` failed even inside its plan directory ("Cannot use write to modify
// files outside the Plan directory"), so the rule takes nothing that works. The shell stays, for the plan agent and
// for the child: the plan agent is held back only by its prompt, and the child, on agent `general`, has no such
// prompt. Plan is therefore not read-only for a child's shell.
func planRules() []Rule {
	return []Rule{{Action: "edit", Resource: "*", Effect: "deny"}}
}

// ask is a rule that asks the owner before the action runs, whatever resource it names.
func ask(action string) Rule {
	return Rule{Action: action, Resource: "*", Effect: "ask"}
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
