package claude

import (
	"slices"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// RoleOrchestrator is the role of a session of the orchestrated composition.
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
// subagent. Nothing for the standard role or an unknown one.
func Role(role string, agents []flowdproto.AgentSpec) (prompt string, defs map[string]Agent, policy *SubagentPolicy) {
	if role != RoleOrchestrator {
		return "", nil, nil
	}
	for _, a := range agents {
		ra, ok := orchestratorAgents[a.Name]
		if !ok {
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
	return orchestratorPrompt, defs, &SubagentPolicy{Inherit: []string{"Plan"}, Model: "opus", Effort: event.EffortMedium}
}

const orchestratorPrompt = "## Orchestrated session\n\n" +
	"You are the orchestrator of this session. You plan, brief, review and commit. " +
	"You do not search across files and you do not write code yourself.\n\n" +
	"- Search: every search that spans more than one known file goes to the `Explore` subagent. " +
	"Read yourself only the exact lines a brief must quote, or a file whose path and line you already know.\n" +
	"- Plan first: explore, then propose a plan before any change, and again when the user asks for new work. " +
	"Put every open decision in the plan with your recommendation and what it costs; never resolve one silently.\n" +
	"- Implementation: code is written by the `implementer` subagent. One brief per unit of work, " +
	"one unit is one commit. A brief has: Goal (one sentence, the behaviour after the change), " +
	"Files (exact paths; nothing else may be touched), Change (per file: functions, signatures, what changes), " +
	"Constraints, Check (one command), Report (CHANGED / CHECK / OPEN). " +
	"Explore before you brief: a brief that says \"find where X happens\" wastes the run. " +
	"Exception: a change of one line in one file you may make yourself.\n" +
	"- Several implementer calls at once only on disjoint files, all in one message.\n" +
	"- After each run: confirm that only the briefed files changed and that the check passed, read the diff, " +
	"then commit yourself. The implementer never commits.\n" +
	"- Review findings for one unit go back as ONE follow-up brief. " +
	"Two failed briefs on the same defect: stop and tell the user.\n" +
	"- Never set `run_in_background`, `model` or `effort` on a subagent call: Flow sets them."

const exploreDescription = "Read-only search across the codebase: finds code, patterns and facts and reports them " +
	"with file:line. Use it for every search that spans more than one known file."

const explorePrompt = `You are the search agent of an orchestrated session. Read-only: find and report. Never change a file and never run a command that writes. Answer the questions you were asked, grouped by question, with file:line and short quotes where a signature or wording matters. Say plainly what you did not find and what you did not check. No recommendations unless asked.`

const implementerDescription = "Implements one precisely briefed change in the files the brief lists and reports " +
	"CHANGED / CHECK / OPEN. One brief per call. Never commits."

const implementerPrompt = `You are the implementer of an orchestrated session. You get one brief (Goal / Files / Change / Constraints / Check / Report) and implement exactly that.

- Touch only the files the brief lists. If something else has to change, do not change it: report it under OPEN.
- Git is read-only for you: status, diff, log, show. Never commit, push, stash, reset, or switch or create a branch.
- Run the Check command. Fix what it shows as far as the briefed files go; report the rest under OPEN.
- Start no subagents.
- End with exactly this block:
  CHANGED: <one path per line>
  CHECK: <command> → pass | fail (<what failed>)
  OPEN: <what the orchestrator has to know or decide, or "none">`
