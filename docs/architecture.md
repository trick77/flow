# Architecture

For implementers. Binding product decisions are the owner's spec; this file settles how the parts fit. Each
decision: what, why, what was rejected. External facts carry their source; **provisional** marks what could not be
confirmed.

## Where what is

| File | What is decided there |
|---|---|
| [processes.md](processes.md) | who owns which process in the sandbox; sidecar, session kinds and roles, modes, supervision |
| [transport.md](transport.md) | the event log's format, how Flow and flowd talk, load admission, the sandbox's directories |
| [credentials.md](credentials.md) | how keys, tokens and session secrets reach an agent, and what flowd keeps |
| [tools.md](tools.md) | the `flow` MCP server: preview, secrets, started sessions, central MCP servers; the Flow chat |
| [network.md](network.md) | the sandbox's bridge, address, ports, egress proxy and limits |
| [lifecycles.md](lifecycles.md) | sandbox, session, archive, helper texts, usage, schedules, signals |
| [projects.md](projects.md) | the owner's operations on projects, repositories, sandbox and profile; notifications |
| [previews.md](previews.md) | preview hosts and their cookies; screenshots without a display |
| [course.md](course.md) | how an orchestrated task runs, the merge guard, the decision model |
| [events.md](events.md) | the event model and the providers' mappings |
| [auth.md](auth.md), [deploy.md](deploy.md) | sign-in; installing, updating and backing up |
| [ownership.md](ownership.md), [schema.md](schema.md) | who edits what; the database's tables |

## Components

```
browser ──HTTPS──▶ Flow (container: API, UI, SQLite, preview proxy)
                     │  Incus REST (restricted cert, pinned server cert): create, start, push files, short exec
                     │  HTTP/1.1 + SSE + WebSocket over Docker's bridge flowbr0, Flow always dials
                     ▼
sandbox (Incus system container `flow-sandbox`, one for all projects)
  flowd.service (root) ─── /run/flow/flowd.sock ◀── flowd git-credential, flowd mcp, flowd land, the agents' shell hooks (admit)
    │ systemd-run, systemctl, unix sockets
    ├─ flow-session-<id>.service  (user flow)  flowd host ─┬─ stdio ─▶ node sidecar ─▶ claude CLI
    │                                                      └─ HTTP ──▶ flow-opencode.service (opencode serve)
    └─ flow-term-<id>.service     (user flow)  flowd term ── PTY ─▶ bash
```

| Process | Owns | Survives |
|---|---|---|
| Flow | DB, credentials (sealed), browser streams; child-session rules and reports | nothing in the sandbox depends on it staying up |
| egress gate (optional, a container of its own) | the sandbox's outgoing connections; asks Flow about each new one (network.md) | Flow restarts and updates |
| flowd | unit management, credential delivery, diffs, repo/worktree git; control requests; load admission | restart and update: no unit is its child |
| session host | the session's event log (single writer), command socket, message queue, status | flowd restarts and updates |
| sidecar | Claude Agent SDK translation, plus what only the SDK's process knows or must happen before the pipe (processes.md, The sidecar's share) | — it is the host's child |
| opencode serve | all OpenCode sessions of the sandbox, every project's (one instance, `flow-opencode.service`) | flowd and host restarts |
| terminal | PTY, scrollback ring | flowd restarts |

**Decision (2026-12-04): one sandbox for all projects.** Why: Flow has a single owner on a dedicated host.
What must hold is that host and Flow stay isolated from the agent and Flow's own secrets never enter the sandbox;
all of that is the sandbox↔host/Flow boundary, which does not change. Isolation between projects is not a goal and
was already void: the shared home volume holds logins, transcripts and hooks of every project, and the Claude and
GitHub tokens in every sandbox were valid across projects. Consequences, detailed in the files above:
- One `sandboxes` row, no `project_id`, fixed instance name `flow-sandbox`; the row keeps flowd token, state and
  harnesses; `setup_hash` is on `project_repos`.
- The filesystem carries a project namespace (`<project-dir>`, transport.md, "Sandbox layout").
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
allowed, see network.md) instead of a Docker
socket. Cost: the host setup's start order, listener unit, storage pool and certificate exist because Incus runs
next to Docker. A VM (own kernel) would be the stronger boundary; not built: the threat model does not defend
against targeted escapes.

## Failures

| Failure | What happens | Recovery |
|---|---|---|
| Browser disconnect | nothing in Flow or the sandbox changes | EventSource reconnects with `Last-Event-ID`; durable gap filled from the log, then `live.snapshot` |
| browser falls behind on the app stream (`/api/events`, no replay) | Flow ends its stream instead of dropping an event unnoticed; other subscribers go on | EventSource reconnects and the UI loads its lists again |
| Flow restart or update | hosts keep running turns; control requests wait in flowd | Flow reads `last_seq` per session, re-dials flowd, re-follows from there; flowd sends the pending control requests again on Flow's next control stream; reports still owed are read from the session rows (`status_seq`, `reported_seq`) |
| Flow dies during a session create | the row stays with its create pending, the host perhaps without its first message | the same create again (by clientId) starts the host and sends the message, once; a row nobody retried is removed after 15 min, as a failed create's, while the sandbox is warm, unless the session is in use or its schedule or signal target is still `pending` |
| Flow away, sandbox egress on | without the gate every open connection of the sandbox closes, a running answer begins again; with it open ones go on, new ones wait up to 20 s, then are refused | the gate asks the next Flow |
| egress gate stopped | the sandbox's open connections close, new ones fail; status `proxy_down` after 30 s, a push note | Docker restarts it |
| flowd restart or update | no unit is its child; turns go on, logs keep growing; open control requests are dropped with their callers' connections (`wait_for_sessions` asks again by itself, any other tool call fails) | flowd reattaches by unit name and socket; Flow's streams reconnect; the agent may call a failed tool again, but not a `deploy` whose answer was lost: it reads the run with `deploy_status` |
| flowd restart Flow did not cause (a crash, systemd) | flowd comes back without the environment, which it keeps in memory | Flow asks at the control stream's next dial and pushes it again when flowd holds none |
| sandbox gone without closing its connections | a stream from flowd with no frame and no heartbeat (every 15 s) for 45 s is broken | Flow dials again, from the last seq it has |
| host crash | sidecar dies with it; turn lost | flowd restarts it on the next message: `turn.ended {lost}`, an open approval `expired`, an open plan or question left open (status `plan`/`question`), `session.resumed`. Without a message: a session still `working` and quiet for 15 min is looked at every minute while the sandbox is warm; its host not running, one is started to log the turn `lost` and stopped again, as after a sandbox stop (queued messages stay queued), so the row says `failed` and a started session is reported to its parent. A session waiting for the owner is left to the answer or the next message |
| work volume full | a host that cannot write its log ends at once, its turn open in the log | the owner frees space; a start with less than 16 MiB free is refused (`work_volume_full`), one after it logs the turn `lost` as after a host crash, tried without a message every 15 min |
| sidecar exit or broken pipe | during a turn: `notice {message_may_not_have_run}` (not for a turn the provider began), `turn.ended {error, adapter_exited}`, open request `expired`; between turns: nothing | the host lives on; the owner re-sends if needed; the next message starts a sidecar with `resume` |
| opencode serve restart | the host's event stream breaks; the turn stays open | once the stream is back the adapter reads the message list from the turn's prompt on (OpenCode's `/api/event` has no replay, [openapi.json](https://github.com/anomalyco/opencode/blob/dev/packages/protocol/openapi.json)), emits what it missed, counts each step once, from the stream or the list, and ends the turn if the list shows its end; an approval, question or plan settled in the break ends `expired`, by the server's pending lists; a turn still catching up two minutes after the break ends with `message_may_not_have_run` and `adapter_exited`, also when serve accepts requests and never answers (the reads share that deadline, the writes 5 s more); a steered message still held is settled from the list and the inbox |
| opencode serve hangs without closing its connections | an event stream with no frame and no heartbeat (every 15 s) for 60 s is broken | the adapter dials again and catches up as after a serve restart; while serve stays silent the turn ends by the same two minutes, from that break |
| sandbox stop | all units end | Flow sets a cut-off turn's row `failed` (not reported until the restarted host logs that `failed`) and keeps it open (`turn_started_at`); on start, only the hosts of those sessions start at once (two at a time, after the sandbox is warm), log the turn `lost` and `session.resumed {sandbox_start}`, leave queued messages queued and are stopped again; a turn that stayed open (its host's start failed, or the turn was mirrored only later) is tried again every 15 min while the sandbox is warm, as after a host crash; every other host starts when needed, and a message's start drains the queue |
| host (machine) reboot | Incus starts a sandbox that ran again (see host boot), a stopped one stays stopped; Flow reconciles; a crash may cost a log its last second (transport.md, crash safety), which Flow may have mirrored already | a sandbox that runs is reconnected to, else it starts on demand; each time Flow dials a session's stream it compares the log's last seq with its row's: a shorter log takes the row back to its end (`last_seq`, `seen_seq` and the other seqs; a turn whose start is lost is over, with the log's status), and the next host's events, which reuse the lost seqs, are mirrored |
| Incus restart | units survive (spike 11) | Flow holds no exec, so Incus restarts in about 2 s |
| setup script fails or runs past its limit | that repository's project is marked failed, its sessions blocked, its log kept; the sandbox and other projects run on | the owner reads `getSetupLog`, fixes the script (the changed hash runs it again) or uses "retry setup"; no rebuild |
| session idle stop with an open approval, question or plan | the session's host shuts down gracefully (`BACKEND_SESSION_IDLE_STOP`, the clock in Flow's memory, restarted with Flow); the turn ends `interrupted`; an approval ends `expired`, a later answer is refused `request_not_pending`; a plan or question stays open | the owner's next message resumes the session and expires one still open (another session's message is queued behind it); its answer resumes the session with a turn that tells the agent |
| Flow down over one or several slots of a schedule | running schedule sessions go on in flowd; nothing is claimed or started | the first pass ends the targets whose session ended meanwhile (from the mirrored rows), claims one run per due schedule, never one per slot missed, and creates the sessions of `pending` targets, a create cut off by the shutdown again under the same clientId, which finishes the session it left |
| sandbox started outside Flow (by Incus at the host's boot, `incus start`) while its row says `stopped` | the row stays `stopped` until Flow next asks for a warm sandbox | Flow reconnects as after its own restart (environment, checkouts, changed setup scripts), then the row says `warm`; a reconnect that fails leaves it `stopped` and is tried again at the next ask, one cut off from its bridge turns `failed` |
| sandbox stopped or unreachable when a `nothing` session is to be archived (one the owner wrote in or pinned, or that works, waits or goes on by itself, is never archived: lifecycles.md, *Nothing*) | the target stays `nothing`, the session unarchived and unseen | one try per pass, 5 in all, then the target counts as `changed` and the owner is told |
| Flow or flowd restart during a setup script | the job's unit runs on; the sandbox row turns `failed` at Flow's start (`Reconcile`), the repository row stays `running` | the next start finds the same job id and waits for it, never runs it twice |
| host bridge `flowbr0` missing | the sandbox is `failed`, nothing created or started, no retry | host-setup.sh makes the network again; the next start brings the sandbox up |
| bridge made again under the running sandbox | it runs on, cut off (Incus never re-attaches a NIC) | the next bring-up restarts it onto the bridge |
| host boot | Incus waits for Docker's bridge (drop-in, at most 120 s), else autostart fails and leaves the sandbox stopped; an API address still missing then is retried once after 30 s, then never | `flow-incus-listen.service` sets the listener again once Docker has made the bridge; the sandbox starts on demand |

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
| Signals, the pushes they came in, their findings and Radar's explanations of them (the agent's report and the deploy Flow saw included) | Flow SQLite (`signal_settings`, `signal_projects`, `signal_deliveries`, `signal_targets`, `signal_findings`, `signal_texts`); nothing in memory but the day of the last prune |
| Presence (a Flow tab in front) | Flow memory only |
| Central MCP servers, their headers (sensitive ones sealed), where each is active | Flow SQLite (`mcp_servers`, `mcp_server_headers`, `project_mcp_servers`); opened values in flowd's memory (the push) and the session's env file (tmpfs) |
| A central MCP server's last reported status | Flow memory only (empty after a restart until a session reports) |

## Security rules that follow

- Sign-in: OIDC through kit/auth, admitting only the configured subject or group; every API route not public needs
  the session cookie or, on some GETs, an API token; state changes made with the cookie must come from Flow's public
  origin. The public routes: `docs/auth.md`, "Session and requests".
- Flow's API refuses requests whose `Origin`/`Referer` is a preview host (`preview_origin`); preview hosts get
  their own host-only cookie through a one-use ticket; the proxy strips that cookie and `Authorization`
  (previews.md, "Previews").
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
  `background-shell.messages.json`); which list holds a subagent (active list, job list) against 2.7.0 on Linux with a
  local fake model (`subagent-woken.sse`, `subagent-persistent.sse`). The unit's systemd properties (`Restart=always`
  over the transient default, `StartLimitIntervalSec=0`, the optional `EnvironmentFile=-`) are not verified on a sandbox
  yet.
- OpenCode's message list carries a failed step's `error` on its assistant entry: measured for `aborted` only (an
  interrupted step, `tool-turn.messages.json`); how the list holds a provider's failure is unmeasured, so the
  adapter reads any shape.
- Incus facts come from `rest-api.yaml` on `main`, newer than the spike's 6.0.4 LTS: fields added after 6.0 are
  provisional until checked against the deployed version.
