package claude

import (
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// RoleOrchestrator is the role of a session that runs a composition.
const RoleOrchestrator = "orchestrator"

// Agent is one subagent definition as the sidecar passes it to the SDK (its AgentDefinition).
type Agent struct {
	Description     string       `json:"description"`
	Prompt          string       `json:"prompt"`
	Model           string       `json:"model"`
	Effort          event.Effort `json:"effort,omitempty"`
	Tools           []string     `json:"tools,omitempty"`
	DisallowedTools []string     `json:"disallowedTools,omitempty"`
}

// SubagentPolicy is what a call of a subagent Flow did not define runs on. Inherit: the types that keep the
// session's model (only their effort is set). Every other type runs on Model at Effort.
type SubagentPolicy struct {
	Inherit []string     `json:"inherit"`
	Model   string       `json:"model"`
	Effort  event.Effort `json:"effort,omitempty"`
}

// roleAgent is the host's part of a subagent definition: its text and tools.
type roleAgent struct {
	description     string
	prompt          string
	tools           []string
	disallowedTools []string
}

// orchestratorAgents are the subagents an orchestrator session may define, by the name the agent calls them.
var orchestratorAgents = map[string]roleAgent{
	"Explore": {description: exploreDescription, prompt: explorePrompt, tools: []string{"Read", "Grep", "Glob", "Bash"}},
	"implementer": {description: implementerDescription, prompt: implementerPrompt,
		disallowedTools: []string{"Agent", "Task"}},
}

// Role is what a session's role adds to its start: the role's text, its subagents' definitions (one per entry whose
// name the role knows, with the entry's model and effort; an unknown name is skipped) and the policy for every other
// subagent. Nothing for the standard role or an unknown one. Where the composition implements in started sessions, the
// text says so and there is no implementer subagent; with any other composition, none or an unknown one, there is.
func Role(role, composition string, agents []flowdproto.AgentSpec) (prompt string, defs map[string]Agent,
	policy *SubagentPolicy) {
	if role != RoleOrchestrator {
		return "", nil, nil
	}
	prompt = orchestratorPrompt
	inSessions := composition == apitypes.OrchestratedOpencode
	if inSessions {
		prompt = orchestratorSessionsPrompt
	}
	for _, a := range agents {
		ra, ok := orchestratorAgents[a.Name]
		if !ok || inSessions && a.Name == "implementer" {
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
	return prompt, defs, &SubagentPolicy{Inherit: []string{"Plan"}, Model: "opus", Effort: event.EffortMedium}
}

// The parts both orchestrator texts share.
const (
	orchestratorIntro = "## Orchestrated session\n\n" +
		"You plan, brief, review, commit.\n\n" +
		"- Search: beyond one known file → the `Explore` subagent. " +
		"Read yourself only the exact lines a brief must quote, or a file whose path and line you know.\n" +
		"- Explore, then propose a plan before any change and for each new request. " +
		"Put every open decision in the plan with your recommendation and what it costs; never resolve one silently.\n"
	briefRules = "One brief per unit of work, " +
		"one unit is one commit. A brief has: Goal (one sentence, the behaviour after the change), " +
		"Files (exact paths; nothing else may be touched), Change (per file: functions, signatures, what changes), " +
		"Constraints, Check (one command), Report (CHANGED / CHECK / OPEN). " +
		"Explore before briefing; never brief \"find where X\". " +
		"Exception: a one-line change in one file you make yourself.\n"
	orchestratorOutro = "- Never set `run_in_background`, `model` or `effort` on a subagent call."
)

// orchestratorSessionsPrompt is the text of an orchestrator whose implementers are sessions it starts, working in its
// own worktree.
const orchestratorSessionsPrompt = orchestratorIntro +
	"- Implementation: a session you start with `create_session` writes the code. It runs on another model, works in " +
	"YOUR worktree (same files, your uncommitted changes too) and never commits. Its `prompt` is the brief, all it " +
	"knows: quote what it needs. " + briefRules +
	"- Never pass `provider`, `model` or `repos` to `create_session`. Refused with provider_unavailable: stop and " +
	"tell the user; do not implement yourself.\n" +
	"- Before a unit note `git rev-parse HEAD`. For one unit call `wait_for_sessions`; do not edit or commit while " +
	"it runs.\n" +
	"- After it reports: HEAD unmoved (moved: inspect and undo it), `git status` shows only the briefed files, read " +
	"the diff, run the Check yourself (never trust the reported CHECK line), then commit.\n" +
	"- Several units at once only on disjoint files, each Check scoped to its own files, all started in one message. " +
	"While ANY unit runs: no commit, no repo-wide check, no edits of your own. When all have reported: one full " +
	"check, then commit per unit.\n" +
	"- A fix for a unit goes with `send_message` to the same session, before you start the next unit (a finished " +
	"session is archived then). Two failed fixes on the same defect: stop and tell the user.\n" +
	orchestratorOutro

// orchestratorPrompt is the text of an orchestrator whose implementer is a subagent.
const orchestratorPrompt = orchestratorIntro +
	"- Implementation: the `implementer` subagent writes code. " + briefRules +
	"- Several implementer calls at once only on disjoint files, all in one message.\n" +
	"- After each run: confirm only the briefed files changed and the check passed, read the diff, then commit.\n" +
	"- Review findings for one unit go back as ONE follow-up brief. " +
	"Two failed briefs on the same defect: stop and tell the user.\n" +
	"- A started session (`create_session`) is for a unit that runs on its own while you go on: its own branch, " +
	"its own turns, visible to the owner. A subagent is for a result you need now. Never pass `provider` or `model` " +
	"to `create_session`. Its report arrives as a message after your turn ends: do not poll, and use " +
	"`wait_for_sessions` only for a result this turn needs.\n" +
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
