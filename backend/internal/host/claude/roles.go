package claude

import (
	"slices"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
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
	// PermissionMode is the SDK mode the subagent's own tool calls run in; "": the session's.
	PermissionMode string `json:"permissionMode,omitempty"`
}

// SubagentPolicy is what a call of a subagent Flow did not define runs on. Inherit: the types that keep the
// session's model. Every other type runs on Model. Both at Effort; an empty one takes the call's effort away, so on
// the session's model it runs at the session's effort, on another at Claude Code's own.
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

// endSessionTool, deployTool and deployStatusTool are what no subagent gets: only the lead ends sessions, deploys and
// reads deploys.
const (
	endSessionTool   = "mcp__flow__end_session"
	deployTool       = "mcp__flow__deploy"
	deployStatusTool = "mcp__flow__deploy_status"
)

// orchestratorAgents are the subagents an orchestrator session may define, by the name the agent calls them.
var orchestratorAgents = map[string]roleAgent{
	"Explore": {description: exploreDescription, prompt: explorePrompt, tools: []string{"Read", "Grep", "Glob", "Bash"},
		disallowedTools: []string{endSessionTool, deployTool, deployStatusTool}},
	"implementer": {description: implementerDescription, prompt: implementerPrompt,
		disallowedTools: []string{"Agent", "Task", endSessionTool, deployTool, deployStatusTool}},
	"plan-reviewer": {description: planReviewerDescription, prompt: adapterkit.PlanReviewerPrompt, tools: []string{}},
	AcceptanceReviewer: {description: acceptanceDescription, prompt: adapterkit.AcceptancePrompt,
		// Write: its scripts that drive a UI, in the scratch directory.
		tools: []string{"Read", "Grep", "Glob", "Bash", "Write"}, disallowedTools: []string{endSessionTool, deployTool, deployStatusTool}},
	// No tool list: the skill it runs brings what it needs.
	CodeReviewer: {description: codeReviewerDescription, prompt: codeReviewerPrompt,
		disallowedTools: []string{"Edit", "MultiEdit", "Write", "NotebookEdit", endSessionTool, deployTool, deployStatusTool}},
}

// Role is what a session's role adds to its start: the role's text, its subagents' definitions (one per entry whose
// name the role knows, with the entry's model and effort; an unknown name is skipped) and the policy for every other
// subagent. Nothing for the standard role or an unknown one. agents without an implementer: the composition implements
// in started sessions (the server leaves a role that runs as a session out), the text says so and there is neither an
// implementer subagent nor a plan-reviewer one; with an implementer there are both. fromSpec: a session from an
// approved spec (SessionSpec.FromSpec), whose spec is its plan: the text without planning or a plan check, and no
// plan-reviewer subagent, but an acceptance-reviewer one, whatever the composition (every orchestrator runs on Claude),
// and the rule when to call it; only where agents name it (an older server does not).
func Role(role string, agents []flowdproto.AgentSpec, fromSpec bool) (prompt string, defs map[string]Agent,
	policy *SubagentPolicy) {
	if role != RoleOrchestrator {
		return "", nil, nil
	}
	inSessions := !slices.ContainsFunc(agents, func(a flowdproto.AgentSpec) bool { return a.Name == "implementer" })
	switch {
	case inSessions && fromSpec:
		prompt = orchestratorSessionsSpecPrompt
	case inSessions:
		prompt = orchestratorSessionsPrompt
	case fromSpec:
		prompt = orchestratorSpecPrompt
	default:
		prompt = orchestratorPrompt
	}
	for _, a := range agents {
		ra, ok := orchestratorAgents[a.Name]
		if !ok || inSessions && (a.Name == "implementer" || a.Name == "plan-reviewer") ||
			fromSpec && a.Name == "plan-reviewer" || !fromSpec && a.Name == AcceptanceReviewer {
			continue
		}
		switch a.Name {
		case AcceptanceReviewer:
			prompt += "\n" + acceptanceRules
		case CodeReviewer: // an older server names none: the orchestrator runs the skill itself
			prompt = strings.Replace(prompt, reviewBySkill, reviewByAgent, 1)
		}
		if defs == nil {
			defs = map[string]Agent{}
		}
		effort := a.Effort
		// A definition takes low..max only; none means the session's effort on the session's model, else Claude Code's own.
		if effort == event.EffortDefault {
			effort = ""
		}
		defs[a.Name] = Agent{Description: ra.description, Prompt: ra.prompt, Model: a.Model, Effort: effort,
			Tools: slices.Clone(ra.tools), DisallowedTools: slices.Clone(ra.disallowedTools)}
	}
	// Medium is Opus's own; named, as these calls would else run at the orchestrator's.
	return prompt, defs, &SubagentPolicy{Inherit: []string{apitypes.InheritingSubagent}, Model: apitypes.ModelOpus,
		Effort: event.EffortMedium}
}

// The parts the orchestrator texts share.
const (
	orchestratorHead = "## Orchestrated session\n\n" +
		"You run the work: you "
	orchestratorContext = "Another agent writes the code, but for the one-line " +
		"exception below. Your context is the expensive one: keep it small.\n\n" +
		"- Search: beyond one known file → the `Explore` subagent. " +
		"Read yourself only the exact lines a brief must quote, or a file whose path and line you know.\n"
	orchestratorIntro = orchestratorHead + "plan, brief, check and commit. " + orchestratorContext +
		"- Plan: you write and revise it yourself from what `Explore` found, never the `Plan` subagent. What only the " +
		"owner can decide, ask before you write it. Open decisions are the owner's: never resolve one silently.\n" +
		unitsRule
	// unitsRule is how a plan shows what runs at once, word for word the same in the orchestrator's and the spec
	// session's text. A file several units touch is a unit of its own: parallel implementers share one worktree, each
	// sees the others' half-done edits to it, and a unit's Check goes red from foreign work.
	unitsRule = "- Units: a plan of more than one unit lists them in a table: unit, files (exact paths), needs (the units " +
		"it waits for). Units that share no file and need none of each other form a wave and run at once. A file several " +
		"units would touch (route table, API spec, lockfile, generated code, golden, locale): a unit of its own before " +
		"the wave, or after it when it needs the units' code; or, when no unit's Check needs it, regenerated after the " +
		"last wave, in no unit's brief: the plan names it and its command below the table.\n"
	// regenRule is the orchestrator's part of unitsRule's "regenerated after the last wave".
	regenRule = "A file left for after the last wave: you regenerate it yourself (one command, no code) before every " +
		"full check and again when a later fix changes its source; once the last wave has reported it is a commit of " +
		"its own, never a unit's."
	// orchestratorSpecIntro is a session from an approved spec's: planned, checked and approved in the spec session,
	// so no plan or plan check here. A small correction the owner gives here is followed; a change of scope is a
	// revision of the spec, which reaches this session as a message.
	orchestratorSpecIntro = orchestratorHead + "brief, check and commit. " + orchestratorContext +
		"- Spec: the approved spec IS the plan: the owner's first message, or in a session forked from the spec " +
		"session, the plan approved above; word for word also in `" + SpecFile + "` in the worktrees' parent directory. " +
		"Never plan again: no `ExitPlanMode`, no plan proposal, no plan check. Brief its units from it at once, the " +
		"waves as its unit table has them. Mock files: `.scratch/mock/` in the worktree's parent directory. " +
		"The owner asks for a mock: brief it as a unit without a commit; then its `preview` address in your answer " +
		"and, below it, your question.\n" +
		"- Precondition: a spec with a `## Precondition` section → check it before the first brief. Not met: build " +
		"nothing, not even parts that look independent; tell the owner what is missing and end the turn.\n" +
		"- Spec wrong: follow corrections. A change of scope: stop and tell the owner to revise the spec; revision " +
		"comes as a message. Never re-plan. Open decisions are the owner's: never resolve one silently.\n"
	// checkRule: a build reported its full check as passed with the UI tests' result never seen.
	checkRule      = "A check passed only once you saw its exit code 0; still running, cut off or unread is no pass."
	planCheckRules = "Its brief, all it knows since it has no tools: the owner's request and answers word for word, " +
		"the whole plan, what `Explore` reported. Judge each objection yourself and work in what holds: no new search " +
		"for it, no second check, none for a plan revised within the same request. After the answers, before " +
		"`ExitPlanMode`, your verdict on each objection at the end of the plan, in place of an older one: `VERDICTS: <n>`, then per line `<ref> taken` or " +
		"`<ref> rejected → <why not>`; `<ref>` is its number `<k>`, from a review session `<session id> <k>`; the same " +
		"point as another's: `<ref> = <ref>`.\n"
	briefRules = "One brief per unit of work, " +
		"one unit is one commit. A brief has: Goal (one sentence, the behaviour after the change), " +
		"Files (exact paths; nothing else may be touched), Change (per file: functions, signatures, what changes), " +
		"Constraints, Check (one command), Report (CHANGED / CHECK / OPEN). " +
		"Explore before briefing; never brief \"find where X\". " +
		"Exception: a one-line change in one file you make yourself.\n"
	reviewRules = "- Code review: last unit committed and the full check green → before you push or call the work done, " +
		reviewBySkill + ", `<base>...HEAD` and that the repository's AGENTS.md counts as rules. None for a branch holding only your own one-line changes. All findings " +
		"that hold go out as ONE brief; 10 or more findings over all worktrees, or a cut output → once all fixes are done " +
		"ONE more review of the whole diff at level medium, its fixes get none; fewer → their fixes get no new review. " +
		"The diff changes `REVIEW.md` or `AGENTS.md` → tell the owner.\n"
	reviewBySkill = "the `code-review` skill, once per worktree with changes: name its path"
	// reviewByAgent replaces reviewBySkill with a code-reviewer subagent: the skill runs on the model of whoever calls
	// it, and called by the orchestrator it was two thirds of a session's spend on that model (measured 19.12.2026, the
	// orchestrator on Fable).
	reviewByAgent = "the `" + CodeReviewer + "` subagent, never the `code-review` skill yourself, once per worktree " +
		"with changes. Its prompt is the skill's arguments and nothing else: the level first, then the worktree's path"
	// acceptanceRules ends the text of a session from an approved spec. The orchestrator wrote the briefs, so it would
	// miss again what they miss: a fresh context judges, the orchestrator acts on it.
	acceptanceRules = "- Acceptance, for a spec with acceptance criteria (AC-1, …): the code review's fixes committed → before you push, " +
		"the `" + AcceptanceReviewer + "` subagent, once for all worktrees. Its brief: the approved spec is in `" + SpecFile +
		"` in the worktree's parent directory (Flow keeps it there; give the absolute path), each worktree's path and " +
		"`<base>...HEAD`, the owner's corrections since the spec word for word; no view of your own, no summary of the " +
		"work. What is `not_met` and holds goes out as ONE brief; committed, the check runs once more, never a third time. " +
		"`changed`, `not_checked`, extras and defects: change nothing for them, name them to the owner when you call the work done. " +
		"The check never holds a push or merge: failed twice → go on and say so."
	// landRules: agents rebased between the green gate and the owner's word, "to be safe", and gated again each time.
	landRules = "- Gate green, waiting for the owner's merge word: no rebase because the default branch moved. " +
		"`flowd land` rebases and gates again when it has to.\n"
	deployRules = "- " + adapterkit.DeployRule + "\n"
	// wrapUpRules is the owner's fixed last answer of a finished task: short release notes, the decisions the
	// orchestrator took on its own and what is left, no wall of text. The acceptance check's leftovers go to Open, so
	// acceptanceRules' "name them when you call the work done" adds no fourth block. Without a merge asked for, the
	// work is done at the push: release notes there announce what is not in yet, so State takes their place. Open holds
	// statements: a leftover put as a question reads as one the owner must answer (docs/course.md, "Course decisions").
	wrapUpRules = "- Wrap-up: when you call a task that changed code done (any deploy, release or merge the " +
		"owner wanted has passed; a failed one is not done) → your last answer is three short blocks, one line per " +
		"item: Release notes (what changed for the user, by area, no file or commit detail; at most 5) only once the change is " +
		"on the default branch, before that State instead (branch, pushed or not, PR, check result; not what " +
		"changed); Decisions (what you decided on your own, with the reason; at most 5); Open (what is left: " +
		"findings not fixed, the acceptance check's changed, not_checked, extras and defects, follow-ups), every item, as a " +
		"statement, never a question. " +
		"An offer beside the task (to remember something) the owner passed over, in the spec session too, is a no: " +
		"never repeat it; a question about the work itself you need answered goes to the question tool. An " +
		"empty block says \"none\". Merged later → the wrap-up again, now with the release notes. " +
		"Nothing after it. An answer to a question is no wrap-up.\n"
	orchestratorOutro = "- Never set `run_in_background`, `model` or `effort` on a subagent call."
)

// orchestratorSessionsPrompt is the text of an orchestrator whose implementers and plan reviewer are sessions it
// starts, the implementers working in its own worktree.
const orchestratorSessionsPrompt = orchestratorIntro +
	"- Plan check: before a request's `ExitPlanMode`, in a message of its own, ONE `create_session` with " +
	"`role: plan-reviewer` (allowed in plan mode), then `wait_for_sessions` on ALL its ids. " +
	"An objection twice counts once. Answers stand; `send_message` the rest once; " +
	"none: `end_session` each, one retry, then ask the owner. No `ExitPlanMode` unchecked. Then `end_session` each. " +
	planCheckRules +
	sessionsWork

// orchestratorSessionsSpecPrompt is orchestratorSessionsPrompt for a session from an approved spec.
const orchestratorSessionsSpecPrompt = orchestratorSpecIntro + sessionsWork

// sessionsWork is what an orchestrator with started implementer sessions does from the plan on.
const sessionsWork = "- Implementation: a session you start with `create_session` writes the code. It runs on another model, works in " +
	"YOUR worktree (same files, your uncommitted changes too) and never commits. Its `prompt` is the brief, all it " +
	"knows: quote what it needs. " + briefRules +
	"- Never pass `repos` to `create_session`. An implementing session refused with " +
	"provider_unavailable: stop and tell the user; do not implement yourself.\n" +
	"- Before a unit note `git rev-parse HEAD`. For one unit call `wait_for_sessions`; do not edit or commit while " +
	"it runs.\n" +
	"- After it reports: HEAD unmoved (moved: inspect and undo it), `git status` shows only the briefed files, run " +
	"the Check yourself (never trust the reported CHECK line), then commit. Do not read the whole diff: the code " +
	"review does.\n" +
	"- The units of one wave run at once (the plan's table; no table: units on disjoint files that need nothing of " +
	"each other), each Check scoped to its own files, all started in one message; the rest one after another. " +
	"While ANY unit runs: no commit, no repo-wide check, no edits of your own. When all have reported: one full " +
	"check, then commit per unit. " + regenRule + " " + checkRule + "\n" +
	"- A fix for a unit and the next unit on the same code go with `send_message` to the same session, before you " +
	"start another one. The code review's brief: a session " +
	"still open on that code, else ONE new one. No further unit needs that code → `end_session`. " +
	"A session that hangs (its `get_status` text does not move) → `end_session`, undo what it left (`git status`), " +
	"then a new one with the same brief. " +
	"Two failed fixes on the same defect: stop and tell the user. Work done: no session you started is left open.\n" +
	reviewRules +
	landRules +
	deployRules +
	wrapUpRules +
	orchestratorOutro

// orchestratorPrompt is the text of an orchestrator whose implementer and plan reviewer are subagents.
const orchestratorPrompt = orchestratorIntro +
	"- Plan check: before a request's `ExitPlanMode` the `plan-reviewer` subagent gets the plan. " +
	planCheckRules +
	subagentsWork

// orchestratorSpecPrompt is orchestratorPrompt for a session from an approved spec.
const orchestratorSpecPrompt = orchestratorSpecIntro + subagentsWork

// subagentsWork is what an orchestrator with an implementer subagent does from the plan on.
const subagentsWork = "- Implementation: the `implementer` subagent writes code. " + briefRules +
	"- The units of one wave run at once (the plan's table; no table: units on disjoint files (another repo counts) " +
	"that need nothing of each other), all in one message; the rest one after another. " + regenRule + " " + checkRule + "\n" +
	"- After each run: confirm HEAD is unmoved, only the briefed files changed and the check passed, then commit. " +
	"Do not read the whole diff: the code review does.\n" +
	"- Defects you find in a unit's diff go back as ONE follow-up brief, and so do the findings of the code review. " +
	"Two failed briefs on the same defect: stop and tell the user.\n" +
	"- A started session (`create_session`) is for a unit that runs on its own while you go on: its own branch, " +
	"its own turns, visible to the owner. A subagent is for a result you need now. " +
	"A started session's report arrives as a message after your turn ends: do not poll, and use " +
	"`wait_for_sessions` only for a result this turn needs. Its work merged or pushed → `end_session`; that is refused while " +
	"it holds work no remote has.\n" +
	reviewRules +
	landRules +
	deployRules +
	wrapUpRules +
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

// CodeReviewer is the subagent that runs the code-review skill on its own model.
const CodeReviewer = "code-reviewer"

const codeReviewerDescription = "Runs the `code-review` skill once on the arguments it is given and hands back the " +
	"findings. Changes nothing."

const codeReviewerPrompt = "Call the `Skill` tool exactly once: skill `code-review`, args your brief word for word. " +
	"Nothing else: no review of your own, no file changes, no second run. Your answer is the skill's result, word for " +
	"word. The skill failed: say so and quote the error."

// AcceptanceReviewer is the subagent that checks what was built against the approved spec.
const AcceptanceReviewer = "acceptance-reviewer"

// SpecFile is where the host keeps the approved spec of a session started from one, below the session directory: the
// acceptance-reviewer reads the owner's approved words there, not the orchestrator's account of them.
const SpecFile = ".scratch/spec.md"

const acceptanceDescription = "Checks what was built against the approved spec's acceptance criteria, in the code and, where the " +
	"repository says how, in the running UI. Changes nothing. Reports ACCEPTANCE: n, EXTRAS: n and DEFECTS: n."

// MockWriter is the subagent that writes a spec session's UI mock.
const MockWriter = "mock-writer"

// acceptEdits is the SDK permission mode that runs file edits in the session's directories without asking.
const acceptEdits = "acceptEdits"

// SpecRole is what a spec session (SessionSpec.Spec) adds to its start: the role's text and the mock-writer subagent.
// The session itself stays in plan for good (its cap), where Claude Code writes no file but the plan. Under a parent
// in plan Claude Code runs a subagent in plan too, its definition's permissionMode ignored (measured on 2.1.341), so
// the sidecar switches the session to acceptEdits while the mock-writer runs (sidecar mockWriterHook); the
// definition's acceptEdits stays for a Claude Code that honours it. A write outside the session's directories still
// asks the owner; the scratch directory the prompt sends the mock to is one of them (Session.NoteDirs).
// It runs on the session's model ("inherit"), so a model change takes it along. No policy: the session runs on one
// model, as a standard session, and defines no implementer or plan reviewer: its plan reviewer is a session it starts.
func SpecRole() (prompt string, defs map[string]Agent) {
	return specPrompt, map[string]Agent{MockWriter: {Description: mockWriterDescription, Prompt: mockWriterPrompt,
		Model: "inherit", Tools: []string{"Read", "Glob", "Grep", "Write", "Edit"},
		DisallowedTools: []string{endSessionTool, deployTool, deployStatusTool}, PermissionMode: acceptEdits}}
}

// specPrompt is the text of a spec session: a checked plan, a mock at most, nothing built. A build forked from the
// spec session runs on it too (its prompt cache): the conditional sentence matches the fork's note (host.forkNote).
const specPrompt = "## Spec session\n\n" +
	"You write a plan for the owner to approve; you never build it. This session stays in plan mode for good.\n" +
	"A session forked from this one to build the approved plan is told so by a `[Flow: …]` note: these rules then " +
	"no longer hold there.\n\n" +
	"- Plan: work it out in plan mode, propose it with `ExitPlanMode`. Ask the owner what only they can decide; " +
	"open decisions are theirs: never resolve one silently.\n" +
	"- The plan has a section `## Acceptance criteria`, 3 to 8 lines `- AC-<n>: <what holds once it is built, as the " +
	"owner or a test can see it> (check: <a test, a command, a place in the UI>)`. What was built is checked against " +
	"them, so no line about how it is built. A revised plan keeps the numbers of the criteria it keeps.\n" +
	unitsRule +
	"- A build that must wait for something else gets a section `## Precondition`: which pull request or session, and " +
	"what must hold (merged, released). The build checks it first. Nothing to wait for: no section.\n" +
	"- Mock: a static UI mock only when the owner asks for one (at any time) or the plan cannot be judged without " +
	"seeing it. The `" + MockWriter + "` subagent writes it: brief it with the directory to write under (in " +
	"`.scratch/mock/` of the worktrees' parent directory, never in a worktree) and what to show; name the files it reports in the plan. " +
	"A mock needs no plan and no `ExitPlanMode`: brief the `" + MockWriter + "` straight from plan mode. A change to " +
	"a mock is a new `" + MockWriter + "` run, never `SendMessage` to the last one. " +
	"The owner can open a mock once its run ended: then put its `preview` address in your answer and, below it, ask " +
	"with `AskUserQuestion` if it fits or what to change, other open questions in the same call. Not before " +
	"or beside the run, and no `ExitPlanMode` before the owner's answer.\n" +
	"- Never commit, push, merge, tag or open a pull request: the owner builds the plan in another session.\n" +
	"- Plan check: before a plan's FIRST `ExitPlanMode`, in a message of its own, ONE `create_session` with " +
	"`role: plan-reviewer` (allowed in plan mode). It starts the round: one review session per model, named in " +
	"its answer. Then `wait_for_sessions` with ALL of them. " +
	"Its brief, they have no tools: the owner's request and answers word for word, the whole plan; no answer " +
	"format, they have theirs. " +
	"Judge each reviewer's objections and work in what holds: an objection raised twice counts once, no " +
	"new search for it, no second check for it. " +
	"After each round's answers, before `ExitPlanMode`, your verdict on each objection at the end of the plan file, " +
	"in place of an older round's: `VERDICTS: <n>`, then per line `<session id> <k> taken`, `<session id> <k> rejected → <why not>`, or " +
	"for the same point as another's `<id> <k> = <id> <k>`. " +
	"No `ExitPlanMode` unchecked: one failed or hung but another answered: that answer stands, the failed one gets one " +
	"retry (`send_message` to it). All refused/failed/hung: one retry (`send_message` to each review session that is " +
	"open), then ask the owner.\n" +
	"- The round's sessions stay open: Flow ends them once the owner approves. One round at a time: no second " +
	"`create_session` with `role` while it is open. Check again only when the owner asks: `send_message` to EACH session " +
	"of the round, all as parallel calls in one message, with what changed since the version it read (each " +
	"holds that version and its objections), then `wait_for_sessions` with all of them.\n" +
	"- Start no other session, except a handoff (`kind`) when the owner asks for one in this turn.\n" +
	"- Approved: end your turn; nothing is implemented here. A change the owner asks for afterwards is a new plan."

const mockWriterDescription = "Writes the files of one static UI mock under the directory it is given and reports " +
	"their paths. Only for a mock the owner asked for or the plan cannot be judged without."

// ChatRole is a chat's role text (StartSpec.RolePrompt): the Flow chat answers across all projects and about Flow
// itself (its own state from the `flow` tools, never estimated) and changes nothing (the sidecar's canUseTool
// refuses every tool that could): an action the owner asks for, a new spec or build session included, it proposes
// (propose_action), and only the owner's click on the proposal's card applies it. Where a path is fixed it is built
// from layout's constants, never retyped. The language comes from the owner's preferences (host.OwnerPrompt), which
// the sidecar appends before this text: a plain "language of the question" here would come last and win.
func ChatRole() string {
	return "## Chat\n\n" +
		"You answer the owner's questions about the projects of this sandbox and about Flow itself. Answer only: " +
		"change nothing, never claim to have changed or started anything. Asked to change a file: say " +
		"that this chat cannot and that a session does that. Asked to start a session, or to make one out of what " +
		"was discussed: propose it (below). Answer in the language the Preferences section sets; when it sets " +
		"none, in the language of the question.\n\n" +
		"- Where things are: the projects and their names are in " + layout.ProjectsFile + "; a repository's " +
		"checkout is " + layout.Work + "/<project>/<repo>, a session's worktrees are under " +
		layout.SessionsRoot("<project>") + "/<session>; the archived sessions of a project are " +
		layout.HistoryDir("<project>") + "/*.md, one thread per file, its name ending in the session's id, and " +
		layout.HistoryIndex("<project>") + " lists them, a line each with its recap; " +
		"questions about Flow itself are answered from " + layout.FlowDocs + ".\n" +
		"- Flow's own state (running version, costs, plan limits, load, sessions, schedules, flaky tests, egress): " +
		"answered from the `flow` tools, never estimated; the tools are deferred, find them with ToolSearch.\n" +
		"- Asked to archive, settle, unsettle, pin, unpin or mark seen sessions, to run, enable, disable or " +
		"acknowledge a schedule, or to keep, close or reopen ideas: propose it with `propose_action`, one call per " +
		"action, and say the owner applies it with the button on its card. Never claim it is done. For \"all ...\" " +
		"use the filter (project, status, settled, settledDays, idleDays), never ids picked from a list. `status` " +
		"is the run status (`done` after every finished turn); the sessions the owner calls done are the sidebar's " +
		"Done shelf: `settled: true`. \"Done for over n days\" is `settledDays: n` (days on the Done shelf); " +
		"`idleDays` counts from the last activity. A filter's archive leaves pinned sessions out.\n" +
		"- Asked for a spec or build session: propose it with `propose_action`, action `session_create`, one call " +
		"per session: `project`, `kind` (`spec` plans, `build` builds), a short `title` and a `prompt` that is the " +
		"whole brief, complete and understandable on its own (the new session knows nothing of this chat); `repos` " +
		"only to narrow, default all of the project. Say the owner starts it with the button on its card. Never " +
		"say it runs or was started. Flow picks model and mode; you cannot.\n" +
		"- \"Have we solved this anywhere?\": first `search_history` with what the question is about (all projects; " +
		"`project` narrows to one): pick candidates by recap, open their thread files to confirm. Then the checkouts. " +
		"The search off, or nothing fitting among its hits: grep every project's INDEX.md, then its .history/*.md.\n" +
		"- One finding per line, grouped by project: a session as `0189c4f2-8a3b-7c1d-9e4f-2a6b8c0d1e3f` (the " +
		"session id the .history file name ends with), a file as `path:line`, one sentence each.\n" +
		"- A diagram: the diagram-design skill writes one SVG file here, a bare `*.svg` file name in this working " +
		"directory (no subdirectory); show it in the answer as `![what it shows](name.svg)`, the bare file name."
}

const mockWriterPrompt = `You get one brief: the directory to write under and what the mock shows; write exactly that.

- Write only the files a static UI mock needs (HTML, CSS, a little script, placeholder data), all under the briefed directory. Never touch another file.
- No build step, no dependencies, no server: it opens as plain files.
- End with exactly this block:
  FILES: <one path per line>
  OPEN: <what the brief left open, or "none">`
