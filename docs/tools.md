# Tools

What Flow gives an agent to call, and the chat that answers through the same server.

## Flow tool server

- **Decision.** One MCP stdio server, `flowd mcp` (`internal/mcp`: newline-delimited JSON-RPC on stdin/stdout, a
  tool table), configured identically for every session of a provider, orchestrators aside (stable tool list: eight
  tools, plus `propose_plan` under OpenCode only and `end_session`, 109 B of text, in orchestrator sessions only, or
  `report_run`, 88 B, in sessions a schedule or a signal started only, and `deploy` with `deploy_status` while a deploy
  server is registered; no session is offered both `end_session` and `report_run`, so 12 is the ceiling, held
  per reachable combination, `mcp/budget_test.go`). A parameter with a fixed set of values carries it as an `enum` in
  the schema (`role`, `kind`, `mode`, the chat tools' `range`, `source`, `action`), not in its text. Why stdio: it survives flowd restarts
  (a tool that needs flowd reconnects to `flowd.sock` per call) and needs no port. Rejected: an HTTP MCP endpoint in
  flowd (a flowd restart breaks the MCP session). The house `toolkit/mcpserver` is not used: it serves HTTP only,
  with a short tool timeout; the stdio subset is served in-house. A `tools/call` runs in its own goroutine, so a call
  that waits (`wait_for_sessions`) holds back no other request. `notifications/cancelled` cancels the call it names
  and the end of stdin cancels every running one: a canceled call closes its `flowd.sock` connection at once (flowd
  drops the request) and writes no result. `create_session`, `end_session`, `deploy` and `deploy_status` wait up to
  360 s (flowd's 300 s hold plus the way), the other non-waiting tools 150 s, a chat's tools
  35 s (flowd's 30 s hold plus the way).
- **Caller.** Each adapter puts `BACKEND_SESSION_ID` (the Flow session), `BACKEND_PROJECT_ID` (its project,
  `SessionSpec.projectId`) and `BACKEND_MCP_TOKEN` (the session's token, when the host has one) into the server's own
  process environment (Claude: the start spec's `env`; OpenCode: the registration's `environment`), never the
  session's; `flowd mcp` reads these three once at start, and `BACKEND_MCP_PLAN`, set for OpenCode sessions only, which
  offers `propose_plan`, `BACKEND_MCP_LEAD`, set for orchestrator sessions only, which offers `end_session`,
  `BACKEND_MCP_DEPLOY`, set by both adapters while a deploy server is registered (`SessionSpec.deploy`, never for a
  started session), which offers
  `deploy` and `deploy_status` (below), `BACKEND_MCP_REPORT`, set by both adapters for a session a schedule or a signal started
  (`SessionSpec.scheduleRun`), which offers `report_run` unless `BACKEND_MCP_LEAD` is set too, and
  `BACKEND_MCP_CHILD`, set by both adapters for a started session (`SessionSpec.parentId`), which leaves out what Flow
  refuses it: `create_session`, `wait_for_sessions`, `end_session`, `report_run`, `deploy` and `deploy_status`, and
  `BACKEND_MCP_CHAT`, set for the Flow chat only (`SessionSpec.chat`), which makes the server serve the ten
  chat tools alone — `flow_status`, `system_load`, `usage_costs`, `list_activity`, `search_history`, `sandbox_log`,
  `schedules`, `flaky_tests`, `egress`, which read, and `propose_action` (see Flow chat) — and none of the others
  whatever else is set, so one server's count stays under the ceiling on its own. Under OpenCode a subagent's call
  reaches its parent's process, so they name the parent session.
- **`list_projects`**: returns the projects of `/run/flow/projects.json` (see credentials.md), read fresh on
  every call, with `current` set on exactly the project `BACKEND_PROJECT_ID` names (none without it), whatever the
  file marks; no socket, no token, no decision by Flow. Before the first push it answers an error saying the list
  is not delivered yet; a file that does not parse is an error too. Every session sees the names and repositories of all projects (owner decision). Work in another project's
  repositories goes through `gh`/`git` with the session's own credentials; the tool reaches no other
  session (reading those is `list_sessions` and `get_status`, "Child-session tools" below).
- **`request_secret`** (`name`, a `layout.ValidName`; `purpose`, one sentence for the owner): the tool asks nobody.
  The agent's permission step asks the owner (kind `secret`). Flow has flowd stage the typed value for the request
  (white space around it dropped, a multi-line value ending in one newline),
  then sends the reply; the host moves the value to `layout.SecretFile` before the agent hears the allow, then reads
  it once there to mask it in the session's events (session secrets, see credentials.md). The browser's reply route grants no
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
  (`docs/events.md`, Plan mode).
- **`report_run`** (`outcome`: `changed` or `nothing`; `summary`, one sentence): how the agent of a session a
  schedule started or a signal started tells its run's result (lifecycles.md, Schedules and Signals).
  Relayed as control request `run.report`
  (see transport.md). Flow stores it on the session's target (the one on the session's row, `schedule_target_id` or
  `signal_target_id`) while that is
  open, a later call replacing an earlier one: `running`, or still `pending` for an agent that reports before its
  create has answered, where the start leaves the report in place. It refuses it for a session neither a schedule
  nor a signal started
  (`forbidden`) and once the run is over (`conflict`); an archived
  caller's is taken, its run may still be open. The tool's text does not say when to call it: that rides the first
  message's suffix, so the tool list and the system prompt note stay as budgeted. Sidecar: the call is allowed
  without asking the owner, in every mode; a report that asked first would wait for nobody, and it changes only what
  Flow shows of the run.
- **`deploy`** (`server`, `project`, `service`, all required; `version` to expect) starts a deploy and follows its
  run; **`deploy_status`** reads: without arguments the project's targets with version and last run, with `server` and
  `id` one run. Flow asks the server's agent; its token stays in the server, never in a sandbox. Both relay the control
  request `deploy`: an `id` is a status query, a `project` or `service` a start, neither the list of targets. The tool
  `deploy` refuses anything but a full target before it reaches Flow, so a mistaken question starts nothing. A tool
  server of an older release, whose `deploy` takes all three forms, sends the same request.
  Why two tools: Claude Code's auto-mode classifier refused the list of targets as destructive while it was a `deploy`
  call without arguments (15 of 106 calls, measured). `deploy_status` carries `readOnlyHint`, and a sidecar PreToolUse
  hook (`leadOnlyHook`) allows the main thread's call in every mode without asking the owner. The hook's allow
  overrides the classifier for an MCP tool too (measured on Claude Code 2.1.354 with an `autoMode.hard_deny` rule for
  every deploy: 5 of 5 calls ran with the hook, 0 of 5 without). Subagents get neither tool:
  the ones Flow defines through `disallowedTools` (or no tools at all), any other's call (Claude Code's own
  `general-purpose`, say) is denied by the same hook, and in `canUseTool` too (`LEAD_ONLY`, `end_session` included).
  Why the hook: `canUseTool` never hears of a call the auto-mode classifier decides, so a deploy it let through would
  run. The main thread's `end_session` the hook leaves undecided, and its `deploy` but for one case: in `auto`, a
  `deploy` whose `version` is a release this session made itself is allowed. The hook asks the session host
  (`deploy_check`, docs/course.md); no answer, no `version`, another version, image or mode: undecided, the classifier or
  the owner decides as before. Why: the classifier refused the deploy after a release the owner had asked for, and an
  unattended run has nobody to clear it (0.1.310 deployed 5 h late, 0.1.350 never). Given up: its say on that deploy,
  so an owner's "release, but do not deploy" is held by the agent alone. A run still going answers with how to
  read it, naming `deploy_status` and `deploy` with `server` and `id`: a session whose host started on an older
  release has only the latter.
  A lost answer: Flow deploying itself restarts flowd under the call (41 of 44 self-deploys, measured). When the
  connection to flowd stood, `deploy` answers with `(flowd_unreachable)`: the run may still go on, do not repeat it,
  wait 45 s and read it with `deploy_status`. When flowd could not be reached at all, it answers that nothing was
  started, without that marker: the course takes only the marker for a lost start (docs/events.md).
- **`preview`** (`port` 1-65535 and/or `paths`, absolute or relative to the session's `cwd`, else `dir`): the owner
  cannot reach the sandbox's loopback, so an agent that says "open localhost:5173" hands out a dead link. The tool
  answers one line per item, `<port>: <origin>` and `<path>: <port-0 origin>/<worktree dir name>/<path in it>`, for a
  path beside the worktrees `<path>: <port-0 origin>/<path in the session directory>`, for the session directory itself
  `<port-0 origin>/index.html` (segments escaped), the origin built as `preview.URL` builds it (`preview-<short>-<port>.<domain>`, `:<port>` in dev
  mode). Read-only (`readOnlyHint`), no channel to Flow: it reads `/run/flow/preview.json` and
  the session's spec (`layout.SessionSpecFile`, for `cwd`/`dir` and the worktrees; with `workIn` the directory it works in and `shared`) fresh on every call, and only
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
  `log`, `asOf`, `items`, `errors`, the tails of the rings in previews.md) fresh on every call and needs no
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
  sessions a signal starts and in no other, whatever project they belong to (lifecycles.md, Signals). The project
  cards do not offer that server, unless it is already active there, where it can be switched off; the API does not
  refuse its activation. The implementer's list fails closed: read before its session is created, an empty answer read again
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
  headers of the servers the spec names into the session's env file (tmpfs, root 0600, see credentials.md) as
  `BACKEND_MCP_HEADERS`; the host puts them into the agent's start and adds the value of every sensitive header (and
  the token after an auth scheme, `Bearer <token>`) to the values it masks in events, `mcp.status` included; a plain
  header's value (`X-Toolsets: repos`) is no secret, masking it would blank that word in every tool output.
  Claude: an http entry in the start spec's `mcpServers`, delivered with `initialize` over stdin, off the command
  line (see processes.md). OpenCode: `PUT /api/experimental/mcp/<name>?location[directory]=…` with `{type: "remote", url,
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
  the sandbox, as for the session secrets (see credentials.md), only the sandbox is the boundary.
- **Egress.** Saving a server (add, or a URL to a new host:port) first stores a global allow rule for host:port
  (443 and 80 are one rule), egress on or off, so switching egress on later needs no follow-up; a failed rule stores
  nothing. A rule a project or session asked for before is taken over as global (a project's delete would take it
  otherwise), a deny there turned into the allow and logged. Another deny that covers host:port (a glob such as
  `*.corp.example`) refuses the save (`url_egress`, nothing stored): every deny wins over every allow, so the allow
  would never hold; the owner removes or narrows that deny first. Global, because an agent's MCP client that ignores
  `HTTPS_PROXY` leaves through Way 2 (DNS + nftables → `CONNECT`), which knows no origin (network.md, Sandbox egress).
  The rule stays after a delete or URL change (it may serve something else); the egress view shows it, the owner
  removes it there. localhost and IP literals get none: they never pass the proxy (`NO_PROXY`).
- **Same name as a manual entry** (`claude mcp add`, `.mcp.json`, `opencode.json`): the start spec wins, and the
  headers go only to the central URL. Claude: measured, see `mcpServersDelivery` in processes.md. OpenCode: the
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
  `end_session` (orchestrator sessions only, "Ending" below) and `wait_for_sessions` (600 s in all, no parameter for it; a `child.wait` without a timeout gets the same from Flow; `MCP_TOOL_TIMEOUT` defaults to about 28 hours, so the cap is
  Flow's; a timeout is a normal answer, the sessions go on, and one still working or queued is answered without its open turn's text).
  When its connection to flowd breaks (a refusal is an answer, a cancel ends the call), `wait_for_sessions` asks again
  after 1 s with the time that is left. It gives up once flowd was unreachable for 120 s in a row (a connection that
  held 10 s or more restarts that count) or the 600 s are over. Asking again loses nothing: the wait reads each
  session's state fresh. Every request of one call carries the same random `wait` id: Flow drops the call's older
  `child.wait` when a newer one comes (as flowd's `dropped` does: unanswered, nothing marked reported), since a flowd
  restart forgets the drop and the old wait would hold the sessions' reports to its timeout. An older request sent
  again never displaces a newer one (by its creation time). Flow counts a wait's timeout from the request's creation in
  flowd, as flowd's 630 s hold does, so one sent again after a Flow restart is still answered in time. No other tool
  repeats itself: a second create, send or deploy would act twice when only the answer got lost. When a review
  session is still working after the wait, the answer points to the plan check rule and names no tool: spec
  and signal sessions have no `end_session`. A started session whose row reads done or failed is not
  ready while its host is ahead of the row: a command to it is under way, or its unit is activating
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
  branch, PR title, project or repository contains it. With `scope` `archived` it is the search over archived sessions
  (`internal/archivesearch`; deploy.md, "Embedding model"): the 8 of the caller's own project closest in meaning to
  `query` (required there), best first, a line each with archive date, title, branch, id, thread file and recap. The
  thread file may be missing: a session from before `.history`, or one without a log when it was dropped, has none. No
  threshold, so a weak match is listed too; the last line counts the sessions not searchable yet. Search off or the
  provider unreachable: a sentence that sends to `.history/INDEX.md`, no error. Why a scope and not a tool of its own:
  a tool's text costs every session that loads it. `get_status` takes any id, an archived session's too. A review
  session's line says so (`review=<role>`). With `scope` `all` and in `get_status`, a started session's line carries
  `started_by=<id>` (it takes no message from a session that did not start it; the id names whom to write instead) and
  a session with a branch `branch=<name>`; the list of the caller's own sessions carries neither. A spec session's
  `get_status` adds a `build:` line with the build its plan went to (a revision sent: the build it revises): the spec
  reads `done` once approved, the work goes on in the build (once read as "spec waits for the owner" while its build
  had merged and released).
- **Caller identity.** flowd writes `BACKEND_MCP_TOKEN` (random per host start) into the host unit's environment file;
  the host puts it only into the MCP server's `env`, not the agent's; `flowd mcp` sends it with each call; flowd
  compares it with the one in the session's environment file (no table in memory, so a restarted flowd still knows
  it) and raises a control request for that session. Spoofable inside the sandbox (see transport.md), so it is a convenience,
  not a boundary.
- **Rules, enforced by Flow** on every control request. Reading: the caller exists and is not archived; a started
  session may read. Messaging a session the caller did not start (any project; a started session may, its own parent
  included): only in a turn the owner's own message started (so no reply, report, schedule or other session's message
  goes on to message a third; the first turn of a session a schedule or signal started, the turn of the message the
  session was created with, is none, while a later owner message in that session starts one; the caller's log decides,
  as its row may lag behind it, and an unreadable log refuses; messages to its own started sessions are not affected,
  unless one runs in a mode above the caller's, which was switched to plan since: the caller's log decides its mode too,
  and a request sent again whose message the target holds is answered as sent),
  never a session another one started (its turn's end would also wake its parent: that one takes messages), at most `BACKEND_MAX_PEER_MESSAGES` (default 5, 1
  to 50) per turn, whatever the two modes (a spec session, capped at plan, can ask a build in auto; the target's agent
  reads that the message is not the owner's), never one working in another's worktrees (its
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
  call, and that mode is stored as `mode_cap`; later mode changes above the cap are `mode_above_cap`. Provider, model, effort and `ClaudeAuth`
  come from the caller, the tool has no parameter for them; so do the repositories unless the call names them (by id,
  `owner/name` or bare name, in the caller's project). A session started by an orchestrator
  always has session role `standard` and runs on its composition's implementer (`implementer()`, read from the composition's
  table). Exception: `role` on `create_session` (only
  `plan-reviewer`), refused unless an orchestrator, a spec session or a signal session calls ("Review sessions"), and with it
  `repos`. Such a create starts a round: one review session per OpenCode model whose key is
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
  processes run as the same uid and can read each other's environment and files (see transport.md), the project rule, the
  mode cap, the own-sessions-only rule of waiting and the rules of messaging guard against mistakes, not against a deliberately hostile agent; the
  hard boundary is the sandbox.
- **Handoff.** `create_session` with `kind` (`spec` or `build`) starts the owner's own session of that kind: no parent,
  no report, no child limit, its own sidebar row and worktrees, not capped by the caller's mode; only in a turn the
  owner's own message started (a handed-over session's first turn is not one). One exception: the agent of a
  schedule's open run may start a `spec` in any of its turns, within the schedules' limits (lifecycles.md, *Spec*;
  `ReserveScheduleSpec`), its brief headed by a Flow note that the owner has not seen it and that it may repeat outside
  text; never a `build`, and never a signal's session. Flow picks what the New session form
  would: the caller's repositories when none are named; provider, Claude credential and mode from the agent catalog's
  availability and stored keys. A spec runs in plan with its cap on Fable, or Opus from 90 % of Fable's week
  (`seven_day_overage_included`: rejected or at least 0.9 used; no report or an unreadable one is Fable); when
  Claude's default credential is `api_key`, the stored defaults restricted to models that write a spec (project, then
  owner, then the catalog's default or first eligible model). A build runs in the catalog's default mode (plan) on the
  project's default model, then the owner's, then the catalog's (the first available provider's default), skipping a
  composition and any model no available provider offers. The same selection picks for a session started from a chat
  proposal ("Flow chat"). `role` and `mode` are refused with
  `kind`, and so are an unknown kind, a blank title or a blank prompt; a turn the owner's own message did not start (a
  handed-over session's first turn included) is `forbidden`, and a started session cannot hand over at all. The request
  id is the idempotency key: a repeat answers
  the same parentless session of the caller's project, also after the turn ended, or `invalid_request` when it is
  taken. The source session's log gets a `child.started` card carrying `kind`; the new session's first message has
  origin `handoff`, `fromSession` the source session, and the Flow note that the brief below is that session's
  agent's. A refusal is an API error code and one sentence, as the other child-session rules. The sidecar lets the main
  thread's handoff call through without asking the owner wherever Claude Code asks it (measured: plan mode; in auto
  its classifier decides): the owner's own turn is the go (owner decision: no click for a session the owner just asked
  for). A subagent's call is asked.
- **Implementer sessions.** What an orchestrator of `orchestrated-opencode` or `orchestrated-mimo` starts without
  `role`. The start is refused (`provider_unavailable`, naming the provider) before any row when the key of the
  composition's implementer model is not stored. `repos`
  is refused, and so are mode `plan` and, while the orchestrator is in plan, every start and message, the owner's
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
  worktree and for what publishes or merges (`flowd land`, `gh pr`, `gh release`, `gh workflow run`; `gh pr` and
  `gh release` whole, so `gh pr view` too), in every mode and for its subagents. The rules stop slips and are no
  boundary: measured, a command behind
  a variable, another command, a path or a git option other than `-C`, `-c` and `--no-pager` (`A=1 git commit`,
  `sh -c`, `/usr/bin/git`, `git --git-dir=x`) passes; so do `gh api` and gh's aliases.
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
  until the orchestrator's archive, which takes every started session along (see lifecycles.md, Session). That archive of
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
  A spec session (processes.md, Session kind) starts a round too, its only kind of child: a create without `role` is refused
  (`invalid_request`). Its sessions run on `specReviewers` (every OpenCode model with a stored key), refused
  `provider_unavailable` before any row when none can run. One round at a time, kept warm: while any of its sessions
  has not ended, finished or not, a further create with `role` is `too_many_sessions`, naming every open one and
  telling the agent to `send_message` to each. A later `send_message` ("Check again", one to each session of the
  round, side by side) starts each one's next turn with the version it read and its objections still in its context.
  A spec session has no `end_session`: at the owner's approval (`plan.resolved` approved, mirrored) Flow ends every
  session of the round as `childEnd` would,
  mid-turn too, beside the mirror (`endSpecReview`); a failure is tried again until a new plan is proposed. One Flow stopped before is ended by the loop above after its
  next start: every session of an approved spec's round that was started before the approval, while the sandbox is warm. The owner's model change (Opus → Sonnet) leaves them warm: the reviewers do not follow the writer's model.
  A signal session (lifecycles.md, Signals) starts a round the same way, but never keeps one warm: it has no `end_session`
  either, and a reviewer that hangs would hold every round after it, so its next create with `role` ends an open
  round's sessions as the approval does and starts the new one. Its create without `role` is an ordinary child and
  checks nothing of a round. A waiting one is still ended by the loop above. The sidecar's unasked calls hold for it (it has role
  text). The main thread's `send_message` is allowed unasked in every session and mode, whatever the target: Flow
  decides whom it may reach (the messaging rules above), and only after the click, which so decided nothing: two were
  approved in a spec session and both refused. A subagent's is asked where the mode asks.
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

## Flow chat

One chat, across all projects and about Flow itself: the owner asks a question, an agent answers. It is never a
session — no row in `sessions`, no project, no spec or build — and its agent changes nothing: an action the owner
asks for it proposes (`propose_action`), Flow stores the proposal, and only the owner's one click applies it.
Starting a spec or build session is such an action too: the agent never starts one, the chat has no
`create_session`. Its role says so: asked for a session it proposes one and never claims it runs; asked to change a
file it says it cannot. Why:
a model's error (a wrong id, a filter read too wide, a claim it acted) can never act unasked. Its rows are the
chats area's (`internal/chats`, tables `chats` and `chat_proposals`); `chats.updated` on the app stream says the
list changed (a create, an answer's end or failure, seen, an eviction, an applied proposal).

- Its agent runs in a flowd unit like a session's, on `SessionSpec.chat`: no project, no worktrees, no claim, no
  `.scratch`, no `.history` file. Its directory and working directory are `/srv/flow-work/chats/<id>`
  (`layout.ChatDir`). It reads every project — the checkouts and the archived sessions' threads in `.history`, found
  with `search_history` first, through their index `INDEX.md` when that is off or finds nothing fitting —
  and Flow's own docs, `layout.FlowDocs`, which flowd writes at every start from the docs embedded in it (the
  image build and `make build` copy `docs/*.md` in; a flowd from a plain `go build` carries none and leaves the
  sandbox's docs as they are). The conversations of sessions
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
  own hooks at the next start; the skill the role names is the image's (`layout.ImageSkills`), read
  whatever the setting sources.
- The `flow` tools answer what the chat is about: Flow itself. A call goes over `flowd.sock` with the token of the
  chat's env file, rides the control stream as one `chat.tool` and is decided in `internal/chattools` on the areas'
  read methods, each tool under its own 15 s. Two guards keep the set the chat's own: only a chat's start spec
  carries the switch, and Flow refuses `chat.tool` from every caller whose id is not a running chat. The answers are
  the areas' API values as compact JSON, `range` naming the window (`system_load`: the live values without it, `1h`,
  `24h` or `7d` with; `usage_costs`: `24h`, `7d` or `30d`, default `7d`); every list is capped before it is
  marshalled — the newest or most important entries kept, `omitted` beside it saying how many went — and a text past
  40 KiB sheds entries by halving the caps again, never by cutting bytes. `system_load` sheds no points: they are
  one continuous window, so neighbouring buckets are merged (means averaged, maxima kept) and `stepSeconds` doubles,
  the answer still covers the whole range (a full window is 42 to 47 KB). `usage_costs` sheds the limits' history
  first, then whole days, the newest kept (`daysOmitted`). Why 40: Claude Code stored a 54.6 KB answer
  in a file instead of showing it to the model (measured). The log's and the journal's lines and what the egress log and its asks quote come back with their
  secrets masked (redact). Like everything the chat reads, the answers go to Anthropic with the conversation. Why
  the shape: no tool changes anything (`propose_action` stores a proposal, nothing more) and none runs a model
  behind it (no API inference) but `search_history`, which embeds its query, so Opus stays the only model an answer
  comes from and a question costs reads only; and the version an answer names is the one this Flow runs, never the newest one there is.
- `search_history` is the search of `list_sessions`' `scope` `archived` ("Child-session tools") over all projects, or
  the one `project` names: the 8 best hits with project, session id, title, branch, archive date, recap (300 bytes)
  and, once its log is dropped, the `thread` file's pattern (an old session may have none, as there); `pending` counts what is not searchable yet. No query, the
  search off or its provider unreachable: a `note` that sends to each project's `INDEX.md`, no error.
- `propose_action` takes one `action` and its selection. Sessions (`archive`, `settle`, `unsettle`, `seen`, `pin`,
  `unpin`): `ids`, or a filter Flow resolves — `project`, `status`, `settled`, `settledDays` (on the Done shelf
  for more than n days, counted from `settled_at` whoever set the session aside), `idleDays` (last activity more than
  n days ago), both at most 36500 (a larger one would overflow the duration and match everything), all given must
  match — over the owner's sessions not archived, never one another session started (it goes with that one). `status`
  is the host's run status, `done` after every finished turn; what the owner calls done is the sidebar's Done shelf,
  the settled sessions, so `settled: true`. "Done for over n days" is `settledDays: n`; `idleDays` counts from the
  last activity. A session not on the shelf never matches `settledDays`, so with `settled: false` it matches nothing;
  one the idle rule set aside matches only `BACKEND_SESSION_SETTLE_DAYS` + n days after its last activity ("done and
  quiet for n days" stays `settled: true` + `idleDays: n`). A filter's `archive` leaves pinned sessions out (the pin
  is the owner's keep); ids may still name one. The filter exists because `list_activity` caps its list: "all done
  sessions" picked by id would lose the ones past the cap. A session's summary there carries `settledAt` while it is
  set aside. Schedules (`schedule_run`, `schedule_enable`, `schedule_disable`,
  `schedule_acknowledge`) and ideas (`idea_done`, `idea_reopen`) by `ids`; `idea_create` with `project` and
  `texts` (each 1 to 2000 characters after trimming), its items' ids their indexes (`"0"`, `"1"`, …);
  `session_create` starts a session (next bullet). Unknown
  ids, an empty selection ("nothing matches") and an unknown action are the agent's error text. Flow stores every
  item (`chat_proposals`, under the calling chat; never capped) last, after everything that can fail, so a stored
  proposal always comes with its answer, and answers
  `{proposalId, action, count, items: [{id, title, project}], itemsOmitted?, note}`, the items capped like the
  other lists, the note telling the agent nothing has been done. The UI shows the call as a card;
  `GET /api/chats/<id>/proposals/<pid>` reads it, `POST …/apply` with `{items: [ids]}` (a non-empty subset)
  applies it; a choice no subset of the items is conflict. Every action but `session_create` has one apply per
  proposal, claimed by one `UPDATE … WHERE applied_at IS NULL` before anything runs, so a
  double click runs once and the second is conflict. The items run one at a
  time on the areas' own operations — `ArchiveUnlessLoss` (never a drop: `work_would_be_lost` leaves that session to
  the owner's archive dialog), the sidebar flags, seen to the session's last event, a schedule's run now, enable,
  disable or acknowledge, an idea's create, done or reopen — and a failing item stops none of the rest: its result
  carries the API's error code. The results are written in one go after the last item and `chats.updated` follows;
  a results write that fails is logged and the apply still answers them (the items ran). `appliedAt` set with no
  results is an apply under way, one a restart cut off or one whose write failed.
- `propose_action` with `session_create` takes `project` (name or id), `kind` (`spec` or `build`), `title`, `prompt`
  and optional `repos` (id, `owner/name` or bare name, as `create_session`; none: every repository of the project).
  Every other selection argument is refused with it, and there is none for provider, credential, model, mode or
  role. An unknown project or kind, an unknown or ambiguous repository, a blank or unclean title and a blank or too
  long prompt are the agent's error text, nothing stored. The proposal is exactly one item, id `"0"`: the title as
  the session will have it, `projectId`, `kind`, `prompt`, `repoIds` (resolved when proposed). The tool's answer
  names id, title and project only: the prompt does not go back to the agent. The card shows project, kind, title,
  repositories and the whole prompt, nothing editable (owner decision): a correction is a new proposal.
- Applying a `session_create` (`{items: ["0"]}`) starts the owner's own session: no parent, no report, no
  `child.started` anywhere, its own sidebar row and worktrees. Provider, Claude credential, model and mode are picked
  by the same code as a handoff's (**Handoff** under "Flow tool server"). Its first message has origin `chat`, no
  `fromSession`, and is masked like another session's text; the agent gets it under the Flow note that the Flow
  chat's agent wrote the brief, that the owner started the session with a click on its proposal, and that the click
  approves no plan, merge or release. It is not the owner's message: its turn is no owner turn (no handoff from it)
  and it carries no go. The result is `{id: "0", ok: true, sessionId}` or `{id: "0", ok: false, code}` with the
  API's error code (`provider_unavailable`, `sandbox_unavailable`, `invalid_request` when the project or a
  repository went since the proposal, …); the card then links the session, or gives the reason and the button again.
  The apply may be repeated until its result is ok, then it is conflict; `applied_at` is the first click and excludes
  nothing here. Never two sessions rests on the first message's `clientId` alone, `chat-<proposalId>`, across a Flow
  restart too: the create is idempotent by it, so a repeat answers the same session, finishes a create cut off before
  its first message, and makes a failed one, which was taken back out, anew. One apply per proposal runs at a time (a
  lock in the process): a second waits, then answers conflict when the first started the session, or tries itself.
  Success is the create having returned the session; nothing after it (publish, the results write) turns it into a
  failure, and a results write that failed is caught up by the next click, which gets the same session.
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
  end already there is the answer's end and never a dead unit's. A sandbox proven stopped
  (`ErrNotWarm`, never `ErrMayRun`) ends the run too, without a look at the log, which cannot be read then; the next
  question starts the sandbox. Either way the chat fails unread and the next question
  clears it; a turn end that arrived before the run's own question is history — the host logs a crash's open turn
  lost at its next start, which is the next question's — and never closes a later answer. The question the run
  waits for is its row's `waiting_msg` (the question's message id, cleared once its `message.user` is on file), so
  a follower a restart starts waits for the same one. A server restart resumes each follower from `followed_seq`:
  nothing is metered twice and a turn end written while nobody followed is caught up. A resumed run whose question the
  log does not hold (the server ended between the unit's start and the send) fails at a unit check, and its unit stops.
- Five chats are kept: creating the sixth removes the oldest and cleans its sandbox up at once (stop with remove,
  then the log); its proposals go with its row (`ON DELETE CASCADE`); a cleanup the sandbox was down for keeps the
  removed row and is retried at the next create and at the server's start.
- A diagram is one SVG file the answer writes in its own directory (`![…](name.svg)`, the `diagram-design` skill).
  `GET /api/chats/<id>/files/<name>` serves it — the id is looked up first, as the stream's, so no session's and no
  removed chat's file goes out, and then a bare `.svg` name, nothing else — as `image/svg+xml` with
  `Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'`,
  `X-Content-Type-Options: nosniff` and `Content-Disposition: attachment`: the SVG is model output served from
  Flow's own origin, so it runs no script, follows no link and downloads instead of rendering.
