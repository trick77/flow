package opencode

import (
	"fmt"

	"github.com/trick77/flow/internal/event"
)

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
// ask rules. auto has no rules of its own: it runs on that default policy, nothing but a secret
// asks, and the sandbox is the boundary. No mode returns nil: the PATCH needs the list to replace an earlier mode's
// rules. No mode denies the subagent tool: a child session inherits the parent session's rules (measured, opencode
// serve 2.4.2: a parent's `shell: ask` made the child ask), so no rule needs a copy for the child, and plan's edit deny
// holds for a child of plan as well (planRules). A child keeps what it inherited at its creation, so a mode change sends its rules
// to every running child too, and a change to plan stops the running children instead (modeToChildren). Every list
// ends with the rules of the flow tools (withSecretAsk, withPlanRule), the empty one of auto included:
// every caller that sends rules takes them from here, for a child from childRulesFor, for an implementer from
// implementerRulesFor, for a spec session from specRulesFor and specChildRules, or for a reviewer from reviewerRules
// (run.rules, run.childRules).
func rulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(modeRules(mode)), planEffect(mode))
}

// planEffect is the effect of the session's propose_plan rule in a mode: only plan mode has a plan to propose.
func planEffect(mode event.PermissionMode) string {
	if mode == event.PermissionModePlan {
		return "ask"
	}
	return "deny"
}

// childRulesFor is rulesFor for a subagent's session: only the session itself proposes a plan.
func childRulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(modeRules(mode)), "deny")
}

// modeRules are a mode's own rules, before the rules of the flow tools.
func modeRules(mode event.PermissionMode) []Rule {
	rules := []Rule{}
	switch mode {
	case event.PermissionModePlan:
		// The plan agent decides what it may touch; the edit deny is for its children, which run another agent, and ask
		// rules on top of it would only narrow its plan.
		rules = append(rules, planRules()...)
	case event.PermissionModeAuto:
		// No ask rules of its own: everything but a secret runs.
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

// implementerRulesFor is rulesFor for an implementer (Config.Implementer): the git denies follow the mode's rules, so
// they win over a mode's shell ask. It proposes no plan in any mode: it has no flow tool server.
func implementerRulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(append(modeRules(mode), implementerDenies()...)), "deny")
}

// specAgent is the agent a spec session (Config.Spec) runs in every mode: the session's, `build` when none, though its
// Flow mode is plan. The plan agent cannot write a mock: its `write` fails outside its plan directory (planRules). So
// no mode change switches its agent either.
func specAgent(agent string) string {
	return agentFor(event.PermissionModeAuto, agent)
}

// specRulesFor is rulesFor for a spec session (Config.Spec): auto's rules, so the build agent may write a mock, then
// the git denies (specDenies), then the flow tools' rules as rulesFor has them, propose_plan asking in plan mode, which
// the session's cap holds it in.
func specRulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(append(modeRules(event.PermissionModeAuto), specDenies()...)), planEffect(mode))
}

// specChildRules is childRulesFor for a spec session's subagent: the same denies, no plan of its own.
func specChildRules() []Rule {
	return withPlanRule(withSecretAsk(append(modeRules(event.PermissionModeAuto), specDenies()...)), "deny")
}

// reviewerRules is rulesFor for a reviewer (Config.Reviewer), in every mode: no tools. Measured, opencode serve 2.4.5:
// with this rule last the model's request carries no `tools` at all, under the plan agent and under build; without it the
// plan agent's has `edit`, `glob`, `grep`, `question`, `read`, `shell`, `skill`, `subagent`, `webfetch`, `websearch`,
// `write` and `execute`. So nothing asks the owner either: the session waiting for the review would wait for the owner
// too.
func reviewerRules() []Rule {
	return []Rule{{Action: "*", Resource: "*", Effect: "deny"}}
}

// implementerGit are the git commands that would move or wipe the worktree an implementer shares.
var implementerGit = []string{"commit", "push", "stash", "reset", "restore", "checkout", "switch", "rebase", "merge",
	"cherry-pick", "revert", "am", "apply", "clean", "pull", "rm", "mv", "config", "worktree", "branch -d", "branch -D",
	"branch -f", "branch -m", "branch -M", "bisect", "read-tree", "checkout-index", "update-ref"}

// implementerGitForms are the ways a denied command is written: right after git, and after git's own options an agent
// uses. Measured, opencode serve 2.4.5: "git -* <cmd> *" also refused "git --no-pager log -- config", these do not, and
// "git -C . -c a=b commit" is still denied. What they cost: read-only git with -C or -c and a listed word as a later
// argument ("git -C app log --grep merge") is denied, so the instruction asks for neither option. Another option before
// the command ("git --git-dir=x commit") passes.
var implementerGitForms = []string{"git %s *", "git -C * %s *", "git -c * %s *", "git --no-pager %s *"}

// implementerDenies deny implementerGit in each of implementerGitForms. Measured, opencode serve 2.4.5: a shell rule's resource is matched against each command of the
// line, so "cd x && git commit" and "if …; then git commit; fi" are denied and `echo "git commit"` is not. A trailing
// " *" also matches the bare command, and leaves "git merge-base" alone, which "git merge*" would not; case counts. The
// deny wins over an earlier ask or allow and loses to a later allow: none may follow it, so the read-only forms of a
// listed command ("git stash list") are denied too. It holds under the plan agent and for a child (agent general). The
// agent sees the call fail with "Permission denied: shell", nobody is asked, the turn goes on. Not matched: a command
// behind a variable, another command or a path ("A=1 git commit", "env", "time", "xargs", "sh -c", "/usr/bin/git
// commit"). So the denies stop a slip, they are no boundary.
func implementerDenies() []Rule {
	return gitDenies(implementerGit)
}

// gitDenies deny each git command in each of implementerGitForms.
func gitDenies(cmds []string) []Rule {
	rules := make([]Rule, 0, len(implementerGitForms)*len(cmds))
	for _, c := range cmds {
		for _, form := range implementerGitForms {
			rules = append(rules, Rule{Action: "shell", Resource: fmt.Sprintf(form, c), Effect: "deny"})
		}
	}
	return rules
}

// specGit are the git commands a spec session is denied beyond implementerGit: a tag publishes, it moves no worktree,
// so an implementer keeps it (its sender commits and tags as it likes).
var specGit = []string{"tag"}

// specGh are the gh commands that open, merge or publish what a spec session must never: it hands over a plan, the
// work comes later. The read-only ones ("gh pr view", "git tag -l") are denied too, as with implementerDenies.
var specGh = []string{"gh pr *", "gh release *"}

// specDenies deny a spec session what implementerDenies deny an implementer, plus specGit and specGh: it writes a
// plan and at most a mock, nothing that would commit, publish or move the worktree. Like those, they stop a slip, they
// are no boundary.
func specDenies() []Rule {
	rules := append(implementerDenies(), gitDenies(specGit)...)
	for _, c := range specGh {
		rules = append(rules, Rule{Action: "shell", Resource: c, Effect: "deny"})
	}
	return rules
}

// secretToolName is the flow tool server's tool that hands the agent a secret the owner types in.
const secretToolName = "request_secret"

// secretAction is OpenCode's permission action for a call of request_secret: an MCP tool's action is
// "<server>_<tool>", the server being the name the flow tool server is registered under (mcpName).
const secretAction = mcpName + "_" + secretToolName

// withSecretAsk appends the rule that makes every request_secret call ask the owner, in every mode. Measured on
// opencode 2.4.4: with no rule an MCP tool call is not asked at all; the rule {flow_request_secret, *, ask} makes it
// ask, alone and after a plan rule such as {edit, *, deny}; a subagent's call is asked as well, in the child's session
// (which inherits the rules). Of two matching rules the later one wins, so the rule follows the mode's own; only
// "alone" and "after a plan rule" were measured.
func withSecretAsk(rules []Rule) []Rule {
	return append(rules, ask(secretAction))
}

// planToolName is the flow tool server's tool that hands the owner a plan to approve. It must match the tool's
// name in package mcp.
const planToolName = "propose_plan"

// planAction is OpenCode's permission action for a call of propose_plan (see secretAction).
const planAction = mcpName + "_" + planToolName

// withPlanRule appends the rule for propose_plan: "ask" where a plan can be proposed, since the prompt the rule raises
// is how the plan reaches the owner (requests.planAsked), "deny" everywhere else.
func withPlanRule(rules []Rule, effect string) []Rule {
	return append(rules, Rule{Action: planAction, Resource: "*", Effect: effect})
}

// ask is a rule that asks the owner before the action runs, whatever resource it names.
func ask(action string) Rule {
	return Rule{Action: action, Resource: "*", Effect: "ask"}
}

// variants are the variants Flow runs a model at, by "providerID/modelID" and effort. They are the model's own, read
// from the server's model list (GET /api/model, opencode 2.4.5: `deepseek/deepseek-flash` has none, low, high and max;
// no medium, no xhigh). The default stays high, the owner's decision. A model whose variants are not known here is sent
// none (the provider's default), since it may not have the one sent.
var variants = map[string]map[event.Effort]string{
	"deepseek/deepseek-flash": {
		event.EffortDefault: "high",
		event.EffortLow:     "low",
		event.EffortHigh:    "high",
		event.EffortMax:     "max",
	},
}

// Variant is the variant the table names for exactly this model ("providerID/modelID") and effort, "" for none.
func Variant(model string, effort event.Effort) string {
	return variants[model][effort]
}

// hasVariant reports whether the model's table names a variant for the effort; false for a model not listed.
func hasVariant(m Model, e event.Effort) bool {
	_, ok := variants[m.ProviderID+"/"+m.ID][e]
	return ok
}

// variantFor is the variant a model runs at for an effort: the one its table names, the table's default entry for an
// effort the model has no variant for (an empty one included), "" (the provider's default) for a model not listed.
func variantFor(m Model, e event.Effort) string {
	table := variants[m.ProviderID+"/"+m.ID]
	if v, ok := table[e]; ok {
		return v
	}
	return table[event.EffortDefault]
}
