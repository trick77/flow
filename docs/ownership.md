# Ownership for the parallel phase

Each area owns its directories outright: nobody else edits files there. Areas meet only through the contracts named
below. A change to a contract or a shared file goes through the coordinator.

## Shared files (coordinator only)

- `backend/go.mod`, `backend/go.sum`; `ui/package.json`, `ui/package-lock.json`; `sidecar/package.json`,
  `sidecar/package-lock.json`
- `backend/internal/store/migrations/` (next free number per change, never edit an applied file)
- `ship.yaml`, `Makefile`, `backend/Containerfile`, `compose.yaml`, `.github/`, `.spectral.yaml`
- `contract/` (event model and fixtures), `backend/api/openapi.json`, every `*.gen.go` / `*.gen.ts`
- `backend/internal/httpapi/routes.go`, `areas.go`, `httpapi.go`, `respond.go`; `backend/cmd/flow/main.go` (wiring)
- UI globals: `ui/src/i18n/resources.ts` (namespace index), `ui/src/i18n/start.ts` (namespaces the app starts with),
  `ui/src/i18n/lazy/` (those that come with their pages), `ui/src/i18n/{index,format}.ts`,
  `ui/src/i18n/locales/en/common.ts`, `ui/src/App.tsx`, `ui/src/main.tsx`, `ui/src/index.css`, `ui/index.html`,
  `ui/vite.config.ts`, `ui/tsconfig*.json`, `ui/src/test/setup.ts`, `ui/.prettierignore`
- sidecar config: `sidecar/tsconfig*.json`, `sidecar/.oxlintrc.json`, `sidecar/.prettierignore`
- `backend/cmd/flowd/main.go` (subcommands `host`, `term`, `job`, `mcp`, `git-credential`, `land`; each area
  hands the coordinator a `Run(ctx, args)` entry point in its own package)
- `backend/internal/layout`, `flowdproto`, `hostproto`, `event`, `apitypes`, `sandbox` (interfaces), `contractgen`,
  `contractfixture` (test support), `config` (new `BACKEND_*` settings: `BACKEND_MAX_CHILD_SESSIONS` and `BACKEND_MAX_PEER_MESSAGES`, read by sessions;
  `BACKEND_SCHEDULE_PARALLEL`, `BACKEND_SCHEDULE_RUN_MAX` and `BACKEND_SCHEDULE_SPECS`, read by schedules; the sealing key, …)
- `docs/architecture.md` and its parts (`docs/processes.md`, `docs/transport.md`, `docs/credentials.md`, `docs/tools.md`,
  `docs/network.md`, `docs/lifecycles.md`, `docs/projects.md`, `docs/previews.md`, `docs/course.md`), `docs/events.md`,
  `docs/ownership.md`, `AGENTS.md`; `docs/schema.md` is generated

Dependencies the coordinator adds when an area starts (vetted: stars, last commit 2026-11): `github.com/trick77/ship/kit/auth`
(house), `github.com/trick77/toolkit` (house: llmwire; not its mcpserver, HTTP-only with a short tool timeout: `internal/mcp`
serves the stdio subset itself), `github.com/coder/websocket` (5.6k stars, 2026-11-19;
terminal WebSocket on both legs), `@anthropic-ai/claude-agent-sdk` (sidecar). The gate runs `go mod tidy`, so none
is added before code imports it.

## Areas

| Area | Owns | Implements | Uses |
|---|---|---|---|
| auth | `internal/auth`, `docs/auth.md` | `httpapi.Auth`, `httpapi.Guard` | kit/auth |
| profile and settings (backend) | `internal/profile` | `httpapi.Profile`, `profile.Store` | flowdproto (config sync) |
| GitHub App and credentials | `internal/github`, `internal/credentials` | `httpapi.Connections`, `credentials.Store`, `Sealer`, `GitHub` (github implements it) | profile |
| projects | `internal/projects` | `httpapi.Projects`, `projects.Store` | sandboxes |
| ideas | `internal/ideas` | `httpapi.Ideas`, `ideas.Store` (a project's kept thoughts; reads `projects`) | imports no area |
| checks | `internal/checks` | `httpapi.Checks`, `checks.Store`, `checks.Recorder` (a `sessions.Meter`: ship's gate runs from `check.ran`, a project's flaky tests, written to the sandbox's `.checks/flaky-tests.md`; reads `projects`) | metering (its `Session`), flowdproto |
| course decisions | `internal/decisions`, `internal/decide` (the decision model, through llmwire) | `httpapi.Decisions`, `decisions.Store`, `decisions.Observer` (a `sessions.Meter`: with a model it asks at a turn's end whether the reply leaves a decision to the owner, and records the answer; reads `projects`) | metering (its `Session`, helper calls), event, toolkit/llmwire, redact |
| sandboxes and Incus | `internal/sandboxes`, `internal/sandbox/incus`, `deploy/` (host setup and teardown, base image, dev run), the sandbox network (`config/network.go`) | `httpapi.Sandboxes` (global: the one sandbox), `sandboxes.Store`, `sandboxes.Manager.Address` (the sandbox's fixed address), `sandbox.Runtime` | flowdproto, credentials.Sealer |
| sessions | `internal/sessions` | `httpapi.Sessions`, `sessions.Store`, the handlers of its control requests (`Service.ControlHandlers`: `child.*`; `deploy`; `run.report`, handed to schedules through `Service.ReportRun` and to signals through `Service.SignalReport`), what schedules need of a session (`schedule.go`: `CheckSettings`, `CreateForSchedule`, `RunState`, `RetitleForSchedule`), what signals need (`signal.go`: `CreateForSignal`, `SignalModel`, `EndReviews`, `SignalFacts`, and the hooks `SignalDeployed`, told of a deploy the deploy tool saw, and `SignalMCPServer`, the server a signal session loads); it reads `schedule_run_targets` and `signal_targets` for a session's run, `metering_commits` and `check_runs` for `SignalFacts`, read-only | control (`Handler`, `Undropped`), sandboxwait, apphub, flowdproto, projects, sandboxes, helper, deploy (its client's types and errors), deploytext, versions, mcpservers (`ResolvedServer`), metering (`Session`, `Wait`) |
| control requests | `internal/control` | `control.Service`: reads flowd's control stream, hands each request to its kind's `Handler` (registered in `cmd/flow` from the areas' `ControlHandlers`), runs each once, stops it when flowd drops it, sends the reply | flowdproto, sandboxwait, apphub; imports no area that decides |
| waits on the sandbox | `internal/sandboxwait` | how a reader of a flowd stream waits for a sandbox that does not run (`NotRunning`, `Changes`, `Drain`, `Wait`, `FollowWaits`); shared by sessions, chats, relay, control and system | sandboxes (its errors), apphub |
| runs | `internal/runs` | what schedules and signals share: the rules that tell whether a run goes on, waits or is over, and the worker (`runs.Loop`, `runs.Worker`: slots, reconcile, end, archive, settle); what differs an area supplies as `runs.Area` and `runs.Store` | sessions (its `Sessions` interface, `RunState`) |
| schedules | `internal/schedules` | `httpapi.Schedules`, the worker (`RunSchedules`), interval text → drawn cron, the app events `schedule.updated` / `schedule.removed` | runs, sessions (its `Sessions` interface; sessions never imports it: the done/failed note and the report reach it through hooks wired in `cmd/flow`), projects, notify (`ScheduleNote`), usage (`SessionCost`), profile (time zone), helper (`ParseSchedule`, `ScheduleName`), toolkit/cron |
| signals | `internal/signals` | `httpapi.Signals` (the public push included), the worker (`Run`), the ingest (Radar's push → one target per repository), the app events `signal.updated` / `signal.removed` | runs, sessions (its `Sessions` interface; sessions never imports it: the done/failed note, the deploy and the report reach it through hooks wired in `cmd/flow`), projects (`ByRepoFullName`), notify (`SignalNote`), usage (`SessionCost`), mcpservers (a chosen server's existence) |
| deploy | `internal/deploy` (table `deploy_servers`) | `httpapi.Deploy` (API area `deploy`: servers listed, added, removed, with what runs there; the projects' targets beside their latest GitHub release; the owner's own deploy, which no session and no signal is told of), the deploy agent's client, which target belongs to a project; its control request `ControlDeploy` is handled in `internal/sessions/deploy.go`, the MCP tools `deploy` and `deploy_status` live in the flowd runtime's `internal/mcp` | credentials.Sealer, projects (store, read-only), github (`LatestRelease`, through its `Releases` interface) |
| mcpservers | `internal/mcpservers` (tables `mcp_servers`, `mcp_server_headers`, `project_mcp_servers`) | `httpapi.MCPServers` (API area `mcp`: central http MCP servers listed, added, changed, removed; switched on and off per project), `sessions.MCPResolver` (`Resolved`: a project's active servers, headers opened), the opened header set of the environment push (`Headers`, wired into `credentials.Service.MCPHeaders`), each central server's last reported status (`Seen`, fed by the sessions follower through `MCPSeen`; memory only); the delivery itself (spec, env file, adapters, sidecar) stays with sessions, flowd runtime, the adapters and the sidecar | credentials.Sealer, egress (`AllowGlobal`: the global allow rule), event (`McpServerState`); reads `projects`, read-only |
| timeline API | `internal/timeline` | `httpapi.Timeline` (SSE by seq, log pages, commands; the app stream) | flowdproto, sessions (its Service), relay, apphub |
| chats | `internal/chats`, `internal/chattools` | `httpapi.Chats`, `chats.SQL` (the Flow chat's rows: a question-and-answer thread across all projects, no project and no row in sessions), `chats.Service` (create, ask, interrupt, seen; five kept and the eviction cleanup with its retry; a proposal's read and the owner's apply) and one follower per running chat (meters its log under `chats.UsageProject`, records the answer's end or the unit's death), `chattools.Service` (the chat's tools: reads, and `propose_action`'s proposal row in `chat_proposals`; its `ControlHandlers` decide the control request `chat.tool`); the MCP tools live in the flowd runtime's `internal/mcp/chat.go` | relay (the chat stream), control (`Handler`), sandboxwait, apphub, sessions (its `Sandboxes` shape), metering (its `Session`), flowdproto, and the areas `chattools` reads: system, sandboxes, harnesses, usage, sessions, schedules, checks, egress, ideas, projects (their repositories too, for a proposed session), redact; proposing a session uses sessions' repository-name resolution and title rule; an applied proposal writes through sessions (`ArchiveUnlessLoss`, `Update`'s flags, `MarkAllSeen`, `StartFromChat`), schedules (`RunNow`, `Update`'s enabled, `Acknowledge`, `APIError`) and ideas (`Create`, `Update`'s done) |
| app events | `internal/apphub` | the hub Flow publishes its app events to (`Hub`), for the browsers' app streams and the waits a change wakes: a browser's subscription (`SubscribeOrClose`) is closed when its buffer is full, so it reconnects and reloads; any other (`Subscribe`) loses the event and stays | imports no area |
| SSE relay | `internal/relay` | the one stream loop the session stream (timeline) and the chat stream (chats) share (`relay.Stream`) | sandboxwait, flowdproto, apphub |
| Flow docs for the chat | `internal/flowdocs` | `docs/*.md` embedded in flowd, written to `layout.FlowDocs` at every start; the image build and `make build` copy them into `internal/flowdocs/docs` (git ignores them there), a plain `go build` carries none. Its tests read the repository: every docs file and section named anywhere exists, no doc outgrows an agent's Read | imports no area |
| review | `internal/review` | `httpapi.Review` | flowdproto, sessions |
| terminal backend | `internal/terminals` | `httpapi.Terminals` | flowdproto |
| preview | `internal/preview` | `httpapi.Previews`, `Options.Preview`, `Options.IsPreviewHost` | flowdproto |
| helper-model tasks | `internal/helper` | titles (`Title`; a branch name follows from one), recaps (`Recap`), a schedule's interval text as a cron template (`ParseSchedule`, task `schedule`; the draw and its limits are schedules'), a schedule's name from its prompt (`ScheduleName`, task `schedule_name`), what runs over egress hosts (`DescribeHosts`, task `egress_hosts`; batching, cache and backoff are egress's), a running turn in a few words (`Doing`, task `doing`; the once-a-minute pace is sessions') | toolkit/llmwire, toolkit/cron (`ValidTemplate`), metering |
| metering | `internal/metering` | the usage ledger: `sessions.Meter` (fed by the follower), `metering.Store`, the `Record*` API | imports no area (every area may call it); reads `session_worktrees` + `project_repos` for a turn's repos |
| usage | `internal/usage` | `httpapi.Usage` (one session's usage, usage across sessions, subscription limits) | sessions (the session lookup), metering (row types); reads the metering tables (`metering_limits` included), `sessions`, `projects`, `chats` and the profile's zone, read-only |
| system | `internal/system`, `ui/src/system`, `locales/en/system.ts` | `httpapi.System` (load now, history, operations), the sampler; writes `system_samples` | flowdproto (`Stats`), sandboxes (`Warm`, never a bring-up), `sandbox.Runtime` (process count, host RAM), projects, sessions; reads the metering tables, `sessions` and `projects`, read-only |
| egress (server) | `internal/egress` | `httpapi.Egress` (mode, rules, hour allowances, recent targets, questions), the proxy, the gate and its socket, the decision, the target log, the lock's state; the app events `egress.asked` / `egress.settled` / `egress.described` / `egress.unseen`; writes `egress_rules`, `egress_allowances`, `egress_log`, `egress_hosts`, `owner_profile.egress_mode`, `owner_profile.egress_seen_at`, `owner_profile.egress_grouped_at` | flowdproto (`EgressStatus`); reads `projects` (a rule's first asker), read-only; names of projects and sessions come through a hook wired in `cmd/flow` |
| flowd runtime | `cmd/flowd`, `internal/supervisor`, `internal/flowdclient`, `internal/eventlog`, `internal/mcp`, `internal/gitdiff` (the parsers of git's diff output, shared by flowd and the session host), `internal/turnfacts` (a turn's changed files and added commits, from two snapshots of a work tree), `internal/gate` (load admission) | flowdproto server and client, units, credentials delivery, MCP, load admission (`admit` on flowd.sock), terminals (`flowd term`) | layout, hostproto |
| flowd Claude adapter host | `internal/host`, `internal/host/claude` (the sidecar child: start line, environment, supervision) | `flowd host`: log writer, queue, status, sidecar child | eventlog, hostproto, event, adapterkit |
| adapter kit | `internal/adapterkit` | queue, drafts and codes every adapter shares | event |
| flowd OpenCode adapter | `internal/opencode` | OpenCode bridge inside the host | event, adapterkit |
| sidecar | `sidecar/src` (not `contract/`) | SDK → `EventDraft` on stdout, `Command` from stdin | `sidecar/src/contract/events.gen.ts` |
| UI shell and sidebar | `ui/src/shell`, `ui/src/sidebar`, `locales/en/shell.ts`, `sidebar.ts` | layout, header, sidebar sections, rail | API client |
| UI timeline | `ui/src/timeline`, `locales/en/timeline.ts` | folds events into the timeline | `ui/src/contract` |
| UI spec | `ui/src/spec`, `locales/en/spec.ts` | a spec session's page: its plan with the changes marked, next step, plan check | API client, UI timeline, UI shell |
| UI composer | `ui/src/composer`, `locales/en/composer.ts` | input, pickers, queue | API client |
| UI right panel | `ui/src/panel`, `locales/en/panel.ts` | diff with repo picker; the session's latest plan | API client, UI timeline |
| UI preview | `ui/src/preview`, `locales/en/preview.ts` | header's Preview button and list; opens previews in a new tab | API client |
| UI terminal | `ui/src/terminal`, `locales/en/terminal.ts` | drawer over the WebSocket | API client |
| UI pages | `ui/src/pages`, `locales/en/projects.ts`, `settings.ts`, `mcp.ts` | Projects and Settings (tabs General `/settings`, Agent `/settings/agent`, Connections `/settings/connections`, Sandbox `/settings/sandbox`; MCP servers among them, switched on per project) | API client, UI usage (`Tabs`) |
| UI schedules | `ui/src/schedules`, `locales/en/schedules.ts` | the Schedules list, a schedule's page with its run history, the edit dialog; the list kept from `schedule.updated` / `schedule.removed` | API client, UI pages (page frame, fields), UI composer (`sessionOptions.ts`: the pickers' options, shared with New session), the app stream UI shell and sidebar holds (`useSessions`' follower) |
| UI signals | `ui/src/signals`, `locales/en/signals.ts` | the Signals list with its five-step bars and Acknowledge, a signal's detail page (findings, deliveries, raw payloads), Settings' Signals section; the list kept from `signal.updated` / `signal.removed` | API client, UI pages (`Page`, `clipboard`), UI schedules (`Toggle`), UI shell (`Icon`, `ProjectBadge`), the app stream UI shell and sidebar holds (`useSessions`' follower) |
| UI egress | `ui/src/egress`, `locales/en/egress.ts` | the Network page (`/network`), the ask banner, the open questions kept from `egress.asked` / `egress.settled`, the delete dialog's rule line | API client, UI pages (page frame), UI usage (`Tabs`), the app stream UI shell and sidebar holds (`useSessions`' follower) |
| UI harness | `ui/drive` | drives the real UI without a backend: stubbed API, invented typed data; for the acceptance check and `ui/readme` | `ui/src/api/types.gen.ts` |
| UI API client | `ui/src/api` (not `*.gen.ts`), `locales/en/errors.ts` | typed fetch, error codes, EventSource by seq | `ui/src/api/types.gen.ts` |

Metering call sites (spec "Metering from day one"). The follower already feeds turn starts and turns, status
transitions, owner waits, permission requests and decisions, file-change counts (a turn's totals when the event
carries them, now written by the host at a turn's end), subagent calls, the commits a turn added, the pull requests
a tool's result names and the counters `passthrough` (class = the provider's message name), `unknown_kind` (class =
the kind), `turn_error` (every error turn, class = `errorCode` or `unknown`), `provider_error` (the same minus the
owner's limits `max_turns`, `budget`, `max_budget_usd`, `max_structured_output_retries` and the host's `adapter`,
`adapter_exited`) and `turn_lost`.
Everything else is recorded by the area that sees it, through the `*metering.Recorder` that `cmd/flow` wires into
the sessions service (one per server):

| Record | Owner | When |
|---|---|---|
| `RecordWait` reason `check_queue` | metering follower, from `gate.started` `waitedMs` (flowd's load admission, `internal/gate`, via the host; not one with `landing`) | a held shell call leaves the queue |
| `RecordWait` `started_sessions` | sessions (`child.wait`) | a parent's `wait_for_sessions` ends |
| `RecordCounter` `credential_renewal_failure` | `cmd/flow`, for the GitHub App and credentials | a renewal failed |
| `RecordHelperCall` | helper-model tasks | every llmwire call |
| `RecordPullRequest` `opened` from a tool result's `pullRequest` (repo and number) | the follower | a `tool.finished` of a call that opened one; once per session, repo and number, a second is dropped without error |
| subagent calls: `metering_subagent_starts` (type and background from the `tool.started` fields) and `metering_subagents` (times, duration, status, background copied from the start) | the follower | a `tool.started` of kind `subagent`, and the `tool.finished` that closes it |
| `metering_commits` (the commits the turn added, ahead of the base ref) | the follower | `commits.added`, written by the host at a turn's end |
| `metering_turn_models` (one row per model that worked in the turn; the same model's entries summed into one) | the follower | a `turn.ended` with `models` |
| `metering_turn_work` (one row per entry of `turn.ended.work`) | the follower | a `turn.ended` with `work` |
| `metering_open_work` (one row per entry of `turn.work`; sessions only, not the Flow chat) | the follower | a `turn.work` of a running turn; the session's next `turn.ended` deletes its rows |
| `RecordLimit` (`metering_limits`) | the follower (`Observe`), from Claude's `rate_limit_event` passthrough and its `rate_limit_warning` / `rate_limited` notices | a limit window changed |
| `RecordCounter` `flow_restart` | `cmd/flow` | every server start |

Rules: an area that needs a new endpoint, event kind, column or dependency asks the coordinator; it never edits the
shared file itself. An API area writes its handlers in its own package and is wired in `cmd/flow`. Tests live next to
the code they cover; fakes for other areas' interfaces: `flowdfake`, `sandboxfake`, or the area's own test doubles.

## Build order

**Walking skeleton (coordinator, sequential):**
1. `cmd/flow` wires `store.Open`, a dev-mode `Guard`, `flowdfake` with `Replay(contract/fixtures/demo.jsonl)` as
   the flowd of a fixed demo session.
2. `internal/timeline`: `streamSessionEvents` (SSE by seq, `Last-Event-ID`) and `sendMessage` over `flowdproto.API`.
3. `ui/src/timeline`: one view rendering a session's stream with the generated types.
4. `eventlog` + `flowd host` + the sidecar replaying a recorded SDK stream (no SDK call), then flowd for real over
   `flowdclient`, with `sandboxfake` or a real Incus behind the `incus` build tag.

**Parallel packages after the skeleton** (→ = needs):

| Package | Needs |
|---|---|
| auth | — |
| profile; GitHub App and credentials | auth |
| projects; sandboxes and Incus | — (fakes) |
| flowd runtime (eventlog, units, client, MCP, terminals) | skeleton step 4 |
| flowd Claude adapter host; sidecar | eventlog |
| flowd OpenCode adapter | host |
| sessions (+ child rules) | projects, sandboxes interfaces |
| timeline API; review; terminal backend; preview | flowdproto (fake until flowd runtime lands) |
| helper-model tasks | — |
| mcpservers | GitHub App and credentials (Sealer, the push), projects, egress (rules); sessions and both adapters to deliver |
| UI shell/sidebar, timeline, composer, panel, terminal, pages, API client | API client first (types exist), rest in parallel against `flowdfake` demo |

Integration order: flowd runtime + host + sidecar → sessions → timeline on real flowd → OpenCode → previews.
