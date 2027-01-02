# Process ownership and commands

Who owns which process in the sandbox, what a session's start carries, and how a message reaches the agent.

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
  must fit before it is written); the command guards (`guard.ts`, `PreToolUse` hooks that deny a call before it runs:
  a merge the host refuses, see `docs/course.md`, "Course and merge guard", a spec session's commit or push, a git
  command that cannot be taken back); load admission (`admit.ts`: the hook asks flowd and holds the ticket while the
  command runs, see transport.md, Load admission); where each Bash call runs (`cwds.ts`: only the hook's input has the
  directory, `tool.finished` carries it); steered messages the agent has not read yet (`session.ts`: Claude Code's frames
  say where each went, an unread one goes back to the host's queue); the context limit (`session.ts` asks Claude Code
  where the conversation compacts, for `context.updated`). Rule: nothing both harnesses need lives only in the sidecar; it has a host-side home
  or a Go twin held to it by a shared fixture (`limits.jsonl`, `pullrequest.jsonl`, `agenttype.jsonl`,
  `secretrequest.jsonl`, `attachments.jsonl`, `names.jsonl`, `merge.jsonl`).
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
  (no public share links, no self-update, the admission plugin, serve's own API denied). Before flowd starts such a host it makes sure the unit is up, waiting up to 15 s for a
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
  figure; only a turn the host ends itself carries the host's measure, for a lost one from its start to its last
  event before the restart; the ledger ends the turn and its `working` or `approval` there, so the downtime is no
  agent time and no wait for an approval). The snapshots' objects go to a side store in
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
  with `BACKEND_MCP_CHAT` in place of `BACKEND_PROJECT_ID` (the flow tool server, see tools.md; the sidecar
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
  `scratchBeside`), else a write there asks the owner. In plan mode Claude Code asks for a write there all the same: the
  sidecar allows a spec session's lead its Write and Edit there (`scratchWrite`), but not in `mock/` or to `spec.md`. The files preview serves it as any file of the session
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
  from the worktree. Exception: an implementer or review session (see tools.md) has no worktree and works in the directory of the
  session that started it (its worktree, or its session directory with several or none), resolved again at each start;
  a build forked from its spec session likewise in the spec session's ("From a spec", "Fork").
- **Claude models** are Claude Code's family aliases, `fable`, `opus`, `sonnet`, `haiku`, never a release's id: the
  owner's rule is always the newest release, no version pinned anywhere (catalog, compositions, chat, signals, stored
  sessions, schedules and defaults; migration 0095 moved the stored ids). Claude Code resolves an alias at each start,
  so a session moves to a new release at its next start and that start's first request writes its prompt cache anew.
  `turn.ended.models` names the release that ran (`claude-opus-5-5`): whatever holds a requested model against a
  reported one compares families (`apitypes.SameModel`: the cost shares of subagents). The catalog and every picker, a
  running session's too, name the family ("Opus"), never a release (owner's call); the usage views name every reported
  release ("Opus 5.5"). OpenCode's ids stay as they are: they have no alias, and MiMo's price is entered by hand per
  release.
- **Session role** (`sessions.role`: `standard`, `orchestrator`). Set at creation and fixed: a Claude session whose
  model is a composition's id becomes an `orchestrator` session on the model and effort it resolves to; the row
  records the id (`sessions.composition`; an orchestrator row without a known one counts as `orchestrated`). Three
  compositions, fixed, not configurable. All: the orchestrator runs on `opus` at `high` (plans, briefs, checks,
  commits; the owner's decision, 02.01.2027: Opus 5.6 is ahead of Fable 5.2 in coding benchmarks, costs less and puts
  no load on Fable's weekly limit), subagent `Explore` on `sonnet` (search; tools Read, Grep, Glob, Bash); a
  `plan-reviewer` without tools checks the plan once, from its text alone (answers `OBJECTIONS:`); the code review is
  Claude Code's own `code-review` skill, run by a subagent `code-reviewer` on `opus` that does nothing else:
  the skill runs on the model of whoever calls it (measured on Claude Code 2.1.341), and called by the orchestrator it
  was 69 % of a session's Fable spend (three sessions, 19.12.2026); a subagent `acceptance-reviewer` on `opus` (Read, Grep, Glob,
  Bash, Write for the scripts that drive a UI) checks a build from a spec against it, defined only there. It drives the
  UI since a trial on three merged builds (26.12.2026): on 23 criteria it never contradicted the reading, but saw five
  defects no criterion named, in about 8 min. Why: a fresh context per step re-read the code every time (measured: 19.5 min
  to a small request's first plan), so whatever the next step needs again stays in one warm
  context. A row keeps the model and effort it was created with; subagents and role text always come from the current
  composition. An orchestrator built from a spec forks the spec session like any Claude build and keeps its role,
  subagents and policy at every start (**Fork**). `orchestrated`: subagents `implementer` (one brief per call, no further subagents) and `plan-reviewer`,
  both on `opus`. Every role on `opus` names its effort, the owner's decision: `high` for the orchestrator, `code-reviewer` and
  `acceptance-reviewer` of every composition and the `plan-reviewer` subagent of `orchestrated`, as their misses are
  costly; `medium` (Opus's own) for the `implementer` subagent. Why named: a subagent on the session's model without an
  effort of its own inherits the session's, here the orchestrator's `high`. Every other role runs at its model's own.
  `orchestrated-opencode` and `orchestrated-mimo`: neither of these two; sessions the orchestrator starts implement, in its
  worktrees, and check the plan (see tools.md, Implementer sessions, Review sessions), at the model's default effort; the
  implementer on `deepseek/deepseek-flash` and `xiaomi-token-plan-sgp/mimo-v2.6-pro`. Their `plan-reviewer` role
  names no model: every OpenCode model whose key is stored reads the plan, each in a session of its own, all at once
  (`planReviewers`); the catalog lists the role once per such model (each OpenCode model when none is stored). A
  composition is available only with the implementer's key and at least one reviewer that can run. The server alone chooses a
  session's subagents (`providerTable.subagents`): the composition's roles without the session ones, without
  `plan-reviewer` in a build from a spec and without `acceptance-reviewer` in any other; that is `SessionSpec.agents`, and the
  host defines what it is given. `GET /api/sessions/{id}/roles` names the same list, plus the orchestrator itself, the sessions that read
  the plan (until there are any, those its check will start), the implementer's sessions and the spec writer. Known
  limit, the owner's decision (no stored state): it answers from the current composition, so a session still running
  from before a release that changed it shows what its next start gets. `claude.Role` reads "no `implementer` among them" as implementing in sessions. The UI labels `orchestrated`
  "Orchestrated · Claude only", `orchestrated-opencode` "Orchestrated · Mixed (DeepSeek)" and `orchestrated-mimo`
  "Orchestrated · Mixed (MiMo)": stored default models name the id `orchestrated` and must keep their mode. The plan review session is started in a message of its
  own: measured, in auto mode a `flow` tool call beside a subagent call gets no verdict, because the hook's rewrite of
  the Agent call's input voids the classifier's review of the other calls in that response.
  Path: the row's role → `SessionSpec.role`, `composition` and `agents` (name, model, effort per subagent), sent on
  every start, so flowd takes none of them from its stored spec → `claude.Session` → the start line's `rolePrompt` (its text differs per
  composition), `agents` and `subagentPolicy` (`claude.Role`). The wording (role text, subagent
  descriptions, prompts and tools) lives in `host/claude/roles.go`; an agent definition's empty `tools` list means no
  tools, a missing one all. What Flow enforces: the model and effort of every subagent call (`docs/events.md`, Subagents
  in the foreground; not a forked skill's, such as `code-review`: it starts through the Skill tool, which neither the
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
  sessions (tools.md, Review sessions). Spec rows from before on OpenCode became build sessions with no approval (0074, as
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
  the answer and a question dialog about it, the plan only after the answer; what the build must wait for goes in a
  section `## Precondition` (the build checks it first and builds nothing while it is not met; role text only: the
  owner decided against Flow holding the start back); never commit, push, merge, tag or open a PR; before a plan's first `ExitPlanMode` one review round (one `create_session`, `role: plan-reviewer`, then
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
  stash, tag, cherry-pick, revert, am, update-ref, subtree, commit-tree or filter-branch, a git command in a form that
  moves, renames or deletes a ref (`branch` with force, delete or move, `checkout -B`, `switch -C`, `worktree add -B`, `symbolic-ref`
  that sets or deletes, `fetch <src>:<dst>` unless dst is under `refs/remotes/`), or `gh pr`/`gh release`/
  `gh workflow run`, the implementer's denies in spirit (tools.md, Implementer sessions); a slip guard, no boundary (`sh -c`, a variable, `gh api` pass). What only
  names such a command (a quoted search pattern, a heredoc's body) is none, in a line of commands known to take text
  as data (`QUOTING`: grep, git commit, python …); a line with any other command (a shell, `ssh`, `flock` …) or one that
  does not read to its end is split at quoted separators too. With it an `ExitPlanMode`
  without a plan check in the cycle and Claude Code's `SendMessage` are denied (course.md, "Course and merge guard"). Its tool server is a
  standard session's, `deploy`, `deploy_status` and their rule included, for the prompt cache alone: a fork that is no orchestrator must
  start with the same tool list and system prompt, one tool less loses the whole cache (measured). The control request
  `deploy`, which both tools send, is refused `forbidden`. Its review sessions: tools.md, Review sessions.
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
  in the build is followed, a change of scope goes back to the owner as a revision, see **Revision**) and the server names no `plan-reviewer` among its subagents, and its course has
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
  `work_in`, `fork_of`, `cwd_of`; the host's `sidecar started` line carries `fork_of`, `role` (`spec`, `orchestrator`,
  `chat`, `standard`), `cache_cold`. Same prefix, for a fork that is no orchestrator: the spec session's role text and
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
  and its spec are one group (lifecycles.md, Session); archiving the spec takes the fork and the sessions it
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
lifecycles.md, Session flags). Its review sessions are reached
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
  network.md, Sandbox egress), and the one credential variable of the session's mode.
  Nothing else passes: no other credential, no cloud-provider switch, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`,
  `GH_TOKEN` or MCP token. The sidecar spreads this environment into the SDK's `env`, which replaces Claude Code's,
  so it is also what every agent command sees; the host masks that value in the session's events (session secrets,
  see credentials.md).
- **Sidecar supervision.** stdin and stdout each have their own goroutine and an unbounded queue: `Send` never blocks,
  a sidecar flooding stdout while not reading stdin stalls nothing. Draft lines that are not JSON, name no contract
  kind, carry no object `data`, do not decode into their kind's payload, or exceed `event.MaxLine` are dropped and
  journalled by reason and size, never by content. stderr goes to the unit's journal line by line, at most 1 MiB per
  sidecar process, drained beyond that; the secret values the host knows and token shapes are masked in it
  (credentials.md). Lines are cut at 4 KiB first: a value the cut splits is not recognised. The sidecar exits or its pipe breaks during a turn: the rest of its output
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
  release a running host's unit starts from (its `ExecStart`), so Flow stops an old host once it is quiet (lifecycles.md, Session
  idle): Flow decides, not flowd, since only Flow knows what keeps a host (scheduled work, background tasks).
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
  with the host, which is why scheduled work keeps a host from its idle stop (lifecycles.md, Session idle).
  `env` replaces the CLI's environment instead of adding to it, so the sidecar passes its own environment plus
  Flow's variables. `agents` = the role's subagent definitions (description, prompt, model, effort, tools or
  disallowed tools), only for a session with a role; no `maxTurns`: it is a soft stop the main model continues past
  with `SendMessage`, which runs in the background. `hooks.PreToolUse` with matcher `Agent|Task` makes every subagent
  call a foreground one and, for a session with a role, also sets the call's model and effort (`docs/events.md`,
  Subagents in the foreground). Never `--bare`.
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
  read-only for a subagent's shell, `docs/events.md`, Plan mode), its plan card from the flow tool `propose_plan`,
  which asks in plan mode and is denied in every other; auto→agent `build` with no ask
  rules of its own, sent on session create and on every change: OpenCode's default policy allows everything, so auto
  is OpenCode's `build` agent as shipped; no classifier, nothing but a secret asks, the sandbox is the boundary.
  Claude's auto keeps its classifier, so the same label asks for risky actions on Claude and never on OpenCode.
  Every list also denies `opencode_api`: since OpenCode 2.7.0 a Code Mode script can call `opencode serve`'s own API,
  and one serve runs every OpenCode session of the sandbox (`modes.go`, `apiDeny`); Flow's OpenCode config
  denies it too, for subagent sessions older than the rule.
  OpenCode's subagent tool is not denied in any mode, plan included: a child session inherits the parent's rules,
  and the adapter carries a subagent's background run in a turn the provider starts (`docs/events.md`,
  Subagents). An OpenCode model takes the
  efforts the catalog names for it; Flow drops another effort on create and refuses it on a change. After a model
  change the adapter takes an effort the new model has no variant for back to default and logs it
  (`session.settings`). A model runs at the variant its effort names when Flow knows the model's variants
  (`deepseek/deepseek-flash`: low, high, max), every other model at its provider's default. Default sends no
  variant on any model, so it runs at its provider's default (the owner's decision). `xiaomi-token-plan-sgp/mimo-v2.6-pro` has no variants in OpenCode: no efforts offered, it runs
  at the provider's default (the owner's decision).
- **End to end.** `backend/internal/e2e` plays an orchestrated course through the real host, sidecar, Claude Code and
  git, from the plan to the release tag. The gate runs the scripted mode when a push moves
  Claude Code's pin or the Agent SDK (`e2e/gate.sh`), and skips it otherwise. It needs the sidecar's bundle
  (`npm ci && npm run build` in `sidecar/`), whose Claude Code must be the version Flow pins.
  - `BACKEND_E2E=fixed go -C backend test -count=1 ./internal/e2e/`: a script answers in the model's place, no cost,
    under a minute. By hand before a release. A request the script does not know fails the run by name: Claude Code
    asks something new, and the script learns it.
  - `BACKEND_E2E=real go -C backend test -count=1 -v -timeout 60m -run 'TestReal$' ./internal/e2e/`, with
    `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` set: a small task on real models, which costs money. Only on the
    owner's word, and only in a Flow sandbox (it refuses elsewhere): nothing else holds the agent's commands in. It
    checks what came out, and logs the cost per model. The run's orchestrator is on Opus at the model's own
    effort, the composition's at `high`, so the run does not measure that level.
  - Not covered: auto mode's safety check in a fixed run (Anthropic's servers make it; the script's commands are
    allowed by rule instead), deploy, spec and started sessions (they need the server), OpenCode.
