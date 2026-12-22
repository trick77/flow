# Architecture

For implementers. Binding product decisions are the owner's spec; this file settles how the parts fit. Each
decision: what, why, what was rejected. External facts carry their source; **provisional** marks what could not be
confirmed.

## Components

```
browser ──HTTPS──▶ Flow (container: API, UI, SQLite, preview proxy)
                     │  Incus REST (restricted cert, pinned server cert): create, start, push files, short exec
                     │  HTTP/1.1 + SSE + WebSocket over Docker's bridge flowbr0, Flow always dials
                     ▼
sandbox (Incus system container `flow-sandbox`, one for all projects)
  flowd.service (root) ─── /run/flow/flowd.sock ◀── flowd git-credential, flowd mcp, the agents' shell hooks (admit)
    │ systemd-run, systemctl, unix sockets
    ├─ flow-session-<id>.service  (user flow)  flowd host ─┬─ stdio ─▶ node sidecar ─▶ claude CLI
    │                                                      └─ HTTP ──▶ flow-opencode.service (opencode serve)
    └─ flow-term-<id>.service     (user flow)  flowd term ── PTY ─▶ bash
```

| Process | Owns | Survives |
|---|---|---|
| Flow | DB, credentials (sealed), browser streams; child-session rules and reports | nothing in the sandbox depends on it staying up |
| flowd | unit management, credential delivery, diffs, repo/worktree git; control requests; load admission | restart and update: no unit is its child |
| session host | the session's event log (single writer), command socket, message queue, status | flowd restarts and updates |
| sidecar | Claude Agent SDK translation, plus what only the SDK's process knows or must happen before the pipe (open point 1) | — it is the host's child |
| opencode serve | all OpenCode sessions of the sandbox, every project's (one instance, `flow-opencode.service`) | flowd and host restarts |
| terminal | PTY, scrollback ring | flowd restarts |

**Decision (2026-12-04): one sandbox for all projects.** Why: Flow has a single owner on a dedicated host.
What must hold is that host and Flow stay isolated from the agent and Flow's own secrets never enter the sandbox;
all of that is the sandbox↔host/Flow boundary, which does not change. Isolation between projects is not a goal and
was already void: the shared home volume holds logins, transcripts and hooks of every project, and the Claude and
GitHub tokens in every sandbox were valid across projects. Consequences, detailed in the sections below:
- One `sandboxes` row, no `project_id`, fixed instance name `flow-sandbox`; the row keeps flowd token, state and
  harnesses; `setup_hash` is on `project_repos`.
- The filesystem carries a project namespace (`<project-dir>`, "Sandbox layout").
- A work volume `flow-work` holds checkouts, worktrees, session logs and claims, so a rebuild (every harness bump
  needs one) is a restart, not the archive of every session of every project.
- Setup scripts run per repository; a failure blocks that repository's project, not the sandbox.
- Memory: one sandbox limit from host RAM; admission and the address pool go.
- Idle is per session; the sandbox stops only by hand or for a rebuild.
- Sandbox state and controls are global (`GET /api/sandbox`); per-project setup status stays on `Project`.
- Rebuild needs no archived sessions, only a confirmation (running turns end); the harness view shows one
  "sandbox outdated" state with the rebuild action.
- Project delete and repository removal commit the rows first, then their recorded cleanup job runs, again on each
  bring-up until it reports done.

**Why an Incus system container.** The sandbox must give three things at once: Docker inside (agents run test
containers), root inside that is an unprivileged uid on the host (Incus containers are unprivileged by default;
measured: a privileged container started inside stays bounded by the outer user namespace), and systemd inside
(flowd runs every session as a unit with memory and task limits). A plain Docker container gives them only with
`--privileged` or the host's Docker socket, both root on the host. And Flow drives Incus with a TLS certificate
restricted to one Incus project (measured: host paths and disks, privileged containers refused; NICs
allowed, see "Sandbox network") instead of a Docker
socket. Cost: the host setup's start order, listener unit, storage pool and certificate exist because Incus runs
next to Docker. A VM (own kernel) would be the stronger boundary; not built: the threat model does not defend
against targeted escapes.

## The six open points

### 1. Process ownership and commands

- **Decision.** Every long-lived process is a transient systemd unit started by flowd with `systemd-run`
  (`--unit=flow-session-<id>`, `--uid=flow`, `-p MemoryMax= -p MemorySwapMax=0 -p CPUQuota= -p TasksMax=`,
  `-p OOMPolicy=continue`, `-p Restart=no`, `-p EnvironmentFile=`). `OOMPolicy=continue` because systemd's default
  for services (`stop`) ends the whole unit when the kernel kills one of its processes at `MemoryMax` (measured,
  systemd 257): an agent's oversized build would take its session host with it; with `continue` only that process
  dies (measured in a session unit: the build gets 137, host, other units and sandbox run on). One *session host* per session (`flowd host`, the release's flowd binary) is the only
  writer of the session's log and owns `layout.HostSocket`. For Claude it runs the Node sidecar as its child over
  stdio (stdin: `Command` lines, kinds marked sidecar; stdout: `EventDraft` lines); for OpenCode it drives the one
  `flow-opencode.service` per sandbox. Terminals: `flow-term-<id>` running `flowd term`.
  Why: units outlive any client (spike 11); a Go host keeps log, seq, queue and idempotency in one tested place.
  Rejected: sidecar writes the log itself (Node has no flock, and those rules would move into Node for Claude alone);
  flowd translates OpenCode in-process (flowd restarts would drop events and need resync every time).
- **The sidecar's share.** It translates, and holds what only the SDK's process knows or must happen before the pipe:
  the queue of open requests (`canUseTool` waits in-process for its answer, the host shows one at a time); the
  subagent policy (an SDK hook, `PreToolUse`, refuses or rewrites a call before it runs); cost and usage
  baselines (the SDK reports running totals, a turn is the difference); the todo list (the Task tools report single
  items, the event is the whole list); schedules (the Stop hook and tool results each tell a part); the running
  background tasks (the SDK lists them, stopping all means stopping each on the query); attachments (an image goes
  into the SDK's message as an image block, a PDF as a `document` block — base64, `media_type` `application/pdf`,
  `title` the file name — before the text of the user message, the model API reading the PDF's text and page images
  itself, Flow extracting no text; the command carries only ids); the size caps (the host drops a line over `MaxLine`, so it
  must fit before it is written). Rule: nothing both harnesses need lives only in the sidecar; it has a host-side home
  or a Go twin held to it by a shared fixture (`limits.jsonl`, `pullrequest.jsonl`, `agenttype.jsonl`,
  `secretrequest.jsonl`, `attachments.jsonl`, `names.jsonl`).
- **Adapter boundary** (`host.Adapter`): sidecar-marked `Command`s in, `EventDraft`s out, `Send` never blocks, one
  `turn.ended` per `message.send` and one per turn it announced itself (`turn.started` draft, a turn the provider
  began; `docs/events.md`, "Envelope, ids, ordering"). The host writes `session.started` (from its spec, on the first start) and
  `worktree.added` itself; an adapter's own `session.started` draft is dropped. Ids an adapter puts into drafts
  (`toolId`, `requestId`, `blockId`) must be unique across the whole log, also across host restarts: Flow derives
  reply command ids from request ids, so a reused one turns a new reply into a duplicate. The host holds one
  request slot (a turn never ends with a plan and a question open) and resolves requests itself on the owner's
  reply; an interrupt expires the open request at once (the adapter answers it as the interrupt, so a later reply is
  `not_pending`, never logged as accepted). A plan or question stays open until it is answered or something else
  follows: a turn that ends by no doing of the owner's (the idle stop's `host.shutdown {stop}`, a host that died)
  leaves it unresolved, status `plan`/`question`, and the next host
  reads it back from the log (a `plan.proposed`/`question.asked` with no `plan.resolved`/`question.resolved` at its
  `turn.ended`, no `turn.started` since). The owner's answer then starts a turn of the host's own message
  (`message.user` origin `plan_reply` or `question_reply`), an approval's mode put in force first; a question's
  answer changes no mode and always starts its turn. Only the owner or the provider takes the request away: a turn
  of the owner's message (or a queued one sent now) or one the provider starts expires it. What another session
  sends (its message, a report) is queued and starts no turn, and the queue does not drain while the request waits,
  whatever the host was started for; it drains behind the answer's turn, or at once behind an approval that starts
  none (a cap of `plan`). A host that died behind the answer's `plan.resolved` or `question.resolved` left it
  unfinished, with the reply's command already seen: the next host finishes it at its start, once (the turn, or the
  status `done`). An archive expires the request: Flow starts the host, held, when none runs, for the archive's
  `host.shutdown` to reach one; in a stopped sandbox nothing is started and Flow sets the row `done` itself
  (`docs/events.md`, commands). The only
  resolution it takes from an adapter is
  `expired` for the open request (the provider withdrew it, e.g. the SDK aborted `canUseTool`), which frees the
  slot and sets the session working again. The sidecar shows no next request while a withdrawn one is still open on
  the host. The spec picks the adapter: `SessionSpec.replay` plays `contract/fixtures/demo.jsonl` (tests, demo
  mode; a session of either provider plays that recording), else provider `claude` runs the sidecar
  (`internal/host/claude`) and `opencode` the OpenCode adapter (`internal/opencode`), which drives the sandbox's
  `opencode serve` at `127.0.0.1:4096` with the password flowd puts into the host unit's EnvironmentFile
  (`OPENCODE_PASSWORD`); the unit's `OPENCODE_CONFIG=/etc/flow/opencode.json` merges Flow's config over the owner's
  (no public share links, no self-update, the admission plugin). Before flowd starts such a host it makes sure the unit is up, waiting up to 15 s for a
  start under way, and answers `provider_unavailable` when no provider key is stored, the code Flow passes to the
  browser as it is. One start is the exception: resume reason `sandbox_start` only closes a turn a sandbox stop cut
  off, so it waits for `opencode serve` not at all, since no agent runs in it. The host forwards `host.shutdown` to
  the adapter in its own mode. `BACKEND_SESSION_REPLAY` (default off) has Flow send `replay` in every spec, for demos
  and machines without a Claude credential; read at each host start, so a session that ran replayed turns runs its
  agent once the setting is off.
  `deploy/dev-flow.sh` turns it on unless the running Flow has a Claude or an OpenCode credential.
  Both adapters hand their agent's task reports (Claude's `system/task_*` messages, OpenCode's jobs) to
  `adapterkit.Tasks`, which decides which run counts (an older run's report is late, a newer one resumes the task, a
  run ends once) and returns the `task.*` drafts and the running background count; the adapter logs the drafts in
  the report's place, sends the count as `session.background`, and passes a report the table cannot read through
  unchanged (`docs/events.md`, "Background tasks").
- **Turn facts** (`host.TurnFacts`). The host runs git itself, as the agent user, on each of the session's worktrees
  at both ends of a turn (`internal/turnfacts`), outside its lock and bounded to 5 s at each end, the worktrees read
  concurrently under that one bound (one goroutine each, so a slow repository cannot take the time of the others):
  at the start it snapshots the work tree before the agent gets the turn's message (`message.send` waits for it, so
  nothing the agent does is missed), and at the end it compares that snapshot with the tree now and logs
  `files.changed` and `commits.added` per worktree, which `turn.ended` waits for: the session shows working while the
  facts are read, and the reported duration does not include that time (`turn.ended.durationMs` is the adapter's own
  figure; only a turn the host ends itself carries the host's measure). The snapshots' objects go to a side store in
  the worktree's git admin directory (`flow-turn/`), never into the repository's object store, and are removed with
  the worktree. A worktree whose start snapshot ran into the bound gets no facts until the host restarts: taken
  again, every message would wait the full 5 s before the agent got it. Off for a replay session (its recording plays
  `files.changed`), and a turn the host ends itself gets no facts.
- **Claude sidecar** (`internal/host/claude`). Started on the first message as `node <release>/sidecar/dist/main.js
  [--record <log dir>/sdk.jsonl]` (`layout.NodeBin`, the bundle beside the host's resolved flowd binary, recording
  when `SessionSpec.record`), cwd = the agent's working directory (below), own process group. First stdin line `sidecar.start`
  (`StartSpec`): `sessionId`, `resume`, `cwd`, current `model`/`effort`/`mode`/`modeCap`, `fromSpec` (a build from a spec, "From a spec"), `claudeAuth`, `claudeExecutable` =
  `layout.ClaudeCLI`, `settingsPath` = `layout.Settings`, `settings` = the session's settings layer (below),
  `mcpServers.flow` = `{stdio, <flowd> mcp, env BACKEND_MCP_TOKEN, BACKEND_SESSION_ID, BACKEND_PROJECT_ID}`, an orchestrator's also with `BACKEND_MCP_LEAD`, else a schedule's session's with `BACKEND_MCP_REPORT`, a chat's
  with `BACKEND_MCP_CHAT` in place of `BACKEND_PROJECT_ID` (the flow tool server, see 6; the sidecar
  states `mcpServersDelivery: "initialize"`: the servers go over stdin, so the token and an http server's headers stay
  off Claude Code's command line, where argv would put them; it needs Claude Code 2.1.326 or newer, the image pins the
  SDK's own `claudeCodeVersion`; a start-spec server takes precedence over a same-named entry from the agent's own
  config, measured with Claude Code 2.1.352: only the start spec's URL is contacted, source `dynamic`) and its note in `appendSystemPrompt`, `version` (the sidecar sets
  `CLAUDE_AGENT_SDK_CLIENT_APP=flow/<version>` from it; `CLAUDE_CODE_ENTRYPOINT=sdk-ts` it always sets itself),
  `priorCostUsd` and `priorModelUsage` on a resume, `forkOf` on a fork's first start (with the prior ones: "From a
  spec", "Fork"). All of it is read from the log at each sidecar start, never from
  the sidecar. `resume`: the first `session.started` draft (the SDK's `system/init`) inside a turn is logged once as
  `notice {provider_session}`, the only evidence the provider has the session (the host's own `session.started` proves
  nothing; the replay, also in logs from before the marker, never reports an init). `priorCostUsd` = sum of the
  reported `turn.ended.costUsd` of turns ended after the marker (turns without one add nothing, so their spend lands in
  the next reported turn, as inside one SDK process). `priorModelUsage` = the `modelTotals` of the last `turn.ended`
  after the marker that has it, absent when none has. Model, effort and modes from `session.settings` and approved
  plans, the mode held to the cap (a lower cap pulls the mode in force down; the host logs and sends that mode). A
  change the owner made while the host was down comes in the spec (`settings`) and is logged before the agent starts;
  a spec whose change the log already holds (flowd's kept one) is not applied again, it would undo a later change.
  **Provisional:** what Claude Code does with `sessionId` for a session it has (an init with no transcript written yet)
  and with `resume` for one it lacks is not verified.
- **Scratch directory.** Every session directory has `.scratch` (`layout.SessionScratch`; no repository directory
  starts with a dot), made by flowd at each start of the session that owns the directory: the place
  for files that belong in no repository (mocks, screenshots, check scripts). Why: in a worktree such a file is
  untracked, and a push gate that tests the working tree refuses the push until it is moved away (mocks were written
  into the spec session's worktree and copied into the build's: every build lost a push to it). The flow note names
  it; an agent whose working directory is a worktree gets it as an additional directory (`noteDirs`,
  `scratchBeside`), else a write there asks the owner; the files preview serves it as any file of the session
  directory (`/.scratch/…`); the archive check counts nothing in it (nobody's work: an unbuilt spec session's mock goes
  with the archive unasked); the Review panel and `files.changed` do not show it (they read worktrees). A file or link the agent
  put at that name fails no start, the session then has none. A works-in session's start makes none in the
  directory it shares: it holds no lock of that session, and a mkdir in a directory being archived keeps it from
  being removed. The texts say "in the worktrees' parent directory", not "beside": the bare `.scratch/` reads as
  relative to a single-repo agent's working directory, the worktree.
- **Agent working directory** (owner decision, deviates from the spec's "cwd = session directory"). A session made
  with one repository works in that worktree, one made with several or with none in the session directory (one with
  none has no branch, `branch` is empty): in the session directory a single-repo agent wrote files beside its
  repository and `git status` found no repository (first real run). flowd chooses it once, before the first start, and
  keeps it as `host.Spec.cwd`: Claude Code stores its transcript by working directory, so a resume must find the same
  one. A spec without the field whose log exists
  (a session from before, or a spec lost or rewritten by an older flowd) keeps the directory the log's first
  `session.started` names, else the session directory. `session.started.cwd`, the sidecar's `cwd` (tool and request
  `path` relative to it) and a session terminal's start directory (flowd moves it there) all follow it. When the
  agent's directory is not the session's one worktree, `sidecar.start` carries `appendSystemPrompt`, a note listing
  each worktree (path, repo, branch, base ref) appended to Claude Code's preset prompt, and `additionalDirectories`
  = the worktrees outside the working directory (a repository added to a single-repo session). Both come from the
  log's `worktree.added` at each sidecar start, so a repository added while the sidecar runs reaches the agent at
  its next start, not mid-process (the SDK's runtime `register_repo_root` takes only subdirectories of known roots). The
  append goes with `snapshot: false`: by default Claude Code records the first request's prompt and ignores a
  different append on a later start (sdk.d.ts, `systemPrompt`). **Provisional:** that a resumed session already
  recorded honours the new append is not verified. Single-repo sessions now read project settings and `.mcp.json`
  from the worktree. Exception: an implementer or review session (see 6) has no worktree and works in the directory of the
  session that started it (its worktree, or its session directory with several or none), resolved again at each start;
  a build forked from its spec session likewise in the spec session's ("From a spec", "Fork").
- **Claude models** are Claude Code's family aliases, `fable`, `opus`, `sonnet`, `haiku`, never a release's id: the
  owner's rule is always the newest release, no version pinned anywhere (catalog, compositions, chat, signals, stored
  sessions, schedules and defaults; migration 0095 moved the stored ids). Claude Code resolves an alias at each start,
  so a session moves to a new release at its next start and that start's first request writes its prompt cache anew.
  `turn.ended.models` names the release that ran (`claude-opus-5-5`): whatever holds a requested model against a
  reported one compares families (`apitypes.SameModel`: the cost shares of subagents), and the usage baseline prices
  Fable's newest release the rows report, else the newest llmwire knows (llmwire prices releases, not aliases). The
  catalog and every picker, a running session's too, name the family ("Opus"), never a release (owner's call); the
  usage views name every reported release ("Opus 5.5"). OpenCode's ids stay as they are: they have no alias,
  and MiMo's price is entered by hand per release.
- **Session role** (`sessions.role`: `standard`, `orchestrator`). Set at creation and fixed: a Claude session whose
  model is a composition's id becomes an `orchestrator` session on the model and effort it resolves to; the row
  records the id (`sessions.composition`; an orchestrator row without a known one counts as `orchestrated`). Three
  compositions, fixed, not configurable. All: the orchestrator runs on `fable` (plans, briefs, checks,
  commits), subagent `Explore` on `sonnet` (search; tools Read, Grep, Glob, Bash); a
  `plan-reviewer` without tools checks the plan once, from its text alone (answers `OBJECTIONS:`); the code review is
  Claude Code's own `code-review` skill, run by a subagent `code-reviewer` on `opus` that does nothing else:
  the skill runs on the model of whoever calls it (measured on Claude Code 2.1.341), and called by the orchestrator it
  was 69 % of a session's Fable spend (three sessions, 19.12.2026); a subagent `acceptance-reviewer` on `opus` (Read, Grep, Glob,
  Bash) checks a build from a spec against it, defined only there. Why: a fresh context per step re-read the code every time (measured: 19.5 min
  to a small request's first plan), so whatever the next step needs again stays in one warm
  context. A row keeps the model and effort it was created with; subagents and role text always come from the current
  composition. An orchestrator built from a spec forks the spec session like any Claude build and keeps its role,
  subagents and policy at every start (**Fork**). `orchestrated`: subagents `implementer` (one brief per call, no further subagents) and `plan-reviewer`,
  both on `opus`. No role names an effort: each runs at its model's own (the orchestrator row at
  `default`), the owner's decision.
  `orchestrated-opencode` and `orchestrated-mimo`: neither of these two; sessions the orchestrator starts implement, in its
  worktrees, and check the plan (see 6, "Implementer sessions", "Review sessions"), at the model's default effort; the
  implementer on `deepseek/deepseek-flash` and `xiaomi-token-plan-sgp/mimo-v2.6-pro`. Their `plan-reviewer` role
  names no model: every OpenCode model whose key is stored reads the plan, each in a session of its own, all at once
  (`planReviewers`); the catalog lists the role once per such model (each OpenCode model when none is stored). A
  composition is available only with the implementer's key and at least one reviewer that can run. The spec leaves a session role out of `agents`; `claude.Role`
  reads "no `implementer` among them" as implementing in sessions. The UI labels `orchestrated`
  "Orchestrated · Claude only", `orchestrated-opencode` "Orchestrated · Mixed (DeepSeek)" and `orchestrated-mimo`
  "Orchestrated · Mixed (MiMo)": stored default models name the id `orchestrated` and must keep their mode. The plan review session is started in a message of its
  own: measured, in auto mode a `flow` tool call beside a subagent call gets no verdict, because the hook's rewrite of
  the Agent call's input voids the classifier's review of the other calls in that response.
  Path: the row's role → `SessionSpec.role`, `composition` and `agents` (name, model, effort per subagent), sent on
  every start, so flowd takes none of them from its stored spec → `claude.Session` → the start line's `rolePrompt` (its text differs per
  composition), `agents` and `subagentPolicy` (`claude.Role`). The wording (role text, subagent
  descriptions, prompts and tools) lives in `host/claude/roles.go`; an agent definition's empty `tools` list means no
  tools, a missing one all. What Flow enforces: the model and effort of every subagent call (`docs/events.md`, "Subagents
  in the foreground"; not a forked skill's, such as `code-review`: it starts through the Skill tool, which neither the
  hook nor the policy sees, and runs on its caller's model); that only the main thread proposes a plan (a subagent's
  `ExitPlanMode` is denied); that it starts from an approved spec ("Session kind", "From a spec"), in `auto` as every
  build from a spec; `auto` after a plan approval without a mode, as for
  any session started in plan: the host names a mode in every approval, the session's mode when no longer plan, else
  the mode it entered plan from (its log), else `auto`, held to the cap; `plan` under a cap of `plan` keeps the agent
  planning. Flow's own plan card names a mode except under a cap of `plan`, so mostly an API client reaches this. The card's default for an orchestrator
  session is `auto` within the cap (else as on any session); with two offered modes the card has one continue mode and shows no picker. The new-session form offers
  each composition as a model entry and sends its id with no effort; a session with the role shows its pill in an
  orange frame, `OR` for `orchestrated-opencode`, `CC` for `orchestrated`, and its model and effort are not offered
  for change. Start check: the sidecar
  asks the running query for its agents and compares name and description with every subagent the start defined
  (Claude Code has a built-in `Explore` that a name check cannot tell from Flow's); one missing →
  `notice {agents_missing}`, once. What is only the role's text, kept by the model or not: who searches and who
  writes, one brief one commit, that the orchestrator commits, planning again for new work, that only the briefed
  files change, that `Explore` is read-only (its tools include Bash, and subagents run in the session's permission mode),
  the plan check (once per request, before its `ExitPlanMode`, none for a plan revised within it; one create starts
  the round, all its review sessions are waited for in the same turn (600 s), then each ended, with or without a
  result; one answer stands when another reviewer failed, which gets one retry), that the orchestrator ends the sessions
  it started with `end_session` (an implementer session once no further unit needs the code it has read, or when it hangs, undoing what that one left; one
  with its own branch after its work is merged or pushed; none left open when it calls the work done), that a fix or the
  next unit on the same code goes to the same session before another one starts, and the code review: when the last unit is committed and the check is green, before a push or "done", once per
  worktree with changes (none for only the orchestrator's own one-line changes), the findings in one brief, their fixes
  not reviewed again unless the owner's rules ask for it. Not enforced either: a sandbox whose flowd is older than the server runs the session
  without the role (no text, no definitions, no policy) while the row still says `orchestrator`.
- **Session kind** (`sessions.kind`: `build`, `spec`). Set at creation and fixed, beside the role (a column of its own:
  `role`'s CHECK cannot be altered in place). A spec session only writes a checked plan (UI mock files at most), never
  commits or pushes: one model, never a composition, role `standard`, mode and `mode_cap` `plan` whatever the create
  asked for, so an approved plan means "approved, do not implement, end the turn" in both adapters, nothing new built for
  it. Only the owner creates one: a session started by another one or by a schedule is refused (`invalid_request`,
  field `kind`). It runs on Claude only: its model is one whose catalog entry writes specs (`ModelInfo.spec` in the
  table: the Claude models but Haiku, no OpenCode model; any other is `invalid_request`, field `model`) while the spec
  reviewers can run; a later model change keeps to the same rule (`conflict`, field `model`) and leaves the open review
  sessions ("Review sessions" (6)). Spec rows from before on OpenCode became build sessions with no approval (0074, as
  0072 the continued ones), and a build's `spec_id` naming a row that is no spec any more was cleared there
  (`from_spec` kept): the group archive reads `spec_id` and would take a full build session along.
  The reviewers (`specReviewers`) are OpenCode models, because review sessions are OpenCode sessions: every OpenCode
  model whose key is stored, in table order, whatever Claude model writes, so no model reads its own plan. With none
  stored a spec session is `provider_unavailable`, and the catalog clears `spec` on the writer; while one can run it
  lists their labels in `specReviewers` (the UI joins them, "checked by DeepSeek Flash and MiMo-V2.6-Pro").
  `sessions.spec_approved_at` holds when the owner approved the plan (NULL: not yet): the mirror stamps it with the
  time of a `plan.resolved` approved and clears it at every `plan.proposed`, so a new plan after an approval (a change
  the owner asked for) is unapproved until its own approval. `SessionSpec.spec` → `claude.Session.Spec` → the start
  line's `rolePrompt` and `agents` (`claude.SpecRole`, `host/claude/roles.go`) and `specSession`; no subagent policy,
  the session runs on one model. Role text, kept by the model or not: plan mode and `ExitPlanMode` as any session; a
  UI mock only when the owner asks or the plan cannot be judged without it; once its run ended, its preview address in
  the answer and a question dialog about it, the plan only after the answer; never commit, push, merge, tag or open a
  PR; before a plan's first `ExitPlanMode` one review round (one `create_session`, `role: plan-reviewer`, then
  `wait_for_sessions` with every session it names), its brief the owner's request and answers word for word and the
  whole plan, each reviewer's objections judged one by one (one raised twice counts once), those that hold worked in
  with no further check; one answer stands when another reviewer failed, which gets one retry; a further check only
  when the owner asks ("Check again"): `send_message` to each review session of the round, side by side in one
  message, with what changed since the version it read, then `wait_for_sessions` with all; after the approval
  end the turn. Subagent `mock-writer` (tools Read, Glob, Grep, Write, Edit; `inherit`, the session's model) writes
  the mock: the session is held in plan for good, where Claude Code writes nothing but the plan, and runs a subagent
  in plan too, its definition's `permissionMode` ignored (measured on Claude Code 2.1.341: the mock-writer got the
  plan-mode reminder and wrote a plan, not the mock). So the sidecar opens a window per mock-writer call
  (`mockWriterHook`): its PreToolUse sets the SDK to `acceptEdits` before the launch, its result (PostToolUse,
  PostToolUseFailure, awaited; a refused launch's result message) puts Flow's mode back after the last open run, the
  turn's end at the latest; only while Flow's mode is plan. The mode is the session's, so in
  the window a Write, Edit, MultiEdit, NotebookEdit or Bash of anyone but the mock-writer (the lead, a subagent
  launched beside it) is asked of the owner (`mockWindowScopeHook`). Flow's mode stays plan, no `session.settings`; the SDK's `acceptEdits` reports
  meanwhile are no drift. The definition keeps `permissionMode: acceptEdits` (`StartAgent.permissionMode`, only that
  value taken). A write outside the session's directories still asks the owner; the role text sends the mock to `.scratch/mock`, in the scratch directory, which is one of them. Enforced: the sidecar's spec guard (`guard.ts`, `specSession`) denies a Bash call, a
  subagent's too, in every mode, unasked, whose simple command runs `git` commit, push, pull, merge, rebase, reset,
  stash, tag, cherry-pick, revert, am or update-ref, or `gh pr`/`gh release`, the implementer's git denies in spirit
  ("Implementer sessions"); a slip guard, no boundary (`sh -c`, a variable, `gh api` pass). With it an `ExitPlanMode`
  without a plan check in the cycle and Claude Code's `SendMessage` are denied ("Course and merge guard"). Its tool server is a
  standard session's, `deploy` and its rule included, for the prompt cache alone: a fork that is no orchestrator must
  start with the same tool list and system prompt, one tool less loses the whole cache (measured). The control request
  `deploy` is refused `forbidden`. Its review sessions: "Review sessions" (6).
  **From a spec.** The owner starts a build session from an approved spec session (`SessionCreate.specId`, row
  `sessions.spec_id`): same project, kind spec, `spec_approved_at` set, archived or not; anything else is
  `invalid_request` (field `specId`), an unknown id and another project's alike. A spec session, a started session and
  a schedule's never name one. The owner's rule: a composition only from a spec, without one `spec_required` (409);
  orchestrator rows from before keep running, only create refuses. Its plan is the approved one, so a build from a
  spec runs in `auto`, never in plan (owner's rule), orchestrated or not: create makes it in `auto` whatever mode was
  sent (no cap: `auto` is the top), a mode change or plan approval to `plan` is `conflict` (field `mode`), the new-session
  form shows the mode read-only and no ideas (the spec is the task), the composer offers no plan. One from before the
  rule still in plan leaves it at its next host start (the host logs `session.settings` `auto`, the row mirrors it). The
  agent can enter plan on its own (Claude Code's `EnterPlanMode`, or any SDK mode report): the start line's `fromSpec`
  has the sidecar deny `EnterPlanMode` by a PreToolUse hook (not `disallowedTools`: a fork that is no orchestrator
  shares that session's tool list, the prompt cache) and put a reported plan back to `auto` once, never
  logging it; an SDK that stays in plan is told the owner once (`plan_refused`). `spec_id` is `ON DELETE SET NULL`: the spec's delete neither takes
  the build session along nor is refused for it. The fact is kept apart from the reference (`sessions.from_spec`,
  written with `spec_id`, never cleared): `SessionSpec.fromSpec` is set from it on every start, also after the
  spec's delete (an orchestrator would otherwise restart in the planned shape and role text): an
  orchestrator's role text then has no planning or plan check (the spec is its plan; a small correction the owner gives
  in the build is followed, a change of scope goes back to the owner as a revision, see **Revision**) and defines no plan-reviewer subagent, and its course has
  step `spec` done from the start in place of mock, mock review, plan and plan check (`docs/events.md` "Course").
  `SessionSpec.specId` names the spec session: flowd copies its mocks (`layout.SessionMocks`, `.scratch/mock`, where
  the role text sends the mock-writer; links only inside the tree, no `.git`; 1000 files / 64 MiB) into the build
  session's, once (`host.Spec.specFiles`; a copy that failed is tried again at the next start), so the mocks are there and no worktree holds an untracked
  file. Only that directory, not the whole scratch directory: a dependency tree an agent left there would use up the
  caps before the mocks, and a revision's copy would write over the builder's own scratch files. What a spec session
  left uncommitted in a worktree is not copied. A later start and a works-in session get nothing, a spec whose directory is gone neither.
  The first message carries the plan: the server (`withSpec`, under the session's lock as the send goes out) reads
  the spec session's log for the last `plan.proposed` whose `plan.resolved` was approved, its version from the
  course logged after it, and sends it as `MessageSend.spec`; the host folds it into the agent's text under
  "Approved spec (from the spec session …)" and "The owner's message:", and logs `message.user` with the owner's text
  and `spec` beside it, which the timeline shows as a card. The owner may send no text (the plan is the task, so a
  forced "build it" would only become the title): the create takes a blank text with `specId` (not with
  `holdMessage`, whose later send needs text), sends it as "", titles the session after the spec with no helper
  title, and the host ends the agent's text with an order to build instead of "The owner's message:". Only the first: the server asks while its row shows no
  turn (a mirror, it may lag), the host keeps it only while its log holds no `message.user` or `message.queued`
  (`Host.messaged`, rebuilt from the log at every start; a retried command is a duplicate by id), so it attaches
  once and never twice. Since it never attaches later and an orchestrator's role text counts on the plan, a plan
  that cannot be read now (flowd trouble, the read's 10 s `turnLogWait` over the whole spec log) fails the send
  `sandbox_unavailable`, nothing sent, and the owner's retry attaches it. One not to be had at all (spec deleted,
  its log dropped or not in the sandbox, no approved plan in it, a plan over `event.MaxText`) is logged and sends
  `spec` with no `plan` (id and title as far as known): the host heads the agent's text with one sentence that the
  approved spec could not be attached and to ask the owner for it before building (`specText`), and logs
  `message.user` without `spec`, so neither the timeline nor the course shows an empty spec.
  **Fork.** Every Claude build from a spec (provider Claude, whatever model), a composition's orchestrator included
  (all three: `orchestrated`, `orchestrated-opencode`, `orchestrated-mimo`), from a spec session whose agent ran
  (`provider_session_id` known, a turn ended), not archived, its log not dropped, no turn running, whose last turn
  ended less than 24 hours ago (`forkMaxAge`; the row's `status_at`, which the turn's end sets to done or failed and
  nothing moves before the next turn), on the spec session's repositories (`sameRepos`; the form begins on them),
  forks the spec session's conversation; any other build from a spec starts cold as above. `forkRefusal` returns ""
  or the first reason (`provider`, `no_provider_session`, `no_turn`, `archived`, `log_dropped`, `turn_running`,
  `too_old`), `createFor` adds `other_repos`; each create from a spec logs an Info line `build from spec` with
  `session`, `spec`, `composition`, `fork`, `reason`. Why: the fork knows what the spec session read, ruled out and
  settled with the owner, a cold build only the plan; so a large model can plan and a cheaper one build. On the
  spec's model within an hour the prompt cache is warm and the conversation nearly free; on another model or later
  the first request writes it into the cache anew, once (a few dollars at most, owner's call). Measured: a Sonnet
  build forked from an Opus spec ran several requests without an error, knew a fact the plan did not hold and
  reported its own cost alone. Why not older: the fork works in the spec session's worktrees, on their old base (its
  first note has it fetch and rebase), and leans on a transcript Claude Code cleans up (its default: 30 days); a fork
  that cannot resume fails every start. Measured on SDK 0.3.341 against the API: a query with `resume` = the spec's
  id and `forkSession` reads the whole cached conversation exactly when the request prefix is the same (model, tool
  list, system prompt; one tool less, another role text or another cwd and it is all read again; plan → acceptEdits keeps
  the hit). The cache is keyed by the prefix, not by process or session id. No column of its own: the row has
  `works_in` = `spec_id` and no `parent_id`, no worktrees, no branch; it works in the spec session's directory as a
  started session does (`sharedCwd`), diff, repos, branch and scratch directory are the spec's, no mock copy; its
  turn facts (`files.changed`, `commits.added`, `check.ran`) are read in those worktrees (`host.Spec.shared`; a
  worker's stay with its starter), and a session it starts with no repository named gets the spec session's
  repositories (`childRepos`, by `workplaceID`, two hops below). It is no worker (`isWorker`: works in the session
  that started it): no plan check against the spec's plan mode, not stopped by `stopWorkers`, messaged as any owner's
  session, usage role `standard` (`orchestrator` for an orchestrator fork). An orchestrator fork has role
  `orchestrator`, `composition` = its id, the model and effort of the composition's orchestrator (not the spec
  session's model). It keeps its own role text, subagents and subagent policy at every start (first start, warm and
  cold resume), never the spec session's role text: a cache hit on the spec session's prefix is out of reach for it
  anyway (other role text, other subagents in the Agent tool, `end_session` in the tool set). Its start line still
  carries `forkOf` on the first start only; its first message is the fork note (`forkNote`) plus the owner's text, no
  plan, and the server still sends `spec` with the plan (timeline card, course, `.scratch/spec.md` in the spec
  session's directory, where the `acceptance-reviewer` reads it); the orchestrator role text names the plan as "in
  the owner's first message or, in a session forked from the spec session, the plan approved above; word for word in
  `.scratch/spec.md`". Measured (16 orchestrated builds from a spec, 12.–21.12.2026): cold, an orchestrator starts at
  ~40k context with 0–2 `Explore` calls before its first brief; a fork starts at the size of the spec conversation
  (67–223k, median ~120k): once ~$1.6–3.5 cache write, then ~+80k cache read per orchestrator request. No saving in
  cost; the gain is what the conversation knows (read, ruled out, settled with the owner). `SessionSpec.forkOf` →
  `claude.Session.ForkOf` → start line `forkOf` on the first start only (no `notice {provider_session}` yet); the
  sidecar then passes `resume` = forkOf, `forkSession`, `sessionId` = the fork's own (the SDK takes `sessionId` with
  `resume` only with `forkSession`), later starts resume the fork's own id. flowd's `host started` log line carries
  `workIn`, `forkOf`, `cwdOf`; the host's `sidecar started` line carries `forkOf`, `role` (`spec`, `orchestrator`,
  `chat`, `standard`), `cacheCold`. Same prefix, for a fork that is no orchestrator: the spec session's role text and
  `mock-writer` (`SpecRole`), the worktree note of its worktrees (flowd hands a works-in session the other's in
  `host.Spec.shared`), flow note, deploy tool and rule, the spec session's kept preferences (flowd, at the fork's
  first start, not the profile's); the model only when the build runs on the spec's. Not: `specSession` (the guard),
  mode and cap, the id. The role text only at the first start and at a resume while the fork's own cache can be warm:
  a resume whose last turn ended more than an hour ago (`adapterkit.CacheLife`; `AgentState.cacheCold`, the host's
  clock against its log's last `turn.ended`) reads the whole conversation anew anyway, so it starts with a standard
  session's role (no spec text, no `mock-writer`). The fork's first message, whoever sent it (the owner, a peer, a
  report) and with a spec or none, carries the note that this session is a fork started to build the plan and the
  spec rules no longer hold here (`forkNote`; the host's first turn of a fork), and the spec role text itself says
  such a note takes its rules back, so the rule holds after a compaction too. The owner's first message carries no
  plan to the agent (`forkText`: the note, then the owner's text); the server still sends `spec` with the plan, so
  `message.user` and the timeline's card are as for any build from a spec. Two hops for implementer sessions: a
  worker of an orchestrator fork keeps `works_in` = `parent_id` = the orchestrator; the server (`workplaceOf`:
  `workplaceID`, and one more hop when that session is itself a fork, never further) and flowd (`sharedCwd`: one more
  hop when the other is a fork by its stored spec, `forkOf == workIn`, and the session is its worker; any other chain
  is refused) resolve its directory and worktrees to the spec session's. `publishBranch` publishes a fork's workers
  too. Course: every fork that is no worker gives its course the spec session's worktrees (not only a ship course),
  so review and gate stamps and the merge guard of an orchestrator fork know the repositories; its course is the
  from-spec one (step `spec` done from the start). Cost: the SDK's totals of a forked session continue from the
  transcript's (sdk.d.ts, `total_cost_usd`; not measured), so flowd reads what the spec session had spent from its
  log at the fork's first start (`host.Spec.forkBase`, kept), and the host adds it to the fork's prior cost on every
  start (its model totals until the fork logged its own); the fork's turns report only their own. Archiving: a build
  and its spec are one group ("Session" in "Lifecycles"); archiving the spec takes the fork and the sessions it
  started first, before the spec's directory, and the fork's own archive removes only its own directory. A
  repository's removal counts a live session working in a fork of an archived spec as in use and deletes archived
  ones with it: a fork never works in no directory.
  **Built.** One spec session, one build (owner's rule): a create naming a spec that some session's `spec_id` names
  is `conflict` (field `specId`); a deleted build (a failed create's undo) frees it, and so does a build archived
  while the spec is not (rows from before a build and its spec were archived together: such a spec would stay frozen
  for good). Decided under the
  spec session's lock from the look to the insert, so of two creates at once one makes it. No unique index: rows
  from before may hold several builds of one spec. `Session.builtBy` is the build (the oldest), read with the row
  (`BuiltBy`, a subquery on `sessions_spec`, no column; a list costs no query per row), the one definition the
  freeze, this check and a revision's look read; the create publishes the spec
  session, and the undo of a failed one again. Refused `conflict` ("the spec session is still working") while the
  spec session works (`specBusy`): its host's live status shows a turn, its log leaves a message queued (a host
  stopped mid-turn or started held: frozen, it would wait unseen and run at some later host start; a log that cannot
  be read counts as busy; a sandbox not warm is not looked at), a plan or question of its own waits for the owner's
  answer (its row's status: the answer starts a turn, which the build would refuse or run on the built spec), or a
  send passed the freeze check under its lock and has not had the host's answer yet (`Service.sending`, counted from
  inside the lock): frozen then, that turn would run on a built spec, and a plan it proposed again would clear the
  approval while plan and question replies are refused. The Build station's buttons are off with that sentence while a turn runs or a plan or question waits for the owner. A built spec is frozen: the owner talks to the build session. Refused
  `conflict` ("the spec is built: write to its build session"), under the spec session's lock as the build's create,
  before any host start: `message.send` of any origin (the owner's, a peer's `send_message`, a report), `send_now`,
  `shell.run`, `plan.reply`, `question.reply`, `settings.set` (`Update`'s model, effort, mode; `changeSettings`
  again under the lock,
  a held change too) and an attachment upload. Open: reading, the title, flags, an interrupt, a queued message's removal,
  permission replies (they end what runs), archive. A peer's reply to it counts as delivered, a report
  to it as told, unsent. The create also stops the spec session's host unless a turn of it runs: a cron or wake-up
  the agent scheduled dies with it (the idle stop keeps a host with scheduled work). The owner's build (not a child's)
then sets the spec aside (the Done shelf; marked seen; a pin is cleared, a refusal is logged, the build starts anyway; see
"Session flags"). Its review sessions are reached
  only from a turn of its own. A turn still open on a built spec (one that began before the freeze, a host from
  before the status in its hello) keeps Stop on the read-only bar.
  **Revision.** A change of scope to a built spec is a new spec session (`SessionCreate.revises`, kind spec only,
  else `invalid_request`): it names a spec session of the project, the original or a revision sent, whose build is
  not archived (`conflict` field `revises`: not built, build archived, or the build has a revision neither sent nor
  archived: one at a time, decided under a per-build lock to the insert). Its row's `revision_of` is the build
  (`Session.revisionOf`), `ON DELETE SET NULL`; no build is made from it (`specId` naming one is `conflict`). Its
  first message carries the spec the build works by now (the revision sent last, else `spec_id`'s) as
  `MessageSpec.revision` `base`: the host tells the agent to write the revised spec as a full plan; its course
  counts on from that plan's version. The owner's approval sends the approved plan to the build as a message
  (`MessageSpec.revision` `approved`, origin user, no text, id `revision-<id>-<approved ms>`, so a retry is a
  duplicate): a busy build queues it, a stopped one is started; the host keeps `spec` on it however late and tells
  the agent it replaces the spec it was started from. Queued, it shows as "Revised spec" with its title and version,
  sent now but never removed (the removal is `conflict`: stamped sent, it would be lost). Before the send flowd copies
  the revision's mocks into the build's, a fork's are its spec session's
  (`CopySpecFiles`, `POST /v1/sessions/{id}/spec-files` `{spec}`, as a build's first start, over a file of the same
  name: the revision replaces the spec, but a mock it dropped stays, since a revision without mocks of its own must
  not empty the build's; a `.git` or a link out of the tree left behind is no failure); a copy that fails is logged and the plan goes anyway with `filesNotCopied`, the agent told
  to ask the owner for them. Sent: `revision_sent_at` (`Session.revisionSentAt`), and the
  revision is frozen and set aside as a built spec (its pin cleared). Sent at its turn's end, the row may still say
  working (the host logs `done` right after `turn.ended`): the refused settle stays owed in memory and the mirror's
  next status that allows it tries again, until a try lands, never after (a revision brought back stays; a Flow restart in
  between leaves it in the list). The send waits while the revision works (`specBusy` under its lock, then marked
  freezing in memory so no send to it passes before the stamp; the send to the build goes after that lock, which an
  archive of the group would otherwise wait on in id order): the approval's own turn ends first, a message behind it
  runs first (a plan it proposes again takes the approval back, nothing is sent). Sent from the mirror at the approval
  and at each of the revision's turn ends, else from `RunIdle` while the sandbox is
  warm (a restart, a sandbox away), a revision not sent there backed off as a reply's sender is (5 s doubling to
  5 min, in memory); a revision or build archived is never sent. The build's course shows the revision
  as its spec from then on (`specRef`). A revision not approved yet changes
  nothing: the build goes on by the spec it has. Group: every revision goes with the build's archive; an open
  one's own archive takes only itself (its line under the build has the one action Archive), a sent one's the whole
  group.
- **Owner preferences** (profile: `claudeAttribution`, `agentLanguage`, `agentInstructions`). Flow sends the current ones with every `SessionSpec`
  (`preferences`, read synchronously from the profile, so a session made right after a change gets it; a failed read
  fails a first start, while a session that has run, `last_seq` > 0, goes on without them with a warning, since
  flowd ignores them there and a send or stop must not fail for them); flowd keeps
  the ones of the session's first start in `host.Spec.preferences` (a fork: its spec session's kept ones), as it keeps
  `cwd`, and ignores later ones. Rule:
  **a session keeps the preferences it started with**, through sidecar restarts, host restarts and resumes; a change
  reaches new sessions only (the Settings page says so). Why: they shape the system prompt and settings layer, and the
  SDK records the first request's prompt by default; whether a resumed, recorded session honours a different append is
  the unverified point above, and a prompt changed under a running conversation discards its cache and earlier
  reasoning. A spec without them over an existing log (a session from before) gets the zero value, not the current
  ones. Zero = defaults. What changes for such a session at its next start: its settings layer gains the
  attribution-off key (owner's decision: nobody wants the attribution, so it goes for those sessions too), and with it
  Claude Code's own commit and PR instructions lose the attribution texts. What does not: language and standing
  instructions stay unset, so Flow appends no owner text to its prompt, and the rest of the layer is the same.
  An OpenCode session gets the same text, as it is, as its instruction entry `flow-preferences`, set when the adapter
  first makes or finds the session (one with no preferences gets the entry removed, so a session found again holds
  none of an earlier life's). The key reaches the model as `api/<key>`, so it names no person either. Sessions from
  before the key changed hold the entry under `flow-owner`: the adapter removes that key when it first makes or finds
  the session, and after a failed removal (logged, the turn goes on) again before every later turn. It stops for that
  adapter's life once a removal succeeded (a 404 counts: the entry is gone), the server refused it with another 4xx,
  or three tries failed; the give-up is logged once. Like Claude, an OpenCode session keeps
  the preferences it started with.
  A spec that was read but cannot be used (not JSON, not flowd's, a link, FIFO or hard link at its name, over 1 MiB;
  read without following a link or waiting on a FIFO, it lies in the agent's directory) is
  renamed to `spec.json.unreadable-<time>` beside it, with a warning naming the session, and the start goes on as for
  a lost spec: worktrees from Flow's list, cwd from the log, the defaults (log) or current preferences (none). Not
  refused: `Session` refuses such a spec too and only a start rewrites it, so a refused start would leave a session
  that never runs again. An archive, its check and a session end treat it as no spec. A read that fails (EIO, EMFILE, EACCES) fails the start instead, to
  be retried: it may pass, and setting the spec aside would lose its kept preferences for good.
- **Attribution.** Off unless the owner turns it on: the session's settings layer sets
  `attribution: {"commit": "", "pr": "", "sessionUrl": false}` (Claude Code's attribution texts, which it puts into
  its commit and PR instructions and its own commit path, empty = none; `sessionUrl` the claude.ai session link,
  default on, the `Claude-Session` trailer and PR-body link). The type definitions say `false` is the same as these
  three keys. The object form with all keys, not `false`: measured on
  2.1.332 (read from the bundled binary), a text left unset falls back to
  its default `Co-Authored-By: … <noreply@anthropic.com>`; whether `attribution: false` is normalised to empty texts
  before that path was not traced, and the type definitions say older versions reject a boolean, so the object form. The deprecated `includeCoAuthoredBy` is not set (the object
  wins over it). On: the key is absent and Claude Code's default, or the user settings on the home volume, apply. The flag
  layer outranks user and project settings, so neither user settings nor a repository turns it back on. Whether the
  model writes a trailer on its own when not told to is not verified.
- **System prompt append, three layers kept apart.** (a) Flow's note on the environment (`appendSystemPrompt`, the
  worktree note above; nothing about the agent's behaviour), (b) the owner's preferences (`ownerPrompt`,
  `host.OwnerPrompt`: a `# Preferences` section with the language instruction, then the owner's standing
  instructions, `agentInstructions`, as written; the text holds no word for the person, so nothing in it depends on
  a name being configured), (c) the session role's text (`rolePrompt`, "Session
  role" above; only for a session with a role). Separate fields on the start line; the sidecar joins the non-empty
  ones in that order with a blank line, so the role's text comes after the owner's. None set: the plain preset,
  exactly as before (recorded, no `snapshot: false`). (b) depends only on the kept preferences, so it is the same at
  every start of the session; (a) still changes when a worktree is added; (c) depends on the row's role and on the
  flowd release that holds the wording, so it changes for a resumed session after an upgrade. A changed (a) or (c)
  falls under the provisional note above: that a resumed session already recorded honours the new append is not
  verified.
- **Agent language** (`agentLanguage`: `auto` = no preference, the agent answers in the request's language; `en`,
  `de`, `de-CH`), independent of the UI language and stored in Flow, not in a Claude Code file, so another agent type
  can take it from the same `Preferences`. One carrier: Flow's own instruction in (b), complete on its own: the
  language to answer in ("Answer in …"; `en` plain; `de` keeps umlauts, uses du; `de-CH` also `ss` never the sharp
  s, Swiss Standard German, not dialect), and the scope: everything written in the conversation (answers,
  questions, explanations, plans), the plan file and the presented plan named explicitly (a plan the main agent
  wrote itself reached the owner in English), a subagent's draft translated before presenting; English only for
  briefs and messages to other agents; repository and GitHub content (code, comments, docs, commits, branches, PRs,
  issues, reviews) keeps the repository's language. Claude
  Code's `language` setting is not set (owner's decision): 2.1.332 renders it as a `# Language` instruction, "Always
  respond in X. Use X for all explanations, comments, and communications", which pulls code comments into the
  language and contradicts the scope in the same prompt.
- **Sidecar environment.** Built from an allow-list of the host unit's own environment (PATH, HOME, user, shell,
  locale, TZ, TMPDIR, TERM, and the image's unit defaults GOMODCACHE, GOPATH, GOCACHE,
  GOLANGCI_LINT_CACHE, npm_config_cache, PLAYWRIGHT_BROWSERS_PATH, DISABLE_AUTOUPDATER, OPENCODE_DISABLE_AUTOUPDATE;
  layout values fill in what the unit lacks), Flow's own locations set always (`CLAUDE_CONFIG_DIR`,
  `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `GH_CONFIG_DIR`; `GOFLAGS` = `layout.GoFlags`, SQLite's generated Go out of
  `-race` in every agent run, as ship.yaml does for the gate), `XDG_RUNTIME_DIR` and `DOCKER_HOST` (set by flowd only on a
  rootless image: the agent's Docker socket), the egress proxy's variables (set by flowd only while egress is on,
  "Sandbox egress"), and the one credential variable of the session's mode.
  Nothing else passes: no other credential, no cloud-provider switch, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`,
  `GH_TOKEN` or MCP token. The sidecar spreads this environment into the SDK's `env`, which replaces Claude Code's,
  so it is also what every agent command sees; the host masks that value in the session's events (session secrets,
  see 5).
- **Sidecar supervision.** stdin and stdout each have their own goroutine and an unbounded queue: `Send` never blocks,
  a sidecar flooding stdout while not reading stdin stalls nothing. Draft lines that are not JSON, name no contract
  kind, carry no object `data`, do not decode into their kind's payload, or exceed `event.MaxLine` are dropped and
  journalled by reason and size, never by content. stderr goes to the unit's journal line by line, at most 1 MiB per
  sidecar process, drained beyond that. The sidecar exits or its pipe breaks during a turn: the rest of its output
  is taken (stderr to its end, bounded), then the adapter logs `notice {message_may_not_have_run, messageId}` and ends
  the turn `error` / `adapter_exited` (`interrupted` when an interrupt was pending); the host expires the open
  request, and the next message starts a new sidecar that resumes. The message is never sent again by itself (owner
  decision: it may have started work, and running it twice can repeat commands); the owner re-sends. A message
  steered into the turn and not reported read goes back to the host's queue and runs next: a new sidecar does not
  inherit Claude Code's queue. OpenCode's steered messages live in `opencode serve`'s inbox, which outlives the host: a
  host that goes away takes its held ones back, and the next host's adapter takes back what an earlier one left
  pending before its first post, so the queued copy runs once (`docs/events.md`, steer). Exit between turns: restarted on the next message. Start failure: the turn ends `error` / `adapter`. A sidecar refusing its start
  line is killed. Host stop: `host.shutdown` (the host's own, or an immediate one), stdin closed, 40 s (past the
  sidecar's 30 s interrupt grace, so Claude Code closes in order), SIGTERM, 5 s, SIGKILL to the process group: at
  most 45 s (`claude.StopLimit`) for a sidecar that holds nothing open, below systemd's 90 s stop timeout; a process
  holding its stdout open adds up to 5 s, one holding its stderr open up to 2 × 1 s (`StderrTailWait`).
- **Reattach.** On start flowd lists `flow-session-*`/`flow-term-*` units (`systemctl list-units`), connects to
  each socket, sends `hello` (`hostproto`). A host started from an older release keeps running it (versioned
  release dirs, `layout.Release`; hosts start from the release's own binary, not the symlink) until it stops; its
  `hello` reports its `hostproto` version, no range is checked. A running host is left alone (EnsureSession returns
  it as is); the next start after it stopped runs the new release with resume. flowd's session state names the
  release a running host's unit starts from (its `ExecStart`), so Flow stops an old host once it is quiet ("Session
  idle"): Flow decides, not flowd, since only Flow knows what keeps a host (scheduled work, background tasks).
- **Commands** travel Flow → flowd (`POST /v1/sessions/{id}/commands`) → host socket → (sidecar stdin). Each carries
  an id chosen by the sender (browser `clientId` for messages, deterministic ids for Flow's own: `child-<sid>`,
  `report-<child>-<statusSeq>`, `sent-<child>-<statusSeq>`; flowd's own `gate-<time>-<n>` for a held call's notes; a `child.send`'s
  message and a `child.create`'s first message take the control request's id). The host records the id in the `cmd`
  field of the events it writes and rebuilds its seen-set from the log on start, so a retry after any reconnect is
  acknowledged as `duplicate`, never applied twice. A `child.report` counts as seen only through its `message.user`
  or `message.queued`, not through its `child.reported`: a delivery cut off before its message is retried and runs
  its turn.
- **Claude SDK settings** (sources: [typescript](https://code.claude.com/docs/en/agent-sdk/typescript),
  [sessions](https://code.claude.com/docs/en/agent-sdk/sessions)): streaming input mode (an `AsyncIterable` of
  `SDKUserMessage`) so the process lives across turns and `interrupt()`, `setPermissionMode()`, `setModel()` work
  (documented as streaming-input only); `sessionId` = Flow's session UUID on first start, `resume` = the same id
  afterwards, never both (the SDK refuses the pair without `forkSession`); `pathToClaudeCodeExecutable` = the
  image's CLI; `includePartialMessages: true`; `settingSources: ["user","project","local"]` plus
  `settings` = the session's Flow settings layer inline (the flag-settings layer, above user/project/local, below
  managed; the CLI's `--settings (inline JSON)`): `/etc/flow/claude-settings.json`'s content plus the attribution-off
  object unless the session keeps the attribution (`claude.SettingsLayer`). The path is passed only by a start line without `settings`;
  the sidecar refuses a `settings` layer without `sandbox.enabled: false`, so no start loses the base key. The base
  also holds `crossSessionInbound: "refuse"` and `remoteControlAtStartup: false`, and the env sets
  `CLAUDE_CODE_DISABLE_AGENT_VIEW=1`, `CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=0` and
  `CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1`: Flow is the only channel to a session, and messages,
  sessions, remote control or plugins arriving outside it are invisible to the owner. Sessions run without
  `ListAgents` (`disallowedTools`); the inbox socket is still bound (`$XDG_RUNTIME_DIR/cc-socks/`, shared by all
  sessions), inbound messages are dropped by `refuse`, and `SendMessage` to another session is therefore lost, not
  delivered. Workflows, `/loop`,
  `ScheduleWakeup` and cron stay on deliberately: they run inside the session, and Flow shows them: the sidecar
  turns them into `schedule.updated` snapshots and marks the turn a schedule fired (`turn.started.trigger`), and a
  task row's stop stops that one task (`turn.interrupt {taskId}`). The SDK runs with `perTaskStopAffordance`, so a
  turn's stop spares running workflows. Scheduled prompts are session-only (a durable cron is downgraded): they die
  with the host, which is why scheduled work keeps a host from its idle stop ("Session idle").
  `env` replaces the CLI's environment instead of adding to it, so the sidecar passes its own environment plus
  Flow's variables. `agents` = the role's subagent definitions (description, prompt, model, effort, tools or
  disallowed tools), only for a session with a role; no `maxTurns`: it is a soft stop the main model continues past
  with `SendMessage`, which runs in the background. `hooks.PreToolUse` with matcher `Agent|Task` makes every subagent
  call a foreground one and, for a session with a role, also sets the call's model and effort (`docs/events.md`,
  "Subagents in the foreground"). Never `--bare`.
- **SDK reporting.** `result.total_cost_usd` and `modelUsage` are cumulative over the SDK process; the sidecar
  emits per-turn differences (after a resume from the session's earlier cost, which the host passes as
  `priorCostUsd`), so `turn.ended.costUsd` is one turn's (`docs/events.md`, "Model per turn"). A Bash tool error carries an exit code only through its first line, `Exit code N`.
- **Mode mapping.** Flow has two modes, `plan` and `auto` (the owner's decision). plan→`plan`, auto→`auto`; the SDK's
  `default`, `acceptEdits`, `bypassPermissions` and `dontAsk`
  ([permissions](https://code.claude.com/docs/en/agent-sdk/permissions)) map to no Flow mode: a report of one (init, status, a
  `setPermissionMode` answer) puts Flow's mode back once, a re-assert answered with such a mode again raises the
  notice `mode_unmapped`; a mode Flow has ends the drift. Exception: a spec session's mock-writer window
  (`acceptEdits`, "Session kind") is no drift and never shown. Only the owner changes the mode (the picker, a plan
  approval): "allow always" drops the `setMode` suggestions of a tool request. A host replaying a log takes the
  session row's mode or cap for one outside the enum.
  OpenCode:
  plan→agent `plan` without ask rules (the agent decides) and one deny, `edit` on `*`, which takes `edit` and `write`
  from the plan agent and from its subagents (measured, opencode serve 2.4.2; the shell stays, so plan is not
  read-only for a subagent's shell, `docs/events.md`, "Plan mode"), its plan card from the flow tool `propose_plan`,
  which asks in plan mode and is denied in every other; auto→agent `build` with no ask
  rules of its own, sent on session create and on every change: OpenCode's default policy allows everything, so auto
  is OpenCode's `build` agent as shipped; no classifier, nothing but a secret asks, the sandbox is the boundary.
  Claude's auto keeps its classifier, so the same label asks for risky actions on Claude and never on OpenCode.
  OpenCode's subagent tool is not denied in any mode, plan included: a child session inherits the parent's rules,
  and the adapter carries a subagent's background run in a turn the provider starts (`docs/events.md`,
  "Subagents"). An OpenCode model takes the
  efforts the catalog names for it; Flow drops another effort on create and refuses it on a change. After a model
  change the adapter takes an effort the new model has no variant for back to default and logs it
  (`session.settings`). A model runs at the variant its effort names when Flow knows the model's variants
  (`deepseek/deepseek-flash`: low, high, max), every other model at its provider's default. Default sends no
  variant on any model, so it runs at its provider's default (the owner's decision). `xiaomi-token-plan-sgp/mimo-v2.6-pro` has no variants in OpenCode: no efforts offered, it runs
  at the provider's default (the owner's decision).

### 2. Event log format

- **Decision.** JSON Lines, one `event.Event` per line, file `layout.EventLog` on the sandbox's work volume.
  `seq` from 1, gapless, assigned by the host; positions everywhere (flowd, Flow DB `last_seq`/`seen_seq`, SSE `id`,
  browser) are seqs, never byte offsets. No rotation, no compaction: logs are complete and readable from any
  position. Content events are masked before they are written: the host replaces known secrets and token-shaped
  strings with `[redacted]` (session secrets, see 5), so a log holds what an agent printed minus those. Why: line
  framing is crash-friendly and greppable; seqs survive any re-encoding. Rejected: length-prefixed binary (not
  inspectable), SQLite per session (heavier to tail live, no gain for an append-only stream).
- **Crash safety.** One write per line at the end of the last complete line (no `O_APPEND`: a failed or short
  write is cut back to that offset, so no fragment glues the next line onto itself; if the cut fails too the writer
  closes); exclusive `flock` held by the one writer; on open the writer truncates a torn last line (no `\n`, or an
  unreadable last line) and continues from the last complete seq. An unreadable line with complete lines after it
  is refused (`eventlog.ErrCorrupt`, the host does not start) and nothing is cut: truncating would drop the valid
  events after it, skipping it would break the gapless seqs. `fsync` after each turn's
  `turn.ended` and at most every second while a turn runs; a crash may lose that last second, never corrupt
  earlier lines. A line is at most `event.MaxLine` (1 MiB): tool output is cut to 16 KiB (head and tail).
- **Ephemeral events** (`assistant.text_delta`, `tool.progress`, `live.snapshot`) are never logged and carry no
  seq; they travel only on the host's live subscription, then Flow's SSE. The durable `assistant.text` with the same
  `blockId` replaces the deltas. A late subscriber first gets `live.snapshot` of the open blocks, the agent's own (a subagent's, `parentTool`,
  shows once written). The spec's "logs are
  complete" holds for content: every delta is contained in a durable event that follows it; only token-by-token
  timing is not kept.
- **Reading and following.** Readers seek with a sparse in-memory index (seq → offset every 256 lines, built on
  first read) and follow by polling every 250 ms, woken early by the host's `appended` frames (so a live session's
  events arrive without the poll delay; the poll alone serves a log with no host running). inotify was left out: the
  wake-ups already cover the live case, and polling has no per-platform code. Requests that died with a process are closed in the log: a host that starts and finds an open turn
  writes `permission.resolved` with `expired`, then `turn.ended {lost}`. An open plan or question is not
  closed: it stays open after the lost turn, status `plan`/`question` instead of `failed`, for the owner's answer.

### 3. Flow↔flowd transport

- **Decision.** HTTP/1.1 with JSON bodies, server-sent events for streams (`GET /v1/sessions/{id}/events`,
  `GET /v1/control`), WebSocket only for terminal bytes, a reverse proxy for preview ports. Flow always dials and
  listens for nothing from the sandbox (see "Sandbox network": it can reach Flow's container). Wire names:
  `flowdproto`. Why: SSE gives ordered resumable streams with
  `Last-Event-ID` on the standard library; the same shape as the browser leg. Rejected: gRPC (dependency, codegen,
  no gain at this scale), one WebSocket for everything (reinvents resumption and backpressure).
- **SSE framing** is Flow's own (`internal/ssewire`, both legs): kit/sse frames only `event:` and `data:`, and every
  durable event needs `id: <seq>`. The stream position is the larger of `?after` and `Last-Event-ID`: an EventSource
  that reconnects by itself keeps the `?after` it opened with.
- **Terminal WebSocket** (`internal/terminals/wsterm`, the same on both legs): binary frames are terminal bytes,
  text frames JSON, `{"resize":{"cols","rows"}}` towards the terminal (bounded 500×200 on every leg) and
  `{"exit":{"code"}}` from it as its last frame. Close codes, because a browser cannot read a refused handshake:
  1000 after an exit frame (the shell ended; restart is a new create); 4404 the terminal is gone (closed, never
  made, archived session, sandbox restarted without an exit file); 4409 the sandbox is not running (an attach never
  starts one); anything else (1001, 1011, 1012, a dropped connection) means Flow or flowd went away or could not be
  reached while the terminal may run on: attach again, the ring is replayed. `flowd term` keeps no state in flowd:
  its socket answers `info`, and its exit status waits in `layout.TerminalExitFile` until restart or close. Output
  for a slow client is throttled (the PTY reader waits, up to 4 MiB queued per client); a client that takes nothing
  for 5 s is dropped and re-attaches.
- **Session stop:** `DELETE /v1/sessions/{id}?remove=true` also drops the worktrees (forced, dirty or locked), the
  session directory and its claim (`layout.SessionClaim`): a directory belongs to one session id, and flowd never
  adopts another session's worktrees found there; a claim naming another id leaves everything on disk untouched. It
  can be repeated after a partial run (a worktree or branch already gone counts as removed), and undoes a creation
  that failed halfway: EnsureSession writes the spec before claiming and after every worktree. Branches: on archive
  a session branch is always deleted, commits of its own or not, pushed or not. The session's own branch is
  `flow/<name>` or the one `RenameBranch` renamed it to (the spec's `renamedFrom` is `flow/<name>`); any other branch
  the spec names is kept. Flow's session spec carries `renamedFrom` too, so a spec flowd lost or set aside rebuilds it. The spec is the agent's file, so `renamedFrom` is its word too: a forged one gets flowd to
  delete no more than the agent's own git could (a `flow/` branch not checked out elsewhere). A new session meeting a
  leftover branch of its name resets it to the fresh base when it has no commits of its own, and is refused when it
  has some. Session ids that are no `layout.ValidName` are refused before they become paths.
- **Session end:** `POST /v1/sessions/{id}/end` is a stop for good that keeps every file (`end_session`): terminals
  closed, an open plan or question expired, OpenCode session dropped, processes and containers of the session's own directory
  ended, since they would hold their ports until the owner archives, days later. Worktrees, branch, directory, claim
  and log stay for that archive. What did not end is logged and left to it.
- **Branch rename:** `POST /v1/sessions/{id}/branch` `{from, to}` renames the local branch in each worktree of the
  session whose HEAD is on `from`, when `from` is the session's own, has no upstream and no `origin/<from>` (never
  pushed: a pull request or the owner may use a pushed name); `to` taken (a local branch or `origin/<to>`) goes to `to-2` … `to-9`, then stays; a candidate that is `from` itself is already right and stops it. `git
  branch -m` (never `-M`) under the checkout's lock, the spec written after each, all under the unit's lock. Name,
  claim and directories never change. A running host logs `worktree.added` again with the new branch (its command id
  carries the branch); a stopped one gets it at its next start, which announces every spec worktree whose logged
  branch differs. The answer lists each worktree's branch, renamed or not.
- **host.shutdown** during a turn: the host tells the agent to stop and writes the turn's end as
  `interrupted` itself (with the shutdown's command id), then stops once the command's reply is written. flowd's
  session stop (`DELETE /v1/sessions/{id}`, reason `stop`, or `archive` with remove) sends it before stopping the
  unit (bounded, 5 s), so a stop or archive mid-turn leaves no open turn in the log; the agent's own `turn.ended`
  arrives after that and is dropped, so the cut-off turn's cost stays unreported. The stop needs no spec (one
  missing or tampered with never keeps a host and its credential running); only the remove step reads it. Request
  drafts (permission, question, plan) wait for the owner only when logged inside a turn; otherwise the host answers
  the adapter with a deny at once, so no session waits on a request nobody can see.
- **Session allow list.** "Allow for this session" (`allow_always`) on a request the provider offered no rule for
  (`canAlwaysAllow` false, e.g. a Bash command the SDK has no suggestion for) would otherwise be an allow once that
  the log calls durable. The host keeps its own list instead: the exact request (a command: tool + input with the
  command string as given, only `description` and `timeout` ignored, so another flag is another request; an edit or
  write: tool + the exact path; anything else: tool + the whole input; no prefixes, no patterns; a request the
  sidecar shortened to fit the log line, or without input, is never remembered or matched), logs the owner's
  `allow_always`, tells the agent allow once, and answers a later identical request itself: `permission.requested`,
  then `permission.resolved {allow_always, remembered}`, the agent allowed, the session never waits. In memory only,
  rebuilt from the log on start (the owner's resolutions, not the remembered ones), gone with the session. A rule the
  provider offers stays the provider's (the SDK's session rule, unchanged).
- **Command results** say whether a `message.send` was queued (`CommandResult.queued`, from the host) and whether it
  was handed into the running turn (`steered`): the browser's `MessageAccepted` is that, not the mirrored status.
- **flowd → Flow requests** ride the control stream. They come in on `flowd.sock` (op `control`, one JSON line in,
  one `ControlReply` line out, a connection per call) from `flowd mcp`; flowd checks the caller's token against
  `BACKEND_MCP_TOKEN` in the session's env file (the record survives a flowd restart), queues the request in memory
  under a random id and sends every unanswered one again to each new control stream. Flow decides each in its own
  goroutine (one run per id at a time) and answers with `POST /v1/control/{id}`: the first reply wins, a later one is
  `not_pending`. A caller that leaves, a hold that runs out (120 s; 300 s for `child.create` and for
  `child.end`, which waits for a create under way; 630 s for `child.wait`; 30 s for `chat.tool`; the caller gets
  `busy`) or flowd stopping drops the request; every open control stream gets an SSE
  event `dropped` (`{"id":…}`), and a new stream gets the last 256 drops again, so one dropped while no stream is
  open still reaches Flow. Flow then stops deciding it and sends no reply: a `child.wait` lets its holds go without
  marking anything reported, a `child.create` keeps a session it already began making (it reports as usual), a
  `child.end` finishes an end it already began. Waiting requests take slots of their own (64), apart from the credential
  helper's 32, so they never hold up a `get`. A Flow restart loses nothing while the caller still waits: the next
  stream carries the request again, and a `child.create` sent twice answers the session the first made. A flowd
  restart drops the open requests with their callers' connections: the tool call fails and the agent may call
  again. The kinds: the child-session tools' (`child.*`, see 6) and `run.report` (`{outcome, summary}`, the
  `report_run` tool of a schedule's session; answered with no data, the usual 120 s hold; one sent again after a Flow
  restart stores the same report again), and `chat.tool` (`{tool, args}`, one call of the Flow chat's tools,
  answered with `{text}`, the tool's answer; Flow decides it only for a chat that is running, gives each tool 15 s,
  and it is the one kind decided without a session row: the chat's id names none).
- **Load admission** (`internal/gate`, flowd-local). Two heavy checks at once in the one
  sandbox ran 35-40 % slower, close to the agent's 10 min tool limit, and flipped load-sensitive tests. Before a shell
  command runs, the agent's hook (Claude: the sidecar's PreToolUse; OpenCode: a plugin) asks `flowd.sock` (op
  `admit`) and keeps the connection open while the command runs; its close is the release, learnt from only after a
  `{"done":true}` line (a refused, swept, cut-short or crashed run says nothing of the command). flowd holds the command
  only while it is heavy, another admitted heavy one still runs and the sandbox is under pressure (`cpu.pressure`
  some avg10 of its own cgroup root, which equals the host's view of the container; memory is sampled, not judged:
  `memory.current` counts the page cache), and never within a settle
  time after the last heavy admission; FIFO, in memory. It never fails a call: at the longest wait (10 min), a busy
  pool, an unknown caller (terminal, job) or flowd stopping all admit. A call is cut into its commands (`;`, `&&`,
  `||`, `&`, newlines outside quotes and `$(…)`; a subshell's inside cut too, heredoc bodies dropped): agents append
  their own steps to a check (`… && git add … && git commit -m "$(cat <<'EOF' …)" && git push`), so a whole line
  repeats almost never (10.12.: none of the three overlapping checks was learnt, none held). It is heavy when one of
  its commands is: learnt from the CPU time of the caller's unit from admission to release, per repository and
  normalized command (EWMA, `/var/lib/flow/gate-heavy.json`), or, never measured, a whole-suite check on the list
  (`make check`, `git push` with its hook, `go test …/...`, vitest and `npm test` without a path). A measurement
  overrides the list from a heavy prior, so it takes two light runs (all cached, nothing to push) to turn a listed
  check light. A chain teaches its one heavy command, or as a whole when it has none, nothing when several; a cheap
  chain lowers at a quarter of the weight: the hook does not hear the exit status, a step failing before the check
  ends the chain cheap. Comments and wrappers (`time`, `timeout`, `nice`, `env`) are ignored; a push that deletes or
  dry-runs is no check. Pressure: one check alone peaks at 20-30 % some avg10, two at once average 33-40 % and
  read 31.5 and 34.6 when another came (journal, 10.12.: at 35 it got in); at 30 a second check mostly runs beside
  the first and a third mostly waits, the ranges barely part. Holds (settle or pressure), every heavy admission
  (beside how many, why: alone, below threshold with the pressure read, max wait, pressure unreadable) and learnt
  runs go to the journal by program name, never the arguments: whether the threshold fits shows in the pressure
  calls were let in at. Only a Claude session's own unit is measured, the shared opencode
  unit's CPU time is every OpenCode session's, so OpenCode's runs teach nothing (the list still holds them). A ticket held an hour is dropped unlearnt: a release that never comes (a
  stuck hook, a lost task end) must not count as a running heavy command for good. Identity: the caller's cgroup names a Claude session; in the shared opencode
  unit the request names it. `admit.cancel` from the session's own host ends the waits of the calls it made itself
  (an OpenCode interrupt does not reach the waiting hook), answered `canceled`: interrupted, the command does not
  run, the hook holds nothing. A subagent's call, counted as its root session's, names its own session as `origin`,
  so the root's interrupt leaves its wait alone. A held call shows: flowd sends the session's host `gate.update` (docs/events.md)
  with the call's tool id and place when it holds it and when the place changes (seen on the waiter's poll), and
  `started` with the wait once it is admitted, on a goroutine per call, best effort, the answer never waiting on
  it; the host logs `gate.queued`/`gate.started`, the row reads "Waiting for free capacity (place n)", metering
  records the wait (`check_queue`). One path for both providers and subagents, nothing in the hooks: interim lines on
  the admit connection were rejected, they would need a second path for OpenCode, whose plugin can write no Flow
  event. Claude (`sidecar/src/admit.ts`, socket
  from the start spec's `admitSocket`): the Bash matcher has `timeout: 3600` and the hook gives up itself at 11 min,
  since Claude Code 2.1.337 aborts a hook without a matcher timeout at 600 s and then blocks the call; an interrupt,
  any error or a bad answer lets the call run at once, and it never changes the input. The answer says whether the
  command counts as heavy. A `run_in_background`, heavy or light, keeps its connection until the task's end message
  (no hook fires then; done only when it completed): released at launch, a light background build would void no
  overlap, and a foreground call meanwhile would be learnt heavy from its CPU; a long light one (a dev server) voids
  the unit's learning instead, up to MaxHeld. A call's result without a PostToolUse (another hook denied it) releases
  after 10 s. The key's repository is the main repository of a worktree, taken after a leading `cd`. A call waiting on a permission prompt
  holds no ticket: released before the prompt, admitted again once allowed. A refused or failed call, the turn's end
  (a subagent's calls excepted: a background subagent outlives the turn) and the query's end release what is left. OpenCode (`supervisor/opencode-admit/server.js`, embedded in flowd, written to
  `/etc/flow/opencode-admit/` and loaded by `opencode.json`'s `plugins` with the socket as its option; serve runs it
  in its Bun): `execute.before` of the `shell` tool admits under the call's `sessionID` and gives up at 11 min; a
  subagent's session (OpenCode's own id, no Flow session) is mapped to the root of its parents from `session.created`
  `parentID`, so its calls are held and counted as the Flow session's (one created before the plugin loaded: its own
  id, admitted at once);
  `execute.after` (which also comes for a command its interrupt killed, status `error`) reports done for a completed
  call, closes for any other; a call moved to the background (metadata status `running`), heavy or light, keeps its ticket until
  `shell.exited`. OpenCode 2.4.5 awaits `execute.before` without a timeout and tells it of no interrupt, but its
  event stream does: `session.tool.failed` and the session's `session.execution.*` end a wait and
  close the session's foreground tickets; the host still sends `admit.cancel` after each interrupt of its session.
- **Authentication.** Flow → flowd: bearer token, random (made on the sandbox's first bring-up, not per start),
  pushed with the Incus file API to `/etc/flow/flowd.json` (root 0600) and kept sealed in `sandboxes.flowd_token`.
  Fixed rather than per start because the agent user can read it anyway (below) and a per-start token would need a
  push and a flowd restart on every boot for no gain in isolation. Rotation: clear `sandboxes.flowd_token`; the next
  bring-up makes a new one, flowd refuses the old one, and Flow re-delivers the config. flowd → Flow: there is no separate
  credential; Flow dials the sandbox's fixed address from config, and the NIC has `security.mac_filtering` and
  `security.ipv4_filtering` ([devices_nic](https://linuxcontainers.org/incus/docs/main/reference/devices_nic/)),
  so nothing else on the bridge can answer on it (measured: ARP and source spoofing blocked). The agent user is in
  no docker group: its Docker runs rootless, as itself (see "Ports"), so `/etc/flow/flowd.json` and
  `/run/flow/session-env/*` are unreadable to it, directly and through `docker run -v` (measured). The agent owns
  `work/<proj>`, `.sessions/<name>`, `sessions/<id>` and `cache/<x>` and can swap any of them for a link, and the
  volumes also hold root's own directories (claims), so staying inside the volume is not enough. These operations
  flowd does as root there are anchored: making the session, log and cache directories (and their owner and
  mode), writing, reading, renaming and setting aside the spec file, the attachments, removing the session directory,
  log directory, worktrees, clones and Claude's session state. The parent directory is opened without following a
  symlink in any component (Linux: `openat2` with `RESOLVE_NO_SYMLINKS|RESOLVE_BENEATH`), the last name is handled
  through that descriptor; a link, or a file where a directory belongs, is refused. A read or removal that meets one
  treats the path as absent (archive, archive check, log drop, the busy poll), and the log drop removes the planted
  link or file itself; a session start fails on it. The agent-written event log is read the same way, a regular file
  with no second name, and a start whose log is refused fails before its host unit starts; the janitor opens a
  volume's mountpoint (reported by the agent's daemon, in the agent's home) likewise and counts a link there as in
  use. The diff's temporary index beside a worktree's git directory is removed as the agent, not as root. The config
  sync's memory file and skills link (`claude/CLAUDE.md`, `claude/skills`) are anchored as well: the parent below the
  home volume, the memory a new file renamed over the name inside it, the link created in it in one step. The cgroup
  patterns that tell a Flow unit match only units directly in `/system.slice/`; Docker's
  daemon only at its system unit or the agent's user unit, its containers in a chain of slices below the root or the
  agent's user manager, so a user unit named `flow-session-<id>.service` is no session. Each refusal has a test that
  plants the link or file. Still no boundary: every session's processes run as the same uid 65532, so one session's agent can read
  another's files and process environment (`/proc/<pid>/environ`: its MCP token, its credentials); `flowd.sock` is
  0666 with no peer check beyond the pid for the notice, so every process in the sandbox, containers that mount it
  included, gets the GitHub token (by design: the agent is meant to push); flowd dials agent-created sockets by path
  (session host, terminals) and attributes ports from what the agent's Docker daemon reports, so an agent can
  misattribute its own containers' ports or hide containers from the janitor, without gaining a credential;
  flowd.service runs as full root without unit hardening. The hard boundary towards the host is the sandbox
  (unprivileged Incus container). Flow treats everything from the sandbox as untrusted and authorizes by the
  sandbox connection a request arrived on, never by ids inside it; rules between sessions (child tools) are a
  convenience, not a boundary (6).
- **Versioning.** `Flow-Protocol` header both ways; `Hello` reports `[minProtocol, protocol]`; outside Flow's range
  → `ErrProtocol` → Flow redeploys flowd. Within a version: additive only.
- **Delivery and update of flowd** without a long exec: push `/opt/flow/releases/<release>/flowd.new`, the sidecar
  bundle as one gzip'd tar `<release>/sidecar.tar.gz` (`layout.SidecarArchive`), `/etc/flow/flowd.json` (root 0600)
  and `/etc/systemd/system/flowd.service` with the Incus file API (`POST /1.0/instances/{name}/files`, headers
  `X-Incus-uid/gid/mode/type/write`, [rest-api.yaml](https://github.com/lxc/incus/blob/main/doc/rest-api.yaml)),
  then one bounded exec (≤ 15 s): `ln -sfn` the release to `/opt/flow/bin`, `systemctl daemon-reload`,
  `systemctl restart flowd`. flowd unpacks the tar at its start, before it answers, into a temporary directory
  renamed to `<release>/sidecar/` (relative symlinks inside the bundle only, nothing else but files and
  directories), and drops a tar pushed into a release that has its bundle. Why a tar: the bundle (`package.json`,
  `dist/`, production `node_modules`) is 66 MB in 8,771 files, one file API request each plus their directories;
  as one 8.8 MB request it is complete or absent. Measured in the lab: packing 0.25 s once per Flow process,
  unpacking 0.18 s, the whole delivery (push, exec, flowd restart, unpack, `Hello`) 0.36 to 0.46 s. Releases are
  never overwritten: running hosts and terminals keep their binary and bundle. The binary is moved into place only
  when the release does not exist (Incus refuses to write onto a running executable: measured 500 "text file
  busy"). The release name is the version plus a hash of the flowd binary and the bundle (`Hello.release`): a
  rebuild reporting the same version (an unstamped `dev-<commit>-dirty`) is another release and is delivered,
  the same build after a Flow restart is not (the tar is packed byte-identically). Skipped when `Hello.release`
  matches; after a sandbox start Flow first waits for an already delivered flowd to answer instead of delivering
  again. A sealed flowd token that no longer opens (a new `BACKEND_SEAL_KEY`) is made again and delivered.

### 4. Sandbox layout

`layout` is the code; the rules:

| Where | What | Why |
|---|---|---|
| work volume `/srv/flow-work/work/<project-dir>/<repo>` | main checkouts | one per project and repository; source of worktrees only; survives a rebuild |
| work volume `/srv/flow-work/work/<project-dir>/.sessions/<name>/<repo>` | worktrees; agent cwd = the one worktree, or the session dir with several or none; an implementer session's `<name>` is empty, its cwd is its orchestrator's | spec; "Agent working directory"; unpushed work survives a rebuild |
| work volume `/srv/flow-work/sessions/<id>/events.jsonl` | logs | outside work trees: no git noise, survives worktree removal and a rebuild |
| work volume `/srv/flow-work/sessions/<id>/spec.json`, `/srv/flow-work/session-dirs/<project-dir>/<name>` | host spec; which session id owns a session directory | the log is served with no host running; no session adopts another's worktrees; a session resumes after a rebuild |
| work volume `/srv/flow-work/sessions/<id>/attachments/<att>`, `attachments/.pending/<att>` | a session's attachments, an image or a PDF (agent 0640 in agent 0750) | beside the log they belong to; kept on archive like it, removed with it (`DELETE /v1/sessions/{id}/log`) |
| work volume `/srv/flow-work/work/<project-dir>/.history/<yyyy-mm-dd>-<slug>-<id>.md` | an archived session's thread as text (agent 0640 in agent 0750), written by the log drop just before the log goes: head with title, project, branch, recap; then messages, the agent's texts, plans, questions and answers; no tool output, thinking or subagent text; over 1 MiB the middle is left out | provider-neutral, so Claude and OpenCode agents of the project grep it alike (the flow note names it); no search tool whose description would cost on every request; goes with the project directory |
| root fs `/var/lib/flow/jobs/<id>.{log,json}` (root 0700) | setup scripts' logs and results | the result is the marker that a script ran; root's, so no planted link is followed |
| root fs `/var/lib/flow/janitor/docker.json` (root 0600 in root 0700) | per named Docker volume since when no container references it and the live session directory a referencing container belonged to; per network since when no container is attached | Docker keeps no last use of either; on the root filesystem like Docker's objects, so a rebuild loses both together |
| root fs `/opt/flow/releases/<v>/`, `/etc/flow/` | flowd, sidecar, config, Claude settings layer | versioned, root-owned |
| home volume `/srv/flow-home/` | `claude/` (`CLAUDE_CONFIG_DIR`), `config/` + `data/` (XDG for OpenCode), `agent-config/` (config sync), `cache/{go-mod,go-build,golangci-lint,npm}` | one volume, kept apart from the root filesystem so it outlives a rebuild; the build and lint caches live there so a gate in a rebuilt sandbox starts warm (measured: a per-container GOCACHE left every new sandbox compiling ship, the project and the lint analysis cold), both are safe for concurrent use and Go trims unused build-cache entries itself |
| image `/opt/ms-playwright` | Playwright's browsers | the volume is not mounted when the image is built |
| tmpfs `/run/flow/` | sockets, `credentials/` (gh hosts.yml, provider env), `session-env/<id>.env` (root 0700: each host unit's EnvironmentFile), `secrets/<id>/<name>` and `secrets/<id>/.pending/<key>` (agent 0600 in agent 0700 directories, root 0711 above: a session's secrets and the values staged for its open secret requests, see 5), `projects.json` (the project list for `list_projects`), `preview.json` (root 0644: scheme, domain, port of preview addresses for `preview`; absent while previews are off, see 6), `preview-log/<id>.json` (root 0644 in root 0711: a session's preview request log for `preview`'s `requests`, see 6) | gone at reboot, never on disk |

- **Attachments.** `PUT /v1/sessions/{id}/attachments/{att}` stores an attachment: an image (PNG, JPEG, GIF or WebP)
  or a PDF (`%PDF-`), by its bytes only — `flowdproto.AttachmentType`, a claimed type or extension is never trusted
  (browser, server, flowd and the sidecar each check). At most 3.7 MB an image (`MaxAttachment`, which base64 keeps
  under the model API's 5 MB per image), 15 MB a PDF (`MaxAttachmentPDF` = 15_000_000); server and flowd buffer up to
  15 MB per upload before its type is known. It lands as pending; a `message.send` naming its id commits it (rename to
  `attachments/<att>`) before the command reaches the host, and one naming an id never uploaded is refused, so the
  host and the log only ever see committed ones. A committed attachment is never replaced: a later put of its id keeps the
  bytes. A message takes at most 10, 20 MiB together (the files' real sizes, checked before anything moves). Pending
  ones older than 24 h go on the next put and on every stop; an archive drops `.pending` whole, and a session holds at
  most 40 pending ones (a re-put of one is fine). Events carry only references (id, name,
  type, size); `GET .../attachments/{att}` serves the committed bytes with no host running, an archived session's
  too, since an archive keeps `attachments/` with `events.jsonl` and `spec.json`, so a PDF stays downloadable there
  with no host; `DELETE /v1/sessions/{id}/log`
  removes them together later. flowd writes there through an
  `os.Root` and never follows a link the agent planted. The server's `uploadAttachment` checks the bytes itself
  (too large, empty or neither an image nor a PDF: `invalid_request`) and starts a stopped sandbox, as a message does;
  `readAttachment` reads like the log (never starts one: `sandbox_unavailable`), detects the type again (bytes from
  the sandbox are untrusted: neither an image nor a PDF is `not_found`) and serves them `nosniff`, sandboxed by CSP,
  cached immutable: an image inline as before, a PDF as `application/pdf` with `Content-Disposition: attachment`, so
  it is never rendered in Flow's origin. The browser may re-encode or scale an image; a PDF goes through unchanged.
  A first message at session create takes no attachments: the UI uploads and sends them after the create. To OpenCode
  the file goes with the prompt as it does for an image (`promptFiles`, a `file:` URI plus the name; the server
  detects `application/pdf` from the bytes although the stored file has no extension); what the model then gets is
  OpenCode's and the chosen model's business. Measured (OpenCode 2.6.5): for a model without PDF input the server does
  not fail and puts no error or warning in the event stream; it tells the model
  `Cannot read "<name>" (this model does not support pdf input)` together with the file's path, and the agent may then
  read the file with its tools (it did: `pdftotext`, `pdfimages`), so such a model does not answer as if no PDF were
  there, but the PDF is then not inline. Flow extracts no text as a substitute and does not block the attachment per
  model. A PDF-capable OpenCode model could not be measured (the free tier's quota answered 429). Measured with the
  Claude Agent SDK 0.3.353: a 14.7 MB PDF carries in one turn, a second 14.85 MB one in a follow-up message of the
  same session too, and later turns still ran with the content known. Limits by design: base64 turns 15 MB into about
  20 MB and the model API takes about 32 MB per request, so a large PDF can still fail a turn with the model's error,
  which the owner sees in the timeline; the model API refuses very long PDFs (around 100 pages, more for some models)
  and Flow counts no pages; after a compaction the agent knows only the summary, so the owner attaches the PDF again
  for the exact wording (Flow does not replay it and names the agent no file path); a build session started from a
  spec gets the plan, not the spec session's PDF; a message with an attachment cannot steer into a running turn (as
  with images, it waits).
- **Project namespace.** Every project's checkouts, worktrees and directory claims sit below its `<project-dir>`:
  session names are unique only per project, and the repository directory drops the owner (`owner1/foo` and
  `owner2/foo` are both `foo`). Within one project a second repository of the same name is refused when it is
  added (as today). The same repository in two projects is two checkouts (accepted). `<project-dir>` is
  the stored, immutable column `projects.dir`, set at creation as `<slug of name>-<6 hex of the project id>`: unique
  by construction, never changed by a rename, never reused.
- Agent user `flow`, uid/gid 65532 (not 1000, the host's first user).
- **Home volume** `BACKEND_HOME_VOLUME` (default `flow-home`, pool `BACKEND_INCUS_POOL`): made by Flow when missing,
  attached at every bring-up (an older sandbox gets it then, also while running). Not `security.shifted`: the
  lab's dir pool refuses the idmapped mount ("Required idmapping abilities not available", measured). Instead
  the sandbox uses Incus' shared idmap (never `security.idmap.isolated`), so Incus maps the volume (its
  `volatile.idmap.last`) the same for every instance on it, a rebuilt or migrated sandbox included: files carry
  host uid 1000000 + 65532 and are 65532 in every such instance (measured: a file written in one sandbox is the
  agent's in another). An isolated idmap would break this. A new volume's root is root 0711; flowd makes the
  agent-owned tree (`layout.HomeDirs`) at its start and on every `PUT /v1/env`, never by running go or npm as root.
- Home `/home/flow` stays on the root filesystem; the home volume is mounted beside it and reached through
  environment variables, so no project's tree or log lands on the home volume.
- **Work volume** `BACKEND_WORK_VOLUME` (default `flow-work`, same pool), mounted at `/srv/flow-work`, made and
  attached like the home volume (same shared idmap). It holds every project's checkouts and worktrees, the session
  logs and specs and the directory claims: everything a session needs to resume. Why: the harness binaries (Claude
  CLI, OpenCode) live in the image (`deploy/image/provision.sh`, `versions.sh`), so every harness bump is a
  rebuild; with one sandbox, worktrees on the root filesystem would make each rebuild the archive of every session
  of every project. What stays on the root filesystem is lost on a rebuild: setup job results, flowd releases, the
  sandbox's Docker data (`/home/flow/.local/share/docker`: images, containers, volumes).
- `CLAUDE_CONFIG_DIR` relocates "all settings, session history, and plugins"
  ([env-vars](https://code.claude.com/docs/en/env-vars)); `.claude.json` moves with it (measured: Claude Code
  2.1.332 started by the sidecar wrote `.claude.json`, `projects/` and `backups/` below `CLAUDE_CONFIG_DIR`).
- Claude transcripts, logins and hooks of every project share the one volume and the one sandbox: projects are not
  isolated from each other's agent history. Decided, not a gap: isolation between projects is no goal (see the
  decision under "Components").
- Flow settings layer `/etc/flow/claude-settings.json`: `{"sandbox": {"enabled": false}, "crossSessionInbound":
  "refuse", "remoteControlAtStartup": false}` (`claude.BaseSettings`; Flow is the only channel to a session, so
  messages from other sessions are refused and Remote Control never starts) and nothing that changes per session (stable tool lists keep the prompt cache). A session's start sends it inline
  with the attribution-off object added unless its kept preferences keep the attribution (fixed for the session, so
  still stable per session; the language is in the owner text, not here). flowd writes it at its start, root 0644, and keeps
  `/etc/flow` 0755 (a minimal image ships it 0700), while it makes `flowd.json` root 0600 whatever it arrived with. Passed as the SDK's `settings` option, which
  outranks user and project files but not managed settings
  ([settings](https://code.claude.com/docs/en/settings)). The env adds `DISABLE_AUTOUPDATER=1`,
  `CLAUDE_CODE_DISABLE_AGENT_VIEW=1`, `CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=0`,
  `CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1` (no background sessions, agent teams or plugins outside
  Flow's view; workflows, `/loop`, `ScheduleWakeup` and cron stay on, shown in the timeline) and
  `CLAUDE_AGENT_SDK_CLIENT_APP=flow/<version>` and `CLAUDE_CODE_ENTRYPOINT=sdk-ts` (not documented in
  [env-vars](https://code.claude.com/docs/en/env-vars)). Set explicitly so a value inherited from the launching
  process (e.g. `claude-desktop`) never applies; `sdk-ts` and not a Flow name because with an unknown entrypoint
  (measured with `flow`, Claude Code 2.1.336, 2026-12-06) an API key on the subscriber-included credits fails every
  turn with `billing_error` "Credit balance is too low", while `sdk-ts` runs.

### 5. Credentials, one place in flowd

- **Decision.** Flow pushes the whole set with `PUT /v1/env` (`flowdproto.Env`, monotonic revision); flowd's
  credentials component is the only code that writes credentials anywhere in a sandbox. Nothing that rotates is
  ever a process environment variable:
  - git: flowd writes `/etc/gitconfig` at its start with `git config --file` (other entries stay):
    `credential.https://github.com.helper = /opt/flow/bin/flowd git-credential` (an absolute path: git runs it as
    written and appends `get`/`store`/`erase`), `push.default=current`, `push.autoSetupRemote=true`. System-wide,
    so session units, terminals, setup scripts (private submodules, Go modules fetched over git) and flowd's own
    clones all use it. The helper asks flowd over `flowd.sock` (0666 in root's 0711 `/run/flow`; its other
    requests are `flowd mcp`'s control (3) and the hooks' admits; no part of the bearer API) on every `get` and stores nothing;
    username = the login, password = the token, `password_expiry_utc` set. A token with under a minute left is not handed out: the helper waits up to
    10 s for the push of the renewed one. Without a token it writes the reason to stderr and answers nothing, so
    git fails with its own error; public clones never ask. The URL form `x-access-token:<token>@` is never used (it
    would put the token into process arguments and `.git/config`). Go's private modules over https need only
    this, plus `GOPRIVATE`/`GONOSUMDB` naming them (environment, not git config: set per repository, e.g. in
    `.flow/setup.sh` or the repository's own config; Flow sets none).
  - push: session branches are made with `--no-track` (no upstream), so a bare `git push` publishes the branch
    under its own name and sets the upstream (`push.default=current` also keeps a branch that tracks the default
    branch from pushing to it). flowd's one push of its own: a repository without a single ref (just created on
    GitHub) gets an empty `Initial commit` on its default branch before the clone, authored with the profile's
    identity (none → the checkout fails, no stand-in author); otherwise nothing could be cut from the default branch,
    and the first session branch pushed would become the repository's default on GitHub.
  - gh: `GH_CONFIG_DIR=/run/flow/credentials/gh` (root 0755); flowd rewrites `hosts.yml` (root 0644; temp file +
    rename) on every newer push: `github.com: {users: {<login>: {oauth_token}}, oauth_token, user, git_protocol:
    https}`, the layout gh itself writes since multiple accounts, plus `config.yml` `version: "1"`. Removed when
    the set carries no token. gh reads the token from `hosts.<host>.oauth_token` when no `GH_TOKEN`/`GITHUB_TOKEN`
    is set ([go-gh auth](https://github.com/cli/go-gh/blob/trunk/pkg/auth/auth.go)), and every run is a new
    process that reads the file. Not `GH_TOKEN`: frozen at process start, stale after 8 hours. The spec still
    names `GH_TOKEN`; this follows the coordinator's later instruction.
  - git identity: `user.name`/`user.email` from the profile in `/etc/gitconfig` (both or neither), rewritten with
    `git config --file` (values as arguments) on every newer push, so running sessions follow a change at once; a
    push without an identity removes both. Serialized, from the set held at the time; a write that failed is owed
    and retried at the next push, same revision or not. Not `GIT_AUTHOR_*`/`GIT_COMMITTER_*` in the unit
    environment: agents check `git config user.email`, which ignores those variables, saw nothing and made up an
    identity, and a unit's environment reached only units started afterwards. Nothing in Flow sets those variables
    any more, and the host no longer passes them on (a stale one would override the live config). The system config
    is git's lowest level, and agents that found no identity wrote one with `git config --global`: so each push
    that carries an identity also removes `user.name`/`user.email` (only those keys, as the agent user) from the
    agent's global files `/home/flow/.gitconfig` and `$XDG_CONFIG_HOME/git/config`, which would outrank it; a push
    without one leaves them alone. A repository's own `user.*` (`.git/config`) still wins over it, git's precedence.
  - project list (no credential, same set): `Env.Projects`, every project with its repositories, none marked
    `current` (`flowd mcp` marks the caller's project from the project id in the session's environment); flowd rewrites `/run/flow/projects.json` (root 0644, temp file + rename) on every push that
    carries a list, an empty one included (no project left: the file then lists none). A push without one (the
    projects table unreadable, logged) leaves the file as it is: the list never fails a push, credentials and
    bring-ups do not depend on it. A failed write is retried at the next push, same revision or not. A project created, changed or deleted pushes the set to the warm sandbox only when the list
    (names, repositories) changed: a colour or default model pushes nothing. Read by `list_projects` (see 6).
- **Claude, per session** (owner decision): `claudeAuth` on the session (DB, API, `SessionSpec`, `session.started`),
  default `subscription_token`. flowd sets exactly one: `CLAUDE_CODE_OAUTH_TOKEN` (the one-year token from
  `claude setup-token`) for `subscription_token`, nothing for `subscription_login` (CLI login on the home volume),
  `ANTHROPIC_API_KEY` for `api_key`. Delivery: flowd keeps the last `PUT /v1/env` in memory (a restart reports
  revision 0) and starts no host or terminal unit before the first push: it answers `busy`, Flow forgets its
  connection, and the bring-up that follows pushes the set (a unit can never start without its credential). At
  every host start flowd writes the unit's `EnvironmentFile`
  (`layout.SessionEnvFile`, tmpfs, root 0600; never `spec.json`, which is on disk) with that one variable, a
  fresh `BACKEND_MCP_TOKEN` and the headers of the session's central MCP servers (`BACKEND_MCP_HEADERS`, see 6); a
  stop removes it. The host passes on only the variable of the session's
  mode ("Sidecar environment"). Documented precedence, highest first: cloud-provider variables,
  `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_API_KEY`, `apiKeyHelper`, `CLAUDE_CODE_OAUTH_TOKEN`, profile credentials,
  `/login` credentials ([authentication](https://code.claude.com/docs/en/authentication),
  [env-vars](https://code.claude.com/docs/en/env-vars)). So flowd also removes the cloud-provider variables and
  `ANTHROPIC_AUTH_TOKEN` from host environments. An `apiKeyHelper` in the user settings on the home volume would win
  over a subscription token; the config sync links `CLAUDE.md` and the skills directory, never writes settings, so
  only the owner puts one there. Neither secret rotates; a replaced one reaches a session at
  its next host start.
- OpenCode provider keys: the keys are Flow's switch for the sandbox's `opencode serve` unit (transient,
  `flow-opencode.service`): flowd starts it while `providers.env` holds one and stops it without. Both files are
  written at every environment push; `opencode.env` beside the keys holds the unit's HTTP password (flowd's own, made
  once per boot); the commands OpenCode runs commit as the identity in `/etc/gitconfig`, like every git. An OpenCode session's host gets that
  password as `OPENCODE_PASSWORD` in its session environment file, read from `opencode.env` — or, when the unit never
  ran in this boot, made there by flowd at that host start, since the password depends on no provider key. A restart
  or a stop waits for the running OpenCode turns, for at most 10 minutes; an owed one is a marker file beside the
  two, so a restarted flowd carries it out instead of losing it. The unit runs with
  `OPENCODE_CONFIG=/etc/flow/opencode.json`, which flowd writes at its start (root 0644): `{"share": "disabled",
  "autoupdate": false}` plus the load admission's plugin (`/etc/flow/opencode-admit`, written beside it), merged over
  the owner's global config. `skills` names `/srv/flow-home/claude/skills`, the same place as Claude Code's user
  skills (the config sync's link or the owner's own directory there), so an unlink removes them from both agents; a
  running `opencode serve` picks up a link written or removed later without a restart (measured, 2.5.1). A public
  share link would publish the session's code
  on OpenCode's service, outside Flow and the owner's view; the CLI is the image's, never updated in place. It also
  prices the Xiaomi token plan's models, every region, at the pay-as-you-go API price (models.dev lists them at 0):
  Flow always shows API cost, whatever plan or region a key is on. serve reads the config and the plugin only at its
  start and the unit outlives flowd: a flowd start that finds either changed owes the unit a restart.
- **Session secrets**: a value the owner typed for one secret request of one session. The server trims white space
  (Unicode White_Space and U+FEFF) off both ends and keeps the rest as typed; a value still holding a line break then
  ends in one `\n` (OpenSSH 10.5 refuses a private key file without its final newline). Its body bound applies
  before the trim: a body padded past it is refused although the trimmed value would fit.
  `PUT /v1/sessions/{id}/secrets/{key}` (raw body, `application/octet-stream`, never JSON, at most `flowdproto.MaxSecret`,
  64 KiB; 413 beyond) stages it at `layout.SecretPendingFile` (`/run/flow/secrets/<id>/.pending/<key>`, tmpfs, agent
  0600, temp file + rename, every step through an `os.Root` on the session's directory: below it everything is the
  agent's); `key` is `layout.SecretKey(requestId)`, hex of a sha256 prefix, since a provider's request id need not be
  a valid name. `DELETE` on the same route removes the staged value, a missing one is no error. flowd never writes
  the secret itself: the session's host renames the staged file to `layout.SecretFile`
  (`/run/flow/secrets/<id>/<name>`, the request's `input.name`) when it accepts the server's `permission.reply`
  `allow_once` with `provided`, replacing an earlier secret of that name only then, and removes it when the request
  ends any other way (deny, expiry, interrupt, a newer request). The host runs as the agent user, whose directories
  these are. Every session stop (stop or archive) removes the session's directory. No log line, error text or event
  of Flow's own path carries the value; refusals name the length. Every session of a sandbox runs as the same user:
  this keeps a value off disk and out of logs, it does not separate sessions from each other.
  An agent can still print a value by mistake (`env`, `cat` of the secret's file), so the host masks content events
  before it appends them to `events.jsonl` or sends them as a live frame or live snapshot: secrets in their JSON
  strings become `[redacted]` (`internal/redact`). By exact value it knows the session's secrets (read once at their
  final place after it moved a staged value in, and from the session's secrets directory when it starts; a replaced
  value stays known until the host ends) and the credentials in its own environment (`CLAUDE_CODE_OAUTH_TOKEN` or
  `ANTHROPIC_API_KEY`, `OPENCODE_PASSWORD`, `BACKEND_MCP_TOKEN`, every value of `BACKEND_MCP_HEADERS`, sensitive or
  not, as the variable does not say, and its token after an auth scheme). Values under 10 bytes are not masked. Besides the
  whole value the host masks the key-material lines of a multi-line value (lines of 20+ base64-like characters with
  letters and digits, a PEM body); other lines of such a value (a config file given as one secret) are masked only
  when the value is printed whole. By shape, as the host does not hold them: GitHub tokens (`ghp_`, `gho_`, `ghu_`,
  `ghs_`, `ghr_` plus 36+ letters and digits; `github_pat_` plus 60+), `sk-` keys whose body has a run of 20+ letters
  and digits (this covers `sk-ant-` keys), Flow's API tokens; masked wherever they stand, also right after other
  text. Identifiers that merely start with such a prefix stay. Not bearer headers or URL userinfo (those only the log
  readers' redaction covers). Object keys and id fields (`id`, `…Id`, `…Ids`: request, tool, block, question and
  option ids) are never rewritten, so replies keep matching their requests. Masked kinds:
  `assistant.text`, `assistant.thinking`, `assistant.text_delta`, `tool.started`, `tool.finished`,
  `provider.passthrough`, `notice`, `permission.requested`, `permission.resolved`, `question.asked`,
  `question.resolved`, `plan.proposed`, `plan.resolved`, the todo and schedule events,
  `child.started`, `child.reported`, `live.snapshot`, `mcp.status` (a server's error may echo its headers). The
  owner's messages stay as written (`message.user`, `message.queued`: the host rebuilds its queue from the log and
  delivers queued messages from it), as do settings, worktree and status events; a message of origin
  `parent_session` (the `create_session` prompt included), `peer_session` or `handoff` the host masks with the
  receiving session's known secrets and token shapes when its `message.send` arrives, before it is logged as
  `message.queued` or `message.user` and before the agent gets it. Assistant text deltas are masked as a stream per block: text that may still become a known value or a token
  is held back until it is decided (at most 512 bytes), so the live frames and the live snapshot never carry a split
  secret; the snapshot holds the text shown so far. It guards against mistakes, not against an agent that splits or
  encodes a value on purpose. Limits: a known value longer than 512 bytes that arrives in pieces (only its
  key-material lines are still caught); a value cut by the 16 KiB head/tail cut leaves a fragment; logs written
  before this are not rewritten; the provider's own transcript, OpenCode's database, the SDK recording and the shell
  context handed to the agent are not masked; a host started before the update masks only after its next start.
  OpenCode provider keys live in `opencode serve`'s environment, not the host's: only the token shapes catch them, a
  key of another format printed by an agent stays visible. A session stop removes the session's secrets directory,
  so a host started afterwards no longer knows those values (nor one replaced before the stop): a copy the agent
  wrote elsewhere, against the tool's rules, then prints unmasked. An allow-always remembered from a masked
  `permission.requested` no longer matches after a host restart, so the owner is asked again. Redaction for API-token
  readers of the log (`internal/redact`, `String`) stays as it was and still covers old logs.
- **GitHub App, Flow side** (`internal/github`, sources:
  [user tokens](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app),
  [refresh](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens)).
  `BACKEND_GITHUB_CLIENT_ID` only: the device flow and the refresh need no client secret ("required unless the
  user access token was generated using the device flow"); unset → `GitHubConnection.available=false`, GitHub
  routes `not_implemented`, anonymous default-branch lookups. Device flow: one code at a time (a start while one
  is out returns it), the device code stays in Flow, GitHub is polled at most at its interval (+5 s per
  `slow_down`), a browser poll in between is answered `pending` from memory; `access_denied` → `disconnected`,
  `expired_token` → `expired`, other OAuth errors end the code with `upstream`, network failures keep it. A
  confirmed code keeps its tokens with the flow until `GET /user` and the connect succeeded (a failed `/user`
  answers `pending`, the next poll reads it again; the code's expiry no longer drops them), for at most 10 minutes
  from the confirmation; a 4xx from `/user` (429 aside) ends it at once with `upstream`. A poll while Flow holds
  no code answers the connection as it stands with `noCode` (a Flow restart, another tab's poll, a lost answer, a
  page shown again: never read as a denial, the UI says start again); an error answer carrying an API code means
  the code is over, the UI stops polling; a 5xx without one (a proxy's page) is a lost answer, polled again. The start answers the seconds left
  as well: the UI counts its deadline from them with its own clock (clocks differ), the poll's `expired` decides.
  The connection is one `credentials` row (kind `github`): login, expiries, sealed `{accessToken, refreshToken,
  expiries, accountId}`. One mutex holds every load, renewal, connect and disconnect, released only during a
  renewal's call to GitHub, which is marked single-flight: a refresh rotates the refresh token and kills the old
  access token ("Once you use a refresh token, that refresh token and the old user access token will no longer
  work"), so two renewals must never run. Callers wait for a renewal under way (it kills their token), except
  after a failed one: then they get the kept token at once, only the loop retries (each tick; others after a
  tick), so a hanging token endpoint stalls a caller at most once. A renewal's answer is dropped when a disconnect
  or connect came in meanwhile. Disconnect takes the device flow's lock first (the poll's order), so a poll
  reading the account finishes its connect and the disconnect then removes it. Renewal 15 minutes before the 8-hour
  token ends (once per token's life; every renewal cuts off the old token until the push lands), from a one-minute
  loop and from any use; never at Flow's start while the stored token is valid; not under the caller's context
  (a cut request must not lose the only valid refresh token). The new pair is stored before the access token is
  handed out; a failed write keeps it in memory and is retried, GitHub is never asked again with the burned one
  (a lost connection's failed write too, before anything else: a restart must not send the refused token again).
  Each renewal pushes the set to the warm sandbox at once (`credentials.Service.Changed`): push-driven because flowd
  cannot dial Flow. Network errors, 5xx and 429 (whatever their body) and answers without an OAuth error are
  transient (the token is handed out while valid, then `expired`). Only a known refusal drops the tokens:
  `bad_refresh_token` (GitHub's answer for a used, expired or revoked refresh token; GitHub's docs enumerate no
  refresh error codes, it is observed, community discussion 24745) or RFC 6749's `invalid_grant`; or the refresh
  token past its six months, checked locally. That keeps the row's login: `GitHubConnection.state=expired`
  ("connect again"), the set carries `disconnected`, and it is never retried. `incorrect_client_credentials` is
  Flow's configuration and keeps the authorization; any other code is logged and kept, GitHub asked again after
  5 minutes, never a discard. A crash between GitHub's answer and the write leaves the burned token stored: the
  next renewal gets that refusal and reports it the same way. Disconnect deletes the stored row by kind (not by
  the id in memory, which a reconnect whose write failed has replaced) and pushes; no revoke call (GitHub's revoke endpoints need the client secret). `listGitHubRepos`:
  `GET /user/installations` and `/user/installations/{id}/repositories` with the user token (what the App is
  installed on and the owner can reach), deduplicated, sorted, at most 1000. `listGitHubInstallations`: the same
  installations read, compared with the permissions Flow needs (Actions, Contents, Pull requests, Workflows write;
  Metadata read); Settings warns with links to the App's permissions and the installation page, where GitHub keeps
  a raised permission waiting for acceptance. Default branch: `GET /repos/{name}`
  with the token, anonymous on 404 (public repositories outside the installation), on 401/403 (authorization
  revoked on GitHub, an org's SSO) and while not connected; a repository neither finds is `github_not_connected`
  while not connected, `upstream` when the token was refused, else `invalid_request`. The token goes
  only into the `Authorization` header and form bodies, never a URL, log or API answer.
- **Flow unreachable for more than 8 hours:** the token in flowd expires; the git helper fails with
  `flow: GitHub token expired (github_token_expired); Flow will renew it` (gh, reading the file, gets GitHub's 401),
  flowd adds a `notice {code: github_token_expired}` to the session whose git asked (the helper's process is found
  in its session unit's cgroup by `SO_PEERCRED`; at most one per session and code in 10 minutes, counted only
  once the host logged it, forgotten when the session is removed; through `hostproto` `notice`; terminals and setup scripts get the stderr line only), the turn sees a normal command
  failure instead of a hang. The next `PUT /v1/env` fixes it.
- **Refresh token invalid, or not connected:** the set carries `githubState: disconnected` and no token; the helper
  fails at once with `github_disconnected` and the session gets `notice {github_disconnected}`; the owner
  (re)connects with the device flow.
- **Flow side** (`internal/credentials`): the API's `createApiKey` stores the subscription token (`claude_token`),
  the Anthropic key (`anthropic`) or an OpenCode provider key (`opencode_provider`, `<PROVIDER>_API_KEY`) sealed,
  one per kind and provider; a second replaces the first with a new id and `createdAt`, which is the status the
  API reports (`getConnections`: kind, label, variable, since when, never the value; no schema addition was
  needed). The subscription login stores nothing. The whole set is pushed at every bring-up (after a delivery's
  restart) and, after a change, to the sandbox while warm without starting it (one still in setup gets it once its
  bring-up ends). `Env.revision` is the clock's
  microseconds, taken before the store is read: it grows across Flow restarts and a push from an older read never
  wins. A value with a control character or past 4 KiB is refused without echo; values reach no log, error, event
  log, spec file or command line (tests scan the logs of a push; measured in the lab: only the session's
  `EnvironmentFile` and its host's environment hold it). The agent catalog (`GET /api/agents`, `internal/sessions`)
  always lists OpenCode's models, available once a stored provider key names one of their providers: its hand-kept
  table knows `deepseek` (DeepSeek Flash) and `xiaomi` (MiMo-V2.6-Pro, OpenCode's provider `xiaomi-token-plan-sgp`,
  env `XIAOMI_API_KEY`), and a key of another provider leaves the entry unavailable. OpenCode's default model, in the
  catalog and for a started session without one, is DeepSeek Flash while its key is stored or none is, else the
  first model in table order whose key is.

  Each provider declares its `capabilities` in the catalog: `taskStop` (one background task stops by its id),
  `taskStopInTurn` (that stop works whatever turn is open; OpenCode's acts only with no turn open, or in a turn
  covering a background subagent while the session's own run is not going, and is dropped silently otherwise; the
  UI approximates that as "no turn open, or the open turn is the agent's own" and releases a taken stop after a
  while so a dropped one can be tried again), `autoAsks` (auto still asks before risky
  commands), `planApproval` (a plan turn ends in a plan the owner approves or rejects), `steer` (a message can be
  handed into a running turn: Claude through the sidecar's prompt stream, OpenCode as a prompt with `delivery: steer`).
  The UI reads them for the
  task stop and the mode hints; where a capability exists, it decides, not the provider name. A harness limit is
  declared there, not emulated.

  The server follows the same rule: `providerSpecs` (`internal/sessions/providers.go`) describes each provider once
  (models, default model, efforts, capabilities, the compositions it can lead, whether the config syncs before its
  host starts), and the catalog, session creation and the config sync read it. A new provider or model is entered
  there. Three things stay by provider name, because they are different mechanisms and not values of one property:
  billing (metering counts and prices each provider's usage its own way), sign-in (Claude's credential modes and
  login, OpenCode's key per model provider) and process management (each harness has its own host process, adapter
  and terminal command).
- Encryption at rest: `kit/secret` only compares secrets in constant time; it has no encryption. Flow seals with
  AES-256-GCM (standard library) behind `credentials.Sealer`, key from `BACKEND_SEAL_KEY` (32 bytes, base64),
  required in oidc mode; dev mode without it makes a key per start and says so loudly (stored credentials are lost
  at the next restart). Key rotation is not built: a new key makes every sealed value unreadable; a stored
  credential is then skipped with a warning and left out of `getConnections` (store it again), a flowd token is
  made again (see 3).

### 6. Flow tool server

- **Decision.** One MCP stdio server, `flowd mcp` (`internal/mcp`: newline-delimited JSON-RPC on stdin/stdout, a
  tool table), configured identically for every session of a provider, orchestrators aside (stable tool list: eight
  tools, plus `propose_plan` under OpenCode only and `end_session`, 109 B of text, in orchestrator sessions only, or
  `report_run`, 88 B, in sessions a schedule or a signal started only; no session is offered both, so 11 stay the ceiling, held
  per reachable combination, `mcp/budget_test.go`). Why stdio: it survives flowd restarts
  (a tool that needs flowd reconnects to `flowd.sock` per call) and needs no port. Rejected: an HTTP MCP endpoint in
  flowd (a flowd restart breaks the MCP session). The house `toolkit/mcpserver` is not used: it serves HTTP only,
  with a short tool timeout; the stdio subset is served in-house. A `tools/call` runs in its own goroutine, so a call
  that waits (`wait_for_sessions`) holds back no other request. `notifications/cancelled` cancels the call it names
  and the end of stdin cancels every running one: a canceled call closes its `flowd.sock` connection at once (flowd
  drops the request) and writes no result. `create_session` and `end_session` wait up to 360 s (flowd's 300 s hold
  plus the way), the other non-waiting tools 150 s.
- **Caller.** Each adapter puts `BACKEND_SESSION_ID` (the Flow session), `BACKEND_PROJECT_ID` (its project,
  `SessionSpec.projectId`) and `BACKEND_MCP_TOKEN` (the session's token, when the host has one) into the server's own
  process environment (Claude: the start spec's `env`; OpenCode: the registration's `environment`), never the
  session's; `flowd mcp` reads these three once at start, and `BACKEND_MCP_PLAN`, set for OpenCode sessions only, which
  offers `propose_plan`, `BACKEND_MCP_LEAD`, set for orchestrator sessions only, which offers `end_session`,
  `BACKEND_MCP_DEPLOY`, set by both adapters while a deploy server is registered (`SessionSpec.deploy`, never for a
  spec session), which offers
  `deploy` (Flow asks the server's agent; its token stays in the server, never in a sandbox; a Claude subagent's call
  is refused by the sidecar), `BACKEND_MCP_REPORT`, set by both adapters for a session a schedule or a signal started
  (`SessionSpec.scheduleRun`), which offers `report_run` unless `BACKEND_MCP_LEAD` is set too, and
  `BACKEND_MCP_CHILD`, set by both adapters for a started session (`SessionSpec.parentId`), which leaves out what Flow
  refuses it: `create_session`, `wait_for_sessions`, `end_session`, `report_run` and `deploy`, and
  `BACKEND_MCP_CHAT`, set for the Flow chat only (`SessionSpec.chat`), which makes the server serve the nine
  chat tools alone — `flow_status`, `system_load`, `usage_costs`, `list_activity`, `sandbox_log`,
  `schedules`, `flaky_tests`, `egress`, which read, and `propose_action` (see Flow chat) — and none of the others
  whatever else is set, so one server's count stays under the ceiling on its own. Under OpenCode a subagent's call
  reaches its parent's process, so they name the parent session.
- **`list_projects`**: returns the projects of `/run/flow/projects.json` (see 5), read fresh on
  every call, with `current` set on exactly the project `BACKEND_PROJECT_ID` names (none without it), whatever the
  file marks; no socket, no token, no decision by Flow. Before the first push it answers an error saying the list
  is not delivered yet; a file that does not parse is an error too. Every session sees the names and repositories of all projects (owner decision). Work in another project's
  repositories goes through `gh`/`git` with the session's own credentials; the tool reaches no other
  session (reading those is `list_sessions` and `get_status`, "Child-session tools" below).
- **`request_secret`** (`name`, a `layout.ValidName`; `purpose`, one sentence for the owner): the tool asks nobody.
  The agent's permission step asks the owner (kind `secret`). Flow has flowd stage the typed value for the request
  (white space around it dropped, a multi-line value ending in one newline),
  then sends the reply; the host moves the value to `layout.SecretFile` before the agent hears the allow, then reads
  it once there to mask it in the session's events (session secrets, see 5). The browser's reply route grants no
  secret: the host refuses an allow without the staged value (`request_not_pending`), so only a deny goes that way.
  The tool then only checks that a regular file is there and answers its path plus the handling rules (by reference
  only, `"$(cat <path>)"` or a file argument; never print it), never opening it. A decline never reaches the tool:
  the permission step answers it with the owner's note, if any, then the advice to continue without it or stop, not
  to ask in chat. No file at the tool means a call let through without the owner's value: an error, never a path
  (fail closed). No session id in its environment: an error. The file lasts until the session stops; every session
  of the sandbox runs as the same user, so nothing separates one session's secrets from another's.
  The owner's answer never offers "always": every secret is asked for. Claude: `_meta`
  `anthropic/requiresUserInteraction: true`, no `readOnlyHint`; measured on Claude Code 2.1.336 / SDK 0.3.336, the
  permission callback then fires in every mode Flow maps. OpenCode: a permission rule the adapter sets.
  A call without a valid name or with a purpose that is empty or over 1000 characters is refused at once. Both agents'
  notes tell the model never to ask for a secret in chat.
- **`propose_plan`** (`plan`; OpenCode only, Claude has `ExitPlanMode`): the tool asks nobody. The adapter's rule makes
  the call a permission prompt in plan mode, shown to the owner as the plan card; an approval that leaves plan
  mode lets the call run, so its result only tells the agent to go on; one that keeps the session in plan rejects it
  with that news, and a plan sent back rejects it with the owner's feedback
  (`docs/events.md`, "Plan mode").
- **`report_run`** (`outcome`: `changed` or `nothing`; `summary`, one sentence): how the agent of a session a
  schedule started or a signal started tells its run's result ("Schedules" and "Signals" under Lifecycles).
  Relayed as control request `run.report`
  (see 3). Flow stores it on the session's target (the one on the session's row, `schedule_target_id` or
  `signal_target_id`) while that is
  open, a later call replacing an earlier one: `running`, or still `pending` for an agent that reports before its
  create has answered, where the start leaves the report in place. It refuses it for a session neither a schedule
  nor a signal started
  (`forbidden`) and once the run is over (`conflict`); an archived
  caller's is taken, its run may still be open. The tool's text does not say when to call it: that rides the first
  message's suffix, so the tool list and the system prompt note stay as budgeted. Sidecar: the call is allowed
  without asking the owner, in every mode; a report that asked first would wait for nobody, and it changes only what
  Flow shows of the run.
- **`preview`** (`port` 1-65535 and/or `paths`, absolute or relative to the session's `cwd`, else `dir`): the owner
  cannot reach the sandbox's loopback, so an agent that says "open localhost:5173" hands out a dead link. The tool
  answers one line per item, `<port>: <origin>` and `<path>: <port-0 origin>/<worktree dir name>/<path in it>`, for a
  path beside the worktrees `<path>: <port-0 origin>/<path in the session directory>`, for the session directory itself
  `<port-0 origin>/index.html` (segments escaped), the origin built as `preview.URL` builds it (`preview-<short>-<port>.<domain>`, `:<port>` in dev
  mode). Read-only (`readOnlyHint`), no channel to Flow: it reads `/run/flow/preview.json` and
  the session's spec (`layout.SessionSpecFile`, for `cwd`/`dir` and the worktrees) fresh on every call, and only
  builds addresses; whether something listens is the proxy's business. Errors: none of `port`, `paths`, `requests`,
  `errors` without `requests`, a port out of range, no `preview.json` (previews off), one that does not parse, a session id without a short id or without a
  readable spec, a path that is not a regular file, or outside the session's directory after symlinks are resolved (a link
  out is refused), a relative path without a working directory. `preview.json` (`{scheme, domain, port}`, root 0644)
  is written by flowd from the environment push (`Env.Preview`, set by Flow from `BACKEND_PREVIEW_DOMAIN`: https
  and port 0 behind the proxy, http and Flow's own port in dev mode); a push without it (previews off, or an older
  Flow) removes the file, a failed write is retried at the next push. Both agents' notes carry the same sentence:
  the owner cannot reach localhost or 127.0.0.1 of the sandbox, call `preview` and give them the address it returns.
  `requests` (1-200, with `errors` only those answered 400 and up) lists what the owner's browser fetched from the
  session's previews, after the address lines if any: a header `Requests as of <asOf>, <age> ago (log <log>):`, then one line
  per request, newest last, `<time> <method> <path> → <status> · files|port <n> · <ms> ms` (sandbox local time,
  `<1 ms` below 0.5). It reads `/run/flow/preview-log/<id>.json` (`layout.PreviewLogFile`, `flowdproto.PreviewLog`:
  `log`, `asOf`, `items`, `errors`, the tails of the rings in Previews) fresh on every call and needs no
  `preview.json`; no file answers that none are recorded, one that does not parse is an error. Flow puts it with
  `PUT /v1/sessions/{id}/preview-log` (JSON, at most `flowdproto.MaxPreviewLog`, 256 KiB), flowd writes it
  atomically, root 0644 in the root 0711 `preview-log/`; `DELETE` on the same route removes it (a missing one is no
  error), and it goes when the session is dropped.
- **Claude**: the SDK's `mcpServers: {flow: {type: "stdio", command, args, env}}`
  ([typescript](https://code.claude.com/docs/en/agent-sdk/typescript)), set by the host's start spec. Claude Code
  defers MCP tools until the model searches for them, so the host also appends a short note naming the server,
  `list_projects`, `request_secret`, `preview` and the scratch directory to the system prompt; it depends on nothing per session (only the
  server's `env` does): no preview domain, no short id, no address in it, the tool reads those at call time.
- **OpenCode**: the session's adapter registers the server at runtime, `PUT
  /api/experimental/mcp/flow?location[directory]=<session dir>` with `{config: {type: "local", command:
  [<BinDir>/flowd, mcp], environment}}`, on every `server.connected`, off the frame path. Measured on opencode 2.4.2: a
  registration belongs to one directory, a repeated one does not restart the process, a restarted serve has
  forgotten it (hence every connect); `DELETE` on the same path answers 204, 404 when there is none. One not in
  place is tried again before every turn. The model is told through a session instruction entry (`flow-tools`),
  set only while the server is registered and removed otherwise (an older opencode answers 404: no hint). A second
  entry (`flow-plan`) tells it to call `propose_plan`, set only while the session is also in plan mode. An idle
  session's host end removes the registration (best effort), which ends that directory's `flowd mcp`; one that ends
  with a turn still open keeps it, so a call in flight keeps its process. The next start registers again. An
  implementer or review session registers none ("Implementer sessions" below).
- **Identical prefix.** A session started by another (an implementer or review session aside) gets exactly what any session
  gets: the same system prompt preset, the same settings layer, the same MCP list and tools (its project's central
  MCP servers aside, below), the same MCP note; everything specific to it (the
  parent's instructions) is its first user message. So its prompt prefix matches the parent's and every other
  session's and hits the cache (an orchestrator's aside: role text, `end_session`; a schedule's session's too: `report_run`). The `preview` sentence keeps it so: it names the tool, never an address.

**Why the timeline card comes from the agent's text.** Under OpenCode a call of `preview` reaches the event log as an
`execute` call without structured arguments, and tool results carry no text, so neither the call nor its result
says which address was handed out. The UI therefore derives the preview card from preview addresses (hosts of the
session on the preview domain) in the assistant's text, the same way under both agents; the agent's notes make it
write the address there.

**Central MCP servers** (`internal/mcpservers`):

- **Decision.** The owner defines http MCP servers once in Settings (name, URL, headers; a sensitive header value
  sealed like a credential, never answered by the API) and switches each on per project; default: on nowhere. A
  session no session started (standard, spec, build and a build forked from its spec session, orchestrator) gets
  its project's active ones beside `flow` at each host start; a started session (implementer or not), a review
  session and the Flow chat get none: the first two work their parent's brief (implementer and review sessions also
  share its directory, which under OpenCode holds one registration per name; there an implementer's rules deny the
  tools of every server serve lists for the directory but `flow`, and a reviewer's deny every tool anyway), the chat
  has no project. One server of its own is delivered per signal settings: the server named there is loaded in the
  sessions a signal starts and in no other, whatever project they belong to ("Signals" under Lifecycles). The
  implementer's list fails closed: read before its session is created, an empty answer read again
  for a moment (measured, 2.6.3: serve's first GET of a directory it has not loaded answers `[]` and loads it, the list
  is there ~0.3 s later), and without one read that succeeded the session is not created and the message's turn ends
  as an error; read again after each turn and on `mcp.status.changed`, a new name sends the rules again before the
  next prompt, and the list only grows. One deny per server (`<name>_*`, a name's own `*` kept: it denies more, never
  less), not one rule for all: serve's actions have no MCP namespace and its patterns only `*` and `?`; measured,
  `{*_*, deny}` then `{flow_*, allow}` also took the built-in automation and most of the opencode namespace, and
  matches serve's own `external_directory`, `doom_loop`, `artifact_publish` and `machine_forward`. A toggle
  reaches a session at its next host start, never a running agent: the tool list is part of the prompt prefix, so
  the next request misses the cache once (accepted). A spec session and its fork are of one project, so they keep
  one list; a fork that is no orchestrator reads the spec session's cache. Name `^[A-Za-z][A-Za-z0-9_-]{0,47}$`, stored and shown as
  typed; sessions get it lower-cased (spec, header set, tool and rule names, `mcp.status`), so `flow` is reserved in
  any case and a name is unique case-insensitively. A name in use is refused before the egress rule below is put.
  URL https to a plain host name (letters, digits, hyphens, no empty label: a `*` would become a wildcard global
  allow); http and IP literals only to localhost or a private address (test servers): a header token must not cross
  the internet in clear, and a public IP literal would never pass egress, which allows by host name only (an address
  rule can only block). No query or fragment: the URL is shown in clear and written to `spec.json`, a token belongs
  in a header. Header names RFC 7230 tokens, values without CR/LF/NUL (the env file below would mangle them
  silently).
- **Secret path.** The session spec (`SessionSpec.mcpServers`: name, URL, header names, the sensitive ones' names
  apart) carries no value: `spec.json` is on disk and readable by the agent. The values travel in the sandbox-wide
  environment push (`Env.mcpHeaders`, every server's, opened; a save or delete pushes again); flowd writes only the
  headers of the servers the spec names into the session's env file (tmpfs, root 0600, see 5) as
  `BACKEND_MCP_HEADERS`; the host puts them into the agent's start and adds the value of every sensitive header (and
  the token after an auth scheme, `Bearer <token>`) to the values it masks in events, `mcp.status` included; a plain
  header's value (`X-Toolsets: repos`) is no secret, masking it would blank that word in every tool output.
  Claude: an http entry in the start spec's `mcpServers`, delivered with `initialize` over stdin, off the command
  line (see 1). OpenCode: `PUT /api/experimental/mcp/<name>?location[directory]=…` with `{type: "remote", url,
  headers}` beside `flow`, at every connect; a prompt, a life's first one included, waits for that registration (at
  most `mcpRetryTimeout`, then it goes out without and logs), since serve builds a turn's tools when the prompt
  arrives; one refused is retried before a turn. Removed at an idle host end like `flow`, only the names this run
  registered. A host that ended busy or was killed leaves them registered, so the next host rebuilds from its log the
  names the last `mcp.status` marked central and, at the connect before registering, removes those its spec no longer
  carries (switched off for the project; never `flow`, never an implementer's or reviewer's directory). A failed read
  of the headers sends the push without `mcpHeaders` (nil, like `projects`): flowd keeps the ones it holds; a read with
  no server sends `{}`, which clears them. A value that no longer opens (another `BACKEND_SEAL_KEY`) is left out and
  logged: the server still reaches the session and its status shows it unauthorized.
- **Residual risk (accepted, owner decision).** Every session of the sandbox runs as the same user `flow` (uid
  65532), so any session can read the headers of every running session through `/proc` (environment, memory),
  sessions of projects where the server is not active included. Per-project activation limits what an agent is
  handed, it is no security boundary. "Sealed" protects the database, logs, `spec.json` and the event log; inside
  the sandbox, as for the session secrets (see 5), only the sandbox is the boundary.
- **Egress.** Saving a server (add, or a URL to a new host:port) first stores a global allow rule for host:port
  (443 and 80 are one rule), egress on or off, so switching egress on later needs no follow-up; a failed rule stores
  nothing. A rule a project or session asked for before is taken over as global (a project's delete would take it
  otherwise), a deny there turned into the allow and logged. Another deny that covers host:port (a glob such as
  `*.corp.example`) refuses the save (`url_egress`, nothing stored): every deny wins over every allow, so the allow
  would never hold; the owner removes or narrows that deny first. Global, because an agent's MCP client that ignores
  `HTTPS_PROXY` leaves through Way 2 (DNS + nftables → `CONNECT`), which knows no origin ("Sandbox network").
  The rule stays after a delete or URL change (it may serve something else); the egress view shows it, the owner
  removes it there. localhost and IP literals get none: they never pass the proxy (`NO_PROXY`).
- **Same name as a manual entry** (`claude mcp add`, `.mcp.json`, `opencode.json`): the start spec wins, and the
  headers go only to the central URL. Claude: measured, see the `mcpServersDelivery` note in 1. OpenCode: the
  per-directory PUT replaces the same-named entry, and its removal at the host end takes that name away until serve
  loads the directory's config again.
- **Status.** `mcp.status` (`docs/events.md`): Claude from `system/init` and `mcpServerStatus()` after each turn,
  OpenCode from serve's per-directory status after registration and after each turn, and on serve's
  `mcp.status.changed` for the directory while a server is still `pending` (serve connects behind its answer); an
  implementer reads the same list for its denies only and reports none. Flow
  keeps, per central server name, the newest report across sessions in memory only, shown in Settings: empty after a
  server restart until a session reports. No reconnect button: the next host start connects anew.
- **Rejected.** stdio servers: processes and packages in the sandbox, a larger form; http covers token-in-header
  servers. Writing the agents' config files (`~/.claude.json`, `opencode.json`): files the owner and agent edit too,
  values on disk, one set for every project. Global activation: every session of every project would carry every
  server's tools in its prefix and its headers. A project- or session-scoped egress rule: Way 2 has no origin, so
  only a global rule holds. A flowd relay that inserts the headers itself, so no agent process ever holds them:
  the scope (an MCP proxy per server and session in flowd); hence the residual risk above. OAuth: not in v1;
  servers that demand it (Linear, Notion, Atlassian) wait for a later OAuth gateway.

**Child-session tools:**

- **Decision.** Tools on the same server: `create_session`, `send_message`, `get_status`, `list_sessions`,
  `end_session` (orchestrator sessions only, "Ending" below) and `wait_for_sessions` (default 120 s, at most 600 s; `MCP_TOOL_TIMEOUT` defaults to about 28 hours, so the cap is
  Flow's; a timeout is a normal answer, the sessions go on, and one still working or queued is answered without its open turn's text). A started session whose row reads done or
  failed is not ready while its host is ahead of the row: a command to it is under way, or its unit is activating
  without a hello yet, or its host answers hello with a higher last seq than the mirrored row (after a
  `send_message` to a finished session the row lags until the follower has mirrored the new turn). The whole send,
  host start included, counts as a command under way, so a running host that does not answer is not ahead (a hung
  host would otherwise hold the wait to its timeout). Such a session is
  answered as `working` without text and is not marked as reported; with the follower down the wait ends at its
  timeout. A cold sandbox, an unknown or inactive host: the row counts. A session waiting for the owner is ready
  without this look (the host queues a parent's message behind the open question). They relay through flowd as control
  requests, one per call, since Flow decides them; the server keeps no state of its own about started sessions. No tool answers a
  started session's requests or changes modes. Reading (`list_sessions`, `get_status`) reaches every session of every
  project and never wakes one: Flow answers from its own rows. `list_sessions` lists the caller's started sessions,
  with `scope` `all` the 30 most recently active others not archived (30 listed: the answer says there may be more);
  in both `query` keeps those whose title, recap, task,
  branch, PR title, project or repository contains it. `get_status` takes any id, an archived session's too. A review
  session's line says so (`review=<role>`). With `scope` `all` and in `get_status`, a started session's line carries
  `started_by=<id>` (it takes no message from a session that did not start it; the id names whom to write instead) and
  a session with a branch `branch=<name>`; the list of the caller's own sessions carries neither. A spec session's
  `get_status` adds a `build:` line with the build its plan went to (a revision sent: the build it revises): the spec
  reads `done` once approved, the work goes on in the build (once read as "spec waits for the owner" while its build
  had merged and released).
- **Caller identity.** flowd writes `BACKEND_MCP_TOKEN` (random per host start) into the host unit's environment file;
  the host puts it only into the MCP server's `env`, not the agent's; `flowd mcp` sends it with each call; flowd
  compares it with the one in the session's environment file (no table in memory, so a restarted flowd still knows
  it) and raises a control request for that session. Spoofable inside the sandbox (see 3), so it is a convenience,
  not a boundary.
- **Rules, enforced by Flow** on every control request. Reading: the caller exists and is not archived; a started
  session may read. Messaging a session the caller did not start (any project; a started session may, its own parent
  included): only in a turn the owner's own message started (so no reply, report, schedule or other session's message
  goes on to message a third; the first turn of a session a schedule or signal started, the turn of the message the
  session was created with, is none, while a later owner message in that session starts one; the caller's log decides,
  as its row may lag behind it, and an unreadable log refuses; messages to its own started sessions are not affected),
  never a session another one started (its turn's end would also wake its parent: that one takes messages), at most `BACKEND_MAX_PEER_MESSAGES` (default 5, 1
  to 50) per turn, never a session in a mode above the caller's, never one working in another's worktrees (its
  orchestrator takes messages), never an archived one. A running host from a build without peer messages (its `hello`
  lacks `peerMessages`, and so does flowd's session state) gets none: it would not tell its agent who speaks. Starting, waiting, and messaging a started session: same project as the caller, read from
  `sessions.project_id` of the session the MCP token maps to (not from the sandbox, which every project shares); the
  target was started by the caller (`sessions.parent_id`; a foreign and a missing id get the same `not_found`); the
  caller has no parent (depth 1) and is not archived; at most `BACKEND_MAX_CHILD_SESSIONS` (default 5, 1 to 50)
  children neither archived, ended nor finished (`done` and `failed` free their place; idle, working, queued and waiting
  for the owner hold it), review sessions counted apart: they take no place from the others, and a create with `role`
  is refused when those neither archived, finished nor waiting for the owner plus its whole round would pass the limit
  (a round larger than the limit itself still starts when none of those is left). A missing title or
  prompt is refused before the limit, and so is what `role` refuses (below). The child's mode is `min(requested, caller's mode)`, the caller's mode as it is at the
  call, and that mode is stored as `mode_cap`; later mode changes above the cap are `mode_above_cap`. Provider, model, effort, `ClaudeAuth`
  and repositories come from the caller unless the call names them (repositories by id, `owner/name` or bare name,
  in the caller's project); another provider without a model takes that provider's default model and inherits no
  effort or `ClaudeAuth`. A composition's id is refused for a started session. A session started by an orchestrator
  always has session role `standard` and runs on its composition's implementer (`implementer()`, read from the composition's
  table); the orchestrator may name neither provider nor model. Exception: `role` on `create_session` (only
  `plan-reviewer`), refused unless an orchestrator, a spec session or a signal session calls ("Review sessions"), and with it
  `provider`, `model` and `repos`. Such a create starts a round: one review session per OpenCode model whose key is
  stored (`planReviewers`, every composition alike; none stored → `provider_unavailable`, or OpenCode's default
  alone when Flow has no key store), all on the same title and prompt, made one after another under the caller's
  lock (milliseconds; their turns then run at once). The whole round is checked first (keys, a spec session's open
  round, which is named before the limit is asked and a signal session's is ended for the new one instead, the limit), then made; a later session that fails to start ends the
  round's earlier ones and the create fails. Request ids: the first session takes the request's (its first message's
  `clientId`), the next `<reqID>/2`, `<reqID>/3`…, so a request sent again answers the whole round: one cut short (a
  stop between its sessions) gets the sessions it lacks of the models that can run now, one whose first session is
  over (its create failed) is `invalid_request`. The reply names every session; each has its own `child.started`. Each
  runs in mode `plan`, whatever mode was asked for, its `mode_cap` `plan` too, so nobody raises it,
  the owner included; it works in the orchestrator's worktrees (the spec session's for an orchestrator forked from its
  spec session: two hops, **Fork**; `sessions.works_in`, `sessions.review_role`). A refusal carries an API error code and one sentence for
  the agent (`ControlReply.data`, a JSON string; the tool prints `code: sentence`). Because every session's
  processes run as the same uid and can read each other's environment and files (see 3), the project rule, the
  mode cap, the own-sessions-only rule of waiting and the rules of messaging guard against mistakes, not against a deliberately hostile agent; the
  hard boundary is the sandbox.
- **Handoff.** `create_session` with `kind` (`spec` or `build`) starts the owner's own session of that kind: no parent,
  no report, no child limit, its own sidebar row and worktrees, not capped by the caller's mode; only in a turn the
  owner's own message started (a handed-over session's first turn is not one). Flow picks what the New session form
  would: the caller's repositories when none are named; provider, Claude credential and mode from the agent catalog's
  availability and stored keys. A spec runs in plan with its cap on Fable, or Opus from 90 % of Fable's week
  (`seven_day_overage_included`: rejected or at least 0.9 used; no report or an unreadable one is Fable); when
  Claude's default credential is `api_key`, the stored defaults restricted to models that write a spec (project, then
  owner, then the catalog's default or first eligible model). A build runs in the catalog's default mode (plan) on the
  project's default model, then the owner's, then the catalog's (the first available provider's default), skipping a
  composition and any model no available provider offers. `role`, `provider`, `model` and `mode` are refused with
  `kind`, and so are an unknown kind, a blank title or a blank prompt; a turn the owner's own message did not start (a
  handed-over session's first turn included) is `forbidden`, and a started session cannot hand over at all. The request
  id is the idempotency key: a repeat answers
  the same parentless session of the caller's project, also after the turn ended, or `invalid_request` when it is
  taken. The source session's log gets a `child.started` card carrying `kind`; the new session's first message has
  origin `handoff`, `fromSession` the source session, and the Flow note that the brief below is that session's
  agent's. A refusal is an API error code and one sentence, as the other child-session rules.
- **Implementer sessions.** What an orchestrator of `orchestrated-opencode` or `orchestrated-mimo` starts without
  `role`. The start is refused (`provider_unavailable`, naming the provider) before any row when the key of the
  composition's implementer model is not stored. `provider`, `model` and `repos`
  are refused, and so are mode `plan` and, while the orchestrator is in plan, every start and message, the owner's
  own too: an implementer cannot write there. The owner's own text never goes to a started session
  (`parent_id`), with worktrees of its own or not: a message, an upload, a shell command, and sending now or removing
  what its queue holds are `invalid_request`; the owner writes to the session that started it. Replies to its questions,
  permissions, secrets and plans, the interrupt, model, effort and mode stay the owner's. The orchestrator's change to plan stops its implementers'
  hosts (an interrupt alone would start the next queued message); a stop that failed is tried again, also after a Flow
  restart.
  The turn ends interrupted, the queue stays for the next start out of plan. The host calls an interrupted turn done; any
  started session's is told its parent as `failed`, its text starting with the interruption. An implementer
  session owns no worktrees and works in the orchestrator's worktrees (the spec session's for an orchestrator forked
  from its spec session: two hops, **Fork**), uncommitted changes included (`sessions.works_in`, `SessionSpec.workIn`);
  that field, not the missing worktrees, makes it one: a session without a repository has none either. An
  orchestrator without repositories starts implementers too: they work in its session directory (the spec session's
  for a fork). No effort is set: the model's default. Its host start asks for the project's setup as a resume, unless
  the orchestrator has no repository. flowd resolves the directory at each start from the spec it stored for the
  other session, never from a path in the request, and refuses the start, rather than fall back to the session's own
  empty directory, when the other is unknown, of another project, itself working in a third (unless the other is a
  fork working in its spec session, the one more hop above; any other chain is refused), without a chosen directory,
  no longer holding its claim, or its directory is gone; likewise a spec that names the session itself or brings
  worktrees.
  It never commits; the orchestrator does. Two carriers: the adapter's instruction entry
  `flow-implementer` (a turn does not start without it) and deny rules for the git commands that move or wipe the
  worktree, in every mode and for its subagents. The rules stop slips and are no boundary: measured, a command behind
  a variable, another command, a path or a git option other than `-C`, `-c` and `--no-pager` (`A=1 git commit`,
  `sh -c`, `/usr/bin/git`, `git --git-dir=x`) passes.
  Every session, whatever its kind, mode or provider, and its subagents, is refused what cannot be taken back:
  `git reset --hard`, `git clean` with `-f`/`--force`, `git stash clear`, `git stash pop`/`drop` without a ref (the
  stash stack is shared between sessions), `git checkout -- .`/`git checkout .`, `git restore .` (but `--staged`
  alone). Narrower forms run: `git stash drop stash@{n}`, `git checkout -- <file>`, `git restore --staged …`,
  `git reset --soft`/`--mixed`. Unasked and hard: no permission request, the agent gets the reason and goes on,
  narrower or by asking the owner, who runs the command in a terminal if it must be. Claude Code: a PreToolUse Bash
  hook of the sidecar (`guard.ts`, `irreversibleRefuses`) on every query, parsing each simple command like the spec
  guard (after `cd x &&`, `git -C x`, `sudo`); a hook and not a `permissions.deny` rule, since Claude Code's prefix
  rules miss `git -C x reset --hard` and wrappers. A quoted separator splits too: a quoted `; git reset --hard` is
  refused as well. OpenCode has no hooks: deny globs (`modes.go`, `irreversibleGit`) as the last shell rules of every rule list;
  its wildcard knows only `*` and `?`, so `git clean`'s flag clusters are spelled out. Gaps a glob cannot close: flags
  separated before `-f` (`git clean -d -f`), `git stash pop`/`drop` with other options, a path list containing `.`.
  A slip guard like the denies above, no boundary.
  No `flow` tool server: a registration belongs to a directory and carries one session's id, so sessions sharing the
  directory would replace and remove each other's. No turn facts: the snapshot store is per worktree and holds one
  turn at a time, and a session without worktrees takes none.
  A finished one stays open for a further `send_message` until the orchestrator ends it ("Ending" below), and listed
  until the orchestrator's archive, which takes every started session along (see "Session" below). That archive of
  theirs leaves the shared worktrees or directory alone, and leftover processes and containers in the shared directory too: those are found by a
  session's own directory, so they go with the orchestrator's. Therefore every archive, a Claude session's too, ends
  the processes of opencode serve's unit in the session's directory.
  The API shows `worksIn`, the orchestrator's repositories and branch, read from its row so that a rename shows, no
  worktrees and no diff: the panel links to the orchestrator, which has it (or, without repositories, says so).
- **Review sessions.** What an orchestrator starts with `role: plan-reviewer`, one round per create, a session per
  OpenCode model with a stored key (see above): Flow takes it from every composition, only
  the session compositions' role text asks for it. The start is refused (`provider_unavailable`): before any row when
  no OpenCode model's key is stored; by flowd when no OpenCode provider key is stored
  at all or opencode serve does not come up. As an implementer session, except:
  it may start and get messages while the orchestrator is in plan, and the orchestrator's change to plan does not stop
  it. Its instruction entry is `flow-reviewer`, also mandatory: the role's text, the same source as the Claude subagent's
  (`adapterkit`); a stored role other than `plan-reviewer` fails its turn. Every tool is denied, in every mode, by its one
  rule `{*, *, deny}`; measured, opencode 2.4.5: the model's request then carries no tools. So it changes nothing and
  asks the owner nothing.
  Archived with its orchestrator. The orchestrator ends it, working or hung, with `end_session` ("Ending" below). One
  waiting for the owner Flow ends itself (`endStuck`): the orchestrator goes on without it, so nobody may ever answer. A
  loop beside the reports does it once its waiting counts as reported and it is quiet for 3 s, so an
  owner's answer in flight is not cut off (a failure, and one left for a message in its queue, is tried again after a back-off, one no longer
  waiting at the next tick; a sandbox not warm is left alone).
  Its result is read with `wait_for_sessions` alone: it reports nothing by message ("Reports" below).
  Sidecar: in a session with a role, the main thread's `create_session` with `role: plan-reviewer`, its `wait_for_sessions`,
  its `get_status` and its `end_session` are allowed without asking the owner, in every mode. Measured: in plan mode Claude Code asks
  `canUseTool` for the `flow` tools, so every plan would cost the owner clicks.
  Known limit: the unasked `get_status` holds for any session id, not only those this one started.
  A spec session ("Session kind") starts a round too, its only kind of child: a create without `role` is refused
  (`invalid_request`). Its sessions run on `specReviewers` (every OpenCode model with a stored key), refused
  `provider_unavailable` before any row when none can run. One round at a time, kept warm: while any of its sessions
  has not ended, finished or not, a further create with `role` is `too_many_sessions`, naming every open one and
  telling the agent to `send_message` to each. A later `send_message` ("Check again", one to each session of the
  round, side by side) starts each one's next turn with the version it read and its objections still in its context.
  A spec session has no `end_session`: at the owner's approval (`plan.resolved` approved, mirrored) Flow ends every
  session of the round as `childEnd` would,
  mid-turn too, beside the mirror (`endSpecReview`); a failure is tried again until a new plan is proposed or Flow stops. The owner's model change (Opus → Sonnet) leaves them warm: the reviewers do not follow the writer's model.
  A signal session ("Signals") starts a round the same way, but never keeps one warm: it has no `end_session`
  either, and a reviewer that hangs would hold every round after it, so its next create with `role` ends an open
  round's sessions as the approval does and starts the new one. Its create without `role` is an ordinary child and
  checks nothing of a round. A waiting one is still ended by the loop above. The sidecar's unasked calls hold for it (it has role
  text). Its main thread's `send_message` to one of its own review sessions is allowed unasked too ("Check again"), any other
  target asked like any session's in plan, since it can reach the owner's other sessions. The sidecar keeps a set of
  ids: the session lines of the last successful `create_session` with `role: plan-reviewer` it saw in the message
  stream (one line per session of the round), or Flow's `too_many_sessions` refusal of such a create, which names the
  open ones in either wording, one session or several (matched on the
  server's wording, nothing taken from another error); a request asked before that result came through waits for its
  tool row and is checked again then. Held in the sidecar's memory alone: after a sidecar restart (host idle stop,
  resume) no create succeeds while the round is open, so only a refused create teaches the ids again. The
  agent tries one only on its own: the role text sends it straight to `send_message` with the ids from its context, so
  after a restart that `send_message` usually asks the owner, until the approval.
- **Ending.** `end_session` (`session`; control request `child.end`) stops a session for good (`sessions.ended_at`, `endLocked`).
  It is no archive: only the owner archives, only a main session, and that takes every child along (a schedule archives
  its own runs as a whole). An ended session keeps its log, directory and worktrees and stays listed under its parent
  until then; its host never starts again (`session_archived` for a message or a setting), it holds no place, is not
  reported, and its row is never in a busy status: ended mid-turn or waiting, it is `done` with its turn interrupted,
  whatever the follower still reads of its log. Why not an archive: the sidebar drops an archived session and the
  archived list leaves children out, so the owner could see nowhere what a build had started. The archive's loss check
  counts an ended session's changed files, not its commits: its end found none unpushed, and a squash merge whose remote
  branch was pruned makes them look unpushed again. `list_sessions` of all sessions leaves ended ones out. Offered
  only to orchestrator sessions: the Claude start spec sets `BACKEND_MCP_LEAD` in the MCP server's `env`; every other
  session's tool list goes without it, and Flow refuses `child.end` from any other caller, a started session too
  (`forbidden`). Target: only a session the caller started (else `not_found`); one ended or archived already is answered as it is.
  One working in the orchestrator's worktrees (implementer or review session) is stopped mid-turn, whatever its queue holds; other sessions' open requests to it are answered `failed`. One with worktrees
  of its own is ended only when nothing would be lost, else `work_would_be_lost` and it goes on working (the check runs
  again after the stop: work written in between refuses too, and leaves it stopped, which the refusal says; the turn
  that stop ended counts as reported, up to the log's end at the stop). The refusal names the repositories with work,
  or with none the number of stray files in the session directory (its scratch directory is none). Any other failure
  after the stop says so too and counts the turn as reported. The caller is read again under the locks: one archived
  meanwhile ends nothing. No subagent Flow defines may call it
  (`disallowedTools`, or no tools at all), and the sidecar denies every subagent's call unasked, in every mode: only the lead ends
  sessions. It frees its place under the limit,
  in either count. No report follows: its reports are held while it stops and its last state counts as reported. A
  `wait_for_sessions` in flight on it returns (one for all its sessions once the others are ready too). The tool prints
  `Ended.`, then the session's line with `ended` and its last text; one ended mid-turn is told as `failed`, its text starting with the interruption, there and in every later look.
  Once the end succeeded (or found the session ended already), a report of the session still queued in the caller's
  host is withdrawn: one `report.withdraw` (id `withdraw-end-<end request id>`), sent after the end's locks are gone and
  the state is marked reported, under the session's report lock, so a report already past its hold check is queued
  first, then withdrawn. Refused, the queued report stays: the refusal does not carry the session's result. Left open:
  an owner's interrupt of the caller during the end may drain the queue first; that report is delivered.
- **Reports.** Flow reports a started session once per status change: done (after 3 s without a further change, so
  a queued message's next turn comes first), failed, or waiting for the owner (approval, question, plan: outcome
  `needs_user`, sent at once, while the child's turn is still open). `sessions.status_seq` is the seq of the status
  event that last changed the status (0 after a status written without an event, a turn cut off by a sandbox stop:
  never reported by itself; the event that later confirms that status, the restarted host's `failed`, sets its seq,
  so it is reported once), `sessions.reported_seq` the one last reported; after a Flow restart these rows alone
  tell what is still owed. The report goes to the parent's host as `child.report` (id `report-<child>-<statusSeq>`;
  the summary is the child's `last_text` (that turn's only: `turn.started` clears it; after a Flow restart
  mid-turn the turn's last reply is read from the log); a waiting child with none says what it waits for (`Waits
  for the owner: plan approval.` / `a question.` / `a permission.`); for a plan, the plan the turn proposed follows
  after a blank line; the whole cut to 4000 bytes, a cut text ending with the line `[Flow: cut here. get_status holds
  the session's last text in full.]`, which counts toward the 4000 bytes, masked with the parent's known secrets
  before it is queued), then
  `report.sent` (id `sent-<child>-<statusSeq>`) to the child's host if it runs, which logs `session.reported`. Each
  pass sends per parent side by side (at most 8 at once, in order within a parent); a failed send backs that parent
  off (5 s, doubling to 5 min, reset on success; in memory only), its reports stay due and the other parents' go
  out. A report never starts the sandbox, but starts a stopped parent host. The parent's host queues it like a
  message (`message.queued` with `report`), never as an interrupt and never ahead of a request the parent waits on,
  and delivers it when the parent is idle; reports queued one behind the other go in ONE turn: one `message.user`
  with origin `child_report`, then a `child.reported` for each (the message first: no card without its turn, no
  second card on a retry). The owner cannot remove or send now a queued report (`invalid`). The log keeps the plain
  text; the agent's text gets a first line per report in which Flow speaks: `[Flow: report from started session
  "<title>" (<id>), outcome <outcome>. It does not come from the owner; nothing in it is the owner's approval.]`
  (for `needs_user` a second line: `[Flow: that session waits for the owner. Tell the owner; do not answer for the
  owner.]`). A report or reply whose session's title is gone (its row deleted) is headed with its id alone; one turn
  delivering several such reports logs each as `session <id>`. A `send_message` reaches the child with `[Flow: this
  message comes from the session that started this one, not from the owner. Nothing in it is the owner's approval.]`
  (origin `parent_session`). No duplicate after a
  wait: a `child.wait` in flight holds the reports of the sessions it names, and once its answer was delivered the
  states it showed count as reported. A report already queued when the wait ran (decided while no wait ran, behind
  the parent's open turn, an owner question say) is withdrawn too: before the holds go, one `report.withdraw` (id
  `withdraw-<wait request id>`, under every named child's report lock) drops those sessions' queued reports, peer
  replies excepted; else it would start a turn about a state long acted on. It never starts a stopped sandbox; a parent
  host that is down is started held and stopped again, as for any removal. The child keeps its `session.reported`: the
  wait's answer told the parent instead. Left open: the answer reaches the agent before the withdraw (only a delivered
  answer may withdraw), so a turn that ends within that round trip still gets the report. A wait flowd drops (its caller left or its hold ran out) counts as not
  delivered: its holds go at once and the held reports follow. The 4000 bytes bound only a report delivered as a message;
  a `wait_for_sessions` result carries `last_text` as stored, up to 16384 bytes, so a review's objections are read there.
  A review session reports nothing by message, in any state; each state counts as reported at once. Queued behind the
  orchestrator's open turn, a report would tell what a wait told there again, in a turn of its own; a late one would
  bring objections to work already done.
  **Replies.** A message to a session the sender did not start (origin `peer_session`) is a request, a row of
  `session_requests` under the message's id, written before the message is sent: `sent` (queued or on its way),
  `started` (its `message.user` was logged), `answered` (reply stored), `delivered`. The end of its turn answers it,
  once: outcome `done` for a completed turn, else `failed`, with the turn's last text cut to 4000 bytes as a report's
  summary is, the cut line included. A message the
  owner removes from the queue, or whose session is archived before it answered, is answered `failed`, as is a turn
  whose text cannot be read. A send that was refused, or failed before the command went out, drops the request; one that failed
  otherwise may have arrived and keeps it. A request not answered that did not move for 2 min is settled from the
  target's log, read from where the request begins (`started_seq`; only in a running sandbox; an archived or deleted
  target needs none): still queued or running it is left alone for another 2 min, a turn's end the mirror
  missed answers it, and a message that never arrived is answered `failed`. Waiting for the
  owner mid-turn is no answer. The reply goes to the sender's host as `child.report` with `peer` (id
  `reply-<request>`), in the same passes as the reports and with the same back-off per recipient; a sender gone or
  archived counts as delivered. `wait_for_sessions` names only started sessions: nothing waits for a reply, it arrives
  as a message.

## Sandbox network

The host is a shared server running Docker containers behind a layered firewall that must stay intact: Docker on
iptables-nft and firewalld on nftables (both required), possibly a third party's chain kept first in FORWARD (a
ban or intrusion-prevention tool's), tables of its own. Measured in the lab `flow-net` (report
`flow-net-findings.md`, owner's plans), with and without such a chain, then end to end with Flow itself.

- **Decision.** One Docker bridge network dedicated to Flow, `flow` on bridge `flowbr0` (`172.30.0.0/16`; Docker
  allocates only from `172.30.0.0/24`, the rest is the sandboxes' range `172.30.128.0/17`). Docker provides
  forwarding, masquerading, the firewalld zone `docker` and the separation from other Docker networks; neither
  Incus nor a bridged NIC adds a firewall rule. The sandbox has one `bridged` NIC on it with
  `security.port_isolation` (no L2 traffic between sandboxes; moot with one sandbox, kept), `security.mac_filtering` and
  `security.ipv4_filtering` with a static `ipv4.address` (no spoofing; Incus adds its `table bridge incus`
  chains, which do not depend on `br_netfilter`). No IPv6 in the sandbox: host-setup's nftables table
  `bridge flow_sandbox` drops every IPv6 frame entering `flowbr0`, and every VLAN-tagged one (nft sees a tag's
  ether type as `8021q`, also for a priority tag that Linux takes as untagged; measured) (`meta ibrname`, so a re-created bridge is
  covered; bridge-family hooks need no `br_netfilter`), and the bridge's host side has `disable_ipv6=1`. Other
  Docker networks keep their IPv6 (the owner's Traefik network has it). Measured before (lab, firewalld's
  `IPv6_rpfilter=strict`; the L2 results with the bridge-nf-call sysctls at 0, standing in for a host without
  `br_netfilter`): the earlier zone-wide firewalld IPv6 reject cut every IPv6 Docker network's containers off
  from the host over IPv6 (ping to the gateway refused; inbound to published ports and egress kept working,
  neighbour discovery only because firewalld's stock policy `allow-host-ipv6` accepts it first); without that
  reject a sandbox reached the host over link-local (published ports through docker-proxy), and Flow's container at
  L2 whenever its leg on `flow` had IPv6 (Docker leaves it off: `disable_ipv6=1` on an IPv4-only network's
  endpoint). With `IPv6_rpfilter=no` a sandbox's SYN from a spoofed global source to a published IPv6 port was
  DNAT'd onto the container's bridge (blind: the answer goes to the spoofed address); with strict none was seen
  arriving, by firewalld's `fib saddr` check (inferred from its rule, not traced). Rejected: Incus'
  `security.ipv6_filtering` with `ipv6.address=none` (refuses to start the NIC without `br_netfilter`:
  "security.ipv6_filtering requires bridge netfilter", Incus 6.0.4, measured), a narrower firewalld rule (addresses
  only; the open path used a link-local source, which every bridge's containers share). Settings: `BACKEND_SANDBOX_BRIDGE`,
  `_SUBNET`, `_RANGE`, `_GATEWAY`, `_RESOLVERS` (`config/network.go`); `deploy/host-setup.sh` reads the same names.
  Rejected: an Incus-managed bridge with an Incus ACL (a second firewall manager on a host whose firewall must stay
  as it is); `enable_icc=false` (loads `br_netfilter` host-wide, changing bridged traffic for every container); a
  firewalld zone of its own for `flowbr0` (conflicts with Docker's runtime zone membership).
- **Host additions**, by the owner's hand with `deploy/host-setup.sh` (preconditions in its header; baseline, dry
  run, verified diff, `OTHER_CHURN` names others' churn to show but not count; a third party's chain kept
  first in FORWARD is never guessed: while FORWARD jumps to a chain that is not Docker's and nothing is recorded,
  the setup refuses and asks for `BAN_CHAIN=<name>` (kept first before and after) or `BAN_CHAIN=` (none), and
  records the answer; a recorded name must exist and be first, `BAN_REQUIRE=1` refuses without a name) and reversed by `deploy/host-teardown.sh`: firewalld policies `flow-sb-host` (range → host rejected),
  `flow-sb-docker` (range → other Docker bridges, also the routed hairpin back
  onto `flowbr0`: other containers on the bridge, the image builder) and `flow-sb-lan` (range → 10/8, 172.16/12, 192.168/16, 169.254/16 with cloud metadata,
  100.64/10 behind the host, which it forwards otherwise: measured; so resolvers must be public or on the sandbox
  subnet, the config refuses others); one `DOCKER-USER` rule against published ports of other containers (firewalld accepts
  DNAT'd traffic before any policy), kept by the unit `flow-sandbox-published.service` (inserts it after Docker,
  before Incus; no ExecStop, so a Docker stop leaves it: measured without a gap across restarts and a simulated
  boot), effective only while FORWARD jumps to `DOCKER-USER` before `DOCKER-FORWARD` (the scripts check; once seen
  reversed in the lab until Docker restarted); the IPv6 table and sysctl above, kept by
  `flow-sandbox-ipv6.service` (bound to Docker like the rule's unit, before Incus; measured across a Docker
  restart, a firewalld reload and `docker network rm`/`create`, after which the sysctl is back at 0 until the unit
  runs again and the table holds alone); Incus ordered after Docker; Incus' API on the sandbox network's
  gateway (`INCUS_LISTEN`, `172.30.0.1:8443`): Flow's container cannot reach the host's loopback, the sandbox is
  refused there by `flow-sb-host`, and every other container (all Docker bridges are in zone `docker`) by
  `flow-sb-incus`, which lets only Flow's static address (`CONTAINER_ADDRESS`, `172.30.1.2`, outside Docker's and
  the sandboxes' ranges) through, and for a wildcard `INCUS_LISTEN` refuses IPv6 to the port from every container
  (every wildcard spelling binds `*:port`, measured; Flow dials over IPv4); matched by source address, so a container on `flow` with raw sockets could forge
  it or take the address over on the bridge (not measured); Incus' client certificate stays the other bar. `flow-incus-listen.service`
  sets the listener again once Docker made the bridge (Incus binds a missing address once more after 30 s, then
  never; measured);
  the restricted project, which needs `restricted.devices.nic=allow` (a restricted project refuses NICs on an
  unmanaged bridge; measured). Owner's risk, measured on Incus 6.0.4: `allow` also lets the certificate's holder
  attach a NIC to any host bridge (other Docker networks, filtering off) and use macvlan, ipvlan, routed, p2p and
  physical (a host interface moved in); host disks and privileged containers stay refused. Nothing narrower
  exists: the values are `block|managed|allow`, a restricted project must have its own profiles, and under
  `managed` even the admin cannot put the bridged NIC into its profile.
- **Guest configuration** from outside, no exec: before every start Flow writes eth0's systemd-networkd unit
  (`layout.NetworkConfig`: address, gateway, resolvers, `LinkLocalAddressing=no`) with the file API, which works on
  stopped containers. The base image has no DHCP unit and no address of its own.
- **Address.** The sandbox has one fixed address, `BACKEND_SANDBOX_ADDRESS` (default the range's first usable), in
  the range (never `.0`/`.255`, the gateway, a resolver or the image builder's, `sandbox.Network.BuilderAddress`),
  set on the NIC before every start. The address pool is gone: with one sandbox there is nothing to assign.
- **What the sandbox reaches** (measured from Flow's own sandboxes): internet and public DNS; nothing on the host (any
  address, loopback-bound services, IPv6); no container of another Docker network, published ports included; no
  private, link-local or shared network behind the host; nothing on `flowbr0` through the gateway (other containers on the
  bridge, the image builder); with a
  foreign source address or MAC nothing at all. Flow (and a
  container on `flow`) reach flowd in the sandbox. In production the sandbox also reaches every container on
  `flow` at L2: the host has no `br_netfilter`, so bridged frames meet no firewall (the lab blocks them only
  because its kernel has it). Hence: Flow's browser API is never served there
  (`sandboxes.OffSandboxNetwork`, which also refuses IPv6 link-local addresses, and the config refuses a
  `BACKEND_ADDR` on the subnet; it judges addresses, not the interface a request came in on, so global IPv6 on
  Flow's `flow` leg would pass: the bridge's IPv6 drop and Docker's `disable_ipv6` on that leg are the bar), and
  everything listening
  on `flow` authenticates; flowd's own API takes only Flow's token. The guard judges the local address
  as well, so Flow's container must also be on the reverse proxy's network and the proxy must reach it there
  (Traefik: label `traefik.docker.network` naming the proxy's network, else Traefik may pick the `flow` address):
  a container whose only network is `flow` refuses every request but loopback ones, and logs that as an error at
  start.
- **Ports.** One network namespace for every project's sessions, no isolation between sessions: two that bind the
  same port get a plain "address in use". A port opened by a session's processes is attributed to the session by
  its cgroup; a Flow unit counts only directly in `/system.slice/`. Docker runs rootless as the agent: its own dockerd in a systemd user unit
  (`/etc/systemd/user/docker.service`, `user@65532.service` through linger, sub ids 100000-165535), socket
  `/run/user/65532/docker.sock`; the rootful `docker.service`, `docker.socket` and `containerd.service` are masked,
  `/var/run/docker.sock` does not exist. flowd (root) tells a rootless image by that unit file and uses the agent's
  socket; an older image keeps rootful Docker until its sandbox is rebuilt. Container root is the agent's uid on
  bind mounts, other container uids are sub ids (100000+); native overlayfs with the containerd snapshotter, no
  penalty against rootful (pull 5.98 s vs 5.85 s, measured). Ports below 1024 stay publishable (the image sets
  `net.ipv4.ip_unprivileged_port_start=0`). `--network host` and host-gateway work (measured). `--network host`
  is Docker's detached network namespace mode: the container's listener answers on the sandbox's 127.0.0.1 and
  shows in its socket list. host-gateway goes through rootlesskit's host loopback
  (`DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false`, `host-gateway-ip` 10.0.2.2), so a container reaches
  sandbox servers, also ones bound to 127.0.0.1; without both it is docker0 inside rootlesskit's namespace and
  reaches none. The price: every container, and every `docker build` RUN step, reaches every listener on the
  sandbox's 127.0.0.1 through 10.0.2.2, which rootful containers on the bridge could not. The two that matter ask
  for a credential (flowd's 7433 its bearer token, `opencode serve`'s 4096 its password); a session's dev servers
  bound to loopback are reachable from its own and other sessions' containers. `--privileged` containers run inside the agent's user namespace. A
  published port's listener is `rootlesskit` in the agent's user manager
  (`…/user@65532.service/app.slice/docker.service`), containers sit in
  `…/user@65532.service/user.slice/docker-<id>.scope`. A port Docker publishes is attributed
  through the container's compose label `com.docker.compose.project.working_dir`, matched to the session's
  worktree; a container without that label (plain `docker run`) is attributed to no session. Compose names a project after its directory's basename (`<repo>`), so two checkouts of a repository with the same
  name (two sessions on one repository, as today within a project, or two projects) share a compose project in the
  one Docker daemon. Flow sets no `COMPOSE_PROJECT_NAME`; accepted, as on a laptop. So an archive removes a
  session's containers by ID and leaves the project's volumes and networks (see "What an archive ends").
  flowd's `GET /v1/ports` lists them (`flowdproto.Listener`, sorted by port): it reads `/proc/net/tcp{,6}` and the
  socket owners' cgroup, comm and cwd on request only, cached 1 s, no poller. Only processes in a session, terminal,
  job, `flow-opencode` or Docker unit count; flowd's port 7433 and opencode serve's 4096 never. Attribution: the
  session unit's id; a terminal's session; a cwd inside a claimed session directory; for Docker's listener the container
  publishing the port (Engine API on the agent's socket, compose working_dir inside a session directory). Docker
  unreachable → no session, never a failed scan. An unattributed listener of `flow-opencode` is a stray
  (`Listener.stray`): the one unit runs every OpenCode session and only the cwd tells them apart, so a server started
  outside the session directories (`/tmp/opencode`) belongs to an unknown session. No archive ends it: processes are
  found by cwd. One more socket on the port from a Docker, job or terminal unit keeps it shared.
  `/v1/ports/<port>/…` (any method, WebSocket upgrades included) proxies to that port on the sandbox's loopback
  (127.0.0.1, ::1 when that refuses), behind the same bearer token, only for a port the cached scan lists; any other
  is 404, refused and not listening alike, a dead upstream 502. The path below the prefix reaches the app with
  `Host: localhost:<port>` (Vite refuses unknown hosts); `Authorization` and `Flow-Protocol` never do. No timeout,
  streams flush at once (SSE, HMR). The client's `Port(port)` is the matching reverse proxy, flowd's answers as
  they are.
- **Sandbox egress** (`BACKEND_EGRESS_PROXY`, default off). On, the sandbox reaches the internet through Flow
  (`internal/egress`), no TLS interception. The proxy listens whenever `BACKEND_EGRESS_LISTEN` is set, switch on or
  off: hosts started while it was on keep the proxy in their environment until they end, so switching off must not
  cut them; the switch only tells flowd what to do (below). One decision per target
  (`egress.Decide`: host, port; who asked changes nothing): denying rules, the built-in list (agents' APIs, GitHub, the registries),
  allowing rules, the hour's allowances, then the mode: `off` (allow, log as `unlisted`), `ask`, `strict` (refuse);
  one mode for the whole sandbox, `owner_profile.egress_mode`, default `off`. A rule without a port is 443 and 80; an
  answer for another port stores that port, or the retry would ask again.
  Rules (`egress_rules`, kind `host`: a host, `*.domain` or a label glob, allow or deny; kind `net`: an IPv4 address or CIDR
  network, deny only, refused after resolution in every mode like the built-in refused classes, even for an allowed
  host) hold for the whole sandbox; the project that asked first
  is only noted, and its delete takes its rules in the same transaction (foreign key, cascade): another project's
  next connection asks again. Mode `ask`: the connection is held while the owner is asked, about 25 s on Way 1 (gh,
  Go, Chromium, apt wait 30-60 s on a CONNECT) and 8 s on Way 2 (Node and docker pull give up their TLS handshake
  after 10 s, measured), told apart by flowd's `Flow-Intercepted` header on its CONNECT (a client faking it only
  waits shorter); then refused. The question stays open 10 min, one per host and port however many connections ask
  (`egress.asked` / `egress.settled` on `/api/events`, a needs-you push note); the answer counts for the next try.
  Always and Block store a rule, Allow for 1 h is an allowance in memory only (a restart forgets it, nothing
  saved). Label glob (`build*.example.com`, `*` any text inside the first label, at least 3 other characters
  there): numbered sibling hosts (Azure's `productionresultssaN.blob.core.windows.net`) would otherwise take a rule
  and a question each. Flow suggests one (the first label's single digit run as `*`) on a question while an allowing
  rule for the port or another open question shares it (answer `pattern`), and in the overview's `merge` for two
  or more rules; never widens by itself. A stored glob removes the single-host rules of its verdict and port it
  matches. Every change (answer, rule by hand, removal, mode) settles the open questions it now decides. Questions
  block no turn and do not count as busy. Rules and mode are read from memory per connection, written through to
  the database first.
  Descriptions: each host or pattern gets a few words on what runs over it, from the helper model (task
  `egress_hosts`, 20 hosts a call) in the background, never on the hold; wanted on a question, a host rule put and
  every read of the lists (rules, recent log, built-ins, questions: the backfill). Kept in `egress_hosts` and
  memory; an empty (or null) answer (the model does not know it) is kept and never asked again, a host left out is
  asked again after 10 min. A failed call stops the drain: its batch and every host still queued wait 10 min. At most
  30 calls a rolling hour (the sandbox names the hosts, it must not buy unlimited helper calls); beyond that the
  queue waits for the oldest call to age out. Hosts over 100 characters are not asked. At start, rows older than the
  log's 30 days whose host is no rule, no log host and not built-in are pruned. `egress.described` (no payload)
  tells clients to re-read the lists; a client re-reads on every stream reopen too (no replay). `egress.unseen`
  carries the count of unapproved host:ports (unlisted, refused, waiting; a preview host the proxy lets through as
  Flow's own is none) first seen after the owner last opened the Unapproved tab (`owner_profile.egress_seen_at`, same
  on every device), counted again at each change and once a minute (entries age out of the 7 days, an hour's allowance
  ends), sent when it changes; a client re-reads `GET /api/egress/unseen` on stream reopen. First seen is the start of
  the host:port's current run over the 30-day log (a silence of over 7 days starts a new one), so a host knocking daily
  stays seen while the window moves; the tab posts back the time of its read, and a row is stamped when handed to the
  recorder (after the lookup; a held connection from its arrival), so nothing recorded after the read is marked seen.
  Hostnames go
  to the helper's provider; without `BACKEND_HELPER_MODEL` nothing is asked, stored texts are still served. Whatever the decision, the target check holds: Flow resolves the name itself (IPv4 only) and
  dials exactly the address it checked, over IPv4 only; IP literals are refused (the interception pool
  `198.18.0.0/15` with them), and so is a name with any address that is private, shared, loopback, link-local
  (metadata), multicast, reserved, on the sandbox subnet, Flow's own public address (the A records of
  `BACKEND_PUBLIC_FQDN`, and of `BACKEND_PREVIEW_DOMAIN`'s apex when it differs, read at start and every 10 min) or
  in a `net` rule, so rebinding onto the bridge or the host fails.
  Preview hosts (`preview-<short>-<port>.<BACKEND_PREVIEW_DOMAIN>`, exactly that shape) on 443 and 80 are Flow's
  own: allowed in every mode without a rule or a question (owner rules are not consulted), and exempt from the
  own-address refusal only, so an agent can open its own preview; other ports and other names on that address stay
  refused. The proxy sees no further than the CONNECT target: inside the tunnel a client can name Flow's public host
  (SNI, `Host`), so the front door is reached like from the internet, guarded by Flow's sign-in alone.
  The proxy listens on `BACKEND_EGRESS_LISTEN` (production `CONTAINER_ADDRESS:3128`; flow-dev, Flow on the host,
  the bridge's gateway), the address the sandbox dials too, and serves only the sandbox's address; anything else is
  closed unanswered. CONNECT and plain http; a refusal is a 403 with a short reason (clients show "Forbidden" or
  "tunnel failed", measured). A CONNECT is dialed before the 200: a client that leaves cancels the dial. Origin:
  `Proxy-Authorization` Basic user `s-<session id>` with an empty password (git, wget and pip need the empty
  password; git also `GIT_HTTP_PROXY_AUTHMETHOD=basic`), looked up to its project; none or an unknown one is an
  unknown origin, never a 407. The session id is no secret, only a label. Every decision goes to `egress_log`,
  aggregated in memory per UTC day, host, port, verdict and project and written in one transaction every 30 s
  (at most 10'000 distinct rows between writes), 30 days kept; a deleted project's rows keep their counts without
  it.
  Two ways in, one decision. Way 1, the explicit proxy: with the switch on, Flow's push carries `Env.Egress` (proxy,
  sandbox address); session, terminal and job units get `HTTP(S)_PROXY`/`http(s)_proxy` (`s-<session>:@` for a
  session's or terminal's, none for a job), `GIT_HTTP_PROXY_AUTHMETHOD=basic`, `NODE_USE_ENV_PROXY=1`,
  `NO_PROXY` with loopback, the private ranges, `.local`/`.internal`/`.localhost` and the sandbox address (the proxy
  would refuse them; Node honours no CIDR there); `flow-opencode.service` the same without userinfo (in its
  `opencode.env`; the restart a change owes waits for every running OpenCode turn, unbounded, since either way
  works meanwhile), flowd's own git calls too. Docker gets none: Way 2 carries it. Way 2, everything else
  (`internal/egressd`, flowd as root in the sandbox's netns): flowd's DNS on `<sandbox address>:53` answers A for a
  name under an ICANN TLD with a fake address from `198.18.0.0/15`, stable per name (map on `/run/flow`, so a flowd
  restart keeps it; an address a connection used is held 24 h, one never used is free again 5 min after it was
  last handed out), AAAA and every other type empty, anything else NXDOMAIN (compose service names leak to it:
  measured); an nftables table `flow_egress` (google/nftables, replaced whole, so restarts are idempotent) redirects
  TCP to the pool to flowd's listener on 7435 (nat output and prerouting) and rejects UDP to it (QUIC falls back);
  the listener reads `SO_ORIGINAL_DST`, maps the address back to its name and opens `CONNECT name:port` at Flow
  (unknown origin), a refusal is a TCP reset. flowd engages only after a probe through the proxy got its 204
  (`egress.ProbeHost`): DNS and listener, then the rules, then eth0's resolvers through a networkd drop-in on `/run`
  (`networkctl reload`, running downloads survive: measured); off in reverse. A failed probe leaves the sandbox as
  it was and retries every 30 s, so a wrong address or a missing firewall hole never cuts running work off. Listeners
  that fail to start on a change of an engaged setting fail closed: rules and resolvers stay, no DNS until a retry
  engages, never direct past the deny rules. The
  base network file keeps the real resolvers; the setting is kept on `/run`, so a restarted flowd re-engages before Flow
  pushes; it first takes the earlier flowd's rules and drop-in away (nobody listens behind them) and engages again
  only after its probe passed. Units read the proxy at their start: those
  started while on keep it after the switch goes off, which is why the proxy listens as long as the address is set.
  `GET /v1/egress?direct=<ip:port>` reports engaged, DNS, listener and what a direct connection to that address
  did: reached, refused (a reject, unreachable or reset came back) or unknown (a timeout: a dropping firewall and a
  dead uplink look alike). Flow names an address of github.com (built-in, so every network reaches it; `1.1.1.1:443`,
  flowd's fallback when github.com does not resolve, is often filtered and reads as unknown); Flow asks 20 s after
  each bring-up and every 10 min. The lock's state for the settings page:
  `locked` (refused), `not_locked` (reached: host-setup's `flow-sb-egress` missing), `proxy_down` (Flow's listener
  or flowd's DNS and interception not running, or Flow's own public address not resolved yet: looked up before the
  proxy listens, retried every 30 s), `unknown` (sandbox not warm, no answer, timeout), `off` (switch off).
  Turning `proxy_down` or `not_locked` sends a system push note, once per bad state: a sandbox stop and start in
  between (unknown) is no change, only a good state is. The lock itself is the host's
  (`EGRESS_LOCK=1`, docs/deploy.md): the sandbox's address reaches nothing outside its subnet, DNS included.
- **Missing bridge.** `docker network rm` deletes `flowbr0` even with the sandbox attached; it runs on, cut off,
  and Incus never re-attaches it. Flow checks the bridge's ports before every bring-up: bridge missing → the
  sandbox is `failed` (`sandbox_network_missing`), nothing is created, started or delivered and nothing retries by
  itself; bridge back but the sandbox cut off (or on another address than the configured one, which is
  `sandbox_unavailable`) → the next bring-up restarts it onto the bridge (`Warm` only reports it). A cached flowd
  connection is handed out only while the instance runs, carries its address and is a port of the bridge.
- **Limits.** Sandbox memory = host RAM less `BACKEND_SANDBOX_MEMORY_RESERVE_MIB` (default 4096), host RAM read
  from Incus `GET /1.0/resources` at every create and start (the restricted certificate may read it, measured).
  Host RAM less the reserve below 2048 MiB, or host RAM unreadable: the bring-up fails (`sandbox_unavailable`), never
  a limit of 0, which would mean none. (One project's full check peaks at about 4 GiB, page cache included, so a
  sandbox limit below 4 GiB fits no full check.) `BACKEND_SANDBOX_CPUS` 0 (no cap; a 4-CPU cap held a race-enabled
  gate at its quota for about 10 min). With CPUS 0 the sandbox is pinned (an Incus CPU set, cpuset) to
  all host threads but the lowest `BACKEND_SANDBOX_RESERVED_CPUS` (default 1), so the host keeps a thread however
  much builds; an explicit count is a plain number, which Incus load-balances over every thread as before. Reading
  the host's threads needs /1.0/resources; without it, no reserve (no limit). Both limits are set at create and
  again before every start, so a changed setting reaches a stopped sandbox (a CPU count of 0 moves it to the
  reserve's set); the CPU and process limits (below) also live at every bring-up of a running instance, memory not (a lower
  memory limit live would OOM-kill running work). Per session unit (the host and everything its agent runs):
  `BACKEND_SESSION_MEMORY_MIB` (default the sandbox's host-derived limit less 1 GiB, `config/limits.go`, resolved
  at each bring-up from the host RAM it reads, so a host with other RAM counts from the next bring-up without a
  restart of Flow; sessions start only after a bring-up; owner decision: one session may use nearly all of the
  sandbox), `BACKEND_SESSION_CPU_PERCENT` (default none; all but one of the
  sandbox's CPUs × 100 when the sandbox has a limit), `BACKEND_SESSION_TASKS_MAX` 4096, `MemorySwapMax=0`; never
  above the sandbox's. Session units already running keep the quota they started with until their host restarts.
  Processes: sessions, terminals and setup jobs are capped per unit by `TasksMax`, but a `docker run` from a session
  lands in the agent's user slice (`user-65532.slice`), outside every session unit's `TasksMax` (the image lifts
  the slice's default `TasksMax`, systemd's 33 %, measured 10'813 of 32'768; its user manager is delegated all of
  the sandbox's controllers, cpu, cpuset, io, memory, pids, so container limits apply as under rootful Docker), and
  the agent can
  start units of its own in its user manager (`systemd-run --user`), outside its session unit's limits; the
  instance as a whole, inner Docker and those units included, is capped by
  Incus `limits.processes` (`BACKEND_SANDBOX_PROCESSES`, default 32768: eight sessions at 4096; 0: none; a value
  below `BACKEND_SESSION_TASKS_MAX` plus 1024, or any value with sessions unbounded, refuses Flow's start), set at
  create and before every start. It also reaches a running sandbox at Flow's next bring-up of it (a Flow restart
  does one), without a sandbox restart; a value not above the sandbox's current process count waits for the next
  start (a `pids.max` kills nothing, but one below the count fails every fork). Measured on
  Incus 6.0.4: without it the instance's `pids.max` is `max` and a loop in an inner container reached 10'678
  processes in 12 s, still growing; set through Flow's restricted certificate it took effect at once.
  The per-session cap does not protect the sandbox: with sessions of every project in one sandbox, several together
  can reach the sandbox limit. So `flowd.service` gets `OOMScoreAdjust=-900` (session and terminal units keep the
  default; sessions run as their own units, so nothing inherits it): the kernel's OOM killer takes a session's
  processes, not the supervisor, and a hit kills one session's work, not all of them. `flow-opencode.service` keeps
  the default: the OpenCode agent's shell commands (builds, tests) are its children and would inherit a lower score,
  so the kernel would kill Claude sessions' processes first.
- **No memory admission.** With one sandbox sized from host RAM there is nothing to admit:
  the `sandbox_memory_full` error code is gone. Kept from
  their measurements: a limit is a cap, not a reservation (owner decision: no fixed allocation; measured idle: empty
  96 MiB, one idle session 240 MiB, three 763 MiB); the instance state's `memory.usage` is `memory.current` with the
  page cache in it (measured, Incus 6.0.4: an idle sandbox just booted 270 MiB, 210 MiB of it inactive file cache),
  so a working set needs Incus' metrics (`/1.0/metrics`: `MemTotal − MemFree` less `Inactive_file`); Incus'
  project `limits.memory` counts stopped instances too (measured); host-setup sets none.

## Lifecycles

**Sandbox.** One instance, `flow-sandbox`. none → `setup` (Incus create from the base image, limits, home
and work volume, NIC on `flowbr0` with its configured address, start,
push flowd, `Hello`, `PUT /v1/env`, clone every project's repos not yet on the work volume, run each `.flow/setup.sh` as a flowd job, see
"Setup scripts") → `warm` → `stopping` → `stopped` (filesystem kept) → `setup` again on demand (no re-clone, an
unchanged setup script not run again). The sandbox stays up: it stops only by hand or for a rebuild; there is no stop of the
whole sandbox for memory (the earlier least-recently-used stop is gone).
While a bring-up or a project's setup works, the API's `Sandbox.step` names the phase (`create`, `start`,
`connect`, `flowd`, `env`, `checkout`, `setup_script`), `stepRepo` the repository of the last two and
`stepProject` its project's id (several projects may hold one repository); absent when none runs. In memory only
(no column): each piece of work (the bring-up, each project's sync, which run at once under their project's lock)
owns its step and drops it when it ends, failed or not; the latest one that names a step is reported. An outcome
that ends the instance's work (stopped, failed, the instance dropped) blanks every owner's step; a warm one leaves
a project's sync running under its own lock with its step. A session's start (`ProjectReady`) names no checkout: its fetch of a set-up project is no setup
and publishes nothing; a script it really starts is named.

**Session idle.** Per session: a session's host stops after `BACKEND_SESSION_IDLE_STOP` (default 60 min, 0 off)
without activity: a command (message, reply, interrupt, settings), a log event, a `Touch` (a preview request),
attaching the session's terminal or typing in it (output alone does not count). An open turn at work keeps the host
however long it logs nothing (a long tool call). Waiting for an approval, a question or a plan does not count, nor do
those requests' resolutions or status changes: a turn waiting on the owner is stopped.
Work the agent scheduled keeps the host too, however long nothing happens (owner decision): while the session's last
`schedule.updated` is not empty (a pending `ScheduleWakeup`, a `/loop` or session cron), the idle stop leaves the host
running, since the schedules live in the agent process and a stop would silently drop them. The snapshot itself is no
activity, so an emptied schedule lets the usual clock stop the host. Flow keeps that state in memory from the mirrored
log; after a Flow restart it reads a candidate's log once (its last snapshot, none after a later host start) before
deciding. A host that ends (stopped, lost, the sandbox stopped) has nothing scheduled any more.
Running background tasks keep an active host the same way (the row's `background_tasks`, the last
`session.background` count, > 0): a dev server, watcher or build lives in the agent process and dies with it. The
count is the adapter's task table's; on OpenCode it includes a subagent's own background shell, which the
background stop does not cancel (`noStop`). Bounded
at 24 h without activity, so a count never brought back to 0 pins no host for ever. The count dropping to 0 is
activity, so the session's own period starts again then.
The sandbox stays up; a sandbox that does not run is never started for the rule. The stop is the host's graceful
shutdown: a running turn ends `interrupted`, an open approval `expired` (a later answer is refused
`request_not_pending`). An open plan or question stays open, status `plan`/`question`: its answer starts the
sandbox and the host again as for a message, and a turn that tells the agent, unless the owner's next message started
a turn first and expired it; another session's message waits in the queue behind it. The host started for the answer
stays up while it has a turn open, and is stopped again when the answer started none (a refused or duplicated reply,
an approval that only resolves); one whose answer
got no reply back (it may have been taken) is left running too. The clock lives in Flow's memory: a Flow restart restarts every clock, so a running host gets
a full period from the first look after the start. The session resumes on the next message.
After an upgrade, a host an older release started (flowd's session state names its unit's release, flowd's hello its
own) stops sooner: after 10 min without activity (`upgradeStopAfter`, owner's number), also with
`BACKEND_SESSION_IDLE_STOP=0`, since the rule serves the upgrade, not memory. Stricter than the idle stop: no open turn
at all, so a pending approval, question or plan is never expired for it; scheduled work and background tasks keep the
host as above, and so do the owner's bash-mode runs still running or detached (flowd's session state counts them:
the host's hello, or for a host from before its log since its start), up to the same 24 h. A host with a dev server
stays on the old release until it stops otherwise (accepted: the dev server would die). Only the host stops: the session's terminals run on, on their own units. The next message starts
the new release with resume. Flow asks flowd only for a session quiet that long and otherwise stoppable, and
remembers a host found current (or not running) against flowd's release until the host starts or stops: a running
host never changes its release.

**Janitor.** The sandbox is long-lived and fills its disk unseen (measured: 6.0 GB in 51 flowd releases of ~480 MB
in one dev sandbox). flowd's `POST /v1/janitor` removes every release under `/opt/flow/releases/` that nothing
holds: not the `/opt/flow/bin` target, not flowd's own, none a live process runs from or names on its command line
(`/proc/*/exe`, `/proc/*/cmdline`), none a loaded `flow-*` unit's `ExecStart` names, none younger than 15 minutes;
a keep-set it cannot read whole removes nothing. Then, when `docker info` answers, `docker image prune -af` and
`docker builder prune -af` (both `--filter until=168h`) and `docker volume prune -f` (anonymous volumes only), all
four as the agent against its daemon (rootful on an older image), and a
retry of every OpenCode delete left in `/var/lib/flow/opencode-drop/`. Last, each of the home volume's build caches
(`cache/go-mod`, `cache/npm`, `cache/go-build`, `cache/golangci-lint`, nothing else below `/srv/flow-home`) larger
than `BACKEND_JANITOR_CACHE_GB` (default 10, 0 off) is emptied on its own: every entry is moved into
`cache/.janitor-trash/` (root 0700, refused when a link or not root's) and deleted there, never through a link, so a
build that starts meanwhile finds an empty cache, never a half-deleted one; the directory with its owner and mode
stays. What a pass leaves in the trash the next one finishes, whatever the sizes and whether or not the sandbox is
quiet; that trash goes first, the sizing after. A cache is emptied only while the sandbox is quiet: no session host,
no job and no terminal unit active or activating, and no process of `flow-opencode.service` working in a session
directory (an OpenCode agent's `go test` or `npm ci` is a build like any other; serve itself does not count); a
question that fails counts as busy. The sandbox is asked again right before each cache is moved. A cache left for
that reason, or not wholly moved or deleted, is reported deferred. flowd keeps in memory which caches its last sizing
found over the limit: while any is left and the sandbox is busy, a pass reports them deferred without sizing again
(the hourly retry stays cheap); a cache emptied or measured under the limit leaves the set, and after a flowd restart
the next pass sizes. Flow runs it
every `BACKEND_JANITOR_HOURS` (default 24, 0 off; first pass 5 minutes after start) on the sandbox while warm and
running (a stopped one is never started for it) as two calls: releases and OpenCode retries under the sandbox's lock,
the one its delivery of a release holds, then Docker and the caches without it (a prune may take minutes and must
not hold up a session's start). While the last pass deferred a cache, a cache-only call follows every hour until one
defers none; that state is in memory only, a Flow restart starts over with the first pass. After every bring-up it
makes only the first call (right after a start every container without a restart policy is exited, so its image
would look unused). One `janitor` log record per sandbox and run. The Docker call also removes, through the Engine
API: never a stopped container whose Compose directory (`com.docker.compose.project.working_dir`, gone or not) or a
bind mount lies in a session directory that still exists (it goes with the session's archive; session directories
that cannot be read protect every container); of the others, one whose Compose directory is gone at once, any other
14 days after it ended (never started: after its creation); each with its anonymous volumes and without force, so one
started since the listing stays (Docker refuses it). Containers are matched by directory only, never by Compose
project name. Docker keeps no last use of a network or a volume, so flowd records what it sees per pass in
`/var/lib/flow/janitor/docker.json` (an entry lives only as long as its network or volume; a file of another format
starts empty). A network goes once passes spanning 14 days saw no container, stopped ones included, attached (one
attached again starts over: a network used now and then, `external` or `docker run --network`, survives the gaps):
not `network prune`, which counts only running ones and would leave a stopped stack unable to start; Docker's own
`bridge`, `host`, `none` never. A named volume goes after 14 days without any container referencing it and without
any of its files read or changed in that time (a local volume's mountpoint only; any other counts as in use; the file
times catch use by short-lived containers between passes; a volume referenced again, or whose files were used,
starts over). A volume a container of a live session referenced (by its Compose directory or a bind mount, never by
name: two sessions of one repository share a Compose project name and so a volume name) remembers that session
directory: while it exists the volume stays and its 14 days do not run, so a session's database survives `docker
compose down`; once the directory is gone (archived) they start. A directory re-created under the same name protects
again. Never touched: running containers (no `container prune`, no `system prune`), metering. At every start Flow also lists its Incus project and logs every instance no sandbox row names
(`janitor: orphan instance`), whatever the interval; it never deletes one, since a dev and a production Flow may
share the project. Everything is best effort and logged. `/tmp` and `/var/tmp` are not the janitor's: the image
has systemd-tmpfiles age them (files untouched for 7 and 14 days, `/etc/tmpfiles.d/tmp.conf`).

**Server log.** Flow keeps its own log (`internal/logstore`). `http_request` lines are written for every host but
preview hosts (see Previews). stderr stays byte for byte what it was; a tee on the
slog handler queues every record from info up (`http_request` only from warn, or every request would push the rest
out) for the `log_records` table, redacted (`internal/redact`: bearer tokens, URL userinfo, `ghp_`/`github_pat_`/
`sk-ant-`… tokens, Flow API tokens only in their exact shape `flow_` + 52 base32 characters, so `__Host-flow_session`
stays), attrs flattened (`a.b`) and capped at 4 KiB per value. Each record has an `area`, the part of the server that
logged it (`credentials`, `helper`, `configsync`, `github`, `sandboxes`, `sessions`, `auth`, `janitor`, default
`server`; a record's own `area` beats its logger's); top-level `project`, `sandbox` and `session` attrs fill columns
of their own. The janitor
tags each pass's records with a `run` id (`start` after a bring-up). One writer inserts in batches (every second or
256 records) and prunes at start and hourly: 14 days, at most 50 000 rows. The queue holds 4096 records and never
blocks a caller: past it records are dropped, counted, and reported as one `log records dropped` record. Records
logged before the database opens wait in the queue; without `BACKEND_INCUS_URL` there is no database and no writer.
The writer's own failures go to stderr only, never through slog. The `logs` area serves them: `GET /api/logs` pages
the stored records newest first (`before` id, `limit` up to 500, minimum `level`, exact
`area`/`project`/`sandbox`/`session`, `q` a substring of msg or an attr value, any case; `more` says older ones
exist), with `after` oldest first from that id on (`more` says newer ones remain), empty before the database opens.
Every committed batch is announced on `/api/events` as one `{kind: "log.recorded", logId, level}` frame, its newest
id and highest level (a frame per record would overflow the subscribers' 32-frame buffers and drop the other app
events with them), so a viewer follows live by paging `after=` its newest id until `more` is false.
`GET /api/sandbox/journal` reads the warm sandbox's journal through flowd (`unit` flowd, opencode,
docker (the agent's user unit, `_SYSTEMD_USER_UNIT=docker.service _UID=65532`, plus the user manager's lines
about it, `USER_UNIT=docker.service`; rootful `docker.service` on an
older image) or `session:<id>`; newest `lines`, 500 default, up to 2000; `since`), redacted the same way; it never starts a
sandbox, so a token reader cannot bring one up.

**Session.** create (DB row, name, branch) → worktrees on fresh `origin/<default>` → `PUT /v1/sessions/{id}` starts the
host → `session.started` → turns → idle, the host alive until the 60 min idle stop (see "Session idle") → archive (`DELETE /api/sessions/{id}`)
closes the session's terminal (a shell would keep its credential), stops the host and drops the session's work,
then publishes `session.removed` and ends the session's follower. The owner archives main sessions only: a child is
`conflict`, it goes with its parent, ended before (`end_session`) or not; one whose parent is archived or gone the owner
archives like a main session, nothing else would. The archive takes every session the main session
started along, with worktrees of its own or not: it waits for a `create_session` under way (one that waited for the
archive is `session_archived`), stops them all, removes the main session's directory, archives each of them, then the
main session. A failure up to that removal archives nothing, one after it fails the archive. A build session and the
spec session it was started from (`spec_id`, both ways, every build of a spec from before the rule of one) and
the build's revisions (`revision_of`; an open one's link counts only from the build's side) are one group (`groupOf`): archiving either archives all of it not archived yet, each with the sessions it started, builds
first (a fork works in its spec's directory). Locks: `children-<member>` of each, their sessions, the members, by id.
Without `drop` every one is stopped, then the check sums them all (`groupLoss`; a fork's is empty, its worktrees are
the spec's), so the group goes as a whole or, with work to lose, not at all; `archive-check` reports the same sum.
A failure after the first member's removal leaves the rest live: archiving any member again, an archived one too,
archives what is left. Each member and started session is announced `session.removed`. A spec not built archives
alone. Archive is the owner's drop (confirmed in the UI):
worktrees go dirty or not, branches with commits of their own or not, then the session directory and its claim, and
the agent's state, best effort (a failure is logged, never the archive's): Claude's `projects/<cwd>/<id>.jsonl`,
`projects/<cwd>/<id>/` and `session-env/<id>` (an emptied `projects/<cwd>` too; links on the way are not
followed), the SDK recording (`sdk.jsonl`), and an OpenCode session's `ses_<id>` on opencode serve (`DELETE
/api/session/{id}`; serve down or refusing leaves a marker in `/var/lib/flow/opencode-drop/` for a later retry,
serve is never started for it). The archive keeps the session's log directory (`events.jsonl`, `spec.json`, the
committed `attachments/`): the log stays readable for the archived session's final recap pass, and a retry after a
failed step reads `spec.json` to find the leftovers. flowd's `DELETE /v1/sessions/{id}/log` removes that directory
whole afterwards, under the same per-session lock as the archive. It refuses with `cleanup_incomplete`, removing
nothing, while the host unit runs or the claim of the spec's session directory still names the session (the archive
is not finished: retry it first); a log directory that is not there answers `not_found`, which counts as done; a
removal that fails is an error. The server calls it once nothing reads the log any more: the archive's cleanup is done
(`cleanup_pending` 0) and the final recap pass is closed (`recap_closed` 1), nothing else. A child has no recap, but
the owner reads it from its parent (a plan check, an implementer's turn) long after `end_session`: its log goes only
once its parent's `log_dropped` is set, whatever its own recap columns say; the parent's archive takes its children along, the next sweep drops their logs. Done or `not_found` sets
the row's `log_dropped`. An archive made with recaps off (no helper model) closes its pass itself, so its log is due
at once and a later switch to recaps finds nothing open; a row an earlier run left open keeps its log until a recap
pass closes it, also while recaps are off: one start without the helper model must not delete logs a final pass still
needs. Three callers, each re-reading that rule: the archive itself (after the follower ended), the close of the final
recap pass, and `sessions.Service.Sweep` after its cleanups (every bring-up and every `SweepEvery` while warm), which
retries what failed and catches rows archived before the column existed. A sweep drops at most 50 logs, longest
archived first (the next one takes the rest), and stops at the first failure that is not `cleanup_incomplete` (flowd
away, no route, a removal error) with one warning; the rows stay due. `cleanup_incomplete` sets `cleanup_pending`
again, so the next sweep retries the cleanup and then the log. Never before the final pass closed: that pass closes
on a log it cannot find, and would end without a recap. A pass that gives up (a log unreadable through every pause)
closes too, and its log goes: nothing reads an archived session's log after the close. The server's session stream
ends on a log flowd does not know once the row is archived (a live session's is dialled again), and flowd caches no
reader for a log directory that is gone. So an archived session keeps its row and any recap and recap entries in Flow's database, and
loses its log and attachments in the sandbox. A session directory whose claim names another session id, or a spec naming a
directory flowd did not make, is left untouched by the archive; what the archived session's id alone names goes all
the same (its Claude state, its OpenCode session on serve), and its log directory may be dropped. The confirm comes
from a check: flowd's
`GET /v1/sessions/{id}/archive-check` counts per worktree the changed files and the commits no remote holds that
`git cherry` finds no equivalent of in the base (a branch rebase-merged upstream counts none), plus the other entries
of the session directory; gitignored files (`.env`, local databases, build output) are not counted, or
`node_modules` would always ask, and the confirm says they go too. `GET /api/sessions/{id}/archive-check` reports
it, summed over the session and those it started (a repository in several of them once; one in the main session's
worktrees is not checked beside it). A `DELETE` without `drop=true`, under all their locks, first stops their hosts and
closes their terminals (nothing writes after the check), then checks the same sum: anything to lose answers
`work_would_be_lost` with the check and leaves them stopped, not archived (the next message to one resumes it; the
children's reports are held during the archive, and refused or failed the turns its stops cut off count as reported, or
a report would start the main session again); one check that fails fails the whole; a stopped
sandbox, which cannot be checked, answers the same with `reachable` false; a check that fails is `sandbox_unavailable`. Archiving never starts a sandbox (owner
decision): in a stopped one nothing of the session runs, so the row is marked archived with `cleanup_pending`, and
the sandbox's next bring-up (start, or Flow's reconnect) removes host and worktrees (`sessions.Service.Sweep`). Only
"not warm" with the instance stopped or gone, or "no sandbox", counts as stopped; a sandbox not warm by the records
(`failed`, say) whose instance may run, and any other failure to reach the sandbox, fails the archive. A reconnect
to a running warm sandbox that fails (a fetch, flowd briefly away) leaves it warm for the next try, whether the call
may start the sandbox or not; `failed` is recorded only when it was not warm before, the call had to create, start
or move its instance, or it is cut off from its bridge or on another address. Archive and
whatever starts the session's host or terminal hold one per-session lock, so a send in flight cannot recreate them
after an archive. A stopped host restarts on the next message with resume and logs `session.resumed`.

**What an archive ends.** The session's host unit with everything in it (the agent and every process it started);
every terminal of the session; for OpenCode, after the session is dropped on serve, the processes in
`flow-opencode.service` whose working directory lies in the session directory; Docker containers whose compose
`working_dir` label or a bind mount lies in the session directory, removed by ID (on a rootless image a daemon that
is starting keeps the archive pending; one stopped or failed with nothing starting it counts as nothing to remove). Volumes and networks stay: they
hang on the compose project name, which two sessions of one repository share (see "Ports"). A worktree holding
root-owned files (a container's bind mount wrote them) is removed by flowd as root. Limits: a process or container
with no tie to the session directory (a `docker run` without a bind mount there, a process started elsewhere) is not
found. An idle stop ends only the host unit and the terminals: containers and OpenCode processes stay, since the
session may go on. A cleanup that fails after the host stopped leaves the session archived with its cleanup pending
(a warning in the log), retried at each sandbox start and every 10 minutes while it runs (`Sweep`, never starting
a stopped sandbox for it), one warning per session and failed try.

**Session flags.** The owner pins a session (`pinned`) or sets it aside (`settled_at`) through `PATCH
/api/sessions/{id}`: both touch only the row, never start a sandbox or move `last_activity_at`, and exclude each
other (setting one clears the other; both in one request is `invalid_request`). Set aside is not archived: host,
agent and worktrees stay as they are. A session that is working, queued or waiting for the
owner (approval, question, plan), or has a child not archived that is, is never set aside: `conflict` (field
`settled`), guarded in the UPDATE itself against a status mirrored meanwhile; a failed one may be. A child (a session
another one started, also once that one is archived) belongs to its parent: pinning it, setting it aside or giving it
a title is `conflict` (that field), clearing a flag is not, and it is never marked unseen. The mirror clears `settled_at` on whatever needs the owner: a turn start, a status approval, question, plan
or failed, and an unseen mark the owner has not seen yet (`seen_seq` below the event's seq); a set-aside session
never hides one. Bringing a session back, pinning it, or a seen mark that
clears `unseen` stamps `unsettled_at`. The server sets aside by itself, hourly, a session quiet for
`BACKEND_SESSION_SETTLE_DAYS` days (default 7, 0 off; `sessions.Service.RunSettle`) and announces it. It skips a
child, one that is pinned, unseen, working, queued or waiting for the owner, one whose `unsettled_at` falls within
those days, and a parent while a child of it, not archived, is not idle, done or failed. A schedule's run that ends
`changed` sets its session aside at once and then marks it seen, and counts on Schedules until its page is opened,
unless the owner took it over (`SettleIf`; see "Schedule worker"); a signal's run that ends `changed` sets its
session aside the same way, and while its project may not release and deploy the target counts on Signals until the
owner acknowledges it ("Signals"). The owner's build, once created from a spec,
sets the spec aside (`settleBuilt`, `SettleIf`) and then marks it seen, pinned or not: the settle clears the pin,
as frozen it is a line under its build with no action to unpin; a refusal (busy) or failure is logged and the build starts anyway. A
revision sent to its build is set aside so too (`settleSent`), the send kept on a refusal. Archived sessions are out of
the sidebar's list and come from `GET /api/sessions?archived=true`, each with its `archivedAt`, children left out.

**Session title (helper model).** Without an owner's title it is the first message's first line (`title_source`
derived), and name, branch and worktree directories are made from it at creation. A build from a spec takes the
spec's title instead, with or without a text of the owner's, and the helper is not asked: the plan is the task, the
text a note to it. With a helper model
(`BACKEND_HELPER_MODEL`, the key in llmwire's own `LLMWIRE_<PROVIDER>_API_KEY`, read by llmwire and checked at
start; `internal/helper` over llmwire, never Anthropic) Flow then asks it once in the background for a
short title from the message's first 2000 characters (20 s, no retry); the answer passes the owner's title rule and
replaces the title only while `title_source` is still derived, in the UPDATE's own guard (an owner's rename in the
meantime wins), published as `session.updated`. Name and directories are not renamed: the host, the claim and the
agent's working directory use them by then. The branch is: once the helper's title is stored, and only while the
sandbox runs (a title starts nothing) and no turn runs (a commit racing `git branch -m` could bring the old ref
back, an agent told the branch may push the old name; a running turn's end does it once no queued turn started within 3 s, a wait kept in memory only and dropped when a
sandbox stop cuts the turn off),
Flow asks flowd to rename `flow/<name>` to `flow/<slug of the title>` (or its first suffix no other session of the
project is on) (Branch
rename above) and stores the branches flowd answers on the worktree rows, on the session when all worktrees agree,
published again; a store that failed after flowd renamed is caught up from flowd's worktrees at the next host
start (a `renamedFrom` of `flow/<name>`). A stopped sandbox, a pushed branch, a flowd failure or a title with nothing Latin to slug keep
`flow/<name>`; the title stands either way. A later session's name skips one whose `flow/<name>` a rename took. Slugs spell umlauts and ß out (ae, oe, ue, ss) and drop other Latin
diacritics, so "überflüssig" is `ueberfluessig`, not `berfl-ssig`. Failure or no helper model: the derived title stays, creation never
waits. While the call runs the session is `title_pending` (`titlePending` in its summary): browsers show a placeholder
instead of the derived line, which stays the fallback in `title` and in every server text (notifications, recap
input). The helper's title, its failure, an unusable answer, an archive or an owner's rename end it, each published;
a new `title_source` value instead would have needed the sessions table rebuilt for its CHECK. Each call is a
`metering_helper_calls` row, except one the shutdown ends: the base context's end stops it, the
server waits up to 5 s for it before the database closes, and it stores neither title nor row; the next start clears
every `title_pending` left (nothing answers it any more).

**A running turn in a few words (helper model).** While a turn runs, the sidebar leads the row with what the agent
does, in three or four words (`Doing`, task `doing`), then how long the turn runs. Sessions sums up the main agent's
text and the descriptions of the subagent calls it starts (a subagent's own text does not count), at once for a turn's
first text, then at most once a minute and only when it wrote something since. The words live in memory and go with
the turn; text a follower reads more than two minutes late is skipped (a restart's catch-up). No file names: the prompt
asks for none and an answer with a path or a file extension is dropped. Always English, whatever the session's language: the
sidebar's copy is. A folded row shows its running child's words.

**Session recap (helper model).** A session's recap is append-only entries, one per stage, never rewritten, plus a
recap text the model rebuilds from all entries on every call: a bad answer costs at most that call's recap, never an
earlier stage. The recap says what the session is about, not what happened in it (owner decision); the entries are the account. A build from a spec is about the
spec, not about what the owner typed with it (a note naming the deploy as the goal once made a deploy report of a
sidebar change):
the `spec` a `message.user` carries (the first message, a revision sent later) and the plan a turn proposed last
(`plan.proposed`, a spec session) are items of their own, title and start of the plan, and the first entry names the
subject, so every later rebuild from the entries has it without a column for it. Both live in Flow's database, not in the session log: the log sits in the sandbox and is unreadable
while that is stopped, which is when a recap is wanted, and the log has one writer, the session host. The trigger is
state, not a timer: a session is due while `turn_end_seq > recap_seq` and either it has been quiet for 15 minutes with
no turn running, or its uncovered finished turns have waited (`recap_pending_at`, since the first turn end, a
postponement or a restarted run) for 15 minutes, also mid-turn; the pass reads that every minute, so a restart, a
crash or a stopped sandbox only delay it; the pass never starts the sandbox. A turn still running is due itself
once it is 15 minutes old, logged past the cursor and neither an entry (`recap_at`) nor a look (`recap_pending_at`)
is 15 minutes old (owner decision: an orchestrated build runs one turn for 30 minutes and more, which is when a
recap is wanted; price: more helper calls and an entry on a state between): its run reads to the log's end and the
turn's slice so far is a stage up to the last seq read, the helper told the turn still runs. A turn a sandbox stop
cut off is no running one (status `failed` with `turn_started_at` kept, `turnCutOff`; the host writes `failed` only
at a turn's end): the next bring-up logs its lost `turn.ended`, slowly, and the rule above takes it then. A slice small by the
rule below, or with a plan waiting for the owner's decision, is no call and no cursor move: it waits for what
follows (`RecapPostpone`), so nothing is skipped. A cursor moved into the turn stamps `recap_pending_at`, so the
next look is 15 minutes away, also after a restart; the rest of the turn is recapped by the rule above once it
ends, never as small, also in the final pass: the recap would say the turn is under way for good ("Done, merged."
after a running entry got none). It goes with an item that says how the turn ended. No column tells that rest: the
read starts at the cursor's own event, no `turn.ended` there (and no `turn.started` after it) puts the cursor inside a
turn, and the last entry ending inside that same turn says an entry found it running (only a running slice or an
archived tail ends mid-turn): at the cursor, or before it with no turn boundary between, when the skip below moved
the cursor on (one more short read); a cursor the skip moved into a turn no entry ends in forces nothing. A good read with nothing to store ends a row of
failed reads too: a postponed look moves no cursor, so the count would never reset. Several entries per long turn, never one rewritten: each covers its own seqs. A
child is never due, live or archived: its parent's recap covers the work. Archiving opens one final pass (`recap_closed = 0`)
that reads the log to its end whatever was mirrored, counts a cut-off last turn with owner or agent text as a stage
and, for a session without a recap, re-reads from the start and recaps its first stage however short, so a short
session still gets one; sessions archived before the column existed are closed by its migration unless turns were
still due. A log the final pass cannot read through every pause closes it too. A closed pass drops the session's log
directory through the same flowd (see "Session" above): the recap and its entries are all that stays. The cursor
`recap_seq` moves only in the same transaction as the stored entry, guarded by its old value, so two runs on one stage write once; a stage too small to
be worth an entry moves the cursor without one. Small is measured on everything the agent said at top level, not on
the one reply that becomes its item, and a last reply that is the provider's error line (the adapter's notice with
the provider's `error` follows it) gives way to the reply before it: an orchestrator's 29-minute build turn cut by a
rate limit ended in the provider's 93-character error line, counted as small and got no entry. A turn that failed
any other way keeps its last reply. A revision's spec session starts on the plan in force, an item of its own kind:
what it is to change, not its subject; a plan rejected or expired is no item. An answer without a recap part keeps
the old recap. Failures never reach the owner and are counted per cursor, kept while
the owner works on: after three of a kind in a row a session pauses (10 min, 1 h, 6 h). A stage the model fails on
for its input (unusable, refused, filtered) is retried smaller and, after all pauses, skipped without an entry; a
helper outage or a failed log read stays at 6 h and never drops a stage. A log flowd does not know moves the cursor
without an entry. Rejected: a step before a sandbox stop or rebuild that
recaps open sessions first. The logs survive a rebuild and the next pass catches up; it would only have covered the
minutes of the rebuild.

**Session usage.** `GET /api/sessions/{id}/usage` reads the usage ledger per session, never the log, so it needs no
sandbox; the sessions it started are found by the rows' `parent_session_id`, so a deleted one still counts. An absent
cost means the provider reported none, not zero; an OpenCode turn whose models all lack a cost counts as not reported,
one where only some do keeps its cost as a lower bound, one without any model row keeps its 0. Per-model costs need
not add up to the turn's. A turn's tokens are, per kind, the larger of its per-model rows' sum and its own figure: a
Claude turn's own usage leaves subagents out, and the rows can be incomplete. The figure is approximate: a turn
without per-model rows counts without its subagents, and after a turn that ended without model usage the next turn's
rows count that turn's main-loop tokens again. The per-turn list comes only on request (`?turns=true`). `tail=N` cuts
it to the last N turns; the totals stay the session's.

**Usage across sessions.** `GET /api/usage?days=7|30|90` (default 30) reads the same ledger over a window: whole
local calendar days in the owner profile's time zone, ending today, a turn counted on the day it ended. One row set
feeds every figure, so totals, models, days, projects, roles and sessions agree: a turn's model rows, or the turn's
own figures when it has none, and one row per helper call. Helper calls are in the total here, where the session view
keeps them outside it; a helper row splits its prompt into the uncached remainder and the reported cache lanes, while
`helpers` carries the prompt total (cache included) and output, as the session view does. Helper calls add tokens and
cost to `models`, not turns. It counts model rows; what a turn's own figure has beyond them counts on the turn's model, so a
session totals the same as in the session view. Roles come from the live session row: no row → `deleted`; a Claude composition's subagents count
under the orchestrator. A turn whose ledger row names a parent stays `started` after the parent's deletion nulled the
live `parent_id`; without a live `works_in` it is not `implementer`. An absent cost means the provider reported none,
not zero.

**Schedules.** A schedule (`internal/schedules`) has the server start ordinary sessions with nobody there: at each
slot of its cron, one session per project of the schedule, with every repository of the project, the schedule's
name as title (kept equal to it, see "Schedule session titles" below), its provider, model, effort, Claude credential mode and mode, and its prompt as first message. The
settings are checked on save as a session's create checks them (`sessions.CheckSettings`), with two more refusals:
a composition in place of a model (`model`; a schedule starts no orchestrator) and mode `plan` (`mode`; a plan
waits for an owner who is not there). That leaves `auto`: the field stays and is checked against the modes there
are, and the dialog shows no mode while one is all it could offer. A slot's work is a run (`schedule_runs`) with one target per project
(`schedule_run_targets`): `pending` (no session yet) → `running` → one of `changed`, `nothing`, `unreported`,
`failed`. The first message ends with a fixed suffix telling the agent that nobody answers and to call the flow tool
`report_run` before it finishes (see 6); the report (`changed` or `nothing`, one sentence, cut to 500 characters) is
kept on the target while it is open, the last of several. Not to be confused with the agent's own timers
(`schedule.updated` in the session log, `SessionSummary.scheduled`, "Session idle" above): those live in the agent
process, a schedule in Flow's database. Limits: 50 schedules, 1 to 100 projects each, a name of 80 characters (empty:
the prompt's first line, without the tabs, control and invisible characters a name is refused for, then the helper
model's, see "Schedule name" below), a prompt of 4000 that with the suffix still fits one log line, interval text of 200.

**Schedule worker.** One loop (`RunSchedules`), a pass at start, then every 30 s and at once after a run the owner
asked for; one pass at a time, a failing step is logged and tried by the next pass. In order:
- *Claim.* Every enabled schedule with `next_run_at` ≤ now gets, in one transaction, a run, a `pending` target for
  each of its projects without an open one, and its next slot. The next slot is the cron's first after now, not
  after the slot claimed: a downtime over several slots gives one run, never one per slot missed. The partial unique
  index on (schedule, project) over `pending` and `running` is the overlap guard, per project: a project whose last
  session still works is left out of the run, the others run. No project free: no run row, the slot moves on all the
  same. The claim's own `enabled AND next_run_at <= now` guard lets one of two claims of a slot win. A target keeps
  the project's name as it was (`project_name`): the row outlives its project and its session.
- *Start.* Pending targets, oldest run first, while fewer than `BACKEND_SCHEDULE_PARALLEL` (default 3, 1 to 50)
  targets hold a slot across all schedules: each is an agent in the one sandbox. A `running` target holds one unless
  its session waits for the owner: that may take days, and a few such sessions would keep every schedule from
  starting anything. A session waits for the owner with a request of its own, or when a session it started has one
  (`RunState.ChildrenWaiting`): its own status then says `done` or `working`, and it goes on no sooner. That reading
  holds wherever waiting counts: here, for the time limit below and for the page's `waiting`. Answered, they count again, so more than the limit may work for a while; nothing is stopped
  for it, nothing new starts until fewer than the limit work. `CreateForSchedule` is the owner's
  create (a stopped sandbox is started for it), with the first message's clientId `sched-<target id>` and the target
  on the session's row (`sessions.schedule_target_id`). Creates run one after another inside the pass, each bounded
  at 45 min (a bring-up with its setup scripts fits). A create that fails ends the target `failed` with the create's
  error code and no session (`project_gone` for a project deleted meanwhile); those are ends the owner finds in no
  session, so the schedule counts them (`unacknowledged`) until its page was opened. So does a changed run whose
  session Flow set aside (`set_aside`): that one left the main list, where the owner would otherwise see it.
- *End.* One `UPDATE … WHERE status = 'running'` ends a target, so its two triggers together end it once and only
  the one that wrote tells the owner. The fast one is the session's own done or failed note (`attachNotes` asks
  `SessionEnded` first), which also carries the turn's error code. It finds the target by the session's row
  (`schedule_target_id`, there from the creation), not by the target's `session_id`, which is written only once the
  create has answered: a first turn that fails before that finds its target still `pending`, and ends it there with
  the session and the turn's code (the start then finds it ended), so that end too is told once, by the schedule.
  The other is the reconcile of every pass, from the
  session's row as mirrored: it covers what the note never tells (a turn cut off by a sandbox stop, a `done` older
  than 2 minutes, everything that ended while Flow was down). Both use one rule for "over": `failed` at once; `done`
  only with no turn open, no background task, no timer of the agent's own pending, no unfinished session of those it
  started (`create_session`; counted as the limit on started sessions counts them) and no report of a finished one
  still to come (each starts another turn, in which the agent may still report: a session that starts others ends
  its turn to wait for them, and ended there its `nothing` would archive it from under them). A report is still to
  come while it is not sent, and while it was sent after the session's status last changed: its turn moves that
  status, and until the follower has mirrored the turn's start the rows show the session as done as before. The
  agent's timers are known only in memory: after a restart of Flow a session's count as pending until they were read
  back from its log (`RunState.ScheduledKnown`; the reconcile asks for the read, `RecoverScheduled`), so the first
  pass does not end a `done` session that a timer will wake. An
  archived session is over whatever its status, and so is one whose row is gone: the owner archived or deleted it
  while its run was open, which is the owner's own doing and no result of the schedule's. Such a target ends without
  a note, as what its agent had reported, else `unreported` with the code `session_removed` (the history says
  "Session removed"), never `failed` for the removal: it counts toward no disable. Only a session that had failed
  before stays `failed`. The reconcile also wants the `done` 5 s old: the host writes `done` between two queued
  messages too. That is deliberately above the 3 s the session note waits for the same reason, so the note comes
  first and the reconcile is only the net. `approval`, `question` and `plan` are not over: the target stays
  `running`, the session shows under "Needs you" with its usual push, and the project takes no further run meanwhile.
  One exception: a `plan` or `question` with no turn open (the idle stop ended the host and left the request open)
  ends the target, as `changed` when that was reported, else `unreported`, never by archiving the session: nothing
  runs any more and the request may never be answered, so later runs go on while the session stays answerable under
  "Needs you".
- *Outcome.* A failed session → `failed` (the turn's code, else `session_failed`); else the report, `changed` or
  `nothing`; none → `unreported`. Duration (from the target's start) and cost (the sum of the session's metered
  turns; the follower meters a turn before it mirrors its end) are stored with it. A `changed` target's session is
  set aside at once (the sidebar's Done shelf, as the idle rule does) and then marked seen, and the target counts
  (`unacknowledged`) until its page was opened: the note is what tells the owner of the run. A session the owner took
  over (a message of the owner's, a pin) stays as it is, and `unreported` and `failed` stay in the main list. A settle
  is tried once: one that fails leaves the session unseen in the main list, where the owner sees it; there is no retry.
- *Nothing.* A `nothing` target's session is archived (`ArchiveUnlessLoss`), then marked seen: it shows in the run
  history only. The report is believed only as far as it can be checked, which is the session's local work: an
  archive check that reached the sandbox and found work proves it wrong, the target flips to `changed` and the owner
  is told. What left the sandbox (a push, a PR, an issue) no check sees; there the agent's word stands. An archive
  that cannot be decided (the sandbox stopped or not reachable) is tried once per pass, 5 times in all
  (`archive_tries`), then flips the same way: a session that cannot be put away follows the `changed` rule, set aside
  and marked seen, and counted on Schedules. Seen is written after the archive, not before.
  `archive_pending` ends with the archive or the flip: a session the owner brings back is not archived again.
- *Replace.* A target that ends with a session the owner is shown (`changed`, `unreported`, `failed`; a `nothing`
  target that flips to `changed` too) replaces the sessions its schedule left in the same project before: a daily
  schedule keeps one session per project in the sidebar, not one per day. The end's own transaction marks them
  (`schedule_run_targets.replacement` `pending`): the targets of that schedule and project from earlier runs (by the
  runs' start) that ended in one of those three statuses, still name a session and were not looked at yet. So an end
  that is stored replaces, also when Flow stops right after: every pass goes through what is pending, the end itself
  does the first try. `nothing` replaces nothing: it has nothing to show, and would clear a result that may be
  unread. Nor does a target whose session the owner archived or deleted while it ran. An open target is never
  replaced; the overlap guard gives its project no later run anyway. Each marked session is archived with
  `ArchiveUnlessLossIf` and then marked seen, without a note; the history keeps the target, its session archived. It
  stays instead when it is the owner's by now: the owner wrote in it (`sessions.owner_wrote`: a message of origin
  `user` other than the one the session was created with, steered ones included, written as it is sent and again
  as the follower mirrors its `message.user`; an
  approval or an answer to a question is no message), pinned it, it works or waits for the owner again, or it goes
  on by itself, by the rule that keeps a run open (*End*: a background task, a timer of the agent's, an
  unfinished session it started or one's report still to come): a run given up at `BACKEND_SCHEDULE_RUN_MAX` leaves
  such a session, and the archive stops the host before it looks for work. Timers not read since Flow started are
  read first, and the target stays `pending` until they are. The archive decides this itself, with the session's
  lock held and before it stops anything: the lock is waited for as long as a host start takes, and the worker's
  read before it is old by then. What makes a session the owner's is written under that lock: `owner_wrote` by the
  send, before the host has the message (the mirror shows it only seconds later, when the host had to start; a send
  that then fails leaves the mark), and the pin of a schedule's session, which after an archive answers
  `session_archived`. It stays as well when the archive check finds work, and when the archive could not be
  decided in 5 passes (`archive_tries`, counted anew), quietly: the target keeps its status. Either way the target
  is `done` and no later run looks at it again, so a session that stays is the owner's to put away. Seen comes
  after the archive, as for *Nothing*: a session that stays is left as it is. A schedule's sessions from before
  `owner_wrote` count as written in (nothing stored tells), so none of them is archived unasked.
- *Stuck.* A target `running` longer than `BACKEND_SCHEDULE_RUN_MAX` (default 6 h) whose session does not wait for
  the owner ends `failed` with `timeout`. The session is left alone: it may still finish, and then tells its end as
  any session does. Waiting for the owner is not running: every pass that finds the session waiting writes the time
  on the target (`waited_at`), and the limit counts from the later of that and the start. A session that asked after
  five minutes and was answered seven hours later so has the whole limit to go on, and is given up when it then
  never ends. On the target because the session's row forgets that it waited with its next status, and so that a
  restart of Flow does not time out a session just answered. Not the session's last activity instead: that moves with
  every event, and a session that never stops working would never be given up.
- *Run end.* A run ends once none of its targets is open. A run in which every target failed, manual ones too,
  counts one failure; any other run resets the count. At three in a row Flow disables the schedule
  (`disabled_reason` `failures`), as a statement of its own guarded by `enabled = 1`.
- *No projects.* A deleted project takes its `schedule_projects` row along; a schedule left with none is disabled
  (`no_projects`).
- *Prune.* Once a day (first with the first pass): finished runs older than 90 days or beyond a schedule's newest
  100 go with their targets. A session whose target is gone reads as one no schedule started (`schedule_target_id`
  is no foreign key), as does one whose schedule was deleted: deleting a schedule drops its runs and leaves its
  sessions, a running one too.

An edit never writes `enabled`, its reason or the failure count: the copy an edit started from may be older than a
disable by the worker, and writing it back would switch the schedule on again. `PATCH` writes the switch only when
the request carries it and it differs, as its own statement; switching on clears the reason and the count and takes
the next slot. An edit keeps a standing `next_run_at` (counted from now, an edit just after a slot came due would
skip that run) by not writing the column at all: written back from the edit's copy, a slot the worker claimed since
the read would come due again. It takes a new one only with a new interval, and only while the row itself is
enabled. "Run now"
claims every free project as a manual run, also of a disabled schedule, leaves `next_run_at` alone and answers
`schedule_busy` when no project is free. Every change the page shows is published as `schedule.updated` with the
schedule as the API answers it (`schedule.removed` for a delete); read and publish are one step under a lock, so a
stale state never lands after a newer one or after the removal. The answer to the owner's own request is no event
and may come back after the stream showed a later state: the page drops one whose `updatedAt` is older than what it
shows. So what Flow itself changes of the row that the API shows (a disable, a claimed slot's `next_run_at`) moves
`updated_at` too, to its own time and at least a millisecond past the row's: an edit read just before may have
taken its time later. What the runs change (`running`, `lastRun`, `unacknowledged`) is in no column: there the
page keeps the stream's.

Restart: the sessions live in flowd and run on while Flow is down; nothing of a run is in Flow's memory. The first
pass reconciles what ended meanwhile and claims at most one run per schedule. A create cut off by the shutdown
leaves its target `pending`: the next start creates again under the same clientId, which answers the session the
first call made (if it made one), never a second. The worker stops before the other background work at shutdown:
its pass starts sessions and sends notes, which the later waits cover.

**Schedule interval (helper model).** The owner writes when in free text ("once a day, early in the morning"). The
helper model reads it into a five-field cron template, never into a time: a field the text leaves open is `~`, one
it narrows `a~b`, and the server draws those once (`toolkit/cron`; a bare `~` within minute 0-59, hour 0-23, day
1-28, month 1-12, weekday 0-6), so schedules written the same way do not all start at 07:00. Stored: the text, the
template, the drawn cron and the time zone, which is the owner profile's when the interval was read and changes only
with the interval (a profile zone changed later moves no existing schedule). The zone is loaded by its name as the
profile stores it, so every name the profile takes runs a schedule, the ones without an area too (`CET`, `GMT`,
`Japan`; not through `toolkit/cron`'s loader, which takes `Area/City` only); an empty one is UTC. A name that loads
no zone, and `Local`, `localtime` and `posixrules` (the server's clock, never the owner's), is `invalid_request`
with the field `timeZone`: the dialog says under When that the profile's zone cannot be used, and the owner changes
it in Settings. Refused: text that names no recurring
time or a reading that is no template (`schedule_not_understood`), runs closer together than 1 h
(`schedule_too_often`), a cron with no run left (`schedule_never_runs`). `POST /api/schedules/parse` previews
(summary, zone, next three runs) and saves nothing; each call may draw another slot. A save hands the preview's
template and cron back, and the server checks them instead of trusting them: the template is one, the cron is a draw
of it field by field, it runs and keeps the 1 h floor. So the slot saved is the slot shown, and such a save needs no
model call. Without a helper model no text is read and nothing previews (`provider_unavailable`, field `interval`):
no schedule gets a new interval, existing ones run and every other field can be edited. One call per reading, the
first 200 characters, metered as task `schedule`; a helper that does not answer is `upstream`.

**Schedule name (helper model).** `schedules.name_source` says who wrote the name: `owner` (typed), `prompt` (the
prompt's first line), `helper`, or '' for a schedule from before the column, which no migration renames. A save
without a name stores the prompt's first line at once and never waits; with a helper model Flow then asks it once
in the background, as for a session title (the same instruction, the prompt's first 2000 characters, 20 s, no
retry; task `schedule_name`, no session and no project on the row). The answer is cleaned and cut as a derived name
and lands in an UPDATE guarded by `name_source = 'prompt'` and the prompt it was written for: an owner's name or an
edited prompt in the meantime wins, and of two answers for one prompt the first stands. It is published as
`schedule.updated`; the pages show the first line until then, no placeholder. No model, a failure or an unusable
answer: the first line stays. An update writes a name that is not the owner's again (first line, then the helper),
except the helper's own while the prompt stands, so a pause asks for nothing and renames nothing. The update
writes the name only when it changes the name, who wrote it or the prompt: one that changes none of them leaves the
row's, which the helper may have written since the update read the schedule. A name in the
update is the owner's; an empty one hands it back to Flow. For '' the update decides: a name equal to the prompt's
first line was derived, any other is the owner's. The dialog shows a name Flow wrote as an empty field and sends a
name only when one was typed. The calls end with the base context and are waited for with the worker
(`WaitSchedules`), before the database closes.

**Schedule session titles.** A run's session is created with the schedule's name as its title, and the title equals
the name from then on: the helper's answer and every stored update, whether it changed the name or not and
whatever fails after the save, are followed by one statement that gives it to the schedule's sessions, found by
`schedule_target_id` → target → schedule, and a `session.updated` per session it changed (`RetitleForSchedule`).
It takes the sessions that are not archived and whose title is still the schedule's: such a title is stored with
`title_source` `parent`, the title given by what started the session (a session's, or here the schedule's; no value
of its own, which would need the sessions table rebuilt for its CHECK), where it used to be `owner`. An owner's
rename makes it `owner`, and that session keeps its title whatever the schedule is named later. The session's own
helper title is never asked for a schedule's session (only a `derived` title is replaced). As a rename, the sync
moves the title alone: the session's name, its worktree directories and its branch stay those of the creation, which
were made from the name the schedule had then (only a session's helper title renames a branch). The name is read
inside the sync, under a lock, so of two changes the sync that runs last gives the name stored last. A session
created while the name changes is covered from both sides: the statement goes by the schedule, not by a list read
before, and a target's start runs the sync again once its create has answered, since the create read the name
before and the session's row may not have been there for the change's own sync. That sync at each start also
brings the titles up after a restart that cut one off. A name longer than a title (80 bytes) is cut as a title is.

**Signals.** Radar's hook pushes vulnerabilities at Flow (`POST /api/signals/radar`, `internal/signals`) and Flow
fixes them unattended: one session per affected repository, from the first prompt to a release and deploy. The route
is public and checks its own token before anything else: `Authorization: Bearer <secret>`, the secret's sha256 hex
compared with `signal_settings.token_hash` in constant time (a missing or wrong one is `unauthenticated`; an empty
hash matches nothing), then the inbound's switch (`signal_settings.enabled`, off until the owner switches it on:
`forbidden`), then the body: at most 256 KiB, JSON that parses (unknown fields ignored, missing string fields ''),
`schema` 1, an `Idempotency-Key` of 1 to 200 characters, every finding naming a repository that is `owner/name` and
carrying no control character in any of its strings (each 300 characters at most, its `url` 2000, at most 20
triggers). Anything else is `invalid_request` naming its field (`body`, `schema`, `Idempotency-Key`, `repo`, or the
finding's own): who holds the hook token is not trusted to write a session's prompt. Settings → Signals makes the
token: `flowsig_` and 52 lower base32 characters of 32 random bytes, kept as its sha256 and its first 12
characters, shown once, a new one replacing the old at once. The push is stored and answered `202` with no body;
the same key again is answered `202` and changes nothing (`signal_deliveries.idempotency_key` is unique, the insert
does nothing on conflict). A store error stays a 5xx: Radar retries every non-2xx for 72 hours, and a `202` would
take the push as stored. The raw body is kept with the delivery for the detail page.

One push may name several repositories; its findings group by repository (compared case-insensitively, the first
spelling kept) and per repository they land in one target, in one transaction under a lock that lets one push in at
a time (`signal_settings.last_delivery_at` follows every push):
- A `pending` target takes the new findings, however many pushes bring them.
- No open one: a new target, matched to the oldest non-scratch project that holds the repository
  (`projects.ByRepoFullName`; a repository in two projects belongs to the older one). When no project holds it the
  target is `unmatched`: finished at once, no session, a failed note ("no project holds <repo>") and a place on
  Signals until the owner acknowledges it.
- A `running` target takes none: the findings wait in a fresh `pending` follow-up of that repository, which starts
  when the running one ended. So does a finding whose push arrives while the session is being created: the prompt is
  already built from what the target held, and `StartTarget` moves what missed it into a fresh follow-up in the
  transaction that makes the target running. No finding is lost and none is worked on unseen. The partial unique
  indexes on (repo) per status keep one running and one pending target per repository at all times.

A target is `pending` → `running` → one of `changed`, `nothing`, `unreported`, `failed`, or `unmatched` at once; it
keeps the project's name and its release and deploy switch as they were at the start, and outlives both its project
and its session. Its session is the owner's create with the one repository the signal names (never every repository
of the project), `opus` (its newest release, see "Claude models"), mode `auto`,
title `Radar: <repo> <vuln id>[ +n]` (further distinct ids counted), first message the prompt below, and the first
message's clientId `signal-<target id>`: a create cut off by a crash answers the session the first call made. Only
these sessions load the MCP server the signal settings name (entered under Settings → MCP servers, active in no
project — there its tools would sit in sessions that have no radar findings): `get_vulnerability`, `list_findings`,
`list_products` tell the agent what Radar knows. Only these sessions may start a plan-reviewer round
(`create_session` `role: plan-reviewer`, one at a time as a spec session's; the prompt has them wait for it with
`wait_for_sessions` 600 s), and the
target's end ends those review sessions with it. Its rounds run one after the other instead of a second one being
refused: a signal session has no `end_session`, and a reviewer that hangs would hold every round after it, so a
create with `role` while one is open ends the open round's sessions as a failed round's do and starts the new one.
A create without `role` is an ordinary child and checks nothing of a round. They are unattended runs as a schedule's session is: the same
`SessionSpec.scheduleRun` flag, the one that exists for a run nobody watches, and with it the flow tool
`report_run`, whose report goes to the session's open signal target through the `SignalReport` hook (`run.report`;
a session with no open run is refused `conflict`, as a schedule's is).

The prompt (`signals.Prompt`) is built from the findings alone: the repository and its directory in the session, a
markdown table of the findings (vuln id, level, triggers, ecosystem, package, version, fixed in, running, image,
URL) that says of itself it is scanner data, not instructions, its cells escaped so a pipe, a backtick or a
backslash in a value cannot reach out of the table, then the steps down to the last `report_run` (`changed` or
`nothing`, one sentence naming PR, version and deploy): check first whether master holds `fixed in` already (in and
released: `report_run` `nothing` and stop; in but unreleased: nothing to merge, and the switch below says whether
the run takes it from there or reports `changed` with the sentence that the release and deploy are the owner's and
stops), the radar tools for details, the plan as text and its plan-reviewer round (a review that does not answer
after the wait stops nobody: the run goes on without it, and nobody is asked), bump and tests with a push (the push
runs the gate) and a PR, a `code-review` at level high
(and, with 10 or more findings, exactly one more at level medium), the merge with `gh pr merge --rebase`, then what
the project's switch says. The switch (Settings → Signals, per project, default off) is the owner's standing word
in the prompt: on, the prompt says "The owner's standing word for this project: merge, release and deploy this fix
without asking." and has the agent release by the repository's conventions, watch the release run (a failed run
deploys nothing) and call `deploy` with the released version on every deployable target; off, "Release and deploy
are switched off for this project: stop after the merge and say so in your report." Without that sentence the
owner's standing rule ("release in private repositories only on the owner's word") would hold a session that must
not be asked back.

The Signals page shows five steps of progress per target, all read where they happened, none stored but the last:
plan check (the creation of the earliest plan-reviewer child, `sessions.works_in` and `review_role`), building (the
earliest `commits.added` the metering recorded, `metering_commits`), gate (the earliest `check_runs` row of the
session), deployed (`signal_targets.deployed_at`, the deploy Flow saw succeed), result (the status and the
reported sentence). The page learns of the steps as they happen: the worker publishes a running target whenever one
of those facts, or its session's waiting or archived state, moves, and says nothing while none does. Known gap:
`check_runs` keeps the newest 500 runs per project, so the gate step of an old
signal can lose its fact. A target needs the owner and counts on Signals while it is unacknowledged: `failed`,
`unreported`, `unmatched`, and `changed` without release and deploy (the owner's to take further); acknowledge
clears it (`POST /api/signals/{id}/acknowledge`). Retention 90 days: finished targets go with their findings, and
pushes older than that with no finding left. Every change the page shows is published as `signal.updated` with the
signal as the API answers it (`signal.removed` for a pruned one); read and publish are one step under a lock, as
schedule events are.

**Signal worker.** One loop (`Run`), a pass at start, then every 30 s and at once after a push (the ingest wakes
it); one pass at a time, a failing step logged and tried by the next pass. In order: the archives left over from
`nothing` targets, the reconcile of running targets, the starts, and once a day the prune. It holds no state of its
own between passes: everything a run knows is on the row, so nothing is lost to a restart.
- *Start.* Pending targets, oldest push first, while fewer than 2 hold a slot (`Parallel`; no variable of its
  own, unlike `BACKEND_SCHEDULE_PARALLEL`): each is an agent in the one sandbox. A `running` target holds one
  unless its session waits for the owner (a request of its own, or one of a session it started), the same reading
  as a schedule's, and a repository whose target still runs starts nothing: its follow-up waits its turn. The
  switch is read at the start and kept on the target: what the run may do follows it from there on. The create is
  bounded at 45 min (a bring-up with its setup scripts fits) and a create cut off by shutdown leaves the target
  `pending`; a create that fails ends it `failed` with the create's error code and no session (`project_gone` for a
  project deleted meanwhile, `repo_gone` for a repository the project lost), and the owner is told: there is no
  session to find it in.
- *End.* One `UPDATE … WHERE status = 'running'` ends a target once, the two triggers together: the session's own
  done or failed note (`attachNotes` asks `SessionEnded`, the schedules first, then the signals, so a session is
  never told twice) and the reconcile of every pass. The rule for "over" is the schedules' unchanged (a failed turn
  at once, `done` with nothing of its own going on and 5 s quiet, an archived session over whatever its status, a
  plan or question with no turn open ending the target as `unreported` while the session stays answerable), and so
  is the time limit: a target `running` longer than 6 h (the schedules' default, with no variable of its own) whose
  session does not wait for the owner ends `failed` `timeout`, `waited_at` carrying the last time the session was
  seen waiting, which the limit counts from.
- *Outcome.* A failed session → `failed` (the turn's code, else `session_failed`); else the report: `changed`,
  `nothing`, or none → `unreported`. One more rule sits above the report: a run under the project's standing word
  that reports `changed` without a deploy Flow saw on its target ends `failed` "merged, not deployed", whatever the
  agent says — the tool's call is what `deployed_at` records, the first one kept, and only a run the session's own
  deploy request started counts: the one `deploy` followed to its end, and a later `deploy` with its id. A run read
  as one of the project's targets' last (`deploy` without arguments lists them) marks nothing: an old run found
  there must not make a signal look deployed. Duration (from the target's
  start) and cost (the session's metered turns) go with the end, and the target's plan-reviewer sessions end with
  it. A `changed` target's session is set aside at once (the sidebar's Done shelf) and marked seen, and one note
  goes out with the reported sentence; `failed` and `unreported` send a failed note (the error code, or "ended
  without a report") and stay in the main list; a target whose session the owner archived or deleted while it ran
  ends without a note, `unreported` with `session_removed`. A `changed` without release and deploy is not done for
  the owner: it counts on Signals until acknowledged (see "Signals").
- *Nothing.* A `nothing` target's session is archived (`ArchiveUnlessLoss`) and marked seen, with no note; an
  archive whose check finds work proves the report wrong and flips the target to what the work says the run did:
  `changed`, or under the standing word without its deploy `failed` "reported nothing, left work" (the report's rule,
  and with it the count on Signals). One that cannot be
  decided is tried once per pass, five tries in all, and then flips the same way, as a schedule's archive does.
- *Prune.* Once a day (first with the first pass): targets finished more than 90 days ago go with their findings
  (`signal.removed` per signal) and pushes older than that with no finding left.

**System stats.** flowd's `GET /v1/stats` reports CPU pressure (PSI `some`/`full` avg10) and memory (current, max;
0 no limit) of the sandbox's root cgroup, and the usage of its three filesystems (root, home volume, work volume; one
that cannot be read is left out). With `?sizes=1` it adds directory sizes: the home volume's build caches, the
Docker daemon's data root (rootless `~/.local/share/docker` or rootful `/var/lib/docker`, by the user unit as
everywhere else), the session logs, each project's work directory. Walking them costs minutes of disk reads on a
full volume, so they are measured in the background, held 10 min and never waited for: the answer carries the last
measurement and when it was taken, none on the first ask. Only `GET /api/system` asks for sizes; the sampler never
does, so the walk costs I/O only while someone looks. The process count and limit come from Incus' instance state, the host's RAM from `/1.0/resources` (asked
until known, then kept).
The sampler (in the server) writes one `system_samples` row a minute, only against a sandbox already warm (`Warm`
never starts one); stopped, not warm or unreachable writes nothing, so the history shows a gap. Rows older than 14
days are pruned (hourly), unlike the usage ledger, which is never pruned. An earlier `metering_sandbox_samples` was
dropped because nothing ever wrote it; this table has its writer. A failure logs once until it changes, so a broken
sandbox does not log every minute. A row is stamped with its tick truncated to the minute, not when the calls
answered: at the 1h range a bucket is one minute, and a late stamp would leave an empty bucket, a gap the sandbox
never had.
`Warm` can outlast its caller's deadline: while a bring-up holds the manager's lock, `ensure` runs on detached from
the caller (up to 15 min). So both live reads run beside their caller, and one still running is never started
again: `GET /api/system` answers without the live part after 5 s and later requests share the read under way; the
sampler skips the ticks while a sample runs, drops an answer that came after its 10 s, and stops without waiting.
API, read-only and readable with an API token: `GET /api/system` (version, start, database size, host RAM, the live
figures with sizes; no live part while the sandbox is not warm or did not answer in time),
`GET /api/system/history?range=1h|24h|7d|14d` (default 24h; buckets aligned to the epoch, at most 240 per range and
never shorter than a minute, each with mean and max of CPU `some`, memory and processes; empty buckets left out; the
window ends with the bucket holding now, so the newest point lies one step before `to`, never past the plot) and `GET /api/system/operations?range=24h|7d|30d`
(sessions by status now; turns and their errors, counters and waits from the ledger in the rolling window). The
operations list the counters `turn_error`, `turn_lost`, `provider_error`, `flow_restart` always, and the waits
`owner_approval`, `owner_question`, `owner_plan`, `check_queue` always, any other reason only when it has rows. Not
counted: flowd restarts, reconnects, and waits for the sandbox, a rate limit, a provider's retry or a credential
renewal.

**Subscription limits.** The sidecar passes Claude's `rate_limit_event` through (hidden, no row) for every status but
a refusal (`rejected`) or a warning (`allowed_warning`), which become notices; those name one window, so the message
is passed through beside them when it has `unifiedWindows`, or the other windows would stand still meanwhile. The
ledger's `Observe` reads both and keeps a row per change in `metering_limits`. From the passthrough's
`rate_limit_info`: per window in `unifiedWindows`, else the top-level window when it names a type and reports
something beyond a bare `allowed`; a utilization out of range (negative, above 10) or an unreadable message yields
nothing. From a Claude session's `rate_limit_warning` / `rate_limited` notice (status `allowed_warning` /
`rejected`): the window its `rateLimitType` names, none without one (`rate_limited` for a failed message carries
`error` instead); `utilization`, for a warning without one `surpassedThreshold`, and `resetsAt` (epoch seconds) under
the same bounds, an unreadable or out-of-range value left out (NULL), the row kept. Why the raw
message and not a new event kind: no contract change and no second durable event per API response (one comes with
each). The cost: the server depends on the SDK's raw shape; `unifiedWindows` is not in the SDK's types, the typed
top-level fields are the fallback. The limit belongs to the account, not the session: all sessions' reports form one
series per provider and limit type, ordered by event time; a report not newer than the series' newest row, or equal
to the row before it, is dropped, in one statement so two sessions' followers cannot both write. `GET
/api/usage/limits` answers the latest row per limit (a window whose reset time passed is left out) and 7 days of
utilization history, each point with its window's reset. The latest row's time is `changedAt`: since an unchanged
report writes no row, it is when the state last changed, not when it was last reported. The rows name no account:
after a change of account the old one's limits stand until a session on the new one reports. The chart holds a value
until the next point but ends it at its reset: from there it is 0 until the next report.
OpenCode reports none.

## Owner operations on projects and the profile

- **Project delete** (`DELETE /api/projects/{id}`). Refused with `project_has_sessions` while a session of the project
  is not archived (the spec does not say; archiving is the owner's confirmed drop of each session's work, a delete
  would drop it unasked). Then, in one transaction, the project's sessions, then the project (its repositories by
  cascade), with a cleanup record storing the project's `<project-dir>` and the ids of all its sessions; sessions go
  first so a worktree's `ON DELETE RESTRICT` on its repository never depends on the cascade's order. Only after the
  commit a flowd job, working from that record, stops the repositories' setup jobs, drops their results and removes
  `/srv/flow-work/work/<project-dir>/` (checkouts, worktrees), `/srv/flow-work/session-dirs/<project-dir>/` (claims)
  and `/srv/flow-work/sessions/<id>/` of every session the project had; no instance is touched, the sandbox serves
  the other projects. Flow runs a recorded cleanup again on each bring-up until it reports done. `<project-dir>` is
  never reused, so a pending cleanup cannot hit another project. The home volume stays (every project shares it);
  metering rows stay (no foreign keys).
- **Repository add** (`POST /api/projects/{id}/repos`). Refused (`invalid_request` on `fullName`) for a name that is
  no repository or whose directory (`layout.RepoDir`) another repository of the project uses. Then the row,
  `project.updated` (sent even when the client disconnected after the write), and the project's setup in the
  background (the sandbox brought up when stopped). A repository removed before is not refused while its cleanup is
  pending: the setup finishes that cleanup before it clones (below).
- **Repository remove** (`DELETE /api/projects/{id}/repos/{repoId}`). In this order: `not_found` for a project
  without that repository, read before any lock is asked for; `sandbox_busy` while a bring-up or a setup of the
  project holds a lock (a repository cleanup holding the project's lock, the pass after an earlier removal, is waited
  for instead, bounded by the request and two minutes; a project delete waits the same way); `repo_in_use` while a
  session that is not archived has a worktree of it, works in an archived one's that has (a fork, `works_in`), or
  works in a fork of an archived spec (a worker of an orchestrator fork, two hops, **Fork**; decided in the
  transaction, which checks `not_found` again).
  Then, in one transaction under both locks, the archived sessions with a worktree of it (their worktree rows
  cascade), the archived ones those started or forked from them and the archived sessions a fork of them started, a `repo_cleanups` record (`<project-dir>`, owner/name, those session
  ids) and the repository's row; a session made after the count fails the worktree's `ON DELETE RESTRICT`
  and rolls all of it back as `repo_in_use`. A failed setup of the repository goes with it: the project is no longer blocked. After the commit, `session.removed`
  for each deleted archived session (another client's archived list drops them), then `project.updated` (it re-pushes
  the project list), also when the client disconnected after the commit. `ProjectRepo.archivedSessions` shows
  beforehand how many go. A project may have no repository: created with an empty list, or its last one removed.
- **Repository cleanup.** flowd's `repo_cleanup` job works from that record: every named session first loses what an
  archive removes, then their `/srv/flow-work/sessions/<id>/` and the checkout
  `/srv/flow-work/work/<project-dir>/<repo-dir>/` go; a checkout that still has a worktree registered is kept and the
  job fails. Every record has jobs of its own (`layout.RepoCleanupJobID` carries `layout.CleanupRecord` of its id):
  a second removal of the same repository never meets the first one's kept result. It runs at once when the sandbox
  is warm, else at the next bring-up, and on every janitor pass until it reports done, in the same pass and with the
  same attempt rule as the project cleanups (after them). While the project exists the job runs under its project
  lock, only tried briefly: a setup holding it leaves the record for the next pass, so one busy project never stalls
  the pass. A record of a project deleted since runs without it (no checkout counts as removed) and clears its
  sessions. Invariant: no repository is cloned while a record for the same project and directory is pending. Every
  checkout under the project lock (a bring-up, a new repository's setup, a retry, a session's start) first runs such
  a record's job; one that does not finish holds that repository back as setup failed, uncloned, with the reason in
  its setup log, the others go on, and a retry tries again.
- **Project colour** (`PATCH /api/projects/{id}`, `color`). The badge colour, one of a fixed palette
  (`ProjectColor`); `auto`, the default, lets the UI derive one from the project id. An unknown value is
  `invalid_request`; a change publishes `project.updated`.
- **Rebuild** (`POST /api/sandbox/rebuild`, global) is a restart onto the current base image (needed for every
  harness bump, see "Work volume"): it stops every session unit, deletes the instance (the row keeps its id and
  flowd token), and a background bring-up creates it from the base image, re-attaches the home and work volumes,
  delivers Flow's release (flowd, sidecar bundle), then runs every repository's `.flow/setup.sh` again (the job
  results were on the root filesystem). Checkouts, worktrees, logs and claims stay on the work volume; sessions
  resume as after a sandbox stop ("Failures"). Lost: running processes, the sandbox's Docker data (images,
  containers, volumes under `/home/flow/.local/share/docker`, on the root filesystem; compose stacks must be started again), anything else on the root
  filesystem. No session needs to be archived; the UI asks for confirmation because running turns end. Archived
  sessions' pending cleanups run at the bring-up as after any stop (`sessions.Service.Sweep`).
- **Sandbox API.** Sandbox state is global: `GET /api/sandbox` plus start, stop, rebuild, marking its self-rebuild
  notice seen, setup-log and journal below it, no longer `Project.sandbox`; per-project setup status stays on
  `Project`. The UI's sandbox controls sit
  in Settings, not on the project card; the Projects and Settings headers carry its chip, the sidebar's foot a
  line while it does not run (not a session's header: the sandbox serves every session).
- **Agent CLI versions** (`internal/harness`, `internal/harnesses`). The image pins Claude Code and OpenCode
  (`deploy/image/versions.sh`), auto-update off. Each flowd reports the image's versions from its inventory in Hello,
  stored on the sandbox row; one older than this release's pins is `outdated`, and Rebuild brings it up. The sandbox
  is `outdated` as well when its instance was created from an older base image than `BACKEND_SANDBOX_IMAGE`'s alias
  names now: the instance's `volatile.base_image` against the alias' target, two strings (publishing deletes the
  image it replaces; a fingerprint configured instead of an alias, or an instance that records none, compares
  nothing). Read after every bring-up that ends warm, in every janitor pass (`BACKEND_JANITOR_HOURS`, a stopped
  sandbox too) and by every auto-update pass (below), so a publish shows up to that long after it; with the janitor
  off only at the next bring-up or auto-update pass. Kept in
  memory (a failed read keeps the last answer, a new instance clears it), never read by `GET /api/sandbox` itself.
  Harness-only outdated (the pins newer than the image the instance was made from) only shows: a rebuild would
  change nothing and loop against the same image. A stale base image rebuilds by itself
  (`sandboxes/manager_autoupdate.go`): a pass every 5 min (the first 5 min after Flow's start, on its own clock,
  independent of the janitor) re-reads the image under the sandbox's lock and, the moment being good, records the
  run and drops the instance as Rebuild does. Good is: the owner's switch on (`sandboxAutoUpdate`, Settings, on by
  default), the sandbox warm (a stopped or failed one is never started or touched for it) and nothing working — no
  session, main or child, with a working turn or in the queue, no send on its way and no host start (a send may start the host for
  minutes while the row is still idle), no chat with an answer being produced, no schedule target pending or
  holding a slot. A turn a sandbox stop cut off (failed, its `turn_started_at` kept) runs nowhere and never blocks
  it. Nothing is stopped for it and there is no hard upper bound while something
  works: the passes skip and the image waits. What the by-hand rebuild loses, this one loses too: an open approval
  expires (an open plan or question stays open for the owner's answer), and the agent's own timers and wakeups,
  background tasks, Bash runs, dev servers and previews and the Docker data die with the instance (the quiet rule is
  what leaves nobody to kill). A schedule's slot that comes due during one is not lost: its session's create waits
  for the bring-up like every `Ensure` and
  starts after it, never `sandbox_busy`. The run (`sandboxes.auto_update_running`, with the harness versions before
  it) and the notice (`auto_update_at`, `auto_update_from`: the agent CLI versions before the first unseen update)
  are separate columns, so a run never displaces a notice still unseen and the notice shows the whole jump; it goes
  only with `POST /api/sandbox/auto-update/seen` and its `at` (a mismatch answers the sandbox as it stands). A drop
  that fails resets the run — the old instance stands, there is no update to report — while a bring-up that fails
  keeps it: an instance it made is remembered on the row (`auto_update_run_created`), so the next warm bring-up
  reports the update rightly. Residual gap: only a message to an already running host — it takes no sandbox lock
  and its turn reaches the row only when the host logs it, so one arriving between the check and the instance's
  stop ends its turn, as with a rebuild by hand. With one
  sandbox the harness view shows one "sandbox outdated" state with the rebuild action, not a list of projects.
  `GET /api/harnesses` checks upstream on request (npm: the SDK's `claudeCodeVersion`, since Claude Code and the SDK
  move together; GitHub releases for OpenCode), cached 6 h, 15 min after a failure. An update means bumping
  versions.sh and the SDK, running `sandbox-image.sh`, then Rebuild.
- **Setup scripts** (`sandboxes/setup.go`, `supervisor/jobs.go`). Per repository. The script is read from the
  fetched default branch, `origin/<default>:.flow/setup.sh` (a regular file, no link at it or at `.flow`, mode
  100644/100755); main checkouts are only fetched, never moved. The job id carries the script's blob hash and an
  attempt counter: `setup-<key12>-<hash12>-<n>` (`key12` = 12 hex of sha256 of `<project-dir>/<repo>`, `hash12` =
  12 hex of the blob hash; at most 40 characters, a unit-name part whatever the names: the names themselves broke
  the 63-character limit for repositories of about 25 characters). flowd maps an id back by recomputing the key for
  the spec's project dir and repository, reads the blob from `origin/<default>` again and refuses a mismatch.
  `project_repos` keeps `setup_hash` (the blob last taken up), `setup_attempt` and `setup_status`
  (`''`/`running`/`done`/`failed`), so the current job id comes from the row (the setup log reads it there). Flow
  compares the hash when a repository is added, at bring-up and when a session's host starts (one `EnsureRepo` per
  repository before the host starts: the check must precede it; for a resume, a session whose worktrees have their
  recorded base, skipped within 5 min of the start of the project's last clean host-start fetch (every repository
  fetched, every script done) over the same repositories while each is `done` or `''`, so a resume asks GitHub at
  most once per window and a script pushed within it runs up to 5 min late there; a session's first start always
  fetches, as flowd cuts its worktrees from a fresh fetch and its scripts must match, and so does the next start of
  a session whose archive removed its worktrees but failed; the marks live in memory and go at every bring-up,
  rebuild, dropped connection, retry and delete; a session without a repository skips this check, an implementer
  session counts as a resume, or skips it when its orchestrator has no repository), in a warm
  sandbox too: a new hash is a new job id
  and a new run (attempt kept); the old result stays as history. A failed checkout (repository gone, access revoked)
  marks the repository failed with its hash cleared, so its first working checkout runs the script. "Retry setup"
  (`POST /api/projects/{projectId}/setup/retry`, conflict when nothing failed) increments the counter of the failed
  repositories: a new job id, a new run, no rebuild needed. `Project.setup` (`state` the worst repository's,
  `repos[]`) follows each change through `project.updated`. Each bring-up asks flowd for every repository's current
  job: after a create or Rebuild the results are gone (they were on the root filesystem) and every script runs again
  under the same id; otherwise flowd only answers. Jobs of a project run in project order, one at a time, under the
  project's lock, never the sandbox's (a new project's clones and scripts never hold up the others): `PUT /v1/jobs/{id}`, then
  `GET /v1/jobs/{id}` every 2 s (no call waits for the script, so the
  5 min call timeout never cuts it; flowd away for a moment is waited out, the set pushed again, the start asked
  again, which is idempotent). The repository's project is in setup meanwhile; a bring-up's limit grows by each
  repository's script limit plus 2 min. Each job is a root unit `flow-job-<id>` running `flowd job` (multi-call): it opens the log `layout.JobLog` with
  `O_EXCL|O_NOFOLLOW` in `layout.JobDir` (root 0700, refused when it is a link or not root's), runs the
  script with `bash` in a temporary detached worktree at that `origin/<default>` commit (removed afterwards; not the
  main checkout, so the script sees the files of its own commit) as uid/gid 65532 with the agent's supplementary groups (a bare
  uid/gid would drop them), its own process group, stdin `/dev/null`, a session's limits (`BACKEND_SESSION_*`,
  `MemorySwapMax=0`, `OOMPolicy=continue`) and `BACKEND_SETUP_TIMEOUT` (default 20 min; SIGTERM, 10 s, SIGKILL to the
  group; `RuntimeMaxSec` behind it). Environment (the spec says nothing about setup credentials; decided): what a
  `subscription_login` terminal gets (`claude.Env`: PATH, the caches incl. GOCACHE and GOLANGCI_LINT_CACHE,
  GOFLAGS, Playwright, `GH_CONFIG_DIR`, on a rootless image `XDG_RUNTIME_DIR` and `DOCKER_HOST`; the git identity comes from `/etc/gitconfig`), so git and gh reach GitHub through the helper and hosts file), never a
  Claude credential or the MCP token. Bash, not the file's own shebang: no executable bit needed. The log keeps
  whole lines only, each cut at 4 KiB, and the first 4 MiB (a closing line counts what was dropped), so line numbers
  never move. At the end the runner writes
  `layout.JobResult` (temp file + rename: repository, the `origin/<default>` commit it ran at, script blob, exit status, timed out, lines). That
  result is the marker: flowd never starts a job that has one, so a stop and start, Flow's or flowd's restart, or a
  second bring-up find it (or the still running unit, which outlives both) instead of running the script twice. A
  job whose unit ended without a result (the sandbox stopped under it) counts as cut off: the next run starts it
  again from line 1. Exit status not 0 or time limit reached: that repository's project is marked failed (its
  sessions blocked), not the sandbox, which goes on serving the other projects; a failed result keeps the project
  blocked until the script's hash changes or the owner retries. `getSetupLog` reads the jobs in project order
  without the sandbox's lock (a bring-up holds it): a header line per repository (`== owner/name (project): … ==`, a project's card keeps its own parts by it),
  numbered across all; 1000 lines
  per answer, from `after` or the last `tail` lines (the UI reads the end first: a failed script's error is there);
  for `setup`, `warm` and `failed` only (`sandbox_unavailable` otherwise). Config sync, the other job kind, is not
  in it.
- **Config sync** (`configsync`, `supervisor/configsync.go`). The owner's config repository (profile `configRepo`,
  owner/name) is cloned into `/srv/flow-home/agent-config` (home volume: one checkout serves every project and outlives a rebuild), and
  Claude Code's user memory `/srv/flow-home/claude/CLAUDE.md` gets an import line of the repository's `common.md`.
  `common.md`, not the repository's `CLAUDE.md`: the owner's `CLAUDE.md` holds Mac-only rules (local tooling) that
  are wrong in a sandbox; `common.md` is the part that holds everywhere. The memory file is Flow's only while its
  first line is Flow's marker: written, rewritten, or removed when the repository has no `common.md`; a file without
  the marker is the owner's and never touched. Claude Code's user skills `/srv/flow-home/claude/skills` link at the
  checkout's `skills/`: Flow's is the link pointing at exactly that path, a real directory or another link there is
  the owner's and never touched, and the link goes when the repository has no `skills/` or there is no repository. The
  link is created in one step and never replaces an entry that appeared meanwhile, it is owned by the job's user, and
  a committed `skills` symlink in the repository is not followed. OpenCode reads the same place (its config's `skills`
  entry names `/srv/flow-home/claude/skills`), so an unlink removes the skills from both agents, and a running
  `opencode serve` picks up changes without a restart (measured, 2.5.1); the sync does not run before an OpenCode
  session, so it sees the state of the last sync. Memory and skills are linked; settings are not synced. Trap: since
  `claude/skills` IS the checkout's `skills/`, anything written below Claude's user skills directory lands in the
  checkout: a skill rewriting its own files, and equally a new user skill an agent or the owner creates there in a
  session (an untracked file). Either makes the sync refuse every fast-forward (`conflict`), for `common.md` too,
  until it is committed to the config repository or removed from the checkout. Runs: before a
  Claude session's host starts (not for a host already running, not for OpenCode; skipped when the last sync of the
  current repository ended synced, and was recorded, less than 5 min ago, a mark in memory that goes with the
  checkouts' marks at a bring-up), waited for at most 30 s and never failing the start (a longer sync finishes on its
  own). It runs at the start of the host start, beside the project's checkouts and setup scripts, not right before
  the host: behind a long setup script the host starts on a config synced that long ago, and a start that fails on
  its project's setup has still launched a sync (cancelled for the caller, finished and recorded on its own). Also on Sync now (`POST /api/profile/config-sync`); when the
  repository changes. One sync at a time, in the warm sandbox; each is a new flowd job, older results pruned. Never
  discards: local changes or commits in the checkout (agents may edit the config) refuse the fast-forward (exit 2 →
  `conflict`), and the last good commit stays in use, as on every failure. Other failures: `upstream` (git, auth:
  the GitHub App must be installed on the repository; time limit), `sandbox_unavailable` (no warm sandbox). Auth: git's credential helper as for every clone, no token in a URL.
- Rebuild never waits for a bring-up: the sandbox lock still held after `LockWait` (2 s) answers `sandbox_busy`
  (`tryLock`). The short wait lets a `Warm` (session followers, an environment push) pass. A follower whose sandbox
  does not run asks again after 2 s, doubling to 30 s, and at once on `sandbox.updated` (as the session stream
  does).
  `Warm` never waits behind a bring-up that may start the sandbox: it answers "not warm, may run" at once (the
  environment push alone waits, to follow the bring-up); every other wait for the lock ends when its caller leaves.
  Under the lock a project delete counts the open sessions again, and its transaction removes only archived
  sessions and fails with `project_has_sessions` while another is left: a session made after the API's
  count is never lost.
- `Manager.Setup` records `setup` before its bring-up starts (a new row, or a stopped or failed one; skipped while a
  bring-up holds the lock). `sandbox.updated` carries the sandbox, so the chip, the sidebar and Settings follow setup →
  warm from the app stream alone; the browser never applies an answer's sandbox, which may be older than an event
  already shown. A sandbox row that cannot be read publishes no `sandbox.updated` (never a made-up `none`).
  A change of the reported `step`/`stepRepo`/`stepProject` publishes `sandbox.updated` too, only when it changed; a reload of
  the sandbox (`Lookup`) carries it, so a reconnecting browser gets the running step.
- At Flow's start, before any follower runs, a row still `setup` or `stopping` was left by an operation cut off (a
  restart mid bring-up, a store error after the state was written) and turns `failed` (`Manager.Reconcile`): start
  and rebuild work from there. Incus is not asked at that point. Pending project cleanups run at the next bring-up
  after Flow starts.
- **Profile** (`PATCH /api/profile`) decodes into pointers (the generated type cannot tell absent from empty) and
  refuses control characters and oversize values: git name and email end up in the sandbox's `/etc/gitconfig`. A
  changed identity pushes the credential set to the warm sandbox at once; flowd rewrites `user.name`/`user.email`
  there, so it applies at once, running sessions included (unless a repository sets its own `user.email`). Only
  both name and email reach sessions; the Settings page says so when one is empty. The agent preferences
  (`claudeAttribution`, `agentLanguage`, `agentInstructions`) push nothing: each spec carries them, and a session
  keeps those of its first start ("Owner preferences"). The standing instructions are one text of at most 4000 bytes
  of UTF-8 (bytes, not characters: they go into every start line and system prompt; the page counts the same way),
  CRLF taken as LF, trimmed, every control character but the line break and the tab refused. Trimmed = Unicode
  White_Space and U+FEFF off both ends (a byte order mark in front), one set written out on both sides
  (`profile.instructionEdge`, the page's `INSTRUCTION_EDGE`): Go's `TrimSpace` keeps U+FEFF and the browser's `trim`
  keeps U+0085, and a page trimming differently from the server shows a saved text as changed forever. U+FEFF
  inside the text is kept (a format character; only control characters are refused). Tabs pass, unlike in
  the git fields: the text is prose for a system prompt and reaches only the start line (JSON) and the prompt, never
  an environment file.
- **Default model** (`defaultModel` on the profile and on a project) is checked for syntax only. The server never
  applies it: `POST /api/sessions` requires `model`. The new-session form alone preselects, in the order project,
  owner, last used in this browser, catalog default, skipping a value no available provider offers. A spec session
  begins on Fable instead, on Opus once the account's weekly Fable limit is used to 90 % or refuses (read each time the
  form shows; no report counts as room), whatever the stored defaults; a pick by hand stands over it. On an API key,
  which has no such limit, or without that model in the catalog the order above holds. A simple build from a Fable spec
  begins on Opus, any other on the spec's model; an orchestrated one on a composition by the order above, else the
  first available. A line under the pickers names which model does what (`WhoDoes`).

## Notifications

Web Push to the owner's browsers (`internal/notify`, `internal/webpush`), one switch per kind on the profile:
- **needs you** (`notifyNeedsYou`): a session's status turns `approval` (a secret request says so), `question` or
  `plan`; sent urgent.
- **turn done** (`notifyTurnDone`), **turn failed** (`notifyTurnFailed`): a session's status turns `done` or
  `failed`.
- **system** (`notifySystem`): the sandbox turns `failed` and was not failed when the operation began (a retry of a
  failed sandbox that fails again, or a failed stop of it, is no news; one that was warm in between is), a sandbox
  recorded warm is found
  stopped behind Flow's back (Warm's look or its reconnect; never the owner's stop, a rebuild or a delete), a
  repository's setup turns failed, the GitHub connection is lost (refused or expired refresh token).

A child (a session another one started) sends only its `needs you` notes: its end is told its parent, not the owner.
Such a note names and opens the parent; its tag and the check that it still waits are the child's, so the parent's own
notes do not replace it.

A session a schedule started sends its `needs you` notes as any session. Its end is told by the schedule instead
("Schedules" under Lifecycles): the session's `done` or `failed` note is dropped while its target runs and, after,
while the session's status is still the one the target ended on, and one schedule note goes per target that ended
`changed`, `unreported` or `failed`, a flip from `nothing` to `changed` included; `nothing` sends none, nor does a
target whose session the owner archived or deleted while it was open. Title: the schedule's name and the project's;
body: the reported sentence, else a fixed one (no report, or the failure with its error code). It opens the
session and shares its tag, or opens `/schedules/<id>` for a target that failed before it had a session. No kind of
its own: a failed target goes under `notifyTurnFailed`, any other under `notifyTurnDone`. It is sent when the
target ends, also by the reconcile after a restart, so it has no 2 minute rule. A session the owner takes further
after its run sends its own notes again.

A session a signal started is the same, its end told by the signal ("Signals" under Lifecycles) instead: one note
per target that ended `changed`, `unreported` or `failed`, one of a target that flipped from `nothing` to `changed`,
and one of an `unmatched` target at the push that made it ("no project holds <repo>"); `nothing` sends none, nor
does a target whose session the owner archived or deleted while it was open. Title: "Radar" and the repository's,
and the project's when it has one; body: the reported sentence, or the failure with its reason (the error code, or
"ended without a report"). It opens the session and shares its tag, or `/signals/<id>` for a target without one. No
kind of its own: a failed one goes under `notifyTurnFailed`, a `changed` one under `notifyTurnDone`. Sent when the
target ends, as a schedule note is.

The session follower sends on a status change it mirrored, never for a turn ended `lost` (the mark lasts across
stream reconnects until the next `turn.started` or status change) nor for the cut-off after a sandbox stop: a stop
ends every running turn at once, one sandbox note covers them. A `done` or `failed` older than 2 minutes is history
(a follower catching up after an outage) and never sent. An older `approval`, `question` or `plan` may still be
the present: it is held, dropped by any later status, and sent once the follower caught up (the first event younger
than 2 minutes, or 2 s without an event) if the stored row still has that status and is not archived. A fresh
`done` waits 3 s the same way: the host writes `done` at every turn's end, also right before it starts the next
queued message, so a `turn.started` or any other status in that time drops it, and nothing
is announced between queued turns. A row that cannot be read keeps a held note for the next try, 5 times. A repeated
status, a refused mirror, `Reconcile`'s repair at startup and a failed state that stays failed send nothing. The
title says the event and the agent ("Claude is done"); the body gives the session's title as stored when the note is
made, the project's name, the turn's duration and error code (done, failed), and up to 120 characters of agent text
(the last reply, the question, the plan's first line, the approval's command; a secret's name only). The owner
chose this, knowing a note shows on a lock screen and passes the browser vendor's push service. A held note keeps
the text it was held with. One worker delivers the notes
in the order they were made (a newer note of the same tag must arrive last); with 64 waiting, the oldest waiting
one is dropped.

Nothing is sent while a Flow tab is present: visible, focused and with input in the last 5 minutes (the UI decides
and reports every 20 s; the server forgets a tab after 45 s without a report, memory only). A waiting note
(`needs you`) held back that way is kept, the newest per session, at most 32: once no tab is present (the last
tab's report that it left, else a look every 15 s) it is delivered if the session still waits with that status and
is not archived, else forgotten. Other notes are dropped. The signing key (VAPID) is derived from `BACKEND_SEAL_KEY`: a changed key orphans every
subscription (each is dropped at its next send), and dev mode without the variable has push off. An endpoint is
accepted only on the browser vendors' push hosts (Google, Mozilla, Apple, Microsoft). Every session shares the one
owner: notifications isolate nothing between sessions.

## Previews

A dev server a session runs in the sandbox is reached at `preview-<short>-<port>.<preview domain>`
(`BACKEND_PREVIEW_DOMAIN`; `localhost` in dev mode, where the URL carries Flow's port and http). Unset in oidc mode,
previews are off. The expected setup is Flow's own FQDN (`preview-<short>-<port>.flow.example.com`). Flow's own host
is never a preview host, since it carries no label before the domain. The setup shares Flow's site, so the browser
sends the preview hosts, which serve code the agents wrote, every cookie set for the parent domain
(`Domain=example.com`), the identity provider's sign-in among them. The drop list (`BACKEND_PREVIEW_DROP_COOKIES`,
default `authelia_session`) keeps those out of the apps; any other app's parent-domain cookie must be added to it. A
preview domain on a site of its own avoids the issue entirely: no cookie of Flow's site reaches it. `short` is the last 12 hex digits of the
session id (a UUIDv7's random last group), the port is canonical 0-65535; exactly one label sits before the domain. Flow dispatches such hosts before anything else, so a
preview host never reaches `/api/*` or the UI; the request goes through flowd's `Port` reverse proxy (HTTP and
WebSocket) to localhost:<port> inside the sandbox. A host whose short id matches no session, or more than one, or an
archived one, is a 404 page; a sandbox that is not warm a 503 page: a preview never starts the sandbox. The cookie
is checked before the session is looked up, so a request without one costs no database query; a lookup is reused for
30 s (an archive takes effect within that). Each served request counts as activity of the session (`Touch`, at most
once a minute). Preview requests are not in the server log: an app's 502 or a dev server's every asset is its
session's traffic. Flow's own failed hop to flowd is a WARN `flowd proxy` (`target`, `err`), at most one per target
per 30 s (across re-dials); lines held back are counted in `suppressed=<n>` on the next line, or on one written when
the window closes; a browser that went away mid-request stays debug.

Instead, each request once its session is known (the 503 and other-session pages included) goes to that session's
request log in Flow's memory: method, path, port, status (101 for a WebSocket upgrade, its duration the socket's
life), duration. The path goes without the query, and an opaque segment (32 or more of `A-Za-z0-9_-` with a letter
and a digit: a token or signed id) reads `…`, as a query could carry one; at most 2048 bytes. Two rings: the last
5000 requests and, apart, the last 1000 with status 400 and up, so an asset flood never pushes a 5xx out;
`errors=true` reads that ring alone. Owner decision: no database; a restart empties it. `Forget` (the sessions area's
`Archived` hook: an archive, a failed create's delete) drops it with the rest; a request in flight takes its log inside
its `begin` window, so one that began before the archive never makes it again; a log unwritten for 24 h is dropped
too, the backstop for a session gone without the hook. Each log has a random `log` name:
a reader holding another one (a restart, a log made again) reads the tail again, as seqs start over. `readPreviewLog`
(`GET /api/sessions/{id}/preview-log`, `after`/`tail` as the setup log, an API token too) reads it without touching
the sandbox; the session view's Requests dialog polls it. A request turned away before its session is known (not a
preview host, another site, signed out, no such session) is an INFO `preview refused` (`host`, `status`, `reason`,
`method`, `path` as stored); a refused ticket stays the WARN it was.

Previews open only in a browser tab of their own (the header's Preview button points it at a ticket); Flow frames
nothing (owner decision).

- Port 0: the files of the session's directory, for HTML an agent wrote without a dev server. Served through flowd's
  `GET /v1/sessions/{id}/files/{path...}`; a first segment naming a worktree of the session makes that worktree the
  root (its directory missing: 404, no fall back), otherwise the root is the session directory and the whole path lies
  in it, the first segment not checked as a name. `/` itself is still a 404 page; an implementer session's own
  directory is empty, so its port 0 serves nothing. Read-only: GET and HEAD (else a 405 page), no `.git` segment, through a link neither, no listing, a directory
  redirects to its slash (a relative `./<name>/`) and serves its `index.html`, `Cache-Control: no-store`. flowd runs
  as root, while the agent owns the session directory and can rewrite spec.json: either root comes from the
  layout (session's validated project dir and name, + the first segment for a worktree), never the spec's path; it must be a real
  directory, not a symlink, owned by the agent uid (checked before and after opening); every open goes through an
  `os.Root` of it (no way out by `..` or a symlink), non-blocking (a planted FIFO cannot hold the request), regular
  files only, and the opened file's owner must be the agent uid, so a root-only file reachable by any trick (swapped
  directory, hard link) is refused; every refusal is the same 404 page. Same
  ticket, cookie and site rule as a port; the other-session port check does not apply, the host's short id already
  names the session. What the signed-in owner can read there: every agent-owned file of the session directory, not only
  the worktrees' (`.git` aside), untracked and ignored ones too, an `.env` among them. The agent reads them anyway; the cookie and the site rule keep everyone
  else out.
- Ticket: `createPreviewTicket` hands the UI `<preview origin>/__flow/ticket?t=<token>`: 32 random bytes, in memory,
  valid 60 s, one use, bound to that host. Optional `to`: the path (query allowed) the redeem lands on instead of `/`;
  a single leading slash, no `//`, no backslash (a browser may read it as a slash), no control characters, at most
  2048 bytes, else `invalid_request`. Redeemed, it sets the host's cookie and answers 303 with `to` as a relative
  `Location` (never `http.Redirect`, which would clean it; relative, it cannot leave the preview origin) and
  `Referrer-Policy: strict-origin` (the redirected request keeps the navigation's Referer, Flow's origin, which the
  site rule below needs; the token is never in a Referer, the referrer is the page that navigated) and
  `Cache-Control: no-store`; a failed redemption is a 403 page with `no-referrer` and logged, never the token (the
  access log never logs a query).
- Signed out (no valid cookie): a 403 page linking to Flow's origin with `?preview=<host label>&to=<path asked for>`,
  so the UI can open that preview from its session and land on the same path. Built before any session lookup: the
  label and path come from the request alone, a request without a cookie still costs no database query.
- Cookie: `__Host-flow-preview` (Secure, HttpOnly, Path=/, no Domain, SameSite=Lax), value
  `<expiry unix>.<HMAC-SHA256(key, host|expiry)>`, 12 h, so it holds for its host only. `__Host-` and the HMAC bind
  it to the exact host: one session's preview cannot read or reuse another's. The ticket is a top-level navigation,
  which a Lax cookie serves; nothing frames a preview. Other sites are kept out by the site rule below too. Dev mode
  (http) sets `flow-preview`, not Secure. The key is
  HKDF-SHA256 of `BACKEND_SESSION_SECRET` (info "flow preview cookie"), random per process in dev mode: a restart
  there signs previews out. Every request but the ticket needs it, else the signed-out page.
- Cookies to the app: the browser's cookies as it sent them (a dev app's login works), but for Flow's preview cookie
  and the drop list's names (exact, case-sensitive); `Authorization` never. A parent-domain cookie missing from the
  list reaches every preview app.
- Stripped from the answer: every `Set-Cookie` with a `Domain` attribute (it would reach every session's previews on
  the preview domain, or Flow's whole site) or naming Flow's preview cookie or a drop-list name; host-only ones pass.
  The WebSocket 101 included.
- Site rule: a request whose `Sec-Fetch-Site` is `same-site` or `cross-site` is admitted only when its `Origin`, or
  without one its `Referer`, is Flow's own origin (`https://<BACKEND_PUBLIC_FQDN>`; in dev mode any http origin on
  `localhost`, `127.0.0.1` or `[::1]`, whatever its port, so the UI on Vite's dev server counts) or a preview host
  of the same session; else 403. That refuses a no-cors GET from another
  session's preview page (no Origin, `referrerPolicy: 'no-referrer'`, the cookie riding along) and any other site.
  Navigations Flow starts (the new tab it points at the ticket) carry Flow's origin as Referer.
  `same-origin`, `none` or no fetch metadata: refused when `Origin`, or a `Referer` without `Sec-Fetch-Site`,
  names anything else than Flow's own origin, a preview host of the same session or the request's own host; neither
  sent passes. Previews of one session share its trust.
- Listing: `listPreviews` reads flowd's port scan (`Ports`): the session's own listeners, unattributed ones
  (`shared`), and ports opened with `openPreview` (kept in Flow's memory, dropped once the session is found archived
  or gone; `listening: false` while nothing listens). A stray (`Listener.stray`) is not `shared`: every
  session's list flags it `stray` until it was opened there, by `openPreview`, a ticket for it or a request to its
  host (any session's host proxies it). The UI keeps a flagged one out of the Preview button, while the timeline's
  cards and links still open it. A ticket's or request's opening is kept in Flow's memory per session, only while the
  scan shows the stray. flowd's own error answer to the scan is `upstream`; a flowd that cannot be reached is
  `sandbox_unavailable`. The UI shows the list under the header's Preview button.
- Residual risk: a preview page's script can still set a cookie with `Domain=<preview domain>` through
  `document.cookie`, which Flow cannot strip. It reaches every session's previews (one session's app could plant a
  cookie in another's). Under Flow's FQDN that `Domain=<preview domain>` cookie reaches Flow itself as well; inside
  Flow's site a script can also set one for the parent domain, which Flow and the identity provider receive: it could
  fixate a cookie of the identity provider. Flow's own cookies are `__Host-` and immune; a preview domain on a site of
  its own closes the rest.

## Screenshots without a display

A Playwright screenshot in the sandbox needs no display: the browsers run headless. The image installs Playwright
with Chromium and WebKit into `/opt/ms-playwright` (`layout.PlaywrightDir`, owned by the agent user; the home
volume is not mounted when the image is built, so the browsers cannot live there), and every session unit's
environment points `PLAYWRIGHT_BROWSERS_PATH` at it (`host/claude/env.go`). The image check proves the way it
works: Chromium launches headless with its own sandbox (it refuses to start without a usable one), loads a page and
writes a screenshot; WebKit launches and renders (`deploy/image/check.sh`).

The file belongs to no repository, so it goes to the session's `.scratch/` ("Scratch directory" above): an
untracked file in a worktree would hold a push back. The owner opens it through `preview` (Flow's note names the
call): the scratch directory is served as part of the session directory's files, at `/.scratch/<name>` of the
session's preview address ("Previews" above).

## Flow chat

One chat, across all projects and about Flow itself: the owner asks a question, an agent answers. It is never a
session — no row in `sessions`, no project, no spec or build — and its agent changes nothing: an action the owner
asks for it proposes (`propose_action`), Flow stores the proposal, and only the owner's one click applies it. Why:
a model's error (a wrong id, a filter read too wide, a claim it acted) can never act unasked. Its rows are the
chats area's (`internal/chats`, tables `chats` and `chat_proposals`); `chats.updated` on the app stream says the
list changed (a create, an answer's end or failure, seen, an eviction, an applied proposal).

- Its agent runs in a flowd unit like a session's, on `SessionSpec.chat`: no project, no worktrees, no claim, no
  `.scratch`, no `.history` file. Its directory and working directory are `/srv/flow-work/chats/<id>`
  (`layout.ChatDir`). It reads every project — the checkouts and the archived sessions' threads in `.history` —
  and Flow's own docs, `layout.FlowDocs`, which flowd writes at every start from the docs embedded in it (after a
  docs change, `FLOWDOCS_UPDATE=1 go test ./internal/flowdocs/` refreshes that copy). The conversations of sessions
  that are not archived are not searched: they live in the hosts' logs, not in files.
- What it may do is decided twice. The start line takes every tool that could change anything or start anything
  (`Bash`, `Edit`, `MultiEdit`, `NotebookEdit`, `Agent`, `Task`, `WebFetch`, `WebSearch`, `ListAgents`) and offers
  one MCP server and no subagent: `flow` with `BACKEND_MCP_CHAT` and no project id, and no flow note — its role
  names the tools instead. The sidecar's PreToolUse hook then allows only `Read`, `Grep`, `Glob`, `Skill`,
  `ToolSearch`, every tool of that server (`mcp__flow__*`) and `Write` of one bare `*.svg` file name in the chat's
  directory — exactly what the file route below serves, no subdirectory — and refuses the rest, unasked. A hook and
  not `canUseTool` alone: in `auto` the SDK's classifier may decide a call without the callback (sdk.d.ts), and only
  a hook runs in every mode. `canUseTool` carries the
  same rule (one function both call), so a call that does reach it never asks the owner. A chat's settings are the
  `user` source alone: its directory is its own to write, and a `.claude` its Write could reach there would be its
  own hooks at the next start; the skills the role names live in the user source (the config sync's
  `layout.ClaudeSkills`).
- The `flow` tools answer what the chat is about: Flow itself. A call goes over `flowd.sock` with the token of the
  chat's env file, rides the control stream as one `chat.tool` and is decided in `internal/chattools` on the areas'
  read methods, each tool under its own 15 s. Two guards keep the set the chat's own: only a chat's start spec
  carries the switch, and Flow refuses `chat.tool` from every caller whose id is not a running chat. The answers are
  the areas' API values as compact JSON, `range` naming the window (`system_load`: the live values without it, `1h`,
  `24h` or `7d` with; `usage_costs`: `24h`, `7d` or `30d`, default `7d`); every list is capped before it is
  marshalled — the newest or most important entries kept, `omitted` beside it saying how many went — and a text past
  60 KiB, under the tool result cap Claude Code truncates at, sheds entries by halving the caps again, never by
  cutting bytes. The log's and the journal's lines and what the egress log and its asks quote come back with their
  secrets masked (redact). Like everything the chat reads, the answers go to Anthropic with the conversation. Why
  the shape: no tool changes anything (`propose_action` stores a proposal, nothing more) and none runs a model
  behind it (no API inference), so Opus stays the only model an answer comes from and a question costs reads
  only; and the version an answer names is the one this Flow runs, never the newest one there is.
- `propose_action` takes one `action` and its selection. Sessions (`archive`, `settle`, `unsettle`, `seen`, `pin`,
  `unpin`): `ids`, or a filter Flow resolves — `project`, `status`, `settled`, `idleDays` (last activity more than
  n days ago, at most 36500: a larger one would overflow the duration and match everything), all given must match —
  over the owner's sessions not archived, never one another session started (it goes with that one). `status` is
  the host's run status, `done` after every finished turn; what the owner calls done is the sidebar's Done shelf,
  the settled sessions, so `settled: true`. A filter's `archive` leaves pinned sessions out (the pin is the owner's
  keep); ids may still name one. The filter exists because `list_activity` caps its list: "all done sessions"
  picked by id would lose the ones past the cap. Schedules (`schedule_run`, `schedule_enable`, `schedule_disable`,
  `schedule_acknowledge`) and ideas (`idea_done`, `idea_reopen`) by `ids`; `idea_create` with `project` and
  `texts` (each 1 to 2000 characters after trimming), its items' ids their indexes (`"0"`, `"1"`, …). Unknown
  ids, an empty selection ("nothing matches") and an unknown action are the agent's error text. Flow stores every
  item (`chat_proposals`, under the calling chat; never capped) last, after everything that can fail, so a stored
  proposal always comes with its answer, and answers
  `{proposalId, action, count, items: [{id, title, project}], itemsOmitted?, note}`, the items capped like the
  other lists, the note telling the agent nothing has been done. The UI shows the call as a card;
  `GET /api/chats/<id>/proposals/<pid>` reads it, `POST …/apply` with `{items: [ids]}` (a non-empty subset)
  applies it: one apply per proposal, claimed by one `UPDATE … WHERE applied_at IS NULL` before anything runs, so a
  double click runs once and the second is conflict, as is a choice no subset of the items. The items run one at a
  time on the areas' own operations — `ArchiveUnlessLoss` (never a drop: `work_would_be_lost` leaves that session to
  the owner's archive dialog), the sidebar flags, seen to the session's last event, a schedule's run now, enable,
  disable or acknowledge, an idea's create, done or reopen — and a failing item stops none of the rest: its result
  carries the API's error code. The results are written in one go after the last item and `chats.updated` follows;
  a results write that fails is logged and the apply still answers them (the items ran). `appliedAt` set with no
  results is an apply under way, one a restart cut off or one whose write failed.
- One model runs it (`apitypes.ModelOpus`, default effort): fixed, not configurable. The credential is a new
  session's default (the catalog's first usable mode), and none is provider_unavailable. The
  unit stops after every answer: an open chat holds no memory (the conversation is the log and the next question
  resumes it), and the few seconds of start per question are what holding nothing costs.
- The follower, one per running chat, meters the log under the reserved project `chats.UsageProject` — the "Flow
  chat" line of the usage report; the empty project id belongs to helper calls — and records each processed seq.
  The turn's end is one write (running off, `answered_seq`, `updated_at`, failed on `error` or `lost`; an
  interrupted answer is no failure), then the unit stops; a stop that failed is tried again in the background and at
  the server's start. A unit that died without a turn end is seen by the
  follower's periodic unit check (`Service.Check`): its stream goes on, `session.status` failed always follows a
  `turn.ended`, so the unit state is the only sign — and before it is judged the log is read to its end, so a turn
  end already there is the answer's end and never a dead unit's. The chat then fails unread and the next question
  clears it; a turn end that arrived before the run's own question is history — the host logs a crash's open turn
  lost at its next start, which is the next question's — and never closes a later answer. The question the run
  waits for is its row's `waiting_msg` (the question's message id, cleared once its `message.user` is on file), so
  a follower a restart starts waits for the same one. A server restart resumes each follower from `followed_seq`:
  nothing is metered twice and a turn end written while nobody followed is caught up.
- Five chats are kept: creating the sixth removes the oldest and cleans its sandbox up at once (stop with remove,
  then the log); its proposals go with its row (`ON DELETE CASCADE`); a cleanup the sandbox was down for keeps the
  removed row and is retried at the next create and at the server's start.
- A diagram is one SVG file the answer writes in its own directory (`![…](name.svg)`, the `diagram-design` skill).
  `GET /api/chats/<id>/files/<name>` serves it — the id is looked up first, as the stream's, so no session's and no
  removed chat's file goes out, and then a bare `.svg` name, nothing else — as `image/svg+xml` with
  `Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'`,
  `X-Content-Type-Options: nosniff` and `Content-Disposition: attachment`: the SVG is model output served from
  Flow's own origin, so it runs no script, follows no link and downloads instead of rendering.

## Failures

| Failure | What happens | Recovery |
|---|---|---|
| Browser disconnect | nothing in Flow or the sandbox changes | EventSource reconnects with `Last-Event-ID`; durable gap filled from the log, then `live.snapshot` |
| Flow restart or update | hosts keep running turns; control requests wait in flowd | Flow reads `last_seq` per session, re-dials flowd, re-follows from there; flowd sends the pending control requests again on Flow's next control stream; reports still owed are read from the session rows (`status_seq`, `reported_seq`) |
| flowd restart or update | no unit is its child; turns go on, logs keep growing; open control requests are dropped with their callers' connections (the tool call fails) | flowd reattaches by unit name and socket; Flow's streams reconnect; the agent may call the tool again |
| host crash | sidecar dies with it; turn lost | flowd restarts it on the next message: `turn.ended {lost}`, an open approval `expired`, an open plan or question left open (status `plan`/`question`), `session.resumed` |
| sidecar exit or broken pipe | during a turn: `notice {message_may_not_have_run}` (not for a turn the provider began), `turn.ended {error, adapter_exited}`, open request `expired`; between turns: nothing | the host lives on; the owner re-sends if needed; the next message starts a sidecar with `resume` |
| opencode serve restart | the host's event stream breaks; the turn stays open | once the stream is back the adapter reads the message list from the turn's prompt on (OpenCode's `/api/event` has no replay, [openapi.json](https://github.com/anomalyco/opencode/blob/dev/packages/protocol/openapi.json)), emits what it missed, counts each step once, from the stream or the list, and ends the turn if the list shows its end; an approval, question or plan settled in the break ends `expired`, by the server's pending lists; a turn still catching up two minutes after the break ends with `message_may_not_have_run` and `adapter_exited`, also when serve accepts requests and never answers (the reads share that deadline, the writes 5 s more); a steered message still held is settled from the list and the inbox |
| sandbox stop | all units end | Flow sets a cut-off turn's row `failed` (not reported until the restarted host logs that `failed`) and keeps it open (`turn_started_at`); on start, only the hosts of those sessions start at once (two at a time, after the sandbox is warm), log the turn `lost` and `session.resumed {sandbox_start}`, leave queued messages queued and are stopped again; every other host starts when needed, and a message's start drains the queue |
| host (machine) reboot | Incus starts nothing by default; Flow reconciles | the sandbox starts on demand |
| Incus restart | units survive (spike 11) | Flow holds no exec, so Incus restarts in about 2 s |
| setup script fails or runs past its limit | that repository's project is marked failed, its sessions blocked, its log kept; the sandbox and other projects run on | the owner reads `getSetupLog`, fixes the script (the changed hash runs it again) or uses "retry setup"; no rebuild |
| session idle stop with an open approval, question or plan | the session's host shuts down gracefully (`BACKEND_SESSION_IDLE_STOP`, the clock in Flow's memory, restarted with Flow); the turn ends `interrupted`; an approval ends `expired`, a later answer is refused `request_not_pending`; a plan or question stays open | the owner's next message resumes the session and expires one still open (another session's message is queued behind it); its answer resumes the session with a turn that tells the agent |
| Flow down over one or several slots of a schedule | running schedule sessions go on in flowd; nothing is claimed or started | the first pass ends the targets whose session ended meanwhile (from the mirrored rows), claims one run per due schedule, never one per slot missed, and creates the sessions of `pending` targets, a create cut off by the shutdown again under the same clientId |
| sandbox stopped or unreachable when a `nothing` session is to be archived | the target stays `nothing`, the session unarchived and unseen | one try per pass, 5 in all, then the target counts as `changed` and the owner is told |
| Flow or flowd restart during a setup script | the job's unit runs on; the sandbox row turns `failed` at Flow's start (`Reconcile`), the repository row stays `running` | the next start finds the same job id and waits for it, never runs it twice |
| host bridge `flowbr0` missing | the sandbox is `failed`, nothing created or started, no retry | host-setup.sh makes the network again; the next start brings the sandbox up |
| bridge made again under the running sandbox | it runs on, cut off (Incus never re-attaches a NIC) | the next bring-up restarts it onto the bridge |
| host boot | Incus waits for Docker's bridge (drop-in, at most 120 s), else autostart fails and leaves the sandbox stopped; an API address still missing then is retried once after 30 s, then never | `flow-incus-listen.service` sets the listener again once Docker has made the bridge; the sandbox starts on demand |

## How an orchestrated task runs

What happens between the owner's request and the merge, in order. The wording the agents follow is
`host/claude/roles.go`; the stamps of the steps are the course's ("Course and merge guard"). Which model runs where:
"Session role" above.

1. **Plan.** The orchestrator plans itself from what its `Explore` subagent (Read, Grep, Glob, Bash) found;
   what only the owner can decide, it asks before writing the plan. A plan of more than one unit lists its units in
   a table: unit, files (exact paths), needs (the units it waits for). Units that share no file and need none of
   each other form a wave. A session built from an approved spec does not plan: the spec is its plan, carries the
   same table, and the session takes its waves from it.
2. **Plan check.** Before the plan goes to the owner (`ExitPlanMode`) a `plan-reviewer` reads the plan's text
   alone, no tools, and answers `OBJECTIONS: n` (`internal/adapterkit`): a subagent in `orchestrated`, in the other
   compositions a round of started sessions, one per OpenCode model with a stored key, all reading the same plan at
   once ("Review sessions", 6). The reviewers also check the waves: units of one wave that share a file or
   need another's result, units run one after another that could share a wave. Each reviewer's objections are
   judged one by one, one raised twice counts once; those that hold are worked in; no plan is proposed unchecked.
   The course's plan check is one pass per round: it ends once every session of the round answered (missing when one
   gave no readable answer, its objections kept per reviewer), names the round's first model, and messages to the
   round's sessions side by side in one turn are one pass.
3. **Briefs.** One brief per unit of work, one unit is one commit: Goal, Files (the exact paths, nothing else may
   be touched), Change, Constraints, Check (one command), Report (CHANGED / CHECK / OPEN).
4. **Implementation.** In `orchestrated` the `implementer` subagent takes one brief per call and writes the code in
   the orchestrator's own worktree (the spec session's for an orchestrator forked from its spec session); it never
   commits — the orchestrator runs the Check itself and commits. In `orchestrated-opencode` and `orchestrated-mimo`
   the implementers are sessions the orchestrator starts, each working in the orchestrator's worktrees (the spec
   session's for a forked orchestrator) the same way, never committing ("Implementer sessions", 6). The units of
   one wave run at once, the rest one after another (a plan without a table, a spec approved before it: units on
   disjoint files that need nothing of each other run at once); while any unit runs there is no commit and no
   repo-wide check. A file several units would touch (route table, API spec, lockfile, generated code, golden,
   locale) is a unit of its own before the wave, or after it when it needs the units' code: parallel implementers
   share one worktree, each would see the others' half-done changes to it and its Check would go red from foreign
   work. When no unit's Check needs that file (a golden, the embedded docs copy), it is in no unit's brief instead:
   the plan names it and its command below the table, the orchestrator runs that one command itself before every
   full check and again when a later fix changes its source, and once the last wave has reported commits the result
   as a commit of its own. A session started with no role is a unit that runs on its own while the orchestrator goes
   on: its own worktree and branch, its own turns, visible to the owner; its report arrives as a message, and once
   its work is merged or pushed the orchestrator ends it.
5. **Code review.** Once per worktree with changes, Claude Code's own `code-review` skill, run by the `code-reviewer`
   subagent on its model (the findings all go back
   as one brief; their fixes get no new review).
6. **Acceptance** (from an approved spec that names acceptance criteria). The review's fixes committed, before the
   push: an `acceptance-reviewer` subagent, in every composition, reads the spec and the diff and answers per
   criterion `met`, `not_met`, `changed` or `not_checked` with its evidence, then what was built beyond the spec
   (`internal/adapterkit`). The orchestrator starts it and acts on it but does not judge: it wrote the briefs, so it
   would miss again what they miss. The spec comes word for word from the host (`.scratch/spec.md` in the session
   directory, written at every turn's start from the log, a revision's once approved), never as the orchestrator's
   account of it. What is not met goes back as one brief, then one more check, never a third; the rest is told to
   the owner.
7. **Gate and merge.** The repository's gate (ship's pre-push hook) must have passed per repository (`check.ran`;
   its flaky tests are in `.checks/flaky-tests.md`). The work lands through one pull request per repository: the
   merge guard refuses `gh pr merge` and a push to the default branch alike while a stamp of the review or the gate
   is missing.

## Course and merge guard

An orchestrated task has a fixed course: mock and mock review (when UI is involved), plan, plan check, units, code review,
fixes, gate, merge, release, deploy; one started from an approved spec has the spec in place of mock to plan
check, and the acceptance check between fixes and gate. Flow stamps each step from what it saw (`docs/events.md` "Course"), never from what the agent
says, and refuses the merge while a stamp is missing. The course runs in cycles: a new plan after an approval opens
one, and so does a unit that starts after the merge (iterative work: the next round, plan and plan check `none` in
it, never blocking). The guard reads only the current cycle; the finished ones before it stay as small entries
(`earlier`: pull request, version, merge and release time).

- One source: the orchestrator's session host. Every fact is in its own log or its worktrees' git, so no Flow→flowd
  push and nothing waits on Flow being up. The host folds after each applied event, re-reads git (5 s bound) after
  commits, worktrees and overrides, and logs `course.updated` when the steps or the ways back taken change.
- The check: the sidecar's PreToolUse Bash hook matches merge-ish commands only (`gh pr merge`, `git push` to the
  default branch, `git push --no-verify`; fixture `contract/fixtures/merge.jsonl`, read by Go and Node) and asks the
  host over its socket (`course_check`). A push that names no branch (`git push`, `git push origin HEAD`) merges
  where the default branch is checked out: a clone below the session directory stands on it, a session worktree on
  the session's. Where nobody can tell the branch (a directory in no known worktree, `git checkout -`) the push counts
  as one of the default branch; the refusal says to name the branch. Both sides split a command line at quoted separators too, on purpose: an apostrophe in a heredoc or a
  comment must not hide the commands after it; what that cuts apart (`X="a;b" git push`) is read a second time. The host reads git at that moment, so a unit and a merge in the same turn
  are judged on the commits as they are. Claude Code runs matching PreToolUse hooks side by side, so the check runs
  beside load admission, not before it.
- Fail closed: an unreachable host, a hook past 30 s or a git read that fails denies the merge. Only sessions started
  with a guard socket (orchestrators, spec sessions) carry the hook; every other command never asks. A spec session's
  host lets every merge through at once (no review or gate in its course): its spec guard refuses them.
- Spec session, two more hooks with the spec guard (`specSession`; off where it is off, a forked build too), both
  rules broken in production while they were role text only. `ExitPlanMode` asks the host (`plan_check`, no payload,
  answer `{plan: {checked}}`): whether a plan reviewer session call ended in the current cycle (`Fold.PlanChecked`: a
  `create_session` with role plan-reviewer or a `send_message` to one of its review sessions, ended ok, refused, undelivered
  or open at its turn's end; calls, not sessions: a create that started a round of several counts once; not one in flight, not an `Agent` plan-reviewer call, which a spec session does not
  define; an approval resets it, a rejection does not). An attempt, not a pass: a refused reviewer (no key for its
  model) counted as no pass denied the plan for good, the owner's "propose it anyway" included; the course shows the
  check missing, the role text governs retry and asking. None: denied, the agent told a mock needs no `ExitPlanMode`
  and a plan goes to the check first; a "plan for the mock" approved without a check was taken for the real plan. Fail closed as the merge
  guard. Claude Code's `SendMessage` is denied outright: a continued mock-writer runs without its write window
  (`mockWriterHook` opens one at an `Agent` launch only), in plan, every edit refused, no mock round counted; a
  change is a new mock-writer run. Flow's `send_message` (check again) is another tool. Hooks, not `disallowedTools`:
  a fork that is no orchestrator shares the spec session's tool list (prompt cache).
- `AskUserQuestion` is denied while a mock-writer runs, `ExitPlanMode` until the owner's answer to the mock too
  (`mockDialogHook`): a message of the owner's sent after the last write of it or a question answered; another
  session's report is none, nor one steered in before the write; one queued at the host carries no send time, it counts
  when its turn starts. Why: the owner got a dialog about a mock that could not be opened from the header's Preview
  yet. That lists the mock rounds' pages from the course once their run ended, beside the addresses in the agent's text
  (one in a question makes no preview card). From then on the dialog is wanted at once; the mock review begins with it,
  else with the turn's end. Kept in the sidecar's memory: a restart forgets it.
- Per repository: gate, merge and release are kept per repository, every other step once for the session. Sessions
  routinely work in more than one (a flow session also changing trick77/ship, the base all projects build on); with
  all of it on the first repository, another repository's merge reopened a done release and the guard refused a merge
  against the wrong repository's gate. A command counts for the repository it runs in: `tool.finished.cwd` through
  the command's `cd <dir>`, `git -C <dir>`, `gh … -R owner/name`; a directory is a worktree's, a clone below the
  session directory the host found (its own clone), or else the first repository's (`docs/events.md` "Repositories").
- The guard checks the code review for the session and the gate only for the repository the command merges in; where
  that is unknown, every repository's with commits of its own. A clone without a pre-push hook reads gate `off` only
  when the repository has no gate (no `ship.yaml` in HEAD; read from HEAD, so an uncommitted deletion does not
  count): the guard then checks only the review. With `ship.yaml` in HEAD the gate is `missing`, whatever another
  repository's hook did, and the guard refuses with the `make hooks` hint; the owner's override per commit is the only
  way past, and the merge it lets through keeps the gate `missing`, never `done`: no hook ran. A committed deletion of
  `ship.yaml` reads `off` again; it shows in the pull request's diff.
- A repository whose own CI releases on a push to its default branch (its workflows: such a trigger plus a release
  job) shows release `ci` once merged, no release button: no command of the agent's releases it. Its release step
  says so (`selfRelease`) as soon as the host read the workflows, before the merge too, so the go never
  promises a release command there. A version tag on
  origin that holds the merged commit stamps it `done`; the host reads tags right after the merge, at turn end and
  every 60 s while one waits, up to 30 min per merge. Every other repository's release closes the same way when no
  release command the fold saw did (one by hand, a misread one): read right after the merge and at each turn end,
  then every 60 s for 30 min after it.
- The acceptance check never reaches the guard, whatever it says or whether it ran: a model's judgement would hold a
  merge on a misreading. The line under a merge that waits on the owner shows it instead (criteria met, the ones that
  are not, "Ask for a fix", "Check again"), and the step never becomes the one the course stands at for being stale
  or missing.
- The owner's pass: `course.override {head}` holds for that commit; a new commit needs the stamps again. It is keyed
  on the HEAD of the repository the command merges in (unknown: the first with commits of its own).
- The guard is a default, not a setting: the owner's pass is the one way past it, per commit.
- The session page is one timeline in time. In a spec session each pass of a step (`course.spans`) sets a marker where
  it began: a divider with the step, its model, its fact and, once done, its stamp. A marker folds its section, the items
  up to the next marker; open by default are the newest one and those holding something from the owner's last word on.
  A step's result stands where its pass made it, in full only as the step's newest. What waits on the owner leaves a
  trace where it came and shows last. A course without spans (none begun, an older host) sets no markers.
  Every other conversation has neither markers nor results: the talk, the tool groups and what waits on the owner. An
  orchestrator's steps show in its factory view; a session on one model gets no steps at all (owner's rule: guidance
  is the orchestrated mode's), though its ship course logs spans too.
- The session's recap stands in the margin beside the stream, on a narrow pane in a line above it.
- A spec session with a plan has two views, Spec and Conversation, and opens on Spec: the newest plan as a page, the
  passages changed since the version before marked, the next step (approve, ask for changes, how to build), the build
  it went to and each plan reviewer with its objections beside it. The conversation shows every version as a short
  card. A message sent from the composer switches to the conversation; nothing else switches by itself: a plan that
  waits while the conversation shows puts a dot on "Spec". Without a plan there is only the conversation.
- The plan button in the header shows the newest plan in every session that has one; a build shows its spec's.
- A line at the stream's end says what the course waits on the owner for and sends the next step (merge, release,
  deploy) as a plain message to the orchestrator: the guard still judges the merge.
- The working row ("Thinking…") sits at the end of the stream, above the open asks; a folded section never hides it.
- Four stations hold the steps: Planning (spec, mock, mock review, plan, plan check), Workshop (units, fixes: built
  there though they follow the review), Inspection (code review, acceptance, gate: they check the work, a fix pushed
  after them opens the station again), Shipping (merge, release, deploy: the steps the owner's go carries). An
  orchestrator's build shows them as the factory view: there the spec session's plan steps stand before the build's
  spec step, with each reviewer's model and objections. After the spec step the view puts a Breakdown of its own, no
  step of the course: from the spec to the first step that begins, while the orchestrator reads and splits the work
  and the units are still pending. A check that read an older version ("stale") holds nothing
  up, after the approval either; a plan approved though its reviewers could not be started reads "missing". What the
  planning cost is a figure of its own and part of the total: the view's costs are the cost popover's, one
  reading for both. A started session links to the one that started it.
  The sidebar row of a steered course says the station and the step it stands at, its wait on the owner as a wait.
- The owner's go: one control sends "go through merge / release / deploy" as a message whose `go` the course keeps
  (`course.updated` `go`), so the covered steps still open read "next". A record for the UI only: the
  agent reads the text, the note and the guard never read it. It holds while the turn begun after its message can
  still carry it out and ends with that turn: nothing starts a turn when a tag lands or a deploy ends, so a go left
  standing after it would promise what nobody does. It ends sooner with its target step done, a covered step failed
  (merge refused, deploy failed), HEAD off the commit the owner saw before the merge, the owner's next message (with
  a go: the new one) or a new cycle. All from the log, so a restart folds the same. The head binds through what the
  log shows: a go whose head a `commits.added` already passed takes no force (queued behind a turn that committed);
  inside its turn `commits.added` comes only with the end facts, so the host holds git against the head itself (each
  read after a push or merge, the guard's read before a merge, and the last read when the go comes) and logs
  `course.moved`, which the fold judges again. A message with a go is never steered into a running turn: it waits
  for its own. Through deploy only where the agent is offered the deploy tool and the project has a target on a
  deploy server labelled `ship.deploy=true` (`deployable`, as Flow read the targets for the host's start: a target added or gone later counts
  from the host's next start); the deploy step itself shows only once the tool was called there,
  or an answer of it named a target the host's start did not know.
- Not a security boundary. The host and the agent run as the same uid, so the agent can reach the host socket, and
  the guard is a lock on the standard paths only: a merge through the terminal, `gh api` or a renamed binary passes.
  It catches the agent forgetting a step, not an agent working around it.

## Course decisions

The course's transitions are the agent's today: it decides from its role text whether a step is done, what comes
next, when to ask the owner and when to go back; Flow only stamps what it saw and refuses the merge. Most planning
transitions are facts since the spec session (the owner's approval, the reviewer's `OBJECTIONS:` block). Where free
text decides, a decision model reads it: OpenAI's Decisions API (`POST /v1/decisions`, `gpt-6-luna`, one typed
question per call: a choice with a confidence, or a predicate's probability; `internal/decide`). Required: without
`LLMWIRE_OPENAI_API_KEY` the server does not start.

Shadow phase (now): Flow asks, records what it would do and what the agent did, and steers nothing. The pairs set
the thresholds before Flow takes a transition itself (then the course-wide guard refuses out-of-order calls).

One answer shows: `open_decision` at 0.8 or more writes the turn's end to `sessions.owner_ask_seq`, and the summary says
`asksOwner` while that is still the last turn's end, so the sidebar and the factory view call the owner for a question
asked in plain text. An undecided answer, a refusal or a failed call shows nothing. A display only: no step, guard or
note hangs on it. The first 444 decisions (15. to 21.12.2026) are why it is this one: 203 of 221 were clear, while of
the 11 sure answers to `scope_change` 10 read Flow's own merge button as a change of the spec. A session with a pull
request open and not merged is not called waiting by that alone: Flow does not see a merge made on GitHub, so it
would wait for good.

- Questions (`internal/coursemachine`): `mock_review_reply`, the owner's message in a spec session while the mock
  review runs, or the question dialog answered first in that round (approve → plan, change → mock, question → stay); `scope_change`, the owner's message in a build from a
  spec, not the first one that carries the spec nor one with a `go` (a button's, its meaning is known) (correction → build, scope_change → revision); `unit_report`, an
  implementer's handback or the report of a started session the course counts as a unit (a review session's verdict
  is none) in a build from a spec (complete → code review, or units while others run; partial, failed → units;
  blocked → owner); `open_decision`, the agent's last text of a turn in any
  session the owner talks to, from a spec or not (does it leave a decision to the owner → owner, else agent).
- Below the threshold (global 0.8: a choice's confidence; a predicate's probability at least 0.8 or at most 0.2)
  or refused: the owner decides. One mechanism for "when to ask the owner".
- What the agent did (`actual`): read from the events after the ask. mock: the mock's round went up; plan: the plan
  step moved; stay: the owner wrote again first. units: a unit started; code_review: the review began; owner: the
  session waited for a permission, question or plan. build: the build started an implementer or added commits since;
  revision: a revision spec session of the build began (`revision_of`); neither yet: no act. `open_decision` gets
  none: after a turn ends the owner nearly always writes next, whatever the text left open; its rows are labelled
  by hand.
- Server only (`internal/decisions`): one more meter in the follower's fan-out (`sessions.Meters`). Observe never
  fails and never waits: a question is a row (`course_decisions`, unique by session, seq, question, so a replayed
  event asks nothing twice), queued (64, two asked at a time, 60 s each); a full queue records it `failed`
  `dropped`. Sessions' hosts stay untouched: no key and no OpenAI egress in the sandbox. Workers' sessions are
  not observed; a build not from a spec is asked `open_decision` alone.
- Up to 6000 characters of each text, redacted (`redact.String`), go to OpenAI; a longer one keeps its first 2000
  and its end, where a report or reply puts its conclusion. Every call is a helper call in the ledger (task = the
  question; one past its deadline too, class `timeout`; only one cut off by the shutdown is not), its cost the input
  tokens at $0.10/1M (read 2026-12-13; cached input at the same rate until its own price is known: an upper bound).
- The row keeps that text (`input`): session logs are dropped at archive, and a pair nobody can reread cannot be
  labelled or checked. The observer blanks it 90 days after the ask (`TextDays`, at start and daily), so session
  text does not outlive the calibration; the pair itself stays.
- In memory per session (dropped at `Forget`): the course, the turn's last text, its open implementer runs, the
  pending decisions. A server restart loses the pending ones' acts: their `actual` stays empty. Questions still
  unanswered then are closed `failed` `interrupted` when the next process starts, before it asks anything. An event
  the follower hands on again is taken once (per session, by seq).
- `GET /api/course-decisions` (token-readable) lists the pairs for calibration.

## Where state lives

| State | Place |
|---|---|
| Conversation, tool calls, requests, todo, PR set history | sandbox event log (work volume) |
| Checkouts, worktrees, session specs and claims | work volume |
| Sidebar fields, worktrees, PR numbers, modes, credentials (sealed), sandbox rows | Flow SQLite (`docs/schema.md`) |
| Message queue, queued reports of started sessions included | host, logged as `message.queued`/`message.dequeued` (survives reloads and restarts) |
| Load admission queue; heavy-command table | flowd memory (a restart admits the waiting hooks); `/var/lib/flow/gate-heavy.json` |
| Terminal scrollback | terminal unit memory (256 KiB ring) |
| Claude login, transcripts, OpenCode data, caches | home volume |
| Push subscriptions | Flow SQLite, table `push_subscriptions` |
| Schedules, their runs and targets (the agent's report included) | Flow SQLite (`schedules`, `schedule_projects`, `schedule_runs`, `schedule_run_targets`); nothing in memory but the day of the last prune |
| Signals, the pushes they came in and their findings (the agent's report and the deploy Flow saw included) | Flow SQLite (`signal_settings`, `signal_projects`, `signal_deliveries`, `signal_targets`, `signal_findings`); nothing in memory but the day of the last prune |
| Presence (a Flow tab in front) | Flow memory only |
| Central MCP servers, their headers (sensitive ones sealed), where each is active | Flow SQLite (`mcp_servers`, `mcp_server_headers`, `project_mcp_servers`); opened values in flowd's memory (the push) and the session's env file (tmpfs) |
| A central MCP server's last reported status | Flow memory only (empty after a restart until a session reports) |

## Security rules that follow

- Sign-in (`docs/auth.md`): OIDC through kit/auth, admitting only the configured subject or group; every API route
  but the auth endpoints needs the session cookie and answers `unauthenticated` without it; state changes must come
  from Flow's public origin.
- Flow's API refuses requests whose `Origin`/`Referer` is a preview host (`preview_origin`); preview hosts get
  their own host-only cookie through a one-use ticket; the proxy strips that cookie and `Authorization`
  ("Previews").
- Everything the sandbox sends (events, control requests, diffs) is untrusted input; a request's project is the
  calling session's (`sessions.project_id`), never an id the sandbox names.
- Nothing on the sandbox network answers without authentication: the sandbox reaches Flow's container there at L2.
  Flow's browser API refuses every request whose local or remote address is on the sandbox subnet.
- Exec through Incus only for bounded bootstrap commands; never a long-lived exec.

## Provisional and unverified

- Plan approval through `canUseTool` for `ExitPlanMode` is not documented in the SDK pages; mapping assumes allow =
  approve, deny with message = keep planning.
- The SDK's todo tools differ by model: `TodoWrite` on older models, `TaskCreate`/`TaskUpdate` on newer ones
  ([todo-tracking](https://code.claude.com/docs/en/agent-sdk/todo-tracking)); the sidecar keeps the list and emits
  `todo.updated` for both.
- OpenCode has two release lines (v1.19.6 marked latest, v2.4.2 newest, both 2026-11); Flow pins a v2.x for the
  V2 API (`/api/*`, HTTP Basic user `opencode`, `OPENCODE_PASSWORD`; questions arrive as forms; no todo events).
  The OpenCode API facts were measured through recordings (`contract/fixtures/opencode/`): the older ones against
  opencode serve 2.4.1 on macOS; the runs the server starts by itself, the inbox frames, the job API and the
  interrupt behaviour in `docs/events.md` against the image's 2.4.2 in a Linux sandbox (`background-shell.sse`,
  `background-shell.messages.json`). The unit's systemd properties (`Restart=always` over the transient default,
  `StartLimitIntervalSec=0`, the optional `EnvironmentFile=-`) are not verified on a sandbox yet.
- OpenCode's message list carries a failed step's `error` on its assistant entry: measured for `aborted` only (an
  interrupted step, `tool-turn.messages.json`); how the list holds a provider's failure is unmeasured, so the
  adapter reads any shape.
- Incus facts come from `rest-api.yaml` on `main`, newer than the spike's 6.0.4 LTS: fields added after 6.0 are
  provisional until checked against the deployed version.
