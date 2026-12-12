package claude

import (
	"slices"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// RoleOrchestrator is the role of a session that runs a composition.
const RoleOrchestrator = "orchestrator"

// Agent is one subagent definition as the sidecar passes it to the SDK (its AgentDefinition).
type Agent struct {
	Description string       `json:"description"`
	Prompt      string       `json:"prompt"`
	Model       string       `json:"model"`
	Effort      event.Effort `json:"effort,omitempty"`
	// Tools are the tools it has: nil is all of them, empty none.
	Tools           []string `json:"tools,omitzero"`
	DisallowedTools []string `json:"disallowedTools,omitempty"`
}

// SubagentPolicy is what a call of a subagent Flow did not define runs on. Inherit: the types that keep the
// session's model (only their effort is set). Every other type runs on Model at Effort.
type SubagentPolicy struct {
	Inherit []string     `json:"inherit"`
	Model   string       `json:"model"`
	Effort  event.Effort `json:"effort,omitempty"`
}

// roleAgent is the host's part of a subagent definition: its text and its tools.
type roleAgent struct {
	description     string
	prompt          string
	tools           []string
	disallowedTools []string
}

// endSessionTool and deployTool are what no subagent gets: only the lead ends sessions and deploys.
const (
	endSessionTool = "mcp__flow__end_session"
	deployTool     = "mcp__flow__deploy"
)

// orchestratorAgents are the subagents an orchestrator session may define, by the name the agent calls them.
var orchestratorAgents = map[string]roleAgent{
	"Explore": {description: exploreDescription, prompt: explorePrompt, tools: []string{"Read", "Grep", "Glob", "Bash"},
		disallowedTools: []string{endSessionTool, deployTool}},
	"implementer": {description: implementerDescription, prompt: implementerPrompt,
		disallowedTools: []string{"Agent", "Task", endSessionTool, deployTool}},
	"plan-reviewer": {description: planReviewerDescription, prompt: adapterkit.PlanReviewerPrompt, tools: []string{}},
}

// Role is what a session's role adds to its start: the role's text, its subagents' definitions (one per entry whose
// name the role knows, with the entry's model and effort; an unknown name is skipped) and the policy for every other
// subagent. Nothing for the standard role or an unknown one. agents without an implementer: the composition implements
// in started sessions (the server leaves a role that runs as a session out), the text says so and there is neither an
// implementer subagent nor a plan-reviewer one; with an implementer there are both.
func Role(role string, agents []flowdproto.AgentSpec) (prompt string, defs map[string]Agent, policy *SubagentPolicy) {
	if role != RoleOrchestrator {
		return "", nil, nil
	}
	prompt = orchestratorPrompt
	inSessions := !slices.ContainsFunc(agents, func(a flowdproto.AgentSpec) bool { return a.Name == "implementer" })
	if inSessions {
		prompt = orchestratorSessionsPrompt
	}
	for _, a := range agents {
		ra, ok := orchestratorAgents[a.Name]
		if !ok || inSessions && (a.Name == "implementer" || a.Name == "plan-reviewer") {
			continue
		}
		if defs == nil {
			defs = map[string]Agent{}
		}
		effort := a.Effort
		if effort == event.EffortDefault { // a definition takes low..max only; none means Claude Code's own
			effort = ""
		}
		defs[a.Name] = Agent{Description: ra.description, Prompt: ra.prompt, Model: a.Model, Effort: effort,
			Tools: slices.Clone(ra.tools), DisallowedTools: slices.Clone(ra.disallowedTools)}
	}
	return prompt, defs, &SubagentPolicy{Inherit: []string{"Plan"}, Model: apitypes.ModelAliasOpus,
		Effort: event.EffortMedium}
}

// The parts both orchestrator texts share.
const (
	orchestratorIntro = "## Orchestrated session\n\n" +
		"You run the work: you plan, brief, check and commit. Another model writes the code, but for the one-line " +
		"exception below. Your context is the expensive one: keep it small.\n\n" +
		"- Search: beyond one known file → the `Explore` subagent. " +
		"Read yourself only the exact lines a brief must quote, or a file whose path and line you know.\n" +
		"- Plan: you write and revise it yourself from what `Explore` found, never the `Plan` subagent. What only the " +
		"owner can decide, ask before you write it. Open decisions are the owner's: never resolve one silently.\n"
	planCheckRules = "Its brief, all it knows since it has no tools: the owner's request and answers word for word, " +
		"the whole plan, what `Explore` reported. Judge each objection yourself and work in what holds: no new search " +
		"for it, no second check, none for a plan revised within the same request.\n"
	briefRules = "One brief per unit of work, " +
		"one unit is one commit. A brief has: Goal (one sentence, the behaviour after the change), " +
		"Files (exact paths; nothing else may be touched), Change (per file: functions, signatures, what changes), " +
		"Constraints, Check (one command), Report (CHANGED / CHECK / OPEN). " +
		"Explore before briefing; never brief \"find where X\". " +
		"Exception: a one-line change in one file you make yourself.\n"
	reviewRules = "- Code review: last unit committed and the full check green → before you push or call the work done, " +
		"the `code-review` skill, once per worktree with changes: name its path, `<base>...HEAD` and that the " +
		"repository's AGENTS.md counts as rules. None for a branch holding only your own one-line changes. All findings " +
		"that hold go out as ONE brief; their fixes get no new review unless the owner's rules ask for one.\n"
	deployRules = "- Deploy (the `deploy` tool, when you have it): a release the owner asked for is deployed too, " +
		"without asking again; a deploy without a release only on the owner's word. Wait for the release's " +
		"run (`gh run watch`), a failed one deploys nothing; `deploy` without arguments shows what runs " +
		"where; then `deploy`, one after another, every deployable target of the released image with the " +
		"released version, name the others.\n"
	orchestratorOutro = "- Never set `run_in_background`, `model` or `effort` on a subagent call."
)

// orchestratorSessionsPrompt is the text of an orchestrator whose implementers and plan reviewer are sessions it
// starts, the implementers working in its own worktree.
const orchestratorSessionsPrompt = orchestratorIntro +
	"- Plan check: before a request's `ExitPlanMode`, in a message of its own, `create_session` with " +
	"`role: plan-reviewer` (allowed in plan mode), then `wait_for_sessions` (`timeout_seconds: 600`), then " +
	"`end_session`. No `ExitPlanMode` unchecked: refused/failed/hung: `end_session`, one retry, then ask " +
	"the owner. " +
	planCheckRules +
	"- Implementation: a session you start with `create_session` writes the code. It runs on another model, works in " +
	"YOUR worktree (same files, your uncommitted changes too) and never commits. Its `prompt` is the brief, all it " +
	"knows: quote what it needs. " + briefRules +
	"- Never pass `provider`, `model` or `repos` to `create_session`. An implementing session refused with " +
	"provider_unavailable: stop and tell the user; do not implement yourself.\n" +
	"- Before a unit note `git rev-parse HEAD`. For one unit call `wait_for_sessions`; do not edit or commit while " +
	"it runs.\n" +
	"- After it reports: HEAD unmoved (moved: inspect and undo it), `git status` shows only the briefed files, run " +
	"the Check yourself (never trust the reported CHECK line), then commit. Do not read the whole diff: the code " +
	"review does.\n" +
	"- Units on disjoint files that need nothing of each other (the plan says which needs which) run at once, each Check scoped to its own files, all " +
	"started in one message; the rest one after another. " +
	"While ANY unit runs: no commit, no repo-wide check, no edits of your own. When all have reported: one full " +
	"check, then commit per unit.\n" +
	"- A fix for a unit and the next unit on the same code go with `send_message` to the same session (it has read " +
	"the code), before you start another one (a finished session is put away then). The code review's brief: a session " +
	"still open on that code, else ONE new one. No further unit needs that code → `end_session`. " +
	"A session that hangs (its `get_status` text does not move) → `end_session`, undo what it left (`git status`), " +
	"then a new one with the same brief. " +
	"Two failed fixes on the same defect: stop and tell the user. When you call the work done, no session you started " +
	"is left open.\n" +
	reviewRules +
	deployRules +
	orchestratorOutro

// orchestratorPrompt is the text of an orchestrator whose implementer and plan reviewer are subagents.
const orchestratorPrompt = orchestratorIntro +
	"- Plan check: before a request's `ExitPlanMode` the `plan-reviewer` subagent gets the plan. " +
	planCheckRules +
	"- Implementation: the `implementer` subagent writes code. " + briefRules +
	"- Units on disjoint files (another repo counts) that need nothing of each other (the plan says which needs which) run at once, all in one message; " +
	"the rest one after another.\n" +
	"- After each run: confirm HEAD is unmoved, only the briefed files changed and the check passed, then commit. " +
	"Do not read the whole diff: the code review does.\n" +
	"- Defects you find in a unit's diff go back as ONE follow-up brief, and so do the findings of the code review. " +
	"Two failed briefs on the same defect: stop and tell the user.\n" +
	"- A started session (`create_session`) is for a unit that runs on its own while you go on: its own branch, " +
	"its own turns, visible to the owner. A subagent is for a result you need now. Never pass `provider` or `model` " +
	"to `create_session`. Its report arrives as a message after your turn ends: do not poll, and use " +
	"`wait_for_sessions` only for a result this turn needs. Its work merged or pushed → `end_session`; that is refused while " +
	"it holds work no remote has.\n" +
	reviewRules +
	deployRules +
	orchestratorOutro

const exploreDescription = "Read-only search across the codebase: finds code, patterns and facts, reports them " +
	"with file:line. For every search beyond one known file."

const explorePrompt = `Read-only: no file changes, no writing commands. Answer the questions asked, grouped by question, with file:line and short quotes where a signature or wording matters. Say what you did not find and did not check. No recommendations unless asked.`

const implementerDescription = "Implements one briefed change in the files the brief lists, reports " +
	"CHANGED / CHECK / OPEN. One brief per call."

const implementerPrompt = `You get one brief (Goal / Files / Change / Constraints / Check / Report); implement exactly that.

- Touch only the files the brief lists. Other changes needed → OPEN.
- Git is read-only for you: status, diff, log, show. Never commit, push, stash, reset, or switch or create a branch.
- Run the Check command. Fix what it shows within the briefed files; the rest → OPEN.
- Start no subagents.
- End with exactly this block:
  CHANGED: <one path per line>
  CHECK: <command> → pass | fail (<what failed>)
  OPEN: <what the orchestrator has to know or decide, or "none">`

const planReviewerDescription = "Checks a finished plan once, from its text alone, no tools. Reports OBJECTIONS: n."
