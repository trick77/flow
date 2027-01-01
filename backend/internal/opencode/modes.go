package opencode

import (
	"fmt"
	"slices"

	"github.com/trick77/flow/internal/event"
)

// agentFor is the OpenCode agent a mode runs, for every call that sets it: plan has its own agent, which decides what it
// may touch; every other mode runs build, since OpenCode has no agent per permission level.
func agentFor(mode event.PermissionMode) string {
	if mode == event.PermissionModePlan {
		return "plan"
	}
	return "build"
}

// rulesFor translates a mode into OpenCode's rules. OpenCode's default allows everything, and auto runs on that default
// policy with no rules of its own: nothing but a secret asks, and the sandbox is the boundary. plan denies file
// changes. Every mode denies serve's own API (apiDeny). No mode returns nil: the PATCH needs the list to replace an earlier mode's
// rules. No mode denies the subagent tool: a child session inherits the parent session's rules (measured, opencode
// serve 2.4.2: a parent's `shell: ask` made the child ask), so no rule needs a copy for the child, and plan's edit deny
// holds for a child of plan as well (planRules). A child keeps what it inherited at its creation, so a mode change sends its rules
// to every known child too, and a change to plan also stops the running ones (modeToChildren). Every list
// ends with the irreversible git denies (irreversibleDenies), the last shell rules, and then the rules of the flow
// tools (withSecretAsk, withPlanRule), the list of auto included: every caller that sends rules takes them from here,
// for a child from childRulesFor, for an implementer from implementerRulesFor, or for a reviewer from reviewerRules,
// which denies everything (run.rules, run.childRules).
func rulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(slices.Concat(modeRules(mode), irreversibleDenies())), planEffect(mode))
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
	return withPlanRule(withSecretAsk(slices.Concat(modeRules(mode), irreversibleDenies())), "deny")
}

// apiDeny keeps Code Mode off serve's own API (fetch("opencode:///api/…")), which OpenCode 2.7.0 turns on and allows
// by default. One serve runs every OpenCode session of the sandbox, and the fetch is authenticated for the agent: it
// would reach every session, and calls made that way pass no rule of Flow's. Measured, opencode serve 2.7.0: without the
// rule GET /api/session answers 200, with it "Permission denied: opencode_api".
var apiDeny = Rule{Action: "opencode_api", Resource: "*", Effect: "deny"}

// modeRules are apiDeny and a mode's own rules, before the rules of the flow tools.
func modeRules(mode event.PermissionMode) []Rule {
	rules := []Rule{apiDeny}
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
// prompt. Plan is therefore not read-only for a child's shell. OpenCode 2.7.0 has no `webfetch` tool: a fetch runs as
// fetch() inside `execute`, under the permission action `webfetch` all the same.
func planRules() []Rule {
	return []Rule{{Action: "edit", Resource: "*", Effect: "deny"}}
}

// implementerRulesFor is rulesFor for an implementer (Config.Implementer): the git denies stand between the mode's rules
// and the irreversible denies, with no shell rule after them that could allow one again. It proposes no plan in any
// mode: it has no flow tool server.
func implementerRulesFor(mode event.PermissionMode) []Rule {
	return withPlanRule(withSecretAsk(slices.Concat(modeRules(mode), implementerDenies(), irreversibleDenies())), "deny")
}

// withMCPDenies appends a deny of every tool of each named MCP server: "<server>_*", as an MCP tool's action is
// "<server>_<tool>" (secretAction). Measured, opencode serve 2.6.3 with a remote server registered for the session's
// directory: {probe_*, *, deny} takes the server out of the model's request (the execute tool no longer lists it),
// a hyphen in the name ({my-srv_*}) works alike, and a server not named stays listed. They go last: they match no
// earlier rule's action, so the order decides nothing. A name with a wildcard character of its own keeps it: its rule
// may deny more than that server, never less.
//
// Not one rule for every MCP server: serve's actions have no MCP namespace, and its patterns only * and ?. Measured,
// 2.6.3: {*_*, *, deny} then {flow_*, *, allow} takes every MCP server but flow out of the request, and with them the
// built-in automation namespace and most of the opencode one; serve's own actions external_directory, doom_loop,
// artifact_publish and machine_forward match it too, so their asks would turn into denies.
func withMCPDenies(rules []Rule, servers []string) []Rule {
	for _, s := range servers {
		if s == "" {
			continue
		}
		rules = append(rules, Rule{Action: s + "_*", Resource: "*", Effect: "deny"})
	}
	return rules
}

// reviewerRules is rulesFor for a reviewer (Config.Reviewer), in every mode: no tools. Measured, opencode serve 2.4.5:
// with this rule last the model's request carries no `tools` at all, under the plan agent and under build; without it the
// plan agent's has `edit`, `glob`, `grep`, `question`, `read`, `shell`, `skill`, `subagent`, `webfetch`, `websearch`,
// `write` and `execute` (2.7.0 has no `webfetch` tool, see planRules). So nothing asks the owner either: the session
// waiting for the review would wait for the owner too.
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

// implementerDenies deny implementerGit in each of implementerGitForms, flowd land and ghDenies. Measured, opencode serve 2.4.5: a shell rule's resource is matched against each command of the
// line, so "cd x && git commit" and "if …; then git commit; fi" are denied and `echo "git commit"` is not. A trailing
// " *" also matches the bare command, and leaves "git merge-base" alone, which "git merge*" would not; case counts. The
// deny wins over an earlier ask or allow and loses to a later allow: none may follow it, so the read-only forms of a
// listed command ("git stash list") are denied too. It holds under the plan agent and for a child (agent general). The
// agent sees the call fail with "Permission denied: shell", nobody is asked, the turn goes on. Not matched: a command
// behind a variable, another command or a path ("A=1 git commit", "env", "time", "xargs", "sh -c", "/usr/bin/git
// commit"). So the denies stop a slip, they are no boundary.
func implementerDenies() []Rule {
	rules := make([]Rule, 0, len(implementerGitForms)*len(implementerGit))
	for _, c := range implementerGit {
		for _, form := range implementerGitForms {
			rules = append(rules, Rule{Action: "shell", Resource: fmt.Sprintf(form, c), Effect: "deny"})
		}
	}
	for _, form := range []string{"flowd land *", "*/flowd land *"} {
		rules = append(rules, Rule{Action: "shell", Resource: form, Effect: "deny"})
	}
	return append(rules, ghDenies()...)
}

// implementerGH are the gh commands that publish or merge, the orchestrator's part. pr and release whole, as in a spec
// session: their reading forms ("gh pr view") are denied too.
var implementerGH = []string{"pr", "release", "workflow run"}

// implementerGHForms are the ways a denied gh command is written: right after gh, and after the repository option, which
// gh also takes there and attached ("-Ro/r", "--repo=o/r"). What they cost: another gh command with that option in front
// and a listed word as a later argument ("gh -R o/r issue list --search pr") is denied.
var implementerGHForms = []string{"gh %s *", "gh -R* %s *", "gh --repo* %s *"}

// ghDenies deny implementerGH in each of implementerGHForms, and "workflow run" with the repository option between its
// two words. What passes implementerDenies passes here too, and so do "gh api" and gh's aliases.
func ghDenies() []Rule {
	var rules []Rule
	for _, c := range implementerGH {
		for _, form := range implementerGHForms {
			rules = append(rules, Rule{Action: "shell", Resource: fmt.Sprintf(form, c), Effect: "deny"})
		}
	}
	for _, form := range []string{"gh workflow -R* run *", "gh workflow --repo* run *"} {
		rules = append(rules, Rule{Action: "shell", Resource: form, Effect: "deny"})
	}
	return rules
}

// irreversibleGit are the git commands, with the arguments that make them so, whose loss cannot be taken back: a hard
// reset, a forced clean, the shared stash stack emptied or its top dropped, every file's changes discarded. OpenCode's
// wildcard knows only "*" and "?" ("[" is a literal, opencode 2.4.5), so the clusters of clean are spelled out.
var irreversibleGit = []string{"reset --hard*", "clean -f*", "clean -df*", "clean -xf*", "clean -dxf*", "clean -xdf*",
	"clean -Xf*", "clean -dXf*", "clean --force*", "stash clear*", "stash pop", "stash pop -q", "stash pop --quiet",
	"stash drop", "stash drop -q", "stash drop --quiet", "checkout -- .", "checkout .", "restore .", "restore -- ."}

// irreversibleGitForms are implementerGitForms without the trailing " *": the patterns carry their own.
var irreversibleGitForms = []string{"git %s", "git -C * %s", "git -c * %s", "git --no-pager %s"}

// irreversibleDenies deny irreversibleGit in each of irreversibleGitForms, in every session, every mode and for
// children. Deny, not ask: the agent sees the call fail, nobody is asked, the turn goes on. Narrower forms stay
// allowed ("git stash drop stash@{0}", "git checkout -- file", "git restore --staged .", "git reset --soft"). A glob
// cannot parse arguments, so these pass: flags separated before -f ("git clean -d -f"), "git stash pop"/"drop" with
// other options, "git restore"/"checkout" with a path list that contains ".", and what passes implementerDenies (a
// variable, another command, a path, another git option). They stop a slip, they are no boundary. They must be the
// last shell rules: a later allow would win.
func irreversibleDenies() []Rule {
	rules := make([]Rule, 0, len(irreversibleGitForms)*len(irreversibleGit))
	for _, c := range irreversibleGit {
		for _, form := range irreversibleGitForms {
			rules = append(rules, Rule{Action: "shell", Resource: fmt.Sprintf(form, c), Effect: "deny"})
		}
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
// no medium, no xhigh). Default names none: every model runs at its provider's default unless an effort asks for a
// level, the owner's decision. A model whose variants are not known here is sent none, since it may not have the one
// sent.
var variants = map[string]map[event.Effort]string{
	"deepseek/deepseek-flash": {
		event.EffortLow:  "low",
		event.EffortHigh: "high",
		event.EffortMax:  "max",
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

// variantFor is the variant a model runs at for an effort: the one its table names, "" (the provider's default) for
// default, for an effort the model has no variant for and for a model not listed.
func variantFor(m Model, e event.Effort) string {
	return variants[m.ProviderID+"/"+m.ID][e]
}
