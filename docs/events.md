# Event model

Flow's provider-neutral contract between agent adapters, flowd, Flow and the UI. Of an agent the UI knows
these events and what the catalog declares (`GET /api/agents`: models, capabilities, …); what it decides by provider
name instead is listed under "Pass-through".

## Source and bindings

- **Source:** `contract/events.schema.json`, a JSON Schema subset plus `x-unions` (kind → payload tables for `Event`
  and `Command`). The browser API's types come the same way from `backend/api/openapi.json`.
- **Bindings:** `backend/internal/contractgen` generates `backend/internal/event/event.gen.go`,
  `backend/internal/apitypes/apitypes.gen.go`, `sidecar/src/contract/events.gen.ts`, `ui/src/contract/events.gen.ts`
  and `ui/src/api/types.gen.ts`. `TestGenerated` fails on a stale file; regenerate in `backend/` with
  `CONTRACTGEN_UPDATE=1 go test ./internal/contractgen/`. The generator refuses keywords outside the subset.
- Why: one language-neutral source, no dependency, drift caught by the gate. Rejected: hand-kept types in three
  places guarded only by fixtures (TypeScript types vanish at runtime, so fixtures cannot hold them), an IDL
  dependency (codegen toolchain for ~40 types).
- **Fixtures:** `contract/fixtures/events.jsonl` (at least one per event kind; examples, not a stream: sessions,
  times and seqs do not form one log), `demo.jsonl` (one coherent turn, a real stream for the skeleton and the UI
  demo), `commands.jsonl` (one per command kind), `mapping/claude.jsonl` and `mapping/opencode.jsonl` (provider input
  → expected drafts), `limits.jsonl` (the cut and path rules both adapters share: shortened strings, capped raw
  values, display paths, cut thinking blocks, clipped task texts and summaries), `pullrequest.jsonl` (the pull request
  `gh pr create` names in its output: command line and output in, `{repo, number}` or nothing out), `agenttype.jsonl`
  (the cut of a subagent call's type), `secretrequest.jsonl` (which `request_secret` calls are refused, the messages
  the agent hears), `attachments.jsonl` (the attachment limits of an image and a PDF, `maxPdfBytes` among them), `names.jsonl` (the valid names of a secret and ids of an
  attachment), `merge.jsonl` (which commands merge, push or land, and where: the host's reader and the sidecar's
  prefilter), `spec-model.jsonl` (the model a new spec session gets, by login and Fable's limit: server and UI),
  `background/claude-bash.jsonl` (logged events of a Claude background shell: the adapter's list of running tasks and the
  UI's), `mapping/claude-schedules/` (recorded SDK messages of cron, loop, wakeup and workflow runs: sidecar and UI).
  The Go suite (`internal/event`) validates `events.jsonl`, `commands.jsonl` and the drafts of the two mapping files
  against the schema and round-trips the first two through the generated types; every other fixture is held only by the
  suites that read it. The sidecar and UI suites read the shared ones from the same place. The two mapping files are
  synthetic, written from the documentation: the adapters' contract tests replace them with recorded real streams (`opencode/text-turn.sse` is one recorded OpenCode turn;
  `opencode/tool-turn.sse` a tool turn and a reasoning turn that is interrupted; `opencode/denied-turn.sse` one with a
  failed read, a rule-allowed command and a rejected permission; `opencode/request-turn.sse` two writes asking for
  permission at once, a failing shell command and a question answered through the form API;
  `opencode/tool-turn.messages.json` the message list of that tool turn; `opencode/background-shell.sse` a shell
  command that outlives its timeout and the run the server starts for its result, and
  `opencode/background-shell.messages.json` that session's message list; `opencode/edit-search.sse` an edit, greps and
  globs with and without a match, a failed edit and a write over an existing file, and
  `opencode/edit-search.messages.json` that session's message list; `opencode/user-shell.sse` two commands the owner ran
  outside any turn, one failing and one killed; `opencode/subagent.sse` a turn whose subagent outlives it and the run
  the server starts for its result, `opencode/subagent-woken.sse` a subagent its own background shell wakes for a second
  round, `opencode/subagent-persistent.sse` the same with a persistent shell, which holds no result back).

## Envelope, ids, ordering

- `v` major version (1); `seq` durable position from 1, gapless per session; `ts` UTC from the host; `session` Flow
  session UUID; `turn` on every event of a turn; `parentTool` = the subagent's tool call; `cmd` = the command that
  caused it.
- Ids: sessions UUIDv7 chosen by Flow (also the Claude `sessionId`); messages = the browser's `clientId`; tools and
  requests keep the provider's ids (`toolu_…`, `requestId`; OpenCode `call_…`, `per_…`, `frm_…`); blocks
  `<message id>:<index>`.
- Order: one writer per log, so durable events are totally ordered by seq. Ephemeral events interleave in emission
  order on the live stream only. Across sessions there is no order.
- A log that takes no event (a full disk) ends its host at once, exit status not 0: nothing more is written, not even
  the open turn's end, as a later event that fits would leave a gap no reader sees; the adapter is cancelled, a
  command is refused and its sender tries again. The next start logs the turn `lost`. An event that is itself over
  the line limit is only logged (the host's own log) and left out: the next one fits.
- A session stream sends the durable events after its position, then `stream.caught_up` once the log is read to
  its end (again after every reconnect), then live events. Its `seq` is the log's last one, lower than the position
  when a crash lost lines the reader has seen (transport.md, **Crash safety**).
- Durable vs ephemeral is per kind (`ephemeral` in `x-unions`): deltas, tool progress, live snapshot, stream caught
  up.
- Turns: `turn.started` has optional `messageId` and `origin` (`user` when absent, `provider`). A user turn answers
  the `message.user` its `messageId` names. A turn with `origin: provider` has neither: the agent went on by itself
  (a background task ended, a wake-up), the adapter announced it with a `turn.started` draft, and the host opened it
  with its own turn id, provider, model and effort, status `working` and turn facts. The adapter's draft is never
  written; a draft while a turn is open is dropped, as that work belongs to the running turn. Its start snapshot is
  the last turn's end snapshot where one exists, so what ran on between the two turns is in its `files.changed` and
  `commits.added`. The adapter owes its `turn.ended` like any other. A provider turn a schedule fired carries
  `trigger` (`wakeup`: a one-shot wake-up the agent set for itself; `cron`: a scheduled prompt) and, when the
  provider reports it, `scheduledFor` (RFC 3339): the adapter puts both on its draft, the host copies them onto the
  `turn.started` it writes. Neither appears without `origin: provider`. A `message.user` inside an open turn (its
  `turn` is that turn's, no `turn.started` follows) was steered into it: the turn still answers the message that
  started it.
- Schedules: `schedule.updated {items}` (durable) is everything the agent has scheduled in the session after a
  change, a full snapshot that replaces the previous one; empty `items` = nothing scheduled. A `ScheduleItem` is
  `id`, `schedule` (as the provider gives it; Claude: 5-field cron), `humanSchedule?`, `prompt`, `recurring` and
  `nextAt?` (RFC 3339). Schedules live in the agent process only: when it ends (input closed, crash, `lost`) they
  are gone, and the adapter writes an empty snapshot. A snapshot is no work: it does not refresh the idle clock.
  API `SessionSummary.scheduled` says the last snapshot had items.
  Two other things carry the name and are neither this event nor in any session log. Flow's own schedules
  (lifecycles.md, Schedules: the server starts sessions at a cron's slots) are rows in Flow's database:
  `SessionSummary.scheduleId` names the schedule that started the session (absent: none did, or that schedule or
  its run is gone), whatever `scheduled` says, and a session can have both. And the app stream (`/api/events`, not
  replayed) has app events of the kinds `schedule.updated` (`scheduleId`, `schedule`: the whole `Schedule`
  as the API answers it, after every change its page shows: an edit, a claim, a target's start, report or end, a
  disable) and `schedule.removed` (`scheduleId`). Same name as the session event, another stream and another
  payload: a client tells them apart by the stream it reads, never by the kind.
- MCP servers: `mcp.status {servers}` (durable) is every MCP server the agent reports, after a change, a full list
  that replaces the previous one; an adapter sends it only when the list differs from the last one its run sent, so
  a fresh agent start reports again. A `McpServerState` is `name`, `status` (`connected`, `failed`, `needs-auth`,
  `pending`, `disabled` as the agent reports it; `unknown`: in the start spec, but the agent said nothing about it),
  `central` (defined in Flow's settings and delivered with the start spec; false for `flow` and for servers the
  agent found in its own config), `error?` (masked like any agent text: a server may echo a header) and `tools?`
  (absent when the agent does not count them). A report is no work: it does not refresh the idle clock. The server
  keeps, per central server name, the newest report across sessions in memory (API `McpServer.lastSeen`), gone on
  a restart until a session reports again.

## Versioning and forward compatibility

- Readers skip events with `v` above theirs and kinds they do not know; ignore unknown fields.
- Writers add kinds and optional fields only; renaming, retyping or making a field required is a new major version.
- Enum values are part of the contract: a new value is a minor change readers must tolerate (show a neutral row).

## Pass-through: nothing an agent emits is swallowed

- An adapter passes every provider message it does not map through as `provider.passthrough`: `provider`, `name`
  (the provider's own name: Claude `type` or `type/subtype`, OpenCode the event `type`) and `raw`, the message as
  received (image and document data stripped). Never dropped, never folded into a notice. The host masks known
  secrets and token-shaped strings in it (and in every other content event) before it writes or sends it, see
  credentials.md, session secrets.
- A tool the adapter does not know is a plain `tool.started` with kind `other`, the provider's `name` and the whole
  `input`, and a `tool.finished` with `output` (its text) and `rawResult` (its structured result, when it has one).
  No per-tool schema is needed.
- Size cap as for tool output: `raw` and `rawResult` over 16 KiB of encoded JSON become the first 16 KiB of that
  JSON as a string, with `rawTruncated` / `rawResultTruncated` set. `input` keeps its existing bound (the writer
  shortens it so the event stays under `MaxLine`); when it does, `input` is the first part of its JSON as a string
  and `inputTruncated` is set.
- `assistant.thinking` holds at most 2 KiB of text: a longer block keeps its head and tail with `…` in a paragraph
  of its own between them, cut on line boundaries where one is in reach, a code fence the cut went through closed and
  reopened, and `truncated` set. A subagent's thinking is not logged.
- The UI renders `provider.passthrough` as a plain generic row (name, collapsible raw content) and an unknown tool
  as a tool row with its name, input and result. Proper rendering follows when the kind is mapped.
- Outside the timeline's fold the UI goes by provider name for the agent's name and mark, and for a new session's
  Claude sign-in choice and what an unavailable model lacks (Claude a sign-in, OpenCode a key).
- Exceptions to the generic row: the adapter marks them with `display` (the events stay in the log and the metering).
  `hidden` gets no row: Claude's `command_lifecycle`, `rate_limit_event` (whatever its status; refusals and warnings are
  notices, with the message beside them when it names several windows; the server's ledger reads the subscription limits from the passthrough's `rate_limit_info` and from
  the `rate_limit_warning` / `rate_limited` notices' params, so both are load-bearing), the user message that is only the interrupt marker (`[Request interrupted by user…]`) and
  the `system` messages `permission_check_status`, `background_tasks_changed`, `vcs_state_changed`,
  `code_change_published` and `permission_denied` (the UI puts its reason on the denied call's row); the UI hides these five in older
  logs too, where they say `row`. `thinking`,
  Claude's `system/thinking_tokens`, becomes one "Thinking" indicator, on its own, while it is the running turn's
  latest activity. Seen as rows in a real session they were noise, one per message. Claude Code sends several
  estimates a second: the sidecar passes on the first of a thinking phase and drops the rest until it writes a durable
  event that is no `hidden` pass-through (its own requests and failure rows included) or the turn changes (they were 78 % of a long session's log, read back
  on every cold open), so the metering counts phases for this name, not estimates. The sidecar
  sets `display` on every pass-through, `row` on all others (a message its mapping failed on included, whatever its
  name; task messages are read as below all the same); OpenCode's adapter never sets it. Without it, as in logs written
  before the field, the UI's fold tells Claude's by message name.
- The fold also reads older logs' tasks by provider and message name. Logs written before the typed `task.*` kinds
  (Background tasks, below) hold Claude's task messages (`system/task_started`, `task_updated`, `task_progress`,
  `task_notification`, `parentTool` their `tool_use_id`) and OpenCode's job reports (provider `opencode`, names the
  adapter's own: `job/started {id, kind, title}`, `job/ended {id, status, exit?}`) as pass-through; the UI keeps
  reading them, by `task_id` (a job's `id`), into the same rows as the typed events: a start as `task.started` (a
  job always background), `task_updated`'s `patch` (`status`: pending/running run, completed, failed, killed =
  stopped, paused; `is_backgrounded`; `description`; `error` as the summary) and `task_progress` as `task.updated`,
  an end as `task.ended`. There the fold orders runs itself: a new `run_id` runs again, a message whose `run_id`
  sorts before the shown run's is late and ignored (the SDK promises plain string order); a `job/started` for a task
  `session.resumed` ended runs it again on the row it ended on (OpenCode's jobs run in its server and outlive the
  host). Flags: `skip_transcript` (housekeeping the SDK asks hosts to keep out of the transcript) hides the task,
  every message of it, no row (a task already shown keeps its row as it is, which still ends); `ambient` as on
  `task.started`. Task messages that pass through today: every message of a `skip_transcript` task (the adapter's
  table never holds it; the UI hides it as above), `system/background_tasks_changed` (the sidecar reads it for the
  background stop), and a task message the table cannot read: a truncated `raw`, an unparsable one, one without
  `task_id`, an unknown `status`, a `task_updated` without `patch`, a patch or an end of a task the table does not
  hold. A message the table reads but that changes nothing (an older run's late report, a repeated start, a patch
  with nothing new) is dropped: not logged. Every other name, any `user` message with more content, and of the task
  messages a truncated `raw` (a `task_progress` with one gets no row: the next report or the end says more), one
  without `task_id` (a job report without `id`), an unknown `status`, an unreadable `patch`, and a `task_updated` or
  `task_progress` for a task the log never started keep the generic row.
- Every pass-through is counted in Flow's metering ledger (`internal/metering`, counter `passthrough`, class = name),
  so a new provider capability shows up in the numbers before anyone maps it. A task message the adapter turns into
  `task.*` is no pass-through and is not counted there.

## Background tasks

A task the agent runs beside its calls (a shell, a monitor, a workflow, a subagent, an OpenCode job) has three typed
kinds. Both adapters emit them in place of Claude's `system/task_*` and OpenCode's `job/*` pass-throughs; logs written
before hold those, and the UI keeps reading them (Pass-through).

- `task.started`: `taskId`, `kind` (`shell`, `monitor`, `workflow`, `agent`, `job`), `background` (runs on after its
  call returned), `output` (readable through the task output route); optional `title` (clipped by the adapter),
  `name` (a workflow's), `ambient` (housekeeping: quiet, not counted), `resumed`, `noStop` (the agent offers no stop;
  absent = it can be stopped). The envelope's `parentTool` is the call that launched it. `noStop`: OpenCode sets it
  on a subagent's own shell job, which is announced and counted like any background task but stopped only with its
  subagent, whose work it is. The UI shows no stop for it.
- `task.updated`: `taskId`; absent fields did not change. `title`, `background` (a foreground task moved to the
  background; only ever true, moving back is not reported), `state` (`paused`, or `running` again), `summary` (also
  after the end: the agent tells more about a run that ended), `usage` (`tokens`, `toolUses`, `durationMs`; absent =
  not known, never reported as 0), `activity` (`tool`, the last one called; `text`, what it does now), `ambient` (it
  turned out to be housekeeping: quiet from here, no longer counted; only ever true, ahead of the `task.ended` when
  the end said so).
- `task.ended`: `taskId`, `status` (`completed`, `failed`, `stopped`); optional `summary`, `usage`, `exit` (a
  shell's exit code when it is not 0).

No optional field's false or 0 carries meaning: Go drops those on write, so every state is a present value.

One `task.ended` per run. A new run of the same `taskId` is a new `task.started`; `resumed` marks a run the table
revived itself (below: a patch or an end of a newer run whose start it never saw), which goes on on the task's row.
A plain `task.started` for a task the log holds (a newer run's own start, an OpenCode subagent woken again, a job
read again at a life's start) carries no `resumed` and is placed like any start. Counted (the running set,
`session.background`) = background, not ambient, not paused, no end yet. All three are masked like other content:
`title`, `summary` and `activity.text` are the agent's free text, the host reads nothing back from them.

Who decides what. The adapter maps its agent's reports to the table's neutral facts (kind, flags, run id, status;
the provider sections below). The table (`adapterkit.Tasks`, one per adapter life, docs/processes.md) orders
runs and counts: a report of an older run than the one held is late and changes nothing; a patch or an end of a
newer run runs the task again (`task.started` with `resumed`, then the report); a further start of a held task is a
plain `task.started` that keeps `background` when the task had it and the start does not say (a start that says
`false` runs in the foreground), and `kind`, `output` and `name` when it does not say the kind; a report that names a call makes it the task's call, so a revived run shows on the
call that revived it and later reports without a call go there too; a task held without a run id adopts the first
one a report names; a run ends once, and a second end of it only adds
a new `summary`, `usage` or `ambient`, as `task.updated`. It clips `title` and `name` to 500 runes and `summary` to 4000
and at most 12000 bytes of JSON (`<`, `>`, `&`, U+2028/9 and U+FFFD counted as six-byte escapes), and
keeps the last 256 ended tasks to refuse their late reports (one evicted is unknown again). A report of a task it
does not hold, or with a value outside the contract, it leaves to the adapter, which passes the agent's message
through. The adapter sends the table's count as `session.background` when it changed (Status). Run ids are Claude's
(`run_id`); OpenCode's reports carry none, so there a start after an end is a new run.

The UI places the rows: a task goes onto the row of the call its envelope's `parentTool` names, else onto one quiet
task row per task (`title`; background as `task.started` said), which a start without a call opens in its turn and
an end opens only when the task has no row at all. Later events update that row wherever it sits, an earlier group
included; a start in a later turn opens a row there unless it says `resumed` (or, after `session.resumed` ended the
row, names no call that exists: a job that outlived the host), a start on another call moves to that call's row, and
the row left ends as "continued below" unless it shows an end. A call's row shows one task: a second task under the
same call (an OpenCode subagent's own shell, under the subagent's call) gets a quiet row of its own nested under that
call, and keeps it. `task.updated` is never a row or a
step itself and opens none; one after the row shows an end only adds its `summary`, `usage` and `ambient`. A background task
without an end runs on after its turn: it and the unfinished calls under it count as running on that turn's line,
and with no turn running the indicator at the bottom says work runs in the background. `session.resumed` and a
`lost` turn end every task without an end as stopped: the agent process that ran it is gone. So does a sandbox that
is not warm (the app stream's state; no event says so), only while it is down: once warm again the log still shows
the task running until the next `session.resumed`. `ambient` keeps a row quiet: no spinner, no step count, not the
line's current step, not running work. The UI lists the running background tasks (the counted set) with kind,
label, command, start, and the newest `activity`. Beside them the composer's chip lists the open turn's running
foreground subagent calls (a call of kind `subagent` whose task is not ambient, not paused and has no end, not nested):
derived in the UI, not counted (`session.background` and the sidebar's number leave them out), and without a stop of
their own; they end with their call or their turn.

## Model per turn

A session can change model between turns (`settings.set` → `session.settings`), so the model is per turn:
`turn.started` carries `provider` and `model` as the session is set when the turn starts (written by the host);
`turn.ended` carries the `provider` and `model` the provider reports (Claude: the turn's per-model entry with the
largest cost, the most output tokens on a tie, so subagents on a cheaper model do not take the turn; OpenCode: the
steps' model, **provisional**). Claude's `total_cost_usd` and `modelUsage` are cumulative over the SDK process, not
per turn: the sidecar emits the difference to the previous `result`, and only a clear drop of the total cost
(`/clear`) restarts it and counts from zero. After a resume the host passes the session's earlier cost as
`priorCostUsd` in the start spec (the sum of the reported `turn.ended.costUsd` after the `notice {provider_session}`
marker), so the first turn after a resume reports its own cost, not the session's.
Readers take `turn.ended.model`, else `turn.started.model`, else the last `session.settings` / `session.started`
model. `session.started.tools` and `mcpServers` name the tools and MCP servers the agent got (Claude only, from
`system/init`, which comes with every turn; OpenCode leaves both out). The server logs them as `session tools` when
the set changes, and a turn's cache tokens on its `turn ended` line: measurement only. `usage`, `costUsd` and
`durationMs` stay as they are; an absent `costUsd` means the provider reported none,
not a free turn (the generator binds optional numbers as Go pointers for this). An OpenCode turn with steps reports
`costUsd: 0` when no step carried a cost, on purpose; its `models` entries then leave `costUsd` out.

`turn.ended.models` lists the turn's work per model, one entry per model (tokens as in `usage`, `costUsd` when
reported). Claude: the growth of each `modelUsage` entry since the previous `result`. A session that was not resumed
starts from an empty baseline. A resumed one, whose SDK process counts on from the session's lifetime totals (measured),
starts from those totals as of the last result: every `turn.ended` whose result carried a `modelUsage` has the whole
baseline after it as `modelTotals` (every model's, also one idle in the turn; not the turn's work), and the host passes
the last one after the `provider_session` marker as `priorModelUsage` in the start spec. With none logged and a
`priorCostUsd` of 0 (no earlier turn reported a cost) the baseline is empty: the first result's whole total is the
turn's cost, so its whole `modelUsage` is the turn's models; a result that bills a cost first without a `modelUsage`
drops that baseline. With none logged and a cost above 0 the session has no
baseline and lists nothing until a result with a non-empty `modelUsage` has set it; that turn's `modelTotals` serve the
next resume. The first `modelUsage` after a resume is checked against the passed
baseline: it must list every model of the baseline, with no token count below the baseline's and no `costUSD` more than
1e-6 below. Cumulative totals only grow, so anything else means the process counts from another point (that covers a
`/clear` earlier in the session, whose effect on a resumed process's totals is not measured), and the session is treated
as having no baseline. A first total below `priorCostUsd` is a restart (below) and lists that result's entries. A turn
the host ended itself (`lost`, `adapter_exited`) has no cost and no models: its spend and usage land in the next
reported turn, as for the cost. Only a restart of the cost total counts every model from zero (the turn's `model` is
then the model that worked, not one that happens to lie above its old value). Otherwise a single counter that fell is
not counted, its growth is 0 for the turn, and a model a result does not list keeps its baseline. A numeric `costUSD` is reported even at no growth, as `0`; a missing or non-numeric one leaves
`costUsd` out. The entries can differ from `usage`, which the SDK reports per turn on its own. OpenCode: the steps'
tokens and cost grouped by each step's model (the model of the `session.step.started` with the same
`assistantMessageID`), in the order the models first appeared, and there the entries add up to
`usage` and `costUsd`. A subagent's steps count into the turn open when the step ends, else into the next turn
("Subagents" below).

`turn.ended.work` (Claude only) lists the turn's model calls as the stream showed them, to split the turn's cost over
time and subagents; `costUsd` and `models` stay the totals. The sidecar counts each call once per message id and takes,
per token kind, the highest value any of its frames showed: assistant messages repeat one usage per content block,
stream frames may update it. A main thread call is one entry, `at` its first frame's arrival; calls under a subagent are
added up per top-level Agent call (`parentTool`) and model, nested agents count to the top-level one. A forked skill's
own calls do not arrive in the stream (measured in a real session log, 22.12.2026: only `task_started` /
`task_notification` with `skip_transcript`, no usage), so it gets an entry with `unseenMs` and zero tokens on its
caller's model; a reader gives it what `models` has beyond the entries. Entries are kept until a `result` ends a turn: one
that belongs to no turn carries its calls into the next turn, as it does its cost. At most 500 entries; beyond that
main thread entries of one model are merged in pairs, evenly over the turn. A lost process loses the calls, not their
cost: that lands in the next reported turn, where it stays unallocated, or goes to a forked skill of that turn (a known
inaccuracy).

`turn.work` (Claude only) carries the same entries while the turn runs, for an estimate of what it cost so far: what was
measured since the turn's previous one. Each measured call is in exactly one: a main thread call once it is complete, a
subagent's entry (per top-level call and model) with its growth since the last one, so a reader adds them up. Written at
the end of a top-level tool call, else every 30 s, only with something new. `turn.ended.work` stays authoritative and
replaces them; readers drop a `turn.work` of a turn that has ended.

The effort goes the same way (`effort`, `Effort`): `turn.started` always carries it, `default` included, so a turn
back on the agent's own effort is never read as the last turn's level; an absent one (logs from before) reads as
`default`. In `settings.set` / `session.settings` an absent effort means no change and `default` the agent's own.
Claude: `default` passes no `effort` option; a running query changes by `applyFlagSettings({effortLevel})` (`null`
for default: the model's own), there is no setter. Metering records the effort Flow asked for: Claude Code lowers a
level the model lacks without saying so (`max` runs as `high`). **Provisional:** that the mid-session change keeps
the flag-settings file layer (`settings` path) and takes effect from the next request is not verified.

## Context window

`context.updated {tokens, limit?}` is durable. An adapter sends it during a turn when an answer of the main
conversation changed the value; the last one wins. The Claude sidecar also sends it at a compaction itself; OpenCode's
compaction frame stays unmapped, so the size after one shows with the next step. The sidecar sends it between turns
too when only the limit changed (a model change, a limit learned late). A subagent's own context is never
reported. `turn.ended.context` is the same object as the turn ended, for the ledger: written once per turn, so a later
change of the model's limits does not rewrite history.

`tokens` is the input side of the latest model call of the main conversation (input + cache read + cache write), not
a sum over the turn; `turn.ended.usage` stays the turn's sum. `limit` is the size at which the session compacts,
never the model's maximum when the provider compacts earlier; absent when unknown, and a reader then shows no fill.
OpenCode: `limit` is the model's limit as the server lists it, not a measured compaction threshold; the server
compacts a configurable buffer below it, which the adapter does not know.

## Status

The host derives `session.status` and writes it on change; Flow mirrors it into `sessions.status`. A sandbox stop
ends the host without a `turn.ended`: Flow, finding the sandbox stopped, sets an open turn's row to `failed` (the
host logs the turn `lost` on its next start, which the sandbox's next bring-up makes at once):

| Status | When |
|---|---|
| idle | no turn yet |
| working | a turn runs |
| queued | a shell call of the working turn waits for the sandbox's load admission (`gate.queued` with its `toolId`), until the last such call started (`gate.started`) or ended |
| approval / question / plan | a permission request (a secret request too) / question / plan waits for the owner |
| done / failed | the last turn ended completed or interrupted / error or lost |

Next to the status the host derives `session.background` (`count`) and writes it whenever the number changes; API
`SessionSummary.backgroundTasks` carries the last one:

| count | When |
|---|---|
| n > 0 | n background tasks run: background, not ambient, not paused, no end yet (Background tasks) |
| 0 | none runs, or the host can no longer know: recover, `session.resumed`, a `lost` turn, the provider process gone |

The count is the adapter's task table's: the adapter sends `session.background` after a task event that changed it,
and the host logs it only when it differs from the last one logged.

Sidebar sections (UI derivation, mock): Needs you = approval, question, plan; Working = working, queued, or idle/done with
`backgroundTasks` > 0 (the row says Working, its status word and dot too), shown last and folded until the owner opens
it (By status only; folded, it shows the one being read alone, in one line: nothing there is the owner's to do); Unseen
(id `done`) = done, failed while `unseen`; Seen (id `idle`) = the rest. The spec's "waiting" is `question`/`plan`;
"needs approval" is `approval`. Two owner flags on the summary sit above the status: `pinned` sessions lead the list in
their own section, `settled` ones (set aside, not archived) sit in a folded section below it. By status a pinned session that
waits stands in Needs you and goes back to Pinned after. Needs you does not fold, and says how long a row waits and what
the owner has to do; a row leaves it the moment it is answered, the one being read too. A section without rows is not
shown. A child (`parentId`) is
never a row of its own: it is a line folded under its main session, and shown nowhere while that is not listed. The
main session's status and flags place the group; a child in Needs you or Working raises it to that section and keeps it
off the `settled` one. A child's `unseen`, `pinned`, `settled`, done and failed count for nothing. A spec stands the
same way under its build while that is listed (the one built from it, or the one a revision is for), a row of its own
otherwise; an open revision raises the build's group like a started session, and its unseen done or failed raises
the build's row to Unseen and keeps it off the `settled` one (a done one already approved is being delivered and
does not); the folded row shows the revision's status only where its own says no more (idle, a seen done; a failed
revision also over the build's own done); a built spec or sent revision rests whatever its status says.

Beside a status, a row stands in Needs you as "Waiting", seen or not, on evidence only (`waitOn`,
`ui/src/sidebar/group.ts`, the one place that decides it):

- the last reply ends with a question the decision model reads as one to the owner (`asksOwner`, never set without the
  model's key: course.md, "Course decisions");
- a pull request the session created (the course's `opened`, every one, a stack's lower ones too) is open on GitHub, no
  draft and without auto-merge (`openPulls`): asked every minute and at each turn's end, in memory; a closed one not
  again before the next turn, a failed question after five minutes (GitHub's hourly limit is the owner's). No answer
  for ten minutes: not waiting. The idle rule does not set such a session aside, nor for a day one GitHub gives no
  answer about; the owner can;
- Flow refused its merge, and that pull request is not closed on GitHub since;
- its release run failed, and on GitHub it neither succeeded nor runs again since, nor did its repository publish a
  release (`overtaken` for both: the course sees only what the session does).

Work that still runs goes first: background tasks before a refused merge too, a busy child and a release in CI only
after it. An approved spec waits on the choice of its build alone. An open revision's reply that asks raises the
build's row as its question would. A step still open is no evidence, nor is anything Flow does not know: until 0.1.371
a steered course at rest at a step waited by that alone, and 9 of the 11 waiting rows in 421 sessions (23.12.2026)
stood there, at least 5 of them finished by their own report. The steps still offer their buttons (merge, release,
deploy, the look at a mock).

## Course

An orchestrator session's host folds its own log and its worktrees' git into a course (`internal/course`): steps
mock, mock review, plan, plan check, units, code review, fixes, gate, merge, release, deploy, each with a state and a
round (mock and mock review shown once a mock round ran). A spec session's host folds the first part only: mock, mock
review, plan, plan check; nothing it runs is a unit, review, push, merge, release or deploy, it reads no git, and its
guard lets every command through. An orchestrator started from an approved spec (`SessionSpec.fromSpec`) folds a third
shape: step `spec` in place of mock, mock review, plan and plan check, then units to deploy as ever, with `acceptance` before the gate (below). An owner's
own session folds a ship course with no guard (below). Of the rest, a replay and a session another one started log none.

From a spec: `spec` is `done` from the start, round 1; its `spec` object (`sessionId`, `title`, `version` when known)
and `at` come from the first `message.user` that carries `spec`, absent until it is logged; a later one changes
nothing but one with `revision` `approved`, whose spec replaces the object (`at` stays): the build works by that one
now. The spec is the approved plan: the approval stands from the start (a code review counts, an orchestrator's
own `*.html` write is no mock round), every implementer run is a unit from its start (no mock round: the mock was the
spec session's). A `plan.proposed` or `plan.resolved` anyway, a `plan-reviewer` run, a `create_session` with role
`plan-reviewer` count for nothing (the role text forbids them; a proposal would otherwise open a cycle and reset the
units). The next cycle opens only by a unit after the merge, as below (an owner's message alone opens none); `spec`
stays `done` with its facts across cycles and is in every `earlier` entry's `steps`. A session without the flag (one
logged before it) keeps the planned shape.

The owner's go (course.md, "Course and merge guard"): a `message.user` of origin `user` carrying `go`
(`through` merge, release or deploy; `repo`, `head` when the UI knew them) puts it in force, `at` its own time; one
without `go` ends it, one with replaces it; other origins leave it alone. It ends with: the `turn.ended` of a turn
whose `turn.started` came after its message (a queued go is logged after the previous turn's end, so that end is not
its); its target step done with a stamp it did not have when the go came (release by command or `course.tagged`;
without `repo`, done in every repository of the cycle; deploy with the last of its targets); `course.refused` of a
covered merge; a deploy run of the session's found `failed` (through deploy), at once, whatever the other targets
do; a `commits.added` or `course.moved` of its repository (none named: the
first) whose head is not `go.head`, while that merge is not done; a new cycle. A go whose `head` is not the last
`commits.added` head of its repository, while that merge is not done, takes no force (a go queued behind a turn that
committed is logged after that turn's end facts). Folded from the log alone: `commits.added` comes only with a turn's
end facts, so within the go's own turn it is `course.moved` that tells HEAD moved.

`decisions` keeps each go and each `course.override` of the cycle, also once the go no longer holds, until a new cycle
opens. It is for the UI only: the agent's note and the merge guard never read it.

| Event | Written | Carries |
|---|---|---|
| `course.updated` | by the host whenever the folded steps change (after an event it applied or a git read) | the whole step list, `backs` (the ways back taken), `spans` (where each step's pass began), `units` (the cycle's implementer runs), `mocks` (the mock rounds' pages), `objections` (the cycle's plan check passes', by `pass`), `answers` (which review session answered which pass), `passes` (the code review passes and their findings), `gateLine` (the passing push hook's last line), `pull` (the cycle's pull request), `release` (the cycle's release), `pulls`/`releases` (per repository, with `repo`, only while more than one is in the cycle), `opened` (every pull request the session created, past its cycle), `earlier` (the finished cycles before it), `head`, `ship` (an owner's own session, below), `work`/`deploy` (every course, below), `go` (the owner's go in force, below), `decisions` (the cycle's goes and overrides, above), `deployable` (the agent is offered the deploy tool and the session's project has a target on a registered deploy server, as Flow read them when it built the host's spec: a target added or gone later counts from the host's next start; a server that could not be asked counts as none; not in a spec session's course); Flow keeps the last one on the session row (`sessions.course`), the summary carries it, archived rows keep it |
| `course.refused` | by the host when its guard denies a merge command | `command`, `missing` (step ids), `head`, `repo` (the repository it merges in, when known); a recap item |
| `course.overridden` | by the host for the owner's `course.override` | `head`; holds for that commit, never used up; a recap item |
| `course.repo` | by the host when a shell command names a directory below the session directory whose git toplevel no worktree holds | `path` (the toplevel), `repo` (owner/name from origin's URL), `default` (origin/HEAD, else master, else main); from here on commands there count for it, a push to its default merges |
| `course.pinned` | by the host right after a merge ended ok | `repo`, `commit` (origin's default branch then); a restart keeps it, never a fresh tip |
| `course.tagged` | by the host when a version tag on origin holds that pinned commit | `repo`, `tag`; the repository's release is done |
| `course.run` | by the host when the workflow run a release command dispatched ended (`gh workflow run` of a release workflow that printed the run's address; read with `gh api`, every minute for at most two hours) | `run`, `conclusion`; `success`: the release is done, any other: `failed`. Until then the step is `ci`; `gh run rerun <id>` of a failed one puts it back to `ci`. Each attempt is told once. A failed run is read again at a turn's end: an empty `conclusion` (it runs again, a rerun no command showed) puts it back to `ci`, a later `success` makes it done. The host's own: `unread` after 30 failed reads in a row (the command counts: done), `gave_up` after two hours (failed) |
| `course.moved` | by the host when a git read (after a command that may have moved git, the guard's before a merge, the last one when a go comes) finds the HEAD of the go's repository (as `head` names it) other than `go.head`, while that merge is not done | `repo`, `head`; the go ends |

Facts, never claims: mock = a mock round being built: an implementer Agent run of a cycle with no unit yet whose
subagent writes (Edit/Write) only `*.html` paths, from its start to its end, or the orchestrator's own `*.html` write
before the approval, until its turn ends (in a spec session: a `mock-writer` Agent run from its start, whatever it
writes, until the first question to the owner after it wrote a file or the end of the turn that ran it, as the lead renders and links the mock after the run (any outcome; a
run still open then ends the round at its own end; the runs of one turn are one round), or the session's own write
of a page or an asset: `.htm(l)`, `.css`, `.js`, `.mjs`, `.svg`, `.png`, `.jp(e)g`, `.gif`, `.webp`, `.avif`,
`.ico`; after the approval too, as it builds nothing: such a round leaves
the approved plan and its check as they were, a plan proposed after it opens the next cycle; an orchestrator's
`mock-writer` run is nothing);
mock review = the owner's look at it, from the round's end to the next
round (the way back), the next plan proposal, the approval or the cycle's first unit (built without a new plan). A
mock the orchestrator writes in the turn that proposes the plan (a spec session's `mock-writer` round too) is seen
with the plan: its look runs until the plan's approval (a rejection leaves it open; a mock after it is the next
round). Implementer runs of one turn are one round: a further run that writes a mock
in the turn of the last round's run takes that round's build back (mock running again, its look begun anew when that
run ends; no way back, no round; not in a spec session, whose round is built with its turn or its plan); one in a
later turn is the next round. A short plan approved before such a run belongs to the
mock: the approval is taken back, the plan is still to come, and the next proposal opens no new cycle; so do the
short plan's checks (the real plan's first check counts as its first); not in a spec session (see above). The price of
reading writes, not declarations: until a cycle's first counted unit, an implementer run counts nothing until its
first write (a non-HTML write makes it and every other such run a unit from its start, and puts back what a page it
wrote changed; a run that wrote nothing is a unit at its end; a round whose own run ended is built when the runs that
joined it turn out units); a first run that changes only HTML reads as a mock
round; once a unit counted in the cycle, every run is a unit. Plan = the owner's approval, `version` the plans
proposed in the cycle (each `plan.proposed` the next, from 1; a short plan a mock round takes back is taken back with
it; a revision's spec session counts on from the `version` of the base spec on its first `message.user`); plan check = a `plan-reviewer` run (Claude composition) or the reports of the review sessions a `create_session`
with role `plan-reviewer` starts (Mixed: a round, one session per OpenCode model with a stored key, all reading the
same pass); a `send_message` to such a session (any cycle) is a further pass, counted as one (way back plan check →
plan as for any check), answered by its next report in a `wait_for_sessions` answer; messages to several of a round's
sessions in one turn, another's answer to that turn's pass still due, are one pass, the first counts it; such a
call, the `create_session` too, that does not end `ok` (refused while a reviewer is open, not delivered) counts
nothing, the check stays as it was before it (messages of one pass none of which is delivered, whatever the order of
their ends, count nothing together; one delivered keeps the pass, its answer due). `read` = the version the cycle's latest check read: the first plan proposed after its start (a check runs
before the proposal it belongs to; one while a plan waits reads the re-proposal that works its objections in); until
one follows, the plan waiting for the owner, else the one the next proposal gets (1 after an approval). A review
session's report ends the pass, before the plan it checked is proposed, once no other reviewer of it is due (one
still waited for or whose `create_session` for this pass has no `child.started` yet; one an `end_session` that
ended `ok` ended is
due no more; else the approval ends it): `done`
only when every session the pass waited for is at status `done` with an answer Flow can read (`objections` below), else
`missing` (failed, idle, an answer in prose: the plan was not reviewed; an approval leaves it so, the next
pass is a retry, no way back), and a
plan proposed with a higher version than a finished check's `read` makes the check `stale` until the next pass; an
orchestrator's check keeps its state (it does not check twice). `provider`/`model` = what the latest pass ran on: the
`plan-reviewer` subagent's from the host's agent specs, a round's from its first session's `child.started` (none
until it comes; the step names one model), a further pass by message the session of the message that counted it. Every other step a model runs names its latest pass's the same way:
plan the turn's (`turn.started`), code review its `code-reviewer` subagent's (the turn's when the main thread ran the skill), units, fixes and a mock round of an implementer run the subagent's
(none in the agent specs: the turn's), a started session's from its `child.started` (none until it comes; a message
that runs it again, the same), a mock the orchestrator or a spec session's `mock-writer` writes the turn's; gate,
merge, release, deploy and mock review name none. Units = implementer runs after
the approval, a started session's ending only on its done or failed report or a `wait_for_sessions` answer telling
it at rest (the answer withdraws the report) or an `end_session` of it that ended `ok`, a delivered `send_message` to an implementer at rest running it again
(across cycles too); code review = a
`code-review` Skill call, the orchestrator's own or its `code-reviewer` subagent's (no other subagent's; a run without the call is none), that ended `ok` after the latest approval or a mock round of the cycle (its work is merged
too; a unit started after it takes it back; a failed
re-review keeps the earlier stamp), `stale` = work followed a heavy one and the one further review it needs has not
ended `ok` yet, which blocks the merge as a missing review does (a stale code review, below); fixes = implementer runs after that review, also while it is `stale` (shown, never blocking by themselves); merge = a `gh pr merge` (not `--auto`), a `flowd land` or a push to the default branch that ended ok; a refusal shows what it
found missing, and the card lists only that; release = a release command of the orchestrator that ended ok (`gh
workflow run` of a release workflow, `gh release create` (not a draft), a push of a named tag (`refs/tags/…` or
a version `1.2.3`; not `--tags`/`--follow-tags`), `make release`, `goreleaser release` (not a snapshot); the command,
not the run it started), back to pending with the session's next merge (an `--auto` one too), pending also when another
call merged while the command ran and no tag closed the release (it was cut before that merge), never guarded; deploy
= every target (server, project, service) the session began to deploy in the current release, the last start of each (a
`deploy` tool call with a project or service named and no `id`; `deploy_status` is never a start; older logs carry the
list of targets and the status query by `id` as `deploy` calls, read as `deploy_status`) answered by a run ended `done`,
as a `deploy` or `deploy_status` call that ended ok says (the start's own or a status query by id); done at the last answer that first
told a target done. Pending while a start is out, a target's last run is `running` or `failed`, or a start has no answer
that names its run (`flowd_unreachable`, as when Flow deploys itself and restarts under the call; an `upstream` or other
error that does not prove none began; interrupted; its turn ended): that one holds the step until a later start of its
target is answered with a run, or a later answer (the list of targets too, there only a `done` run) reports a run of its server, project/service and asked version (a start without
one claims nothing) that no call begun before the start named. A start refused (denied, or an error that proves no
run began: `conflict`, `not_found`, `forbidden`, `invalid_request`, no agent at the URL, token unreadable, or the tool's own before it asked Flow:
arguments missing or of another type, no session, Flow not reached) changes
nothing; a new start after `done` takes the step back until it is refused or its run ended `done`. A target's `failed`
run is done once a later list of targets shows the target `running/healthy` on the version the start asked for, another
than it ran before (the container came up after the agent stopped waiting), or on a newer plain `major.minor.patch`,
whoever's run is the target's last; accepted: a newer release after a revert or from another branch counts too. It stays
done, though a status query goes on answering `failed`. Otherwise a run of another session, or started before that release, counts for nothing; a call still out when a release,
merge or new plan comes records nothing; after a merge put a done release back to pending, none stamps until
the next release; shown once the session called `deploy` or `deploy_status` in a project with a target (`deployable`, or an answer that
listed one or ran there), read from the answer's first line `deploy <id> <state> …` (the agent's word, relayed by
Flow; not what the orchestrator says), back to pending with the session's next release or merge, never guarded; gate =
git at check time: every worktree with commits ahead of its base has HEAD equal to `refs/remotes/origin/<branch>`,
an executable `pre-push` hook and, where HEAD has a `ship.yaml`, a passing, clean gate run on HEAD on record: one of
ship's records not taken yet, or the mark a taken one left (`check.ran`, below). Without the hook it is `off` where
HEAD has no `ship.yaml` (only the review counts) and `missing` where it has, a merge refused until the hook is
installed; `missing` too for a HEAD pushed with no run on record (before the hook was installed, or from elsewhere),
until `make check` ran on the committed tree; one such worktree is enough, whatever another's hook did; shown
`running` while a `git push` call runs (the hook runs inside it; not with `--no-verify`, a dry run, a delete, no
hook) and until git is read after it, its time the end of the push that passed it (none for a HEAD pushed outside the
orchestrator's own calls, or one whose run came after the push; a host restart drops it, but a kept gate carries its
push's end through one, its commit then from the `check.ran` that passed inside that push: the log's last head may predate a rebase in the same turn); a turn's
end ends a push whose call never finished; git is read again after every shell command that runs git or names a push.
A shell call in the background (its task's `task.started`, `parentTool` the call, says `background`, or a
`task.updated` moves it there) ends for gate, merge and release with its `task.ended`, across turns: its
`tool.finished` is only the launch. `completed` is its ok: a merge, release or default-branch push in it is stamped
then, with `failed` or `stopped` not at all. Of the gate that status says nothing (a push piped into `tail` completes
though its gate failed): git and `check.ran` decide, as after any push. Directory, checked-out branch, merged HEAD, the
gate the merge keeps and turn are those of its launch, whatever the session switched to or committed since. One called before the current cycle opened stamps
nothing in it, nor does its push run that cycle's gate; but where new commits open the cycle (`ship`, below), a push or
merge called in their turn is the new cycle's, a push with its repository and its gate's pass. A `lost` turn, the agent
process gone or a host restart (in a replay each `session.resumed`, at the last event before that start) ends such a
call without a stamp, its gate no longer `running`. A host restart ends every implementer and reviewer call still open
the same way, one in the background too; started sessions run on.
Once the cycle's merge is `done`, the gate keeps what it was at the merge (`done` bound to the merged HEAD with its
time, `off`, or `missing` without commit and time for a merge the owner's override let past a gate with no run)
while no worktree has a pushed ref again or a HEAD other than the merged one, and git's `off` or `missing` (no hook,
or no run on record) decides over it. The kept commit is the one the merge found; a replay takes it from
the log's last head, or from the first git read after it, and carries the push's end that passed it only when the last push call ended ok
with nothing committed since. A default push that skipped the gate (`--no-verify`, a dry run) keeps no pass of its
own. A new plan proposed after an approval opens a new round: later steps go back to pending, a plan
check or mock round since that approval stays (it was made for the new plan). So does a unit that starts (an
implementer Agent call, a unit session's `create_session`, a `send_message` running an implementer again) while the
merge is `done` and no unit runs: a round of work without a plan. Plan and plan check are `none` in it (no time, no
count; `none` blocks nothing, the guard judges such a merge like a planned one from units on: its review and gate),
mock and mock review pending, the unit counts as the round's first unit (not a fix), everything after it pending, the
approval stands, no way back is counted. A unit still running when the merge ran keeps its cycle. A plan proposed in
such a round leaves `none` and runs as usual (the way back from the furthest step, as above). In a new cycle, either
way, the gate shows `pending` (no commit, no time, no `gateLine`) while every worktree with commits of its own still
has the HEAD the last git read before the cycle opened found (the old cycle's push), until a read finds one moved (for
good: a reset back to it later reads git as ever); the guard is not touched by this, a merge with nothing new committed
is judged as git says (gate passed). A replay remembers no HEAD (git reads are not in the log): the gate reads git as ever.

Earlier cycles (`earlier`): whenever a new cycle opens, either way, and the closing one's merge is `done`, that cycle is
kept as one entry: `seq` the event that opened the next cycle (the plan's `plan.proposed`, the unit's `tool.started`),
`pr` the merge step's pull request (else the cycle's `pull`), `version` the cycle's release tag, `mergedAt` the pull
request's merge time (else the merge step's), `releasedAt` the release's `at` when the release step is
`done`; each absent when not seen. A cycle closed without a done merge leaves none. Oldest first, at most 8, the oldest
dropped; never cleared. The newest entry also carries `steps` (the cycle's steps as `steps` showed them when it closed,
a step still `running` as such; the gate as the last git read said, or its merge kept it) and `spans` (its passes, the
last 32), so a client shows that cycle's stations and files its part of the log under them; a newer entry takes them
over, the older ones stay summaries. Git reads are not in the log: a replay closes the cycle without them, so the
replayed entry's gate keeps `done` on the log's last head when a push call that ended ok went before the merge, else
is what the log alone says (`pending` when no read came), and a review or merge stamp holds no commit it only got
from a read. The live entry is written to `course.updated`, so a restart's first update can show the less complete
one.

Repositories: gate, merge and release are kept per repository, every other step once for the session. A command
counts for the repository it runs in: the directory of its segment that merges, pushes or releases, from the call's
`tool.finished.cwd` (else the last one seen, else `session.started.cwd`) through the `cd <dir>` segments before it
(absolute or relative; a target with `$`, a backtick, `~`, `*` or `?` makes it unknown), `git -C <dir>` for its own
segment; `gh … -R/--repo owner/name` names the repository outright. A directory is a worktree's
(`worktree.added.path`), or a clone below the session directory the host found (`git rev-parse --show-toplevel`,
`remote.origin.url` as owner/name, default branch from `refs/remotes/origin/HEAD`, else master, else main; logged
as `course.repo`, so a restart reads the same); any other counts for the session's first repository (worktree
order). A push merges when it lands on the default branch of the repository it runs in; one in no known repository
against any default the session knows. One that names no branch sent the one its output names (`master -> master`),
else the one checked out. A `gh pr merge <n>` that names no repository in no known directory is the cycle's pull
request `n`'s repository, else the first. A repository joins the cycle when a command pushes, merges or releases in
it; the first one is always in it. With more than one in the cycle, `steps` lists gate, merge, release per
repository (`repo`; worktree repositories in worktree order, then the others by first touch), `spans` of those
steps carry `repo` too, and `pulls`/`releases` hold each repository's; `pull`/`release` stay the first one's. With
one, no `repo` anywhere. A merge resets only its repository's release; the round is over once a repository merged,
none of the cycle has commits of its own still to merge and no unit runs; deploy waits while a release a merge put back to pending in any repository is not done again. The
guard checks the code review for the session and the gate only for the repository the command merges in (`repo` in
`course.refused`); a repository whose HEAD is still the one the guard let through for its merge counts for no later
merge of another; a command whose repository is unknown (an unread `cd`, `-R` or pull request URL, two
repositories in one line) is checked against every repository with unmerged work, and refused on the first that
lacks a stamp: `repo` and `head` that repository's, its merge `refused`, the owner's override of that head passes it.

**A stale code review.** Heavy = 10 or more findings, or a cut output, in the review: the rounds with no work between
them, a round whole even when work began beside it. Per worktree (the args' first absolute path, else the word after the
level, no range) the last call that ended `ok` counts, the worktrees' counts are added; calls that name no worktree
count each. Work = a unit or fix run started or ended (one open during a review may have committed what that did not
see), or a git command that changes the branch's own work (as for the acceptance; also in `bash -c "…"`, `eval` or a
substitution) that ended `ok`, failed with another command after it (`git commit … && git push`, the push refused), or
whose end was lost with its turn or agent process; told by these events, not by HEAD. A shell call counts from its
start: one called before a review's round began is no work after or during that round, however late it ends. A hard
reset to origin's default branch is no work. Once the cycle merged, a debt counts only while git shows a worktree with
commits still to merge (not at the HEAD its repository's merge took) or a merge stands refused: work after the merge
may go into the cycle's next pull request, a cycle merged through is never `stale` and nothing is refused for it. The
first work after a heavy review makes the step `stale`; without any it stays `done`. A unit's start that never came
about puts the stamp back; the build's first unit takes back a review from before it with all it owes.

The further review covers every worktree a call of the heavy one ended `ok` for, in one round or several: each call
begun with no unit or fix run open (an implementer session ended with `end_session` is none), ended `ok` with a
findings array Flow can read or a cut output, and no work since it began. Such a call that names no worktree, or one no
call of the heavy review named, covers them all: the whole diff read from where they were merged into one. Then `done`,
and later work leaves it so in this cycle, whatever it found; until then the step stays `stale`, the passes listed all
the same, and the refusal's sentence names the worktrees still missing. While `stale`, `count` and `cut` are the heavy
review's; a refused merge leaves the state `stale`, not `missing`. The guard also refuses a command that commits and
then merges after a heavy review, though the step is still `done`; that refusal makes it `stale`. The owner's override
lets the merge through as for a missing review; a new cycle owes nothing.

Ways back (`backs`), each counted where the fold already sees the case, never from a declared reason: plan check →
plan = a further check before the approval, after a reviewer call that ended ok or a review session of an earlier
turn (a retry of a failed call and reviewers side by side are one check; the first one after an approval checks the
next plan); mock review → mock = a further mock round while the owner looks at the last one (a run in the turn that
built it is that round, no way back); fixes → code review = the first review that ends ok
after a round of fixes (one that leaves the step `stale` is not it); gate → fixes or units = an implementer run started after the orchestrator's last `git push`
call of the cycle to end did so in an error (one in the background: its task `failed`), with no push through a
wrapper that passed after it (a push that fails for another reason than the gate counts too; one the guard refused
or the owner stopped does not, nor does a run that never started; a fix the orchestrator commits itself counts for
nothing; from the log alone, never from a git read, so a replay counts the same); merge → code review,
gate = a refusal, once per step it missed, `open` while the refusal stands and that step is still missing; units,
code review, fixes, merge, release or deploy → plan = a new plan after an approval, from the furthest of them
the cycle had reached. Which ways exist at all is the UI's list (`ui/src/course/model.ts`), held to these.

Spans (`spans`) place each step in the log, so the UI hangs timeline items on the step they belong to: one per pass
of a step in the current cycle, `seq` = the event that began it, `at` its time, `end` once the pass ended. A pass a
tool call makes begins at that call's `tool.started`, not at the event that told: a plan at the call `plan.proposed`
names, a merge or a release at its command's start (a release no earlier than the merge it holds: the same command
may have made that; one tagged while its command ran has the command's pass alone), a deploy, one pass per run found
`done`, at the start of the `deploy` call that told it (`end` its `tool.finished`), a refusal at the refused command's
start when logged before it (else the refusal, `at` = `end`); a step ending with no pass open and no call behind it:
that event, `at` = `end`. A plan proposed while the last one still waits (rejected, a "check again") after a plan
check pass began since that one's pass: a plan pass of its own, the waiting plan's ending where that check pass began
(a plan round too). Sorted by `seq`; a
new cycle clears them but those of a plan check or mock round it keeps (begun since the approval, an open one
too) and the gate's of a push still running that is the new cycle's; at most 64, the oldest dropped. A run counted later (as unit or mock round) spans from its
Agent call; a mock round that takes back a short plan's approval turns that plan's span into its own (proposal and
approval belong to the mock, the short plan's checks drop), and a run that turns out a unit puts the spans back as
before. A unit's start taken back (a message not delivered, a session never started) drops the pass it opened. Gate:
from the push call's event to its end (a background push: its `task.ended`, across the turn's end and whatever a git
read says meanwhile, or the end of the agent process; a push begun while one runs shares its pass); a gate git
says passed with no push of the session's spans from the last event logged, unless the first git read
after a host restart finds it (when it passed is in no event: no span, the station shows its fact alone).

Units (`units`) list the current cycle's runs in start order, one per implementer Agent call or started unit session
counted as a unit (a run read as a mock round is none; one that turns out a unit is one from its start): `id` (the
Agent call's tool id or the session id), `step` (`units` or `fixes`, what it counted for), `title` (the call's
`description` or `child.started.title`, at most 200 bytes), `state` (running; done or failed by the call's
`tool.finished` status, or the session's done/failed report or a `wait_for_sessions` answer telling it at rest), `at`
its start, `ms` once it ended (the call's `durationMs`, else end − start). An Agent call's `files` (distinct paths its
subagent's Edit/Write calls wrote with at least one call that ended `ok`, at most 64 kept) and `added`/`removed` (their `tool.finished.result` sums) are
absent while it runs and come with its end, so its writes do not write a `course.updated` each; a started session (`session`) has none, its writes are in its own log. A unit of step `fixes` carries `after`:
the `count` of the code review pass that ended before it started (absent when zero, or unknown because that pass's
output was cut). A message handing a session its next unit adds no entry. At most 64, the oldest dropped; a new cycle
clears them.

Mock pages (`mocks`) list the `.html` files the mock rounds wrote: per round (`round`, the mock step's round then) and
path (`file`, as the tool gave it), `added`/`removed` summed over that round's writes of it (a run's from its
subagent's calls, the orchestrator's own from its write's `tool.finished`), absent while a run or write call that
writes the page has not ended and when zero. `open` is true exactly while such a run or call has not ended. The
orchestrator's own write of a page with no entry yet that ends in an error drops the entry it made; a failed write of a
page listed already only closes it. A run's page that none of its writes ended ok for goes with the run's end: it may
not exist. A run still read as a mock round lists its pages; one that turns out a unit takes them out. `to` is the path
below the session directory (the parent of a worktree, `worktree.added.path`), a relative path read against
`session.started.cwd`: `/.scratch/<path>` in the scratch directory, where a mock goes, `/<worktree dir>/<path>` in a
worktree, which the session's files preview serves; absent outside it. At most 32, the oldest dropped; a new cycle
keeps them exactly when it keeps the mock step.

Objections (`objections`) are the cycle's plan check passes', `pass` the plan check's `count` when the pass began
(the highest is the last check's), read from the reviewer's answer in the block
`PlanReviewerPrompt` asks for (`OBJECTIONS: <n>`, then `<k>. <claim> → <why> → <change>`; text around the block, an
objection wrapped over lines and `->` tolerated; without the `OBJECTIONS:` line an answer that is only a list
numbered 1, 2, 3 is read too, when each point is `<claim> → <why> → <change>` or a bold claim and its why: some models
drop the line; any other is unreadable, since nothing says its points are objections): a `plan-reviewer` Agent call's output when it ends `ok`, or a review
session's last text in a `wait_for_sessions` answer telling it at rest (the indented lines under its head line). Each
part at most 300 bytes, a missing `why`/`change` absent; at most 5 per reviewer of a pass (the review sessions of a
round each answer the same pass, in the order their answers came); past 20 in all whole passes are dropped, the oldest
first, never the latest (a pass present is complete, one below the lowest `pass` present may have been dropped; the
latest alone may hold more, 5 for each of its reviewers, at most 8 review sessions waited for at once).
A further pass keeps the earlier passes'; the cycle's first check (count 1 again) clears them; an answer replaces its
own reviewer's objections of its pass, another reviewer's of that pass stay; one Flow cannot read adds
none. A new cycle keeps them exactly when it keeps the plan check
step. This is the
reviewer's word, relayed: no stamp depends on what it says, only a review session's check on whether it could be read.

Each objection names its review `session` (absent: the `plan-reviewer` subagent's) and, once the plan writer judged it,
its `verdict` (`taken`, `rejected`), a rejection's `reason` (at most 300 bytes) and `models`, how many reviewers raised
the same point (from 2). Read from a block at the end of the plan, in the input of the
`ExitPlanMode` call's `tool.started`, or in the session's own `assistant.text`, never a subagent's. Not the text alone:
what Claude writes between two calls may arrive reworded, as `assistant.thinking`, a call's input arrives as written.
The host logs `plan.proposed` without the block, so neither the plan card nor a build from the plan has it; a block
that judged no objection (none kept, no `<ref>` known, a call whose input held no plan) stays in the plan:

```
VERDICTS: <n>
<ref> taken
<ref> rejected → <why not>
<ref> = <ref>
```

`<ref>` is `<session id> <k>`, `<k>` the objection's number in that reviewer's answer, or `<k>` alone where one reviewer
raised them all, in every pass kept (the subagent). The end of an id will do when no other reviewer with objections in
any pass kept ends so. It means the newest pass its reviewer has objections in (a failed reviewer asked again answers a
later pass than the rest of its round), and nothing once that reviewer answered a newer pass without any.
`=`: the left objection makes the right one's point and takes its verdict and reason, wherever in the block that stands;
without one it has none either, and no `models`. Every such block of a text is read; a later one replaces the verdicts
of those it names, the others keep theirs. Text around it, unreadable lines, a heading between two verdicts and unknown
objections are skipped, `->` and a wrapped reason tolerated (a line that begins like a `<ref>` is none). An answer that
replaces a reviewer's objections drops their verdicts and takes them out of the `models` of the others.

`answers` says which review session answered which pass, with its `count` of objections and the `provider` and `model` it
runs on (absent when not known): `OBJECTIONS: 0` is an answer
with count 0, a reviewer that failed or got no message in that pass has none. Kept, cleared and replaced as the
objections are, but capped on its own (24, the oldest go): a pass whose objections were dropped may still be in it. Only
sessions: the `plan-reviewer` subagent's answer is in `objections` alone.

Acceptance (step `acceptance`, between fixes and gate): the check of a build against its approved spec. Listed only
from a spec, where that spec has criteria (lines `- AC-<n>: …` under `## Acceptance criteria`, at most 20) and the
host's agent specs name an `acceptance-reviewer`, and only in the cycle that builds the spec: a cycle after its merge
has the step again only once a revision was approved, and a cycle merged without a check does not list it. A run = an
`acceptance-reviewer` Agent call of the orchestrator, its answer the message of the subagent's own `SubagentHandback`
call (the Agent call's output only points at it; without a handback the output is the answer). `done` once it ended `ok` with an answer Flow can read
(`ACCEPTANCE: <n>`, then `AC-<n> <met|not_met|changed|not_checked> → <note> → <evidence>` each, `EXTRAS: <n>`, then
`<k>. <what> → <where>`, `DEFECTS: <n>`, then the same; without `DEFECTS` there are none), `missing` with one it cannot; a call that failed, was stopped or is still open at its turn's
end puts the step back to what it was. `stale` = a unit or fix run started, a git command that changes the branch's own
work (`commit`, `revert`, `cherry-pick`, `am`, `reset --hard`) ended ok or a revision was approved after it (or while it ran), told by these events and not by HEAD: a rebase before the push rewrites HEAD and
changes nothing that was checked. `missing` also once the work went on past a finished code review without a check:
pushed, a pull request, a merge tried, or at rest in a repository without a gate, in any repository of the cycle.
With several repositories the cycle counts as merged once none has work left to merge. Never guarded, and no state of it
holds a later step. `acceptance` is the cycle's last answer: `criteria` every criterion of the spec in its words
(`id`, `text`, `result`, `note`, `evidence`; one the answer leaves out is `not_checked`), `extras` what was built
beyond it (`what`, `where`; at most 5), `defects` what it saw broken in the running UI and no criterion names (`what`,
`where`, `to`; at most 5). `to`, of a criterion too, is the path in the files preview of a proof that is a screenshot in
the session directory. The checker's word, relayed.

Passes (`passes`) list the cycle's code review passes in order, one per `code-review` Skill call that counts for the
step: `level` (its args' first word), `at` its start, `end`, `count` and `cut` once it ended `ok` (`count`/`cut` as the
step gets them), `findings` read from the JSON array after `Result:` (`file` at most 200 bytes, `line`, `summary` at
most 300 bytes; at most 32, the first ones kept, `count` still the whole). A cut output keeps the complete objects
before the cut, no `count`. `count` is the array's length when the whole array parsed, else the `"summary":` keys
counted. A call that failed or was stopped drops its pass. Calls that overlap (one per worktree, side by side) each have
their pass; the step runs until the last ended, is done when each ended `ok` (a failed one may run again meanwhile, on
the same worktree: its args' second word), else as before them, and its `count` is theirs together. A subagent's call still open at its turn's end counts as stopped. At most 8, the oldest dropped; a new cycle clears them.

The gate's line (`gateLine`) is the last non-empty line the pre-push hook of the orchestrator's last foreground push
printed when that push ended `ok` (`tool.finished.output`, ANSI escapes stripped, of a line rewritten with carriage
returns what stood last, at most 200 bytes). The hook prints before git's own report, so the output is cut at the
remote's `To <url>` line and git's lines are skipped (`remote: …`, object counting and writing, `Total …`, ref updates
`a..b  x -> y`, `branch '…' set up to track …`, `Everything up-to-date`); a push whose output holds only git's lines
has none. Shown only while the gate step is `done` for the git state written with it. Only a push that is its
command's last part counts (`git push && gh pr create …` prints the create's output last; `2>&1` joins nothing); a
later push that fails or prints nothing, a push in the background, or a unit's start (it may push itself) clears it.

The pull request (`pull`) is the one a call's `tool.finished.result.pullRequest` names (the adapters set it on a
`gh pr create`): `number`; `title` from the create's `--title`/`-t` (`--title "a b"`, `'a b'`, `--title=a`, `-t a`,
escapes inside double quotes read; absent when built from `$(…)`, backticks or `$VAR`), at most 200 bytes; `branch` the
latest `worktree.added` of that repository (a rename comes as another); `base` the create's `--base`/`-B`, else that
worktree's `baseRef` without `origin/`/`refs/heads/`; `commits` its repository's `ahead`, from `commits.added` and every
git read, held once merged. A `gh pr merge` that ends `ok` (not `--auto`) sets `mergedAt` and `method` (`--merge`/`-m`,
`--squash`/`-s`, `--rebase`/`-r`; absent when none named) on the pull request it names, or the created one when it names
none; a number this log never created (or another than the created one) stands alone, with its number. The repositories
kept for branch, base and ahead are the latest 16. A new create replaces it; a new cycle clears it.

The release (`release`) is the last release command (the release step's) that ended `ok`: `at` its start, or the time
of the merge it holds when that is later (the same command merged, or a tag that holds the merge came while it ran);
absent when another call's merge overtook it (the step is pending again); `run` the
first `https://github.com/<owner>/<repo>/actions/runs/<id>` in its output, `version` the tag the command names
(`gh release create <tag>`'s first argument that is no flag or a flag's value; a pushed `refs/tags/<tag>` or version
tag), each absent when not there, never guessed. A merge that puts the release step back to pending clears it, so does
a new cycle.

A repository whose CI releases itself (on `origin/<default>` some `.github/workflows/*.yaml|yml` runs on a push to the
default branch: `on: push`/`[push]`, or `on.push` whose `branches` globs take it, whose `branches-ignore` do not,
or with neither and no tag filter; and has a job named `release` or one whose `uses:` names a release) shows its
release step `ci` once merged, until a version tag (`v?1.2.3[-x]`, peeled) on origin holds the default branch's tip
as the host read it right after the merge (`git ls-remote`, logged as `course.pinned`; the tag's commit fetched
without touching any ref, `git merge-base --is-ancestor`): then `course.tagged`, the step `done` at its time,
`version` that tag. Read right after the pin, at turn end and every 60 s while such a repository waits, at most 30
min per merge; errors are read again on the next tick. A merge with no pin logged (the host went first) stays `ci`.
Its release step carries `selfRelease` from the moment the host read the workflows (each start, a worktree added, a
clone found), in every state, before the merge too; the state itself turns `ci` only with the merge.

A release command that only dispatches a workflow (`gh workflow run` of a release workflow, no release of its own in
the same call) has released nothing when it ends: with the run's address in its output the step is `ci` until
`course.run` tells how the run ended (`done`, or `failed`: the owner is offered the release again), or the tag comes
first. Without an address nothing could tell, and the command counts like any other.

The gate is git's (the pushed ref is HEAD) with the pass on record, which know no failure. Where they cannot tell, the
last `check.ran` of the repository does: with commits to push and a run that failed on HEAD the gate is `failed`; after a merge that kept
no gate (merged while stale, nothing left to push) the last run on the head the log knows decides, `done` or
`failed`, a `ship check` by hand included.

Every other merged repository waits for the same tag with its release step `pending`: a release command the fold
saw closes it at once (one that made the release itself: `gh release create`, a pushed tag, `make release`), a tag that holds the pin closes it too (a release the fold missed, misread, or that ran outside
the session; a later merge the fold took for this repository's that origin already released). Read right after the
pin and at each turn end, then every 60 s for 30 min after it (a release workflow the turn started tags minutes after
the turn ended); never given up: a release by hand may come hours later, and the Release button's message ends a turn.
A release a tag closed carries `tagged`, `at` when the host found the tag: no release command of the session ran. One
whose tag came while a release command of the session still ran is that command's once it ended `ok`: the step stays
`done`, a deploy begun since the tag stands, a dispatched run is not waited for, `at` and `run` are the command's,
`version` the tag, no `tagged`.

The agent reads the same course. Ahead of the message that starts a turn the host puts a `[Flow: …]` block with the
merge, release and deploy as they stand (only what is established, never a pending step; not the gate, which reads
differently before a restarted host's first git read), when that text differs from the one it sent last; `turn.started` carries it as `courseNote`, `message.user` never does. A message
that begins with `/` (a command) and one steered into an open turn carry none: the next turn's message does. The
block stands ahead of the owner's plain text, and after a text that opens with a line of Flow's own (another
session's message, a report, a spec, a fork's note). It goes again after a `notice {context_compacted}` (Claude
only: OpenCode reports no compaction), after `/clear`, and after a turn that ended `error` or `lost`. Ahead of every
`message.send` the host reads origin's tags once for a merge still waiting (at most 5 s), so a release made while
the session rested is in the block. It is only ever part of the newest message, so the provider's prompt cache of
everything before it holds.

## Mock elements

| Mock element | Expressed by |
|---|---|
| user message, "from parent session" | `message.user` (`origin`, `fromSession`); origin `handoff`: the first message of a session handed over from another session by `create_session` with `kind`, `fromSession` the source session (the agent gets it under the Flow note that the brief is that session's agent's); origin `chat`: the first message of a session the owner started from a Flow chat's proposal (tools.md, "Flow chat"), no `fromSession` (the agent gets it under the Flow note that the chat's agent wrote the brief and that the owner's click on the proposal approves no plan, merge or release), masked like another session's text, not the owner's message; origin `peer_session`: a message of a session that did not start this one; origin `plan_reply`: the host's own line for the owner's answer to a plan whose turn had ended (commands, `plan.reply`), no text the owner typed; origin `question_reply`: the host's own line for the owner's answer to a question whose turn had ended (commands, `question.reply`), one line per answered question and the composer's text, no bubble of its own; one with origin `child_report` makes no bubble of its own when its `child.reported` cards follow it (older logs: precede it): the cards say who reported and what; one inside an open turn was steered into it, and stands where the agent read it |
| the owner's go on a user or queued message | `message.user`/`message.queued` `go` (`through`, `repo`, `head`): what the owner's go control sent; the course's `go` says whether it still holds (course.updated, "The owner's go") |
| attachments of a user or queued message | `message.user`/`message.queued` `attachments`: references (`id`, `name`, `mediaType`, `size`) to an image or a PDF stored with the session through the API's `uploadAttachment`, read back with `readAttachment`; the bytes never travel in an event. An image is a thumbnail that opens large; a PDF is a chip whose click reads it and downloads it under its name (nothing reads it while the timeline renders) |
| approved spec card on a session's first message | `message.user` `spec` (`sessionId`, `title`, `version` when known, `plan` Markdown): the plan of the spec session the build session was started from, which the agent read in front of the owner's `text` (processes.md, Session kind, From a spec); `text` stays the owner's as typed; only ever on the session's first message (also on its `message.queued`, where one without `plan` is Flow's mark that the spec could not be attached: `message.user` then logs none). `revision` (processes.md, Revision): `base` on a revision's first message, the spec it revises; `approved` on the message Flow sends a build session with a revision's approved plan, at any point of its log, no `text`; with `filesNotCopied` when the revision's files could not be copied into the build's scratch directory first (the agent is told). Its queue row shows "Revised spec", title and version, no Remove |
| activity fold, "Worked for 2m 14s" | `turn.started`/`turn.ended` (`durationMs`) and the tool rows between; the agent's `assistant.text`, `plan.resolved` and `question.resolved` split a turn's rows into groups, so a step never lands above the newest text or resolved plan/question card (while the card is open, rows join the group above it only while that group is still open, else one below the card; the card's own call, by its `toolId`, always sits above the card; `permission.requested` does not split); a step or text with `parentTool` lands under its subagent's row, in that row's group (a subagent's text is not streamed, its thinking not logged; a text whose subagent has no row splits like the agent's); the latest group carries the clock |
| tool rows, "6 results", "+18 −4", "2 of 20 failed", "Opened draft pull request" | `tool.started` (`kind`, `path`, `command`, `pattern`) + `tool.finished.result` |
| assistant text, code blocks, tables | `assistant.text` (Markdown), live `assistant.text_delta` |
| preview card, "Dev server on port 5173", "3 files to look at" | no event of its own: the UI derives it from a finished `assistant.text` holding addresses of the session's preview hosts (`preview-<short id>-<port>`, fenced code included; port 0 = files of the session directory) and places it below that text. The `preview` tool call stays a normal row: OpenCode's arrives as `execute` code without its `{port, paths}` and tool results carry no text, while the agent is told to hand the owner the tool's addresses under both agents |
| changed-files card | `files.changed` per repo at turn end; over very many files the list holds the first by path and `totalFiles`, `added`, `removed` carry the turn's totals over all of them |
| permission card and its resolution, "capped at Plan by the parent" | `permission.requested` (`mode`, `modeCap`), `permission.resolved` (`remembered`: allowed by the session's earlier choice, no card shown waiting) |
| secret request, value field | `permission.requested` kind `secret` (`input` `{name, purpose}`, `canAlwaysAllow` false), `permission.resolved` `allow_once` once the host moved the staged value in, or `deny`; the value goes through `provideSecret`, never into an event; should an agent print it, the host masks it in content events (credentials.md, session secrets) |
| question with options, "Answer in the composer" | `question.asked`, `question.resolved` (`answers` or `text`, or outcome `declined`); a question stays open like a plan: a `turn.ended` with no `question.resolved` before it (the host stopped idle, or died) leaves it open with status `question`, and its `question.resolved` comes later, outside any turn: the owner's answer, or `expired` just before the `turn.started` of the owner's next message or of a turn the provider starts (ahead of the `message.dequeued` when that message ran from the queue). Its buttons stay after the turn ended while the session's status is `question`, until it is resolved or another turn starts; an `expired` one reads "Question not answered", no error look. An answer carries text only: with attachments in the composer the UI sends text and attachments as an ordinary message first, then answers with a line of its own that tells the agent to end its turn and take the message as the answer. The message goes first so that a failed upload leaves the question open; with no turn open it expires the question itself, and the answer's `request_not_pending` is no failure. When the answer fails, the UI takes the message out of the queue again |
| plan card | `plan.proposed`, `plan.resolved`; a plan stays open until it is answered or something else follows: a `turn.ended` with no `plan.resolved` before it (the host stopped idle, or died) leaves it open with status `plan`, and its `plan.resolved` comes later, outside any turn: the owner's answer, or `expired` just before the `turn.started` of the owner's next message or of a turn the provider starts (ahead of the `message.dequeued` when that message ran from the queue) |
| todo list | `todo.updated` (whole list) |
| subagent row | `tool.started` kind `subagent` + events with `parentTool` |
| session-resumed divider | `session.resumed` (`reason`: `message` the owner's message started the host; `sandbox_start` started after a sandbox start to close a cut-off turn; `command` started held to take a stop, reply or queue removal (a settings change starts no host: one made while the host is down is held by Flow and logged as `session.settings` under its command id at the next start, before the agent starts)); a host started for `sandbox_start` or `command` leaves queued messages queued, and so does any host while a plan or question waits with no turn open |
| working indicator, "running make check" | status `working` + the open `tool.started` |
| queued message, Send now, Remove | `message.queued`/`message.dequeued`; commands `message.send_now`, `message.remove`; a queued report (`message.queued` with `report`, origin `child_report`) shows the started session's `title` and no buttons: the host refuses removing or sending it now; one with origin `peer_session` can be removed and sent now like the owner's; one with `steer` is handed to the agent and not read yet, the same id logged again without it is an ordinary queued message |
| held shell call, "Waiting for free capacity (place 2)" | `gate.queued` (`toolId`, `position`) on the call's row until its `gate.started` (`waitedMs`) or `tool.finished`; status `queued` |
| waiting merge, "Waiting to land (place 2)" | the same two with `landing` (course.md, "Landing"): the command runs, mostly in the background, so it shows until `gate.started` or the end of the call's task; the status stays. Its last `gate.started` says how it ended, whatever status the call ends with (a pipe hides it): `failed` it merged nothing, `merged` it did; of several landings in one call the last word counts. `confirms`, on a `gate.started` with `landing` once flowd matched the running `flowd land` to its call, says that it tells its merge: in the background it counts as one only with `merged`. Without `confirms` (a log from before it, or flowd restarted between the call's admission and its landing) it counts unless `failed` |
| repositories card | `worktree.added` + API `Session.worktrees` |
| sessions-started block, "Reported back from loom" | `child.started` (`kind` `spec`/`build` on a handoff's card, absent for a started session), `child.reported` (`title`: the started session's; `peer`: the reply of a session this one messaged, not started), one card each; child side `session.reported` |
| per-repo diffs | API `getSessionDiff` |
| statuses and sidebar sections | `session.status`, API `SessionSummary.status`/`unseen` |
| sandbox chip, setup log, config sync line | API `Sandbox.state`, `getSetupLog`, `Profile.configSync` |
| generic row for anything not mapped yet | `provider.passthrough`; `tool.started` kind `other` + `tool.finished.rawResult` |

`commits.added` has no timeline row yet. The host writes it and `files.changed` itself, at a turn's end, per
worktree and before `turn.ended`: `count`, `ahead` and `head` of that worktree's branch when the branch moved and it
is the branch the turn began on (a turn that switched branches gets no `commits.added`: the other branch's commits
are not its; a branch renamed meanwhile, its start name gone, is the same branch), and the turn's changed files with the totals (`totalFiles`, `added`, `removed`) over all of them. Both
come from a snapshot the host took before the agent got the turn's message; a turn the provider started takes the
last turn's end snapshot instead, where the host has one ("Envelope, ids, ordering"). A turn that rebased onto, merged
or pulled a moved base (a merge left uncommitted too) compares against its start with that base merged in: the base
branch's changes are not the turn's, also in a file both changed, and a conflict the turn resolved is its own. A turn that pushed to the base itself compares against its plain start: the base then holds its own commits. The changed-files card and metering take
the totals when the event carries them, the list's sums otherwise.

A turn ends without these facts when the host ended it itself (a lost turn after a crash, an adapter that exited,
a host that stopped: no adapter left to wait for, or the host is going), when the session is a replay session (its
recording plays `files.changed` already), when a worktree was added during the turn (it has no snapshot to compare
against), or when the change is only a file over 1 MiB: a file that size, tracked or untracked, is left out of a
snapshot at either end of the turn and counts at neither, and more than 1000 such files fail the snapshot instead of
comparing a list it cut. A git that failed or took longer than 5 s ends the turn's files, not its commits: the two
answers are read apart. A file that only became ignored during the turn, or that the turn took out of the index
(`git rm --cached`) while it stayed on disk, is not reported as deleted: one the start tree held stays in the end
tree while it is on disk.

`check.ran` has no timeline row. ship leaves a record of every gate run in the worktree's git dir
(`ship/runs/<start ns>.json`: HEAD, the steps reached, the tests it saw fail). At a turn's end, beside the facts, the
host turns each record into a `check.ran` and deletes it once written; a run in a background task or the owner's
terminal lands with the next turn's end. A run that passed on a clean tree it first marks with an empty file
`flow/gated/<head>` in the same git dir, which stays: the gate step and `flowd land` ask for it once the record is
gone. A run whose mark fails keeps its record for the next turn's end. Read from the record, not the push's output: agents pipe a push through
`tail` and tool output is capped, both cut the FAIL lines. The checks area keeps them per project and lists the tests
that were red in one run and green in another (`listFlakyTests`). After each run it adds it writes that list to
`.checks/flaky-tests.md` beside the project's `.sessions/` (flowd's `PUT /v1/projects/{dir}/flaky-tests`), which the
flow note names: an agent told to fix the flaky tests reads it there, with no tool in every request. A directory, not
a file beside `.sessions/`: Claude Code gets it as an additional directory (like `.history/`); a read outside those
asks first. A write that fails is logged; the next run writes the file whole again.

An owner's own session (not a spec, not one another session started, not a replay) keeps a ship course: the same
fold with only `gate`, `merge`, `release` and `deploy` (`ship: true`), and no guard: its merges are never refused,
nothing to override. It feeds the sidebar's second line only, never stations or a wait line.
The sidebar's second-line lead reads the `work`/`deploy` state of every course, a build's like a ship session's.
A commit after the cycle's merge (`commits.added` of a turn other than the merge's with a HEAD other than the merged
one), or in a later turn after a release or deploy without a merge, opens the next cycle, as a unit after the merge
would in a build. A turn that only found an earlier `failed` run healthy deployed nothing: its commits open one too. A build forked from its spec session takes the spec's worktrees, as its turn facts do. Git is read
again at every turn's end. Every `course.updated` with a git read carries `work`, per worktree (clones included,
the course's first repository first): `ahead` and `pushed` from git, `gateFailed`/`gateStep` from the last `check.ran` on that
HEAD, and `risk`: what the host read from the diff of HEAD against its fork point from the base, by fixed rules (the
range's size, and `items` for weakened checks, removed tests, new dependencies; `level` is the highest among them).
Absent means nothing was read (HEAD not ahead, a failed read, a replay), not `none`. It holds nothing: no step, stamp
or guard reads it. `deploy` is one target's last run (`state`, `version`, `server`, `target` as `<project>/<service>`): of the
targets the session deployed the last found `failed`, else the last still `running`, else the last answered; until
the next merge, release or cycle; a build's course carries it too. Nothing comes from GitHub: a merge or close there
is not seen.

A `tool.started` of kind `subagent` carries the type the call asked for (`agentType`: general-purpose, Explore, cut to
100 bytes; the adapter reads it from the uncut `input`) and, where the provider reports one, `background` for a call
that returns at once and whose task runs on: that call's `tool.finished` then says the launch worked, not how the task
ended. The Claude sidecar does not set it: it sets every subagent call's input to the foreground ("Subagents in the
foreground" below) and does not report the exception named there. OpenCode sets it on every subagent call: that call
always returns at once, so its `tool.finished` means launched and the task's run shows as a job row ("Subagents"
below).

A `tool.started` with `origin: user` is a command the user ran in bash mode (command `shell.run`), not the agent's
call: toolId `shell-<runId>`, kind `bash`, name `Bash`, and the command's `cmd` is the runId. Both adapters cap its
`command` at the raw cap (16 KiB, head and tail kept); the command runs whole. The host writes it and its
`tool.finished` without a `turn`, also while a turn runs. Without `origin` a tool row is the agent's. Only these rows
use `tool.finished.detached`: the command exited, but processes it started still run in its process group
(`npm run dev &`); the row shows it as running in the background. A later `tool.finished` of the same toolId without
`detached` says they are gone (ended, or killed by a stop) and repeats status and result of the first, status
`interrupted` when a stop killed them. Its output differs by adapter: Claude's is the command's full output, including
what the leftovers wrote since (head and tail kept); OpenCode's repeats the first row's (the server's shell is gone,
Flow sees no later output). The context the agent gets is taken when the command itself exits: what the leftovers
write later reaches only the row, never the agent. When the host stops, a detached row gets no final `tool.finished`
(the host writes nothing more): the UI treats a detached row from before the latest `session.resumed` as ended.

Both adapters set `tool.finished.result.pullRequest` (`repo` "owner/name", `number`) when a shell tool ran
`gh pr create` successfully and its output names the pull request: the last pull request URL that stands alone on its
line, the line trimmed of spaces, tabs and carriage return and holding no whitespace after the URL. gh prints the
created pull request's URL on a line of its own, while `gh pr view`, `--json` and prose print it inside a line, and an
earlier command of the same line (`gh pr view 5 --json url && gh pr create --fill`) may print another. The rule and its
cases are `contract/fixtures/pullrequest.jsonl`, read by the Go rule (`internal/adapterkit`) and the sidecar's. The
command counts when some segment of the command line, split at `&&`, `||`, `;`, `|` and newlines, begins with the words
`gh pr create` once what may precede a command is skipped (leading assignments such as `GH_TOKEN=$T`, an opening `(`,
and `then`, `do`, `else`, `if`, `elif`, `while`, `until`, `!`, `{`, `time`), so `cd repo && gh pr create --fill` is one
and `gh pr view` is not. An output matching gh's own message `a pull request for branch … already exists`, one line,
names none: gh failed, and a masked exit (`| tail`, `|| true`) would otherwise report it as opened. Any text merely
holding "already exists" is not gh's message: git's `fatal: a branch named 'feature' already exists` before the create
leaves the create's pull request in place. A pull request opened another way (an MCP tool, the web) is not seen: no
tool row names it.

The rule reads the words at the start of a command segment; it does not parse the shell, so a create hidden in a
variable, an alias or a script is not seen, and text inside quotes or a heredoc that begins a line with the words can
count. The blanks it trims and splits at are a space, a tab and a carriage return, and a pull request number has at most
9 digits. A masked failure is caught only through gh's own already-exists message: when the pipe also cuts that message
away (`gh pr create --fill 2>&1 | tail -1`), the row is still reported as opened.

**Provisional:** the PR set's free-text `note` ("Opens once v0.9.0 is tagged") has no source yet; it needs an agent
tool the spec does not list.

## Claude Agent SDK → Flow

Sources: [typescript](https://code.claude.com/docs/en/agent-sdk/typescript),
[user-input](https://code.claude.com/docs/en/agent-sdk/user-input),
[streaming-output](https://code.claude.com/docs/en/agent-sdk/streaming-output),
[subagents](https://code.claude.com/docs/en/agent-sdk/subagents),
[todo-tracking](https://code.claude.com/docs/en/agent-sdk/todo-tracking).

| SDK | Flow |
|---|---|
| `system`/`init` (`session_id`, `model`, `permissionMode`, `cwd`, `tools`, `mcp_servers[].name`) | `session.started` (first start; `tools`, `mcpServers` as reported) |
| `stream_event` `content_block_delta` `text_delta` | `assistant.text_delta` (`blockId` = message id : block index) |
| `assistant` content `text` | `assistant.text` |
| `assistant` content `thinking` | `assistant.thinking` |
| `assistant` content `tool_use` | `tool.started` (`kind` from the tool name: Read→read, Edit/MultiEdit→edit, Write→write, Grep/Glob→search, Bash→bash, WebFetch/WebSearch→web, TodoWrite/Task*→todo, Agent/Task→subagent, AskUserQuestion→question, ExitPlanMode→plan, `mcp__*`→mcp) |
| `user` content `tool_result` (`is_error`) | `tool.finished` (`ok`/`error`; `result` from the tool's structured output where present; Claude Code gives a subagent's calls none, so an `ok` Edit/MultiEdit/Write without it gets `added`/`removed` from its input (an edit's line diff of old and new string, a `replace_all` counted once; a write's content lines as added, none removed); a Bash error whose text starts with `Exit code N` gets `result.exitCode` N (Claude Code reports a non-zero exit only that way); any other Bash error carries none; a Bash call's `cwd` is its PreToolUse hook input's `cwd`, kept per tool use id until its `tool.finished`, at most 256 at once; absent when no hook saw the call) |
| any message with `parent_tool_use_id` | same mapping, `parentTool` set; its `thinking` blocks are not logged |
| `tool_progress` | `tool.progress` |
| `TodoWrite` input `todos[{content,status,activeForm}]`; `TaskCreate`/`TaskUpdate` | `todo.updated` (the sidecar keeps the list) |
| Stop hook input `session_crons[{id, schedule, recurring, prompt}]` (every scheduled prompt; a wake-up shows as a one-shot cron) | `schedule.updated` with all of them (`schedule` the cron as given), when it differs from the last snapshot; `[]` → empty `items` |
| `ScheduleWakeup` result `{scheduledFor, clampedDelaySeconds, stopped?}`; `CronCreate` result `{id, humanSchedule, recurring, durable, nextFireAt?}` (epoch ms); `CronDelete` result `{id}` | `schedule.updated` between Stop hooks: the item added (`humanSchedule`, `nextAt` from `nextFireAt` / `scheduledFor`), removed, or a wake-up stopped. `durable` is not kept: the SDK session downgrades it to session-only. The tool rows stay as any tool's |
| `command_lifecycle {command_uuid, state: started, wakeup_source, scheduled_for?}` | the provider turn it begins carries `trigger`: `loop_wakeup` (ScheduleWakeup) → `wakeup`, `schedule_wakeup` (CronCreate, `/loop`) → `cron`; `scheduled_for` → `scheduledFor`. The message itself stays a hidden pass-through, as does `state: completed` |
| input closed, sidecar exit, `lost` turn | `schedule.updated {items: []}` when the last snapshot was not empty: the schedules died with the process |
| `system/init` `mcp_servers[{name, status}]`; `query.mcpServerStatus()` after each turn (`status`, `error`, `tools[]`) | `mcp.status`, sent only on change: `central` for a name of the start spec's central servers, `tools` = the length of `tools[]` where reported, a central server the agent does not list → `unknown` |
| `system/task_started` (`task_id`, `run_id`, `tool_use_id`, `task_type`, `description`, `workflow_name`, `is_backgrounded`, `ambient`) | `task.started`, `parentTool` = `tool_use_id`, `title` = `description`, `background` = `is_backgrounded` (absent: a held task keeps its flag); `kind` from `task_type`: `local_workflow` → `workflow` (`name` = `workflow_name`, else `description`; background also when `is_backgrounded` is absent), `local_bash` → `shell` with `output`, `monitor` when the launching call's name is `Monitor`, any other → `agent`, absent → what a held task was, else `agent`. A later message's `ambient` or `skip_transcript` → `task.updated` `ambient`. A task started with `skip_transcript` stays pass-through, every message of it |
| `system/task_updated` `patch` (`status`, `is_backgrounded`, `description`, `error`) | `task.updated`: `status` pending/running → `state: running`, paused → `state: paused`; `is_backgrounded: true` → `background`; `description` → `title`; `error` → `summary`. `status` completed / failed / killed → `task.ended` completed / failed / stopped, `error` as its summary |
| `system/task_progress` (`usage`, `last_tool_name`, `summary`) | `task.updated` `usage` (`total_tokens`, `tool_uses`, `duration_ms`) and `activity` (`tool` = `last_tool_name`, `text` = `summary`); with `tool_use_id` also `tool.progress` of that call |
| `system/task_notification` (`status`, `summary`, `usage`, `output_file`) | `task.ended` completed / failed / stopped with `summary`, `usage`; a second end of a run → `task.updated` with what it adds, or nothing; `output_file` is kept for the task output route. In every task message an optional field of another type reads as absent (a usage number is rounded, a negative one dropped); `task_id`, `run_id`, `status` and `patch.status` of another type leave the message pass-through |
| query end, sidecar exit | `task.ended {stopped}` for each task still running: the sidecar's synthetic `task_notification {stopped, synthetic: true}` at the query's end for the tasks Claude Code still lists, the adapter's own when the process dies; only for tasks whose start the table saw (any other synthetic end stays pass-through), never for ambient ones |
| task messages, in the sidecar | compacted before they pass to the adapter: only the fields the adapter and the old-log fold read (ids, `task_type`, flags, `status`, `usage`, `summary`, `output_file`, …), the free text of a start, a patch or a progress clipped to 500 characters (code points, the task table's runes), an end's `summary` and a patch's `error` as the task table clips a summary (4000, at most 12000 bytes of JSON), an end's `reason` to 500 and 2000 bytes of JSON, of `usage` its three numbers, an `output_file` over 1024 bytes left out (a cut path names another file), the summary given what the other fields leave of the cap, no `prompt` or cumulative `workflow_progress`; `task_progress` at most one per task every 2 s. So a workflow of dozens of agents still ends under the size cap |
| `canUseTool(toolName, input, {toolUseID, requestId, suggestions})` | `permission.requested` (`canAlwaysAllow` = a suggestion other than `setMode` present); in a session with a role the main thread's `mcp__flow__create_session` with `role` `plan-reviewer`, its `mcp__flow__wait_for_sessions`, its `mcp__flow__get_status` and its `mcp__flow__end_session` are allowed at once in every mode, no `permission.requested`; so are, in any session, `mcp__flow__report_run` (only one a schedule started is offered it, and nobody is there to ask), the main thread's `mcp__flow__send_message` (Flow decides whom it may reach), and the main thread's `mcp__flow__deploy_status` (it only reads; a PreToolUse hook allows it before `canUseTool` is asked). A subagent's `mcp__flow__end_session`, `mcp__flow__deploy` or `mcp__flow__deploy_status` is denied at once, by the same hook already |
| `canUseTool("mcp__flow__request_secret", {name, purpose})` | `permission.requested` kind `secret`, `input` `{name, purpose}`, `canAlwaysAllow` false (never "always"); the value is in no event; the callback fires in every mode Flow maps (measured on Claude Code 2.1.336 / SDK 0.3.336, with the tool's `anthropic/requiresUserInteraction`); a call whose `name` is no valid name (`layout.ValidName`) or whose `purpose` is empty or over 1000 characters (a model calling the deferred tool before loading its schema sends `{}`) is denied at once with a note telling the agent to load the schema and call again, no `permission.requested`, its `tool.finished` status `denied`; the owner's deny carries the default guidance (continue without it or stop, do not ask in chat), after the owner's note if there is one |
| `canUseTool("AskUserQuestion", {questions})` | `question.asked`; reply = allow with `updatedInput.answers` keyed by question text; a declined reply = `{behavior: "deny", message}` without `interrupt`, so the turn goes on; a call its turn left unanswered is answered as the interrupt (an idle stop) or reads aborted when Claude Code resumes after a crash: the owner's answer is told in the turn its late `question.reply` starts, never as the call's result |
| `canUseTool("ExitPlanMode", {plan?})` | `plan.proposed` (**provisional**: approval path not documented; allow = approve, deny + message = keep planning); in a session with a role a subagent's call is denied at once, its `tool.finished` status `denied`, no `plan.proposed`; a build from an approved spec, orchestrated or not, starts in `auto` and never enters plan (`StartSpec.fromSpec`: its `EnterPlanMode` is denied, a plan the SDK reports is put back to `auto` and never logged; processes.md, From a spec); the host names a mode in every approval (without one from the owner: the session's mode when no longer plan, else the mode it entered plan from, else `auto`, held to the cap), so the SDK never leaves plan for its own `default`; an approval in `plan` (a cap of `plan`) is a deny that tells the agent the plan stays, as on OpenCode |
| hook `PreToolUse`, matcher `Agent\|Task`, `onFailure: "block"` | no event: the sidecar returns `updatedInput` = the call's input plus `run_in_background: false`, in a session with a role also with the model and effort rewritten (a defined subagent's removed), and, only when the call's permission mode is `auto` or `plan`, the permission decision allow, for the launch only (in a session with a role a `fork` call is denied instead; below, "Subagents in the foreground") |
| `permission.reply` allow_once / allow_always / deny | `{behavior:"allow"}` / allow + `updatedPermissions` = suggestions with `destination: "session"` (the UI's "Allow for this session"; the SDK's own destination, often `localSettings`, would write a settings file into the worktree), every `setMode` left out: only the owner changes the mode / `{behavior:"deny", message}`. For a request without suggestions (`canAlwaysAllow` false) the host remembers the exact request itself and passes allow_once on (docs/transport.md, Session allow list); a later identical request is answered by the host, `permission.resolved {allow_always, remembered: true}` |
| `system`/`status` `requesting` that names no `user_message_uuids`, after a `system/init` since the last `result`, on a CLI that stamps its frames, with no turn running | `turn.started {origin: provider}` draft, before any draft of that turn (below, "Turns Claude Code begins by itself") |
| `result` `success` | `turn.ended {completed}` with `usage`, `duration_ms`, `costUsd` = this turn's share of the cumulative `total_cost_usd`; `model` from `modelUsage` (largest `costUSD` growth; with no baseline, the first result after a resume whose `priorModelUsage` is absent or does not fit, largest cumulative `costUSD`), `models` from each entry's growth, `modelTotals` the cumulative entries themselves (both only when the result has a `modelUsage`), `work` the model calls counted since the last turn's end ("Model per turn" above), `provider` claude, `context` = the last reported value |
| `assistant` and stream frames with usage, while the turn runs | `turn.work` with the calls measured since the last one, at the end of a top-level tool call, else every 30 s ("Model per turn" above) |
| `assistant` (main thread, `message.usage`) | also `context.updated {tokens}` when the value changed; `tokens` = `input_tokens` + `cache_creation_input_tokens` + `cache_read_input_tokens` |
| query's `getContextUsage()` | `limit` of `context.updated`: `autoCompactThreshold` while auto-compact is on, else `maxTokens`; asked beside the message pump after `init`, after a model change and after a compaction, never awaited by an event |
| `assistant` content `tool_use` of a tool not in the list above | `tool.started` kind `other`, `name` and `input` as given |
| `user` message `tool_use_result` (structured result) | `tool.finished.rawResult` |
| any other message type or subtype | `provider.passthrough` (`name` = `type` or `type/subtype`) |
| a call still open at its turn's `result`, at its background task's end or at the query's end | `tool.finished {interrupted}`: at the `result`, before the `turn.ended`, every open call but those under a live background task (one whose launching call has its result already, at any depth), which close with their own `tool_result`; at the task's end (`task_notification`, or `task_updated` completed / failed / killed) those it left open, before its `task.ended`; when the query ends, or the turn without a `result`, all of them |
| `result` `error_during_execution` after `interrupt()` | `turn.ended {interrupted}` |
| `result` other `error_*` | `turn.ended {error, errorCode}` (max_turns, budget, …) |
| `result` that belongs to no turn (a CLI that does not stamp its frames began one, a session shutting down took none, a result stamped for another turn, an unstamped one with `origin.kind` `task-notification` in a turn not begun for it, zeroed or not; without an origin, an unstamped one not zeroed after `command_lifecycle` `queued` named the turn's own message and before its `started`) | `provider.passthrough` (`name` `result`); its spend counts in the next turn that ends. Measured (Claude Code 2.1.341): a resumed process that closes a background task of the last one (`task_notification` `reason: unfinished_at_resume`) answers that row with an unstamped `result` (`origin` `task-notification`, `num_turns` 0, zero usage) between the message's `queued` and `started`, before it has stamped any frame |
| `system`/`compact_boundary` | `notice {context_compacted}`; also `context.updated {tokens: post_tokens}` when `post_tokens` is set |
| `system`/`status` with `compact_result: failed` | `notice {context_compaction_failed}` |
| `rate_limit_event` rejected / allowed_warning, `system`/`api_retry`, `auth_status` errors | `notice` (`rate_limited`, `rate_limit_warning`, `api_retry`, `auth_required`) |
| `assistant` message `error` | `notice` (`rate_limited`, `auth_required`, else `provider_error`) |

Turns Claude Code begins by itself: a background shell command ended, a scheduled wake-up, a `SendMessage` that
continues a subagent. The signal is a `system/init` followed by the `system/status {status: requesting}` that names
no `user_message_uuids`, on a CLI that stamps its frames (one that never stamped gives no way to tell, so its turns
stay unannounced). Measured: such a turn always sends `system/init` right before that status; the sidecar requires an
init since the last `result`, so a stray status alone opens no turn that nothing would end. `system/init` alone is no
signal: it comes at the start of every turn, the user's too. Not `system/task_notification`: a wake-up sends none, and
one also arrives in the middle of a turn. The sidecar announces the turn (`turn.started {origin: provider}`) before
it translates the status; its unstamped `result` ends it as `turn.ended` with `costUsd` and `models` as the
difference to the previous `result`, like any turn, and a stamped one is not its own. A notification that arrives
while a turn runs is part of that turn. A user message sent while such a turn runs is queued by the host as in any
turn. When host and sidecar cross (the host started the message's turn before it read the announcement), the host
drops the announcement, the message joins the running turn at the sidecar (dropping an interrupt the
announced turn had got), and Claude Code stamps the one `result` with the message's uuid. The end of a turn the sidecar announced
and no message joined carries `origin: provider` (also the adapter's end when the sidecar exits in it): the host
ends only a turn it opened from an announcement with such an end, and drops it while a message's turn is open (the
announcement was dropped, the message still on its way to the sidecar); that turn's spend is then lost to the
turns, the smaller harm than closing the owner's turn early. The host never logs the marker. A sidecar that exits
during such a turn ends it `{error, adapter_exited}` without `notice {message_may_not_have_run}`: no message of the
owner's went unanswered.

Messages steered into a running turn (`message.send` with `whenBusy: steer`; OpenCode below). Claude: the sidecar
pushes the
message into the prompt stream, under a uuid of its own (Claude Code silently ignores a message whose uuid it has
cancelled, and one taken back is sent again), and holds it until Claude Code's `command_lifecycle` frames say what became of it.
Measured (SDK 0.3.337): `started` is the moment the agent reads it, after the running tool call (a foreground subagent
counts as one call); the turn's one `result` then names both uuids. Pushed too late, the `result` names only the first
message and Claude Code starts a turn for the second by itself. Each held message leaves with one draft, of a kind
the host interprets and never logs as it comes (`data` is `{messageId}` alone):

| Draft | Says |
|---|---|
| `message.user` | the agent read it inside the open turn |
| `turn.started`, no `origin` | it came too late: Claude Code started a turn of its own for it, which ends like any turn |
| `message.queued` | it was taken back unread: `message.remove`, a stop, the query's end, no word about it for 30 s with no turn open; or it found no turn open, one Claude Code began itself, or a session that ends; or it carries attachments, which are never pushed into a turn |

A stop cancels each held message (`cancelAsyncMessage`) ahead of its `interrupt()`, after which Claude Code at once
starts a turn for each message it still has queued. Not `cancelQueued`: that also drops what Claude Code queued itself
(task notifications, wake-ups). A turn stopped before Claude Code began its message gets no `result`: the sidecar
ends it `interrupted` at once. After a turn that ended by itself a message Claude Code has queued stays held, as its
turn is about to start. A `message.remove` that comes too late does nothing; the other two drafts tell. When the host
starts another message's turn while one is still held, the held message is read inside that turn, and a `result` that
names only the held message does not end it.

OpenCode (2.5.1, measured on flow-dev): the adapter posts the message as a prompt with `delivery: steer`, its inbox id
`msg_<messageId>`, `metadata {flow: steer}` (the model never sees it), only into a live turn of the owner's whose
stream is up; else, and on a 4xx, it hands it back at once, nothing posted. Every post of Flow's goes `steer`,
ordinary ones too: a `queue` prompt is not promoted together with the steer items already pending (the owner's shell
results), so the model would answer those in a step of its own first. The same three drafts:
`session.inbox.delivered` of a held id in a turn → `message.user`; with none open, the run the server starts for it
(`execution.started`, then its delivery) → `turn.started {messageId}`, its end unmarked; `session.inbox.cancelled` →
`message.queued`. A run that starts while steers are held is announced only once a frame of the session says whose
it is: the delivery of another item or the model's output makes it the server's (a held steer delivered later is read
in it), a request announces it too, an end before any delivery is the empty execution a re-post of a delivered id
resumes (no model call) and is dropped. Other sessions' and subagents' frames, the owner's commands and their result
items, a muted result's delivery and the inbox's enqueued and cancelled frames leave it unannounced. A take-back is `DELETE
/api/session/{id}/inbox/{inboxID}`: 204 for a pending item (with `cancelled`) and a delivered one (no frame), so only
the frame decides; never `message.queued` without it. A stop takes each held message back before its interrupt (an
interrupt leaves a pending steer in the inbox, for the next post to deliver); `message.remove` (also what send now
sends) takes it back. A post whose answer was lost is taken back too. No run 30 s after a turn's end: taken back; a
take-back whose frame did not come by the next 30 s is settled from the record (there: read, or its own turn taken up
from the record) and the inbox (pending: taken back again; in neither: handed back). Every `turn.ended` passes one
place first: a held steer the record shows in the execution (a stream break took its frame) gets its `message.user`
before the end; an end `{error, adapter_exited}` owes none (the host sends the message again as an ordinary one), the
adapter takes it back as far as the server answers. After a stream break with no turn open, the record and the inbox
settle each held message the same way. A host that goes away takes them back before its interrupt; a life's start
takes back the pending items an earlier life marked steered (user, `delivery: steer`, the mark), which `opencode
serve` (its own unit) kept: re-posted under the same id, a pending item would be answered back as is (taken back
first, the id posts anew and runs once). A re-post of an id delivered before a crash runs nothing.

Subagents in the foreground: in Claude Code 2.1.332 (SDK 0.3.332) a subagent call that does not set
`run_in_background` runs in the background, and models leave the field out about every other time. A background
subagent ends the turn at once: the `result` arrives before the subagent is done; its steps, its report and the final
answer then arrive in a turn Claude Code starts on its own (`task_notification`, a second `result`). That turn now
exists ("Turns Claude Code begins by itself"), but the launching turn would still read done while the subagent works,
its `tool.finished` would say only that the launch worked, a stop of that turn would leave the subagent running, and
the subagent's start and end would fall into different turns, which metering does not join (it closes a subagent call
only with a finish in the call's own turn). So the sidecar registers a `PreToolUse` hook for
every Claude session; for a call whose tool is of kind subagent (`Agent`, `Task`) it returns the input rewritten to
`run_in_background: false`; when the call's permission mode is `auto` or `plan` it answers allow together with it, in
every other mode it returns the rewritten input alone. Why allow in `auto` and `plan`: the classifier reviews the call
before the hook runs, in plan mode too (measured on SDK 0.3.337, 2026-12-06), so a hook that then changes the input
leaves that review not covering what would run; Claude Code refuses the call once and the model repeats it. The allow
covers the launch only: the subagent's tool calls go through the permission mode on their own, the definition's
`permissionMode` where it sets one, and in the other modes a subagent launch is not asked for at all. Given up: the
classifier's review of a launch's prompt. The allow holds for every type: a `.claude/agents` file of the user or the
repository may take a built-in's name (`Explore`, `Plan`) with its own tools and `permissionMode`; in plan mode such a
launch now starts without the classifier's review. Not narrowed to Flow's own types: that brought the refusal back for
every session without a role, which defines no types.
`onFailure: "block"` makes a hook that fails block the call, where the default would let it go ahead in the background.
Several calls in one message still run side by side, in the foreground; the composer's chip still lists each while it
runs ("Background tasks"). A hook, because `canUseTool` is not asked for
the Agent tool, and `background: false` on an agent definition has no effect. Not covered, and reported
as background tasks (`task.*`, "Background tasks"): a subagent whose definition says
`background: true` (a file under `.claude/agents` of the user or the repository), which runs in the background
whatever the call says: `task_started` reports it (`is_backgrounded: true`), `tool.started` carries no `background`,
and its turn ends early as described above; a shell command in the background; other background tasks (a monitor, a
scheduled wake-up); and a `SendMessage` that continues a subagent, which runs in the background by default.

In a session with a role (docs/processes.md, Session role) the same hook also sets the model and effort of
every subagent call (`subagentPolicy`), in both compositions: they are fixed, not the main model's to pick. The Agent
tool's own `model` and `effort` fields win over a definition's, so a call of a subagent the start defined (`Explore`;
in `orchestrated` also `implementer` and `plan-reviewer`) loses both and runs on its definition. A defined subagent the start check
found missing (Notice codes, `agents_missing`) is treated like a type Flow did not define, so a built-in of the same
name does not run on its own model. `Plan` loses `model`, so it runs on the session's model. Every other type,
a call without `subagent_type` included, gets model `opus`. Both get effort `medium`: without one, a subagent on the
session's model inherits the session's effort, the orchestrator's `high`. An owner's own subagent whose definition names another model runs on `opus` too: the hook sees the call, not the
definition. A call with `subagent_type: "fork"` is refused (deny with a reason): the Agent tool ignores `model` and
`effort` for a fork, so it would run on the session's model and effort, which the role does not
allow. Not covered: a forked skill (`code-review`). It starts through the Skill tool, so neither the hook nor the policy
sees it, and it runs on its caller's model: the `code-reviewer` subagent's, the session's when the main thread calls it.

## Notice codes

`notice.code` is a free-form string, not an enum: a reader shows a known code's sentence and a neutral row with the
code for any other (the UI's `timeline` namespace, `notices.<code>`). `params` are strings, for logs and detail;
no sentence depends on them. Codes in use:

| Code | Level | From | When (params) |
|---|---|---|---|
| `context_compacted` | info | sidecar | the CLI compacted the conversation (`trigger`, `preTokens`, `postTokens`) |
| `context_compaction_failed` | warning | sidecar | a compaction failed (`error`) |
| `rate_limited` | error / warning | sidecar | a rate limit refused a request or an assistant message failed on one (`rateLimitType`, `resetsAt`, `utilization` or `error`) |
| `rate_limit_warning` | warning | sidecar | close to a rate limit (`rateLimitType`, `resetsAt`, `utilization`, `surpassedThreshold`); the UI shows, from 70%, the first per limit and reset time, then at 90% and 95% |
| `api_retry` | warning | sidecar | the CLI retries a failed API call (`attempt`, `maxRetries`, `retryDelayMs`, `errorStatus`, `error`) |
| `auth_required` | error | sidecar | Claude Code is not signed in or its credential was refused (`error`) |
| `provider_error` | error | sidecar, host (OpenCode adapter) | any other assistant message error (Claude: `error`); a failed step or execution (OpenCode: `type`, `message`) |
| `mode_change_failed`, `model_change_failed` | error | sidecar, host (OpenCode adapter) | `setPermissionMode` / `setModel` failed; a `session.settings` with the mode or model in force follows, from the OpenCode adapter with the effort in force too when the effort went with the same model call (`mode` / `model`) |
| `mode_unmapped` | warning | sidecar | the SDK reported a mode Flow has no mode for (`default`, `dontAsk`: init, status or a `setPermissionMode` answer), the sidecar put Flow's mode back (on the settings chain, after any owner change before it) and the SDK answered that with such a mode again, or refused it; once until the SDK reports or answers a mode Flow has (a later drift is put back once again), no `session.settings` (Flow's mode stays what the owner set; a re-assert answered with another mode Flow has logs that one as `session.settings`, as a mode change does) (`mode`: Flow's, `sdkMode`: the SDK's) |
| `plan_refused` | warning | sidecar | a build from a spec (`StartSpec.fromSpec`), which never runs in plan: the SDK reported plan, the sidecar put `auto` back and the SDK answered with plan again; once, as `mode_unmapped`, no `session.settings` (`mode`: Flow's, `sdkMode`: `plan`) |
| `agents_missing` | error | sidecar | a subagent the start defined is not in the running query's agent list, compared by name and description (Claude Code's built-in `Explore` shares the name); an invalid effort in a definition removes a subagent without an error, so only this check shows it; a check that could not be made (the query's agent list failed) is tried again at the next init, a re-created query is checked again, the same missing names are reported once (`agents`: the missing names) |
| `effort_change_failed` | error | sidecar, host (OpenCode adapter) | `applyFlagSettings` refused the effort, or OpenCode's server the model call an effort change needs; a `session.settings` with the effort in force follows, `default` included (`effort`) |
| `draft_too_large` | warning | sidecar | a draft stayed over the line limit even shortened and was replaced by this notice (`kind`) |
| `request_too_large` | error | sidecar | a permission, question or plan request too large to show; the agent was answered no (`requestId`, `tool`) |
| `sidecar_translate_failed` | warning | sidecar | the mapping failed on a message; it follows as `provider.passthrough` (`name`) |
| `sidecar_bad_command` | error | sidecar | an unreadable command line, a second start or a command before the start (`reason`, `id`) |
| `sidecar_command_skipped` | warning | sidecar | a command of a kind the sidecar does not handle (`reason`, `kind`) |
| `sidecar_shutting_down` | warning | sidecar | a command arrived while the sidecar stops (`kind`) |
| `sidecar_busy` | error | sidecar | a `message.send` without `whenBusy: steer` while a turn runs: the host's queue should have held it (`messageId`); a steered one with attachments is handed back as `message.queued` instead |
| `sidecar_reply_not_pending` | warning | sidecar | a reply to a request the sidecar no longer holds (`requestId`, `reason`: `answered` for one answered, cancelled, refused or withdrawn by the SDK, `unknown` for an id it never held or forgot) |
| `sidecar_message_dropped` | warning | sidecar | the turn ended while the message's attachments were read (the query lost, a shutdown): it never reached the agent and is not sent again (`messageId`) |
| `sidecar_attachment_failed` | error | sidecar | the message's attachments could not be read: it is not sent, and its turn ends as one whose query could not start (`messageId`, `reason`) |
| `github_token_expired` | error | flowd | the session's git asked for the GitHub token and flowd's copy had expired with no renewed one pushed (Flow unreachable, or its renewal failing); at most once per 10 minutes (docs/credentials.md) |
| `github_disconnected` | error | flowd | the session's git asked for the GitHub token and GitHub is not connected, or must be connected again: the row says to connect it in Settings (notice rows carry no action); at most once per 10 minutes, a notice the host did not log counts for nothing |
| `interrupt_failed` | warning | host (OpenCode adapter) | the stop call failed; the turn is still open, so the owner can stop again |
| `reply_failed` | error | host (OpenCode adapter) | a reply could not be delivered to OpenCode after one retry; the agent may still wait, so the owner stops the turn (`requestId`) |
| `message_may_not_have_run` | error | host (Claude and OpenCode adapters) | the agent process or the event stream went away during a turn; the message is never re-sent by itself (`messageId`) |
| `provider_session` | info | host (Claude adapter) | the provider has the session (the first `system/init` of a turn): the marker resume, `priorCostUsd` and `priorModelUsage` are read from; readers show no row for it |

## OpenCode (V2 API) → Flow

Source: [packages/protocol/openapi.json](https://github.com/anomalyco/opencode/blob/dev/packages/protocol/openapi.json)
at dev `8ec08f49`, docs [opencode.ai/docs/api](https://opencode.ai/docs/api). Events from `GET /api/event`, filtered
to the session's `sessionID`; envelope `{id, type, location, data}`.

| OpenCode | Flow |
|---|---|
| `session.text.delta` (`assistantMessageID`, `ordinal`, `delta`) | `assistant.text_delta` |
| `session.text.ended` (`text`) | `assistant.text` |
| `session.reasoning.ended` (`text`) | `assistant.thinking` (block id `<assistantMessageID>:r<ordinal>`) |
| `session.tool.input.started` (`id`, `name`) | the call's name for `tool.started` (the frames after do not repeat it) |
| `session.tool.called` (`id`, `input`) | `tool.started` |
| `session.tool.progress` | `tool.progress` |
| `session.tool.success` (`content`, `metadata`) | `tool.finished` ok, or error with `result.exitCode` when `metadata.exit` is non-zero, or error without a code when it cannot be read. An ok edit: `result.added` / `removed` = the sums of `metadata.files[].additions` / `deletions`; an ok search: `result.matches` = grep's `metadata.matches`, glob's `metadata.count`, zero included; missing or odd counts: none of them, and none for a search with `metadata.truncated` (its count is then only that of the results listed, 100 by default). A write's metadata has no counts (opencode serve 2.4.5) |
| `session.tool.failed` (`error.type`, `error.message`) | `tool.finished` denied when `error.type` is `permission.rejected`; interrupted when a stop cut the call off, as the calls a stop's end closes end: `error.type` `aborted`, or a shell call the interrupt killed, which opencode serve 2.4.2 sends (parent and child sessions alike) as `{"type":"tool.execution","message":"[no output; output file: /…/sh_….out]\n\nCommand interrupted by the user (shell ID: sh_…)."}` (matched on `Command interrupted by the user`); else error, also after a stop (one whose interrupt failed stopped nothing). The message list reads a tool part's error the same way |
| `permission.asked` (`id`, `action`, `resources`, `save`, `source.id`) | `permission.requested`; reply `POST /api/session/{id}/permission/{requestID}/reply {decision: once\|always\|reject}` |
| `permission.asked` with `action: flow_propose_plan` | `plan.proposed` (`requestId` = `id`, `plan` = `metadata.input.plan`, no `toolId`); `plan.reply` approved out of plan mode → the mode change, then `once`; rejected → `reject` with the feedback ("Plan mode" below) |
| `form.created` with `metadata.kind = question` | `question.asked`; reply `POST /api/session/{id}/form/{formID}/reply {answer}`, withdraw `DELETE /api/session/{id}/form/{formID}` |
| `todowrite` tool calls | `todo.updated` — opencode serve 2.4.1 has no such tool and no todo event, so this adapter does not produce it |
| — | `schedule.updated`, `turn.started.trigger`: OpenCode has no scheduled prompts or wake-ups, so this adapter produces neither |
| `GET /api/mcp?location[directory]=…` (`data[{name, status: {status, error?}}]`) after the run registered its MCP servers, after each turn, beside the turn's end, and on `mcp.status.changed` (`location.directory` the session's, `data.server`) while the last list sent holds a `pending` one (a failed query only logs) | `mcp.status`, sent only on change: every server listed (`flow` and opencode.json's too), `needs_auth` → `needs-auth`, an unknown status → `unknown`, `error` passed through, no `tools`; `central` for a name of the start spec's central servers, one serve does not list → `unknown`. serve 2.6.3 answers `data: []` on the first GET of a directory it has not loaded yet. A run that registers no MCP server (implementer, reviewer) reports nothing |
| `session.execution.started` | with a turn open: nothing (host already wrote `turn.started`); with none: a run the server started, announced as a `turn.started {origin: provider}` draft, its `turn.ended` marked `origin: provider`; while steered messages are held, announced only once a frame says whose it is (steer section above) |
| `session.inbox.cancelled` (`inboxID`) | a held steered message's: `message.queued {messageId}` (handed back); any other: nothing |
| `session.inbox.enqueued` (`item.payload.metadata`: `jobID`, `state`, `exit`) | a synthetic item with the `jobID` of a job reported running: `task.ended` ("Background jobs" below) |
| `session.shell.started` (`shell`: `id`, `command`, `time.started`, `pid`) | a command the owner ran (`shell.run`): `tool.started {toolId: shell.id, name: shell, kind: bash, command, origin: user}`, `cmd` = the `shell.run`'s id; turnless, with a turn open or not, and it neither opens nor ends one. The frame's envelope `id` is `evt_<runId>`, which the server derives from the call's `id` `msg_<runId>`: that ties it to its `shell.run`. A start of another client's command goes out without `cmd`. `pid` is kept: it is the process group a stop signals |
| `session.shell.ended` (`shell`: `status` `exited`\|`killed`, `exit`, `time`; `output`: `output` (stdout + stderr merged), `truncated`) | `tool.finished`: `ok` on exit 0, `error` otherwise, `interrupted` when killed or when the adapter's stop asked for its kill (a command SIGTERM ended reports `exited` with 143 or a signal; `result.exitCode` keeps what it reported); `output` head and tail, `outputTruncated` when the server or Flow cut it, `durationMs` = `completed - started`, `result.exitCode` when `exit` is there. An end whose start a stream break took brings the row's `tool.started` first when it is the command of a `shell.run` still waiting (matched by command); any other end whose start this host life never saw (an earlier life's command, whose start that life may have written and the host's resume closed) emits nothing |
| `session.inbox.enqueued` with `metadata.source: shell` and no `jobID` | nothing: the result of a command the owner ran, enqueued with `resume: false`, so no run starts, no `session.inbox.delivered` or `session.execution.started` follows; the next prompt takes it in. No job's end, never muted, never a run's trigger (neither its delivery nor its record entry, nor the `shell` entry the message list holds for the command) |
| `session.inbox.delivered` (`inboxID` = the prompt id) | starts the turn: only from here are its frames translated. A crossed message's delivery makes the run its turn; the first delivery in a provider turn names the run's trigger, the anchor its record is found by, and stops the run when it names a prompt whose turn ended as not started. A held steered message's: `message.user {messageId}` in the open turn, `turn.started {messageId}` with none |
| `session.execution.succeeded` / `.interrupted` / `.failed` | `turn.ended` completed / interrupted / error |
| `session.step.ended` (`cost`, `tokens`) | summed into `turn.ended.usage`, `costUsd`, and per model into `models`; for a step of the main session also `context.updated`: `tokens` = `tokens.input` + `tokens.cache.read` + `tokens.cache.write`, `limit` = the step model's `limit.input`, else `limit.context`, from the server's model list (`GET /api/model`, scoped to the session's directory; absent when the list or the model is missing); `turn.ended.context` = the last one. Subagent sessions' steps produce none |
| `session.retry.scheduled`, `session.compaction.ended` | no mapping yet: neither was seen in a recording, so they travel like any other `session.*` frame (`provider.passthrough`) |
| any other event type | `provider.passthrough` (`name` = `type`, `raw` = the whole envelope) |
| reconnect | the turn stays open; `GET /api/session/{id}/message`, paged by cursor, read from the turn's prompt on: drafts for what the stream missed, the list's finished steps into the turn's usage and cost (each step once), and its end when an idle entry is there; with the turn still open, then the pending permissions and forms (`GET /api/session/{id}/permission`, `…/form`): a card settled in the break is closed as `expired`, a new one shown (stream break below) |

A tool call arrives in pieces: `session.tool.input.started` names it, `session.tool.input.ended` carries the input as
written, `session.tool.called` the parsed input, `session.tool.progress` optional metadata, and
`session.tool.success` or `session.tool.failed` its end. A `success` whose `metadata.exit` is non-zero is
`tool.finished` with status `error` and `result.exitCode`; one whose `metadata.exit` cannot be read (no whole number,
or beyond int32) is `error` without a code, never `ok`; a search whose `metadata.truncated` is set shows no count; a
`failed` with `error.type` `permission.rejected` is
`denied`, any other failure `error`. A tool still open when the turn ends is `tool.finished` with status
`interrupted`, before the `turn.ended`, in the order the tools started: the frame that would have finished it never
came. Thinking block ids are `<assistantMessageID>:r<ordinal>`: text and reasoning number their ordinals separately,
so the `r` keeps the two blocks of one message apart.

A `permission.asked` frame is a prompt the owner answers, not the model's output: its `id` is the
`permission.requested.requestId`, `source.id` the `toolId`, and `tool` the name the turn holds for that call, the
action when the frame names one it does not hold, with that call's `input` beside it. The kind follows the action:
`shell` → `command`, `edit` → `edit` (or `write` when the call is OpenCode's write tool), `read` → `read`,
`webfetch` and `websearch` → `web` (2.7.0 has no `webfetch` tool: a fetch runs as `fetch()` inside `execute` and still
asks the action `webfetch`, measured for parent and child, with `resources: [url]` and `metadata: {method, url}`; its
timeline row is the `execute` call's, `other` and no web row, and the `toolCalls` in that call's success metadata, which
name the fetch, are not read), `flow_request_secret` → `secret` (tool always the action, input built from the
frame's `metadata.input` as `{name, purpose}` alone, never `canAlwaysAllow`, the value in no event;
a frame whose input has no valid name or a purpose that is empty or over 1000 characters is not shown: the adapter rejects it at once on the frame's
session, a child's included, with a note telling the agent to load the schema and call again;
every mode's rules end with `{flow_request_secret, *, ask}`, without which OpenCode never asks for an MCP tool, then
`{flow_propose_plan, *, ask}` in a session in plan mode and `deny` in every other mode, for a subagent and for an
implementer session; a review session's one rule denies every tool), anything else `other`. `flow_propose_plan` is no permission request ("Plan mode" below). A request names every resource it covers: `command` and
`path` carry all of them joined by `, ` (paths relative to the working directory), and for `web` and `other` the
resources go into `command` the same way. `canAlwaysAllow` only when the frame carries `save` patterns, the rule
OpenCode offers to remember; without one the host remembers by tool and input itself. The owner's answer is `once`,
`always` or `reject` (`allow_once`, `allow_always`, `deny`), a denial carrying the owner's note. The owner's rejection
of a request of kind `secret` (denied, or an unknown decision) carries the default guidance (continue without it or
stop, do not ask in chat), after the owner's note if there is one; a prompt refused outside a turn carries no message.
Measured on opencode 2.4.4, a reject ends the tool call inside `execute` as a thrown error and the turn continues,
with or without a message; the message is what the model reads.

One request is shown at a time. Parallel tool calls can ask at once, so the adapter queues what follows the shown
prompt, and the server's answered frames name what the owner's answer settled: a queued prompt they settle is dropped
unseen, and the next one is shown at the first frame after them, so a prompt one "always" already covers never
flashes up. A new prompt ends that wait as well: the answered frames come before it, so it shows at once, and a prompt
a tool waits on never stays unseen. A shown prompt something else settles (a rule, another prompt's "always") is
closed with the `expired` resolution, the only resolution an adapter writes; the true one is the host's. A prompt
that arrives while no live turn runs is rejected on the server, since nothing could show it and the agent would wait
for good. A `session.created` whose `parentID` is this session's (or a session it created) is a subagent's; its
prompts reach this session's owner in the open turn and are answered on the child's path, since a child's prompt
nobody answers blocks the parent's report ("Subagents" below).

A `form.created` whose `metadata.kind` is `question` is a question the agent asks mid-turn: each field's `key` is the
`question.asked` question id, its `description` the text every question needs — the `title` when there is none, and
then the title is also the header. Options carry their `value` as their id. The answer goes as
`{answer: {<key>: <value or free text>}}`, a list for a field of type `array` (only `string` was measured:
provisional). A question the owner declines (`question.reply {declined}`) is withdrawn instead of answered
(`DELETE /api/session/{id}/form/{formID}`). Measured on OpenCode 2.4.4: the question tool then ends `interrupted`
("The user dismissed this question") and the turn ends `interrupted`, so on OpenCode a decline closes the question and
ends the turn. A form of another kind is withdrawn the same way: Flow shows nobody a form it has no owner question
for, and the agent would wait. A form a new host finds pending before it posted anything may have been shown by an
earlier host: it is refused, no new card under the same id (a plan found in the same case is refused likewise,
"Plan mode" below).

These frames carry nothing for the log and produce no draft (bar the inbox and start cases in the table above):
`session.created`, `session.renamed`, `session.inbox.enqueued`, `session.inbox.delivered`, `session.inbox.cancelled`,
`session.execution.started`, `session.instructions.updated`,
`session.step.started`, `session.step.first-token`, `session.step.streamed`, `session.text.started`,
`session.reasoning.started`, `session.reasoning.delta`, `session.tool.input.started`, `session.tool.input.ended`,
`session.usage.updated`, `session.permissions`, `session.agent.selected`, `session.model.selected`.

The event stream (`GET /api/event`) has no replay, so the adapter opens it and waits for its `server.connected`
frame before it posts the prompt; no frame of the turn can be lost that way. The server writes a heartbeat comment
every 15 s (measured, 2.7.0, Linux): a stream with no byte for 60 s counts as broken and is dialled again, in a turn or
not. A stream that breaks mid-turn leaves
the turn open: once it is back the adapter reads the message list from the turn's prompt on, emits the parts and
calls the log does not hold yet (no deltas, no progress), counts the steps the list holds and ends the turn if the
list shows its end. A call taken from the list starts at the record's `time.ran` (`time.created` without one), which
equals the `created` of its `session.tool.called` frame, so its `durationMs` is the live one. An assistant entry's
`error` becomes the `notice {provider_error}` its `session.step.failed` frame would have been, once per step (by the
assistant message id), none for `aborted`; measured for `aborted` only, how the list holds a provider's failure is
unmeasured.

Steps count once, by their assistant message id, whether a frame or the list brings them: the list's finished entry
replaces the values of the turn's own step, an entry not finished (or without tokens) leaves a step counted live as it
is, a step counted live stays when the list lacks it, and an entry without an id is not counted.

A turn still catching up two minutes after the break ends with `notice {message_may_not_have_run}` and
`turn.ended {error, adapter_exited}` (`interrupted`, without the notice, when the owner stopped it). That instant
bounds the catch-up as a whole: its reads share it as their deadline, also when the server accepts requests and never
answers. 5 s more are shared by what follows: with the stream connected, one last read of the turn's own record, on
half of the time left (the subagents' records are read before it and may have taken the whole budget; readable, the
turn goes on or ends from it), then the writes (taking the prompt back, stops). Commands the owner sends meanwhile are
outside that budget: one that holds the adapter past that instant moves the start of the 5 s to its own end.

Requests after a break: the server's pending lists (permissions, forms) of the session and its subagent sessions
decide, since the frame that settled a request may be lost. A shown card its session's lists do not hold is closed as
`expired`, a queued one is dropped unseen; only then is what is new shown. A session is reconciled only when both its
lists were read (a 404 is an empty list), else it keeps its cards. An idle subagent is asked too while one of its
requests is held here.

`tokens.input` excludes the cache reads (the recorded cost only adds up that way), so it maps to `usage.inputTokens`
and `cache.read` to `usage.cacheReadTokens` as they are; the reasoning tokens count as output, since Flow's
`Usage` has no field of their own. `turn.ended.provider` is `opencode`, and `turn.ended.model` is
`<providerID>/<modelID>` of the turn's last step. The OpenCode session id is `ses_` + Flow's session id, and creating
it again under that id returns the one already there, which is how a host that restarted finds its session.

The prompt is posted under `msg_` + Flow's message id: the server refuses a bare id, and the same id again is
answered with the same message without running it twice. A turn runs only from the `session.inbox.delivered` frame
that names its prompt id, so the tail of an earlier execution is never its answer; without that frame the turn
fails after two minutes. A prompt whose post got no definite answer is taken back at once (a
404 counts as gone). The `DELETE` answers 204 for a delivered prompt too, so until its `session.inbox.cancelled` frame
a prompt may still sit queued or run after its turn failed as not started, whatever the take-back answered: the next
post takes it back first; a run the server starts for it before that is stopped at its first
`session.inbox.delivered` naming it and ends as an interrupted provider turn (a stop that fails says nothing to the
owner, the run goes on and the next post stops the session first); delivered into any other run it ran, which is only
logged. An interrupt keeps the turn open until the server's own end frame, the call failed
(`notice {interrupt_failed}`, so the owner can press stop again) or the server said nothing runs and ten seconds
passed; a step or execution the provider failed reports `notice {provider_error}` (`type` or `code`, `message`)
before the `turn.ended`.

Plan mode: agent `plan` (`docs/processes.md`, Mode mapping). OpenCode has no plan-approval request of its own; the card comes from the flow tool
`propose_plan {plan}`, whose ask rule turns the call into a permission prompt that carries the plan, so there is a
card only when the model calls it. The instruction entry `flow-plan` tells it to, in plan mode while the flow tool
server is registered; a plan written as text stays text. The call arrives inside OpenCode's `execute` tool: the card
stands alone, and the `execute` row above it repeats the plan as code. An approval with another mode changes the mode
first, as a `settings.set` does, then answers `once`, and the agent goes on in the same turn (the host names a mode
in every approval, from Claude's need: see `canUseTool("ExitPlanMode")`); one that
leaves plan mode in force (`plan`, under a cap of `plan`) rejects the call with "approved, do not implement it, end your turn",
since the tool's result would say to implement. An approval of a plan the adapter no longer holds still changes the
mode, as the host logged it. A mode change that fails rejects the call ("propose the plan again") and reports
`notice {mode_change_failed}` with the `session.settings` in force. A plan sent back is a `reject` with the owner's
feedback, and the turn goes on; one the host could not show is a `reject` that says so. The host writes `plan.resolved`; the adapter only an `expired` one, for a prompt
something else settled. Rejected at once, with a message and no event: a call without a plan, one while Flow's mode is no longer plan (a host died between the logged approval and the mode change: the adapter brings the session to that mode and says so), a
subagent's, one whose id the owner already answered (the stored answer goes out again), one with no turn open, and one found pending after a stream break before the host's first message, since
an earlier host may have shown it: that host's log holds it, open (a host that died) until the turn now starting closed it, expired or with the owner's answer, and a resolved id is not shown again. The agent proposes anew; after an approval the session has left plan mode, so that call is told to implement. Plan allows subagents, since reading is part of planning, and denies file changes by rule instead: `{action: edit, resource: *, effect: deny}`. Measured against
opencode serve 2.4.2: the rule removes the tools `edit` and `write` from the plan agent and from its child (agent
`general`); the child keeps `read`, `glob`, `grep`, `shell`, `webfetch` and `websearch`, and read a file and ran a
shell command (2.7.0 has no `webfetch` tool, a fetch runs inside `execute`). Without the rule the plan agent has `edit`
and `write`, but `write` failed even inside its plan directory ("Cannot use write to modify files outside the Plan
directory"), so the rule takes nothing that works. The shell stays, for the plan agent and for the child: the plan agent
is held back only by its prompt, and the child runs agent `general`, which has no such prompt. Plan is therefore not
read-only for a child's shell.

Subagents (measured against opencode serve 2.4.2, `subagent.sse`): the `subagent` tool always runs in the
background. Its call returns at once: `tool.finished` says the child was launched, and `metadata.sessionID` names the
child session. The child's frames arrive under that session's id and are translated like a turn's, every event with
`parentTool` = the launching call, a turn open or not; the child's thinking is not logged, neither from its frames nor
from its record after a stream break. Nothing of the child opens, anchors or ends a turn by itself,
and its end closes only its own open tools. The child's run is a job row: `task.started {taskId: child session id, kind:
agent, background, title: the call's description}` when the call names the child, `task.ended` at the child's end frame
(`completed`, `stopped` when interrupted, `failed`) unless the server holds its report back ("Held reports" below); the
call's subagent row runs in between. A row runs once: a call that names a child whose row still runs starts none, and a
round the child runs without a new call after its row ended (woken by a shell started as persistent) starts it again at
the child's `session.execution.started`, under the call of its last round. A child inherits the parent session's
permission rules at its creation (a parent's `shell: ask` made the child ask), so Flow's rules need no copy for it. It
keeps them afterwards, so a mode change sends the new rules to every child session
the adapter knows, running or idle, since a later call may run an idle one again (`PATCH /api/session/{child}`; a
failure is logged, the mode change stands). A change to plan also stops the running children, mapped to a call or
not, with what they started and their results muted as on a stop ("Stop" below): a running child was started under
another mode's rules with a task that may write, so it is stopped rather than left to run on; it gets the plan rules
before its interrupt, so one whose interrupt fails at least loses the file tools, and such a failure gets the
`interrupt_failed` notice. A held child is not stopped: no round of it runs, and its next one runs under the plan rules,
unless it did not take them: then it is stopped as well. A child can start subagents of its own (depth 2 by default,
`experimental.subagent_depth`; measured, 2.7.0: a child started one, whose job is listed with the child as its
`sessionID`). The adapter maps such a grandchild to no call and shows neither its rows nor a job row; its prompts are
routed like a child's. A later call may reuse a child session: its job row starts again, its rows go under the new call.
A child's `session.deleted` frame ends a child that still runs or is held as one whose job is gone (its open calls
close, its row ends `stopped`) and forgets the session.

Held reports (measured against opencode serve 2.7.0 on Linux with a local fake model, `subagent-woken.sse`,
`subagent-persistent.sse`): a child whose round ended `succeeded` while background work of its own is unfinished (a
shell, a subagent, a pending inbox item) reports nothing to the parent until that work is done. The shell's result
wakes the child for another round, and the parent gets one report with every round's text. A failed or an interrupted
round is reported at once. A shell started with `persistent: true` holds nothing: the report follows the round, the
shell's end later wakes the child, and a second report follows that round. There is no bound: with a shell that never
exits the parent gets nothing (60 s watched, no frame at all).
No frame says that a report is held, so on the end frame of a completed round the adapter reads the job list: a child it
still holds as `running` is held (10 of 10; one that is not held was gone from it, 10 of 10). Its row keeps running, the
turn stays open, and no report wait is armed, for as long as the hold lasts: until the child's next
`session.execution.started`, the parent's inbox item with its result, which ends the row (`completed`, `stopped` for
`cancelled`, else `failed`), or a stop. A list that cannot be read keeps the child held and is asked again after the
reconnect wait, since an end told too early cannot be taken back.

Turns: the launching turn ends with the parent's run, which does not wait for the child. Whenever a turn ends while a
mapped child still runs or is held, a turn opens at once (`turn.started {origin: provider}`, live at once, no anchor),
so the session does not read idle while the child works (a long shell call sends no frame) and the host takes its
requests; not when the owner's stop ended the turn, nor while a muted run winds down or the stream is down (the
reconnect opens it). A child's prompt shown in the turn that ended was expired with it while the server still holds it:
the new turn
reads the child's pending lists and shows it again. A frame of a running child with no turn open (the cases above)
opens such a turn too. One that opens after a turn ended while its execution may still run (a catch-up that gave
out, an unconfirmed stop) drops the parent's frames until the parent's next `session.execution.started`: they are
that execution's tail, and its end would end the turn while the child works. The catch-up after a stream break
does the same: a run the reconnect finds executing whose trigger is the anchor of the last anchored turn that ended
so is that tail and is not taken up (no rows, no steps, no anchor); from the record only a report run after that
execution's end goes in. A report run the reconnect takes up, or a session it finds idle, ends the dropping, since
the break took the start frame that would have. When a child ends, or its hold does, the server enqueues its result for
the parent (synthetic item, `metadata.childID`) and starts the parent's report run for it; that run goes on inside the
open turn, its first delivery anchors it, and its end ends the turn, whatever other children still run or are held (the
next turn opens at once for them). Each report is a parent run of its own. When the last child at work, running or held,
has ended and no report run starts within `ReportTimeout` (5 s; measured, the run starts in the same millisecond), the
turn ends `completed`. A child's step counts into the turn open when the step ends, else into the next turn the adapter
opens. A child's prompts go to the owner in the open turn and are answered on the child's path.

Stop: with a turn open, the children at work are stopped first, mapped to a call or not, then the parent. A running
child is interrupted on its own session (a parent's interrupt answers `interrupted: false` while only its child runs,
and the child goes on). What it started outlives that interrupt, and its result would wake the child again and bring the
parent a second report: so its subagents, theirs and the shells of all of them are cancelled first, with `?quiet=true`,
the shells' rows ending `stopped`. The job list, read once per stop, names them, also a shell a stream break hid; a list
that cannot be read leaves the reported shells and gets the `interrupt_failed` notice. The cancel of a running
grandchild is not quiet: its child gets a `cancelled` item, which wakes it only when its round ended before (measured,
2.7.0: 0 of 4 with the cancel sent before the interrupt, 4 of 4 after it, the order of a row's own stop); that round is
interrupted too, and its second report muted. A held child takes no interrupt (`interrupted: false`, nothing changes);
its job is cancelled with `?quiet=true`, which ends its shells, its subagents and theirs and reports nothing to the
parent (measured, 2.7.0), so its row and its shells' end `stopped` at once. That cancel is not quiet on a child its own
work just woke: the round ends interrupted and the parent gets a `cancelled` report, which is muted like any stopped
child's. A child stopped just as its round ended, its end frame not seen yet, is stopped as a held one once the job list
says it is held. A child whose interrupt or cancel fails gets the `interrupt_failed` notice, and a turn opened for the
children does not end `interrupted` by the stop's grace while it runs or is held. A stopped child's result item would
wake the parent's model: it is muted like a cancelled job's (the run it wakes is stopped, not announced), also when a
stream break hid the item and the run is found running at the reconnect. A turn opened for a child, with no parent run,
ends `interrupted` once the last child ended; stopped while only held children are left or while it waits for a report,
it ends at once and that report is muted. A stopped child's call the stop cut off (`aborted`, or a shell call's
`tool.execution` with the interrupt's message) ends `interrupted`, like the calls of a stopped turn; one that failed
otherwise is an `error`. The background stop with no turn open stops the children at work, what they started included,
the same way before it cancels the jobs; of those it cancels this session's own only: an idle child's shell (such as one
started as persistent) is left to that child, whom a cancel's result would wake, and through it the parent's model. The
host drops the background stop while any turn is open, a turn opened for a child included, but the composer sends it
only with no turn running: there the stop button sends a plain stop, which stops the children and ends the turn; the
session's own background shell survives it, and a second press, with no turn open, stops it. A task's own stop
(`taskId`) works in a turn opened for a child while the parent does not run; on a running child's row it interrupts the
child's session whatever the job list holds, then cancels what it started, on a held child's it cancels the job, and
when that was the last child at work the turn ends `completed` at once, as no report comes. When the host goes away, the
running children are interrupted on their own sessions, what they started and the held children are cancelled with
`?quiet=true`, turn or not, and then the parent is interrupted, again every 400 ms over a bound of 2 s: the run the
server starts for a stopped child's result does not exist yet when the first interrupt arrives, and an
`interrupted: true` may be the answer for the parent's own run. Only an interrupt that answers `interrupted: false` after the job list
no longer holds any of the children ends it early.

Stream break: a running child is caught up from its own message list, from the inbox item its round was last
delivered with, or, with no such item seen, from the prompt of its last subagent call (its whole list in its first
call); its steps already shown or counted are not again. A break may hide several rounds, each woken by the result of a
shell or a subagent of its own: all of them are read, and the last one says how the child stands. Whether a child that
ran still does is what the active list says (`GET /api/session/active`), not the job list. A child it does not hold
ended its round: with its record's outcome, a completed one held when the job list says so, or `stopped` when the record
shows no end. When that record cannot be read, the job list says whether the child is held, and the record is read again
after the reconnect wait. For a child that was held both lists decide: in the active list it was woken and is read on;
in the job list alone it is still held, the rows of a round it ran meanwhile coming from its record; in neither its
report went out in the break, and its row ends with its last round's outcome (`completed` when the record cannot say). A
record whose last round ended while the active list holds the child ends an earlier round only (the child was woken
again in the break): its newest execution is read on, and the child goes on running. When the active list cannot be read
and a child's record shows no end, or a list a held child needs cannot be read, that child is read again after the
reconnect wait until the lists or its record answer, or a frame says what became of it. A subagent the result of its own
shell woke is caught up from that result's entry, the oldest of several ("Background jobs" below), also without a break,
when a turn's end finds the result; its row starts again when the active list holds it. The pending lists of an idle
child are read only when the active list holds it, or cannot be read. A subagent call whose frames the break took is
found in the record: when exactly one such call and exactly one running subagent job no call maps exist, the job (its id
is the child's session id) is mapped to the call and caught up like any child. A running child no call maps that the
active list does not hold ended in the break. The report wait stops at a break; the reconnect decides. A turn opened for
a child and broken before its report run was seen delivered asks on reconnect whether the parent runs, also while a
child still runs or is held: a report run going on is taken up from its record, one that began and ended in the break
ends the turn from its record (while another child is still at work, its rows and steps go into the turn, which goes on,
and a later catch-up looks for a report only after that one), and with nothing running and no report it ends `completed`
(`interrupted` when stopped). Adapter restart: a child the job list holds, running or held, is listed as a job
(`task.started` with no parent call) and ends as any listed job; its steps are neither shown nor counted. It is a child
from there: its prompts are routed (shown in a turn, refused outside one), and a prompt it raised before the restart is
read from its pending list at the life's start and refused.

Which list holds a subagent, measured against opencode serve 2.7.0 (`subagent-woken.sse`, `subagent-persistent.sse`):

| Subagent | Active list | Job list |
|---|---|---|
| in its first round | yes | yes |
| held: idle, its shell runs | no | yes |
| woken by that shell, a permission prompt open or not | yes | yes, the shell's job gone |
| idle, only a persistent shell runs | no | no, the shell's job is listed |
| woken by a persistent shell | yes | no |

A wake starts the execution before the result is in the child's record, so a result found there means the active
list read afterwards holds a child still at work. Known limit: a host that crashed while a subagent woken by a
persistent shell works does not know that subagent in its next life, as the job list does not name it: its rows are
missing and a prompt of it is not answered.

Server restart (measured, plain `opencode serve` 2.7.0): nothing resumes, a held child's report never comes, and no
frame says so before the stream drops. The job rows of a child, held, in its first round or woken by a normal shell, and
of its shell stay listed as `running` for good: a cancel answers 204 and removes nothing, and a later round of the child
adds a second row with the same id and another `time.started`. `GET /api/info` carries the server's `pid`, stable in a
process and new after a restart (`server.connected`'s `stream` is new per connection and says nothing). The adapter
reads it at every stream start, again after the reconnect wait when the call fails (a server that stops or starts
answers 503). A changed pid ends every child held since before that stream, and every job reported running before it
(the session's own shells, any subagent's), `stopped`, with a turn open or not, and a job row
with a `time.started` before that stream's `server.connected` is left out of every later read; a child that ran is left
to the active list, as above. With the same pid it was a stream break. Known limit: a host life that starts after a
server restart has no earlier pid to compare and reports the dead rows as running.

Runs the server starts by itself: a shell command that outlived its timeout comes back as a synthetic inbox item
(`metadata.source: shell`, `jobID`, `state`, `exit`), and the server starts an execution of the session for it. Its
`session.execution.started`, seen with no turn open, is announced (`turn.started {origin: provider}` draft); the turn
is live at once, no prompt to wait for. Its frames translate like any turn's, and every `turn.ended` of it carries
`origin: provider`, the mark the host tells it from the owner's turn by. Its first `session.inbox.delivered` names
the trigger, the synthetic item's inbox id, which the message list files the run's entries under. A tail of an
earlier execution has no start frame and is still dropped.

A message can cross such a run: the host sent it before it read the announcement, so it holds the message's turn open
and dropped the draft. The adapter posts the message without a stop first; the server takes it into the run at its
next step boundary (no delivery bound, a long tool can hold it back), and from its `session.inbox.delivered` on (or
its entry in the run's record, before the run's end) the run is the message's turn, its end unmarked, its sums so far
kept; the record still finds the run by its trigger. A run that ends before that delivery, whichever way its end is
seen (frame, record, a stop's grace, a catch-up that gave out), hands its sums to the message's own turn, which then
waits for its delivery as any turn does and is found in the record by the message from there; a request the run showed
is resolved `expired` first, since the host drops the run's marked end. A message delivered into a run the adapter
stopped itself (a prompt reported not started, above) ends at once with `notice {message_may_not_have_run}` and
`turn.ended {error, adapter_exited}`. A stop in between takes
the queued message back (`DELETE /api/session/{id}/inbox/{inboxID}`) and the run ends as the owner's turn; a take-back
that fails reports `notice {interrupt_failed}` and the message keeps its turn. A post that fails ends the message's
turn and announces the run again.

Stream break in a provider turn: a trigger seen delivered is the anchor, and the turn stays the provider's and catches
up like any turn from the trigger's inbox id, a crossed message still queued included (settled as above). Without a
trigger, a crossed message still queued makes the run its turn, caught up by its prompt, whose delivery bound waits
while the session runs; with neither it ends as a catch-up that gave out (`turn.ended {error, adapter_exited}`, no
`message_may_not_have_run`: no message of the owner's) and the next post stops what still runs. A break with no turn open, or one whose turn
ends in its catch-up with none open after it (the server may have started a run behind it): once back, the adapter asks
whether the session runs (`GET /api/session/active`). If it does and the message list since the last idle entry
starts with a synthetic item, that run is announced with the item as its anchor and filled from the list (rows,
usage, cost), its own frames go on from there, unless the item is the anchor of a turn that already ended while its
execution ran on (that run was shown); any other running session, or a list that cannot say, is stopped before the
next post as before. A run that begins and ends wholly inside a break is not reconstructed: not shown, not counted;
with jobs reported running, an idle session's record since the last turn's anchor is read once for the job results
it holds (`task.ended`).

Background jobs: `GET /api/experimental/job?sessionID=<id>&descendants=true` lists a session's jobs, its subagent
sessions' included (`kind` `shell` or `subagent`, `id`, `sessionID`, `status` `running` while it runs, `title`,
`time.started`; a job that ended is no longer listed, one a server restart killed stays, "Server restart" above);
`POST /api/experimental/job/{id}/cancel` stops one (a 404, the job ended meanwhile, is no error), with `?quiet=true`
without a result item, so nobody is woken (measured, 2.7.0: a subagent's shell ends and the subagent is not woken, but a
report held for that shell alone goes out; on a subagent whose round runs it is not quiet). Flow uses the quiet form for
what a stopped subagent started and for held subagents ("Stop" above). Experimental, may change with a server version;
Flow pins the version, so a change shows as a failing call. The adapter reports jobs through its task table as `task.*`
(Background tasks), `taskId` the job's id, a shell's its `shellID` (the same on 2.4.5), `parentTool` the call the job
went to the background from when known (the call's `session.tool.progress` or `session.tool.success` names it in
`metadata.shellID`, a record's tool part in `state.metadata.shellID`):

- `task.started` (`kind` `shell` with `output`, `agent` for a subagent, `job` for a kind this build does not know;
  always `background`; `title` the job's): a shell the moment its call's `session.tool.success` says it runs on in
  the background (`metadata.status: running` with a `metadata.shellID`; the progress frame names the shell of every
  shell call, one that ends in the foreground too), under that call and before its `tool.finished`, as Claude's: behind
  it the course would take the launch for the command's end; the job list read later adds its `title` as a
  `task.updated`. Every other job, and a shell whose success frame was not seen: at a life's start (its first
  `server.connected`), outside a turn, for every running job of this session, since jobs outlive the host; and at a
  turn's end, before its `turn.ended`, for a running job not reported yet. The list is read at a turn's end only when
  the turn moved a shell to the background or took rows from the record, a reported job has no end yet, or the
  life's start could not read it. The read has a bound of its own (3 s) and is skipped on an end the server's absence
  forced (a catch-up that gave out, a stop that found the session gone); a list that cannot be read reports nothing.
- `task.ended` (`status`, `exit`): from the synthetic item whose `jobID` is a reported job, its
  `session.inbox.enqueued` frame or its entry in a record a catch-up or a resume reads (`state: completed` with no
  `exit` or `0` → `completed`, with another `exit` or one that cannot be read → `failed`, `cancelled` → `stopped`, any other state → `failed`;
  `exit` when the item has one other than 0), or `stopped` at a turn's end for a reported job two list reads in a row
  no longer hold with no result in between: a job that just completed is missing too while its result is on its way
  (a subagent's own shell is looked up first, below). A job never reported started is not reported ended.

A subagent's own shell job (a job of a child session the adapter knows) is reported too, under the subagent's call,
with `noStop`: announced at the child's `session.tool.success` as above, or by the job list; counted in
`session.background`; ended by the inbox item the server enqueues for the child with its result. That frame may be
lost in a stream break, so a shell the list does not hold is looked up in its subagent's message list (the synthetic
entry with its `jobID` or `shellID`), at every reconnect and at every read that misses it: found → `task.ended` with
the result's status and `exit`; not found → `stopped` once two reads in a row missed it, as above (the look at a
reconnect does not count as one); unreadable → no conclusion. A result still undelivered in the subagent's inbox is in
no message list: the next read of the job list finds it. Once its subagent was deleted no such item comes: the first
read that misses it ends it `stopped`, and with no turn open the list is read for it at the deletion and every 30 s
until it is gone. The list holds this session's and its descendants' jobs only, so a shell of any other session is a
subagent's, also one the adapter does not know in this life (an idle subagent's at a life's start: no `parentTool`); a
subagent's own subagent jobs are not reported. Such a shell has no stop of its own: it is cancelled with its subagent
when that is stopped at work, and the background stop leaves an idle subagent's alone ("Stop" above). Logs written before hold these
reports as `job/started` / `job/ended` pass-throughs (Pass-through).

Background stop (`turn.interrupt {background: true}`, no turn open): the adapter lists the session's jobs and cancels
the running ones; a list or cancel that fails reports `notice {interrupt_failed}`, the other jobs are still
cancelled. The server answers each cancel with a synthetic item (`state: cancelled`) and starts a run for it, which
would call the model: the adapter interrupts that run at once and announces nothing, also when it finds it only
after a stream break; an interrupt that fails or answers `interrupted: false` leaves the next post to stop the
session first. A run the server starts for another reason while such an item is outstanding is stopped with
it. The result stays in the agent's history and goes in with the next run. Not stopped: a run that starts while a
steered message is held, or whose record holds one: the server delivers every pending item into it, a delivered item
can neither be taken back nor re-posted to run again, and a stop would leave the message unanswered.

Measured against opencode serve 2.4.2 on Linux: a background result that arrives while a run is going is taken into
that run; an interrupt leaves an undelivered inbox item queued, delivered with the next run; the stream carries no
frame of a shell job itself (`experimental.job.updated` was not seen for one), so nothing builds on it.

## Commands

| Command | From | Effect |
|---|---|---|
| `message.send` | Flow (browser message, parent session, peer session) | idle: `message.user`, `turn.started`, deliver; busy: `message.queued` (or with interrupt `message.queued {front}`, then interrupt; or with steer `message.queued {steer}` and handed to the adapter, when it is the owner's, without attachments, for Claude or OpenCode, in a turn the owner's message or late plan or question answer started that waits for no request, else plain). Idle while a plan or question waits with no turn open (`plan.reply`, `question.reply`, below): the owner's message expires the request and runs, behind older queued ones (`message.queued`, `plan.resolved {expired}` or `question.resolved {expired}`, then the queue in its order); any other origin is `message.queued` and starts no turn, the request stays open. A steered message the agent reads in the turn: `message.dequeued {sent}`, `message.user` in that turn; one the provider (Claude Code, opencode serve) starts a turn for by itself: the same plus `turn.started`, nothing sent; one handed back unread: `message.queued` without `steer`, with those behind it again so the order stands. While one is handed, no queued message starts, so one the provider starts a turn for runs ahead of messages queued before it: steer means now. An end of the provider process or the host makes it an ordinary queued message, with nothing logged: a restarted host replays its `message.queued {steer}` as a plain entry. A message the log ends with dequeued (`sent`, no turn open) but without its `message.user` is logged `message.queued {front}` again at the next host's start. Origin `peer_session`, `handoff` or `chat`: text masked with the session's known secrets before it is logged or queued; the agent gets it under a header naming `fromSession`, a `chat` one under a header naming the Flow chat. `attachments` (references only, never bytes) carry over to `message.user` / `message.queued`; `report` (origin `child_report`) only from the host's own `child.report`, carried to `message.queued`; `spec` (the owner's message only) kept only while the log holds no `message.user` or `message.queued` (one with `revision` `approved` always), else dropped, carried to `message.user` / `message.queued`, and folded into the adapter's text, never sent to it as a field; `go` (the owner's message only, dropped on any other origin and in a session without a course with a merge; through deploy refused `invalid` unless the agent is offered the deploy tool) carried to `message.user` / `message.queued` and the course, never sent to the adapter; a message with `go` is never steered, it waits for a turn of its own |
| `message.send_now`, `message.remove` | Flow | send now: `message.queued {front}` again under the message's id (it moves to the head; the queue holds each id once, where its last `message.queued` put it), interrupt + deliver, a steered one only once the adapter took it back unread (read meanwhile, the turn goes on), and a plan or question that waits with no turn open is `expired` first, as by the owner's message; remove: drop it, a steered one only once the adapter took it back unread (`message.dequeued {removed}` then; read meanwhile, it stays) |
| `turn.interrupt` | Flow | Without `background` (a turn's stop): a turn open → `interrupt()` / OpenCode interrupt; background tasks keep running (a dev server outlives the turn that started it). No turn open → nothing, so a stop that came late ends no background work. With `background: true` (the API's `{"background": true}`): no turn open → the host logs nothing and hands it to the adapter; Claude stops every background task Claude Code lists (the last `system/background_tasks_changed`, each one the whole list) except ambient ones (`ambient`, or `ambient`/`skip_transcript` on its `task_started`), each reporting `task_notification {stopped}`, logged as `task.ended {stopped}`; OpenCode cancels the session's running jobs, a subagent's own (`noStop`) only with that subagent at work, and interrupts the run each cancelled result wakes, announcing none (OpenCode section), each reported job ending `task.ended {stopped}`. A turn open → nothing. Tasks still listed when the query ends get a synthetic `task_notification {stopped, synthetic: true}` from the sidecar each, before the end of a turn still open, except ambient ones and those whose own `task_notification` already came, logged as `task.ended {stopped}`; when the sidecar process dies the Claude adapter writes `task.ended {stopped}` itself for every task its table holds running, except ambient ones. With `shells: true` (the API's `{"shells": true}`): only the user's bash-mode commands (`shell.run`) are killed, running ones and the leftover processes of detached ones, a running turn and background tasks go on; with none of either → nothing. `runId` (only with `shells`, the API refuses it without: `invalid`) narrows that stop to one run: its command or its leftover processes; a run that is neither running nor detached → nothing. A plain stop, the owner's or the host's own (a message sent with interrupt, send now), leaves them running, Claude and OpenCode alike. With `taskId` (the API's `{"taskId": …}`, never together with `background` or `shells`, the API refuses that: `invalid`): only that one background task of the provider stops (a workflow, subagent or shell task; Claude: its `task_id`, stopped through the SDK, reporting `task_notification {stopped}`, logged as `task.ended {stopped}`), whether a turn is open or not (OpenCode: acts only with no turn open, or while a turn covering a background subagent is open and the session's own run is not going, else dropped without an error; the catalog declares it as `taskStopInTurn: false`); a running turn and the other tasks go on; a task not running → nothing |
| `permission.reply`, `question.reply`, `plan.reply` | Flow (owner only) | resolve the open request; a `question.reply` with `declined` carries no answers and no text and resolves the question as `declined` (the Claude turn goes on, the OpenCode turn ends, see the OpenCode section), one naming a question or option the request does not have is refused `invalid` and leaves the question open; a secret request takes an allow only as the server's `allow_once` with `provided` (under command id `secret-<requestId>`), sent after flowd staged the value (`provideSecret`), never carrying it: the host then moves the staged value to the secret's name, and refuses (not pending, the request stays open) an allow without `provided`, `provided` without a staged value or on any other request; a deny or any other end of the request removes the staged value; a `plan.reply` approval without `mode` in an orchestrator session still in plan mode continues it in `auto`, held to the cap, not when the cap is `plan`. A `plan.reply` or `question.reply` for a request whose turn has ended (left open by an idle stop or a host that died) with no turn open: `plan.resolved`/`question.resolved` under the command's id, outside any turn, and the adapter gets no reply, it no longer holds the request. Plan, approved: `mode` as above; a mode other than the session's → `session.settings {mode}` and a `settings.set` to the adapter; a mode of `plan` (the cap) ends there, status `done`, and the queue drains at once; else `message.user` origin `plan_reply` ("The owner approved the plan. Implement it."), `turn.started`, deliver, and the queue drains behind that turn. Plan, rejected: the mode stays, the message is "The owner sent the plan back: <feedback>" (masked) or "The owner wants you to keep planning.". Question, answered: `message.user` origin `question_reply` ("The owner answered your question.", then one line per question `<question>: <labels, free text>`, and the composer's text if any); declined: "The owner declined to answer your question. Go on with your best judgement."; either way `turn.started`, deliver, and the queue drains behind that turn; no mode change, a question's answer never changes the one the session runs in. Until then nothing queued starts, and only a turn of the owner's (a message, a queued one sent now) or the provider's expires the plan or question; the reply is `not_pending` after, and a retry under the same command id (the id is the request's) is a duplicate. A log that ends behind the answer's `plan.resolved` or `question.resolved` (the host died there) is finished by the next host at its start, whatever it was started for: the turn as above without the mode change (its agent starts in the approved mode), or the status `done`; the reply's command is a duplicate by then |
| `settings.set` | Flow | `setModel`/`applyFlagSettings` (effort)/`setPermissionMode`, `session.settings` |
| `gate.update` | flowd's load admission (transport.md, Load admission): a held call's place on hold and on change, its start once admitted (a call whose hook left while held gets none) | `gate.queued`/`gate.started` with the call's `toolId`; inside a turn status `queued` while a call is held and the status was `working`, back to `working` once none is (a `tool.finished` or the turn's end drops a held call too); outside a turn the status stays; with `landing` (`flowd land` waits its turn) it always stays, and a call long finished is told too. A `flowd land` that flowd matched to its call gets a start with `landing` and `confirms`, before any other note of its own. `failed` and `merged` are the landing's own word at its end, told again for up to 30 s until the host took it, so one may be logged twice. A host older than a field drops it |
| `child.start`, `child.report`, `report.sent` | Flow | `child.started` (a handoff's carries `kind` `spec`/`build` from `child.start`); `child.report` (`title`: the started session's; `peer`: the reply of a session this one messaged, not started, and the agent's header says so; summary and title masked with the session's known secrets; never sent for a review session) is never an interrupt: busy (a turn open, a request pending, a plan or question waiting with no turn open) or other messages queued → `message.queued` with `report`, delivered when idle, each report as `message.dequeued`; idle with an empty queue → no `message.queued`; either way then one `message.user` origin `child_report`, a `child.reported` per report (written after the message, so a report whose message cannot be logged leaves no card and its retry no second one), `turn.started`, deliver: reports queued one behind the other go in that one turn; `message.send_now`/`message.remove` on a queued report → `invalid`; `report.sent` → `session.reported` |
| `report.withdraw` | Flow (a delivered `wait_for_sessions` answer; an `end_session` that ended the session) | every queued report of the `sessions` (not a `peer` reply) → `message.dequeued {removed}` under the command's id; none queued → nothing |
| `worktree.add` | Flow; also flowd: a worktree added or its branch renamed while the host runs, or found unlogged at a start | `worktree.added`; a later `worktree.added` of a repository already logged replaces it (its branch renamed) |
| `shell.run` | Flow (browser, bash mode: `POST …/messages` with `shell: true`, `runId` = the browser's clientId) | runs `command` as the agent user in the agent's working directory, outside any turn, whether one runs or not: never queued, starts no turn, writes no `message.user`. Its output becomes a turnless bash tool row with `origin: user` (`tool.finished` `ok` on exit 0, `error` otherwise, `interrupted` when killed; `result.exitCode`, 128 + signal when a signal ended it). A run without `runId` or with a blank `command` is refused (`invalid`). Time limit 10 min; `turn.interrupt` with `shells: true` (the API's `{"shells": true}`, the bash-mode stop button) kills every running one and the leftover processes of every detached one (below) and nothing else, with `runId` only that run's: a running turn and background tasks go on, the host hands it to the adapter only while a run goes or is detached and the sidecar never hears of it. Besides that stop only a host shutdown now and the host's own stop kill them (Claude: SIGTERM to its process group, SIGKILL after a grace); a plain `turn.interrupt`, the owner's or the host's own for a message sent with interrupt or send now, leaves them running (a user's `npm run dev` outlives the turn), Claude and OpenCode alike. Claude: a stop that meets a command which already exited is no kill: the row says `interrupted` only for a command a signal ended after the stop. The host forgets the runs when the adapter's run ends. A command that exits while processes it started still run in its process group (`npm run dev &`) is detached: its `tool.finished` carries `detached: true` (status, result as for any end, output as far as written when the command exited, at once: Claude hands its context to the agent now, and what the leftovers write later reaches only the row, never the agent; Claude takes it once its pipe readers caught up, at most 200 ms, so what the command printed last is in it), and the adapter watches the group (Claude: `kill(-pgid, 0)` right after the exit, then every 2 s) until it is empty, then writes the final `tool.finished` without `detached`: same status and result. Claude: output the command's full output including what the leftovers wrote since (head and tail kept; Claude keeps reading the command's pipes while they run, so their writes never fail, and waits up to 1 s for the rest once they are gone). OpenCode: output repeats the first row's (the server's shell is gone, Flow sees no later output). A shells stop (all, or that `runId`), a host shutdown now and the host's own stop kill the group: SIGTERM, then SIGKILL after a grace (Claude 5 s; OpenCode's host stop 2 s, `ShellStopWait`); after a shells stop the final row says `interrupted`. The group is never signalled once a probe found it empty, but a stop signals it without a fresh probe: between probes (up to 2 s) the group may have emptied and its id been reused by another group. Accepted: the window is short and the ids are the sandbox's own. The composer's stop button covers only running commands; a detached row's leftovers are stopped by that row's own stop (`runId`). A host that stops writes nothing more, so its detached rows get no final `tool.finished`: the UI treats a detached row from before the latest `session.resumed` as ended. A process that leaves the group (`setsid`, a daemon) is not tracked. The OpenCode adapter does the same with the process group its start frame's pid leads; measured on flow-dev (opencode 2.4.4, Linux), serve's pty daemon ends the group with the command, so an OpenCode row rarely ends detached and `&` does not outlive the command there. Claude: the adapter runs it itself with `/bin/bash -c`, sidecar or not, without the Claude credential in its environment; each finished run's `<bash-input>…</bash-input>`, `<bash-stdout>…</bash-stdout><bash-stderr>…</bash-stderr>` (head and tail kept, "Command was killed" in stderr for a killed one) goes in ahead of the text of the next `message.send` handed to Claude Code, its `message.user` keeps the owner's text; a run still going then waits for the message after. The waiting context is held to 4 × 16 KiB: past it the oldest commands go whole and a first line `<bash-stderr>[N earlier bash-mode commands omitted]</bash-stderr>` says how many. A message that never reached Claude Code gives its context back to the next one: the sidecar did not start, died, or ended the turn other than completed before any proof that Claude Code took it (the agent's text or thinking, a tool call of the agent's, the query's `session.started`; a background task's passthrough, a `turn.started` announcement or a user's tool row prove nothing). That pending context lives in the adapter only: it is lost when the host restarts. OpenCode: the adapter runs it through the server's native `POST /api/session/{id}/shell {id: msg_<runId>, command}` (204, the call lasts as long as the command; the server's shell and environment, merged output), kills with `DELETE /api/shell/{shellId}` plus its own SIGTERM to the command's process group (`shell.pid` from the start frame leads its own group; same user, same container), SIGKILL when no end frame came within 5 s, or at the end frame when a probe finds processes left in the group, never later (pid reuse): on Linux the command runs in serve's pty daemon, where the remove answers 204 and leaves it running (opencode 2.4.4; on macOS the remove ends it). A host that stops sends the SIGKILL itself before it returns, within its 2 s wait. A killed command's row is `interrupted` whatever exit it reports (`turn.interrupt {shells: true}` kills only these and stops nothing else, a plain interrupt leaves them running; a host that stops waits up to 2 s for start frames not seen yet, to kill those commands too), and maps its `session.shell.*` frames (see OpenCode mapping); a call that fails before the start frame ends a row `shell-<runId>` as `error`, and one whose frames a stream break lost ends as `error` when its end frame did not come within 2 s after the call returned either. The model context is OpenCode's own: it enqueues the result as a synthetic item with `resume: false`, delivered with the next prompt, so Flow prepends nothing, and it survives a host restart. The replay answers it with a canned row |
| `host.shutdown` | flowd | stop now, for stop or archive: an open turn is interrupted and ends `interrupted` under the command's id, an open permission `expired` first. A `stop` waits up to 3 s for the adapter's own `turn.ended`, the only one with the turn's cost, and takes no other command meanwhile; past that, and on `archive`, the host writes the end without cost. Answered once the end is in the log: flowd stops the unit at the answer. An open plan or question: `stop` writes no `plan.resolved`/`question.resolved`, the request stays open and the status `plan`/`question` (answered later by `plan.reply`/`question.reply`); `archive` expires it, also one an earlier stop left open (status `done`): Flow starts the host for that when none runs in a warm sandbox |
| `course.override` | Flow (browser, `POST …/course/override {head}`, orchestrator sessions only) | `course.overridden {head}`; the guard lets a merge at that HEAD through without the missing stamps; a host without a course refuses it (`invalid`) |

The other direction, flowd → Flow, is no command and writes no event: control requests (transport.md, "Flow↔flowd transport": the
child-session tools' `child.*`, and `run.report`). `run.report {outcome: changed | nothing, summary}` is the
`report_run` tool of a session a schedule started; Flow keeps it on that session's schedule run target while the
target is open, the last of several, and answers no data. In the log the report shows only as the tool call it is
(`tool.started` / `tool.finished`).
