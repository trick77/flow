# Transport, event log and sandbox layout

What a session's log looks like, how Flow and flowd talk, and where things lie in the sandbox.

## Event log format

- **Decision.** JSON Lines, one `event.Event` per line, file `layout.EventLog` on the sandbox's work volume.
  `seq` from 1, gapless, assigned by the host; positions everywhere (flowd, Flow DB `last_seq`/`seen_seq`, SSE `id`,
  browser) are seqs, never byte offsets. No rotation, no compaction: logs are complete and readable from any
  position. Content events are masked before they are written: the host replaces known secrets and token-shaped
  strings with `[redacted]` (session secrets, see credentials.md), so a log holds what an agent printed minus those. Why: line
  framing is crash-friendly and greppable; seqs survive any re-encoding. Rejected: length-prefixed binary (not
  inspectable), SQLite per session (heavier to tail live, no gain for an append-only stream).
- **Crash safety.** One write per line at the end of the last complete line (no `O_APPEND`: a failed or short
  write is cut back to that offset, so no fragment glues the next line onto itself; if the cut fails too the writer
  closes); exclusive `flock` held by the one writer; on open the writer truncates a torn last line (no `\n`, or an
  unreadable last line) and continues from the last complete seq. An unreadable line with complete lines after it
  is refused (`eventlog.ErrCorrupt`, the host does not start) and nothing is cut: truncating would drop the valid
  events after it, skipping it would break the gapless seqs. `fsync` after each turn's
  `turn.ended` and at most every second while a turn runs; a crash may lose that last second, never corrupt
  earlier lines. The writer then gives the lost seqs out again, so a reader that had seen them holds events the log
  does not: `stream.caught_up` names the log's real last seq (0 without a log), and a session's tab whose own is
  higher drops what it has and reads the log anew. Not seen: a log that has grown past the tab's seq by the time it
  reconnects. A line is at most `event.MaxLine` (1 MiB): tool output is cut to 16 KiB (head and tail).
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

## Flow↔flowd transport

- **Decision.** HTTP/1.1 with JSON bodies, server-sent events for streams (`GET /v1/sessions/{id}/events`,
  `GET /v1/control`), WebSocket only for terminal bytes, a reverse proxy for preview ports. Flow always dials and
  listens for nothing from the sandbox (see network.md: it can reach Flow's container). Wire names:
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
  has some. Session ids that are no `layout.ValidName` are refused before they become paths. `?restart=true` (never
  with remove) is the stop before a restart on a replaced Claude credential: the session's secrets stay.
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
  under a random id and sends every unanswered one again to each new control stream. In Flow
  `internal/control` reads the stream and hands each request to the handler registered for its kind: the sessions
  area's for `child.*`, `run.report` and `deploy`, the chat's tools' (`internal/chattools`) for `chat.tool`; a kind
  without one is refused `not_implemented`. A sandbox that does not run is asked again ever more rarely, at once
  when it changes (`internal/sandboxwait`, the wait the followers and the browsers' streams share). Each request
  runs in its own goroutine (one run per id at a time) and Flow answers with `POST /v1/control/{id}`: the first reply wins, a later one is
  `not_pending`. A caller that leaves, a hold that runs out (120 s; 300 s for `child.create`, for `deploy` and for
  `child.end`, which waits for a create under way; 630 s for `child.wait`; 30 s for `chat.tool`; the caller gets
  `busy`) or flowd stopping drops the request; every open control stream gets an SSE
  event `dropped` (`{"id":…}`), and a new stream gets the last 256 drops again, so one dropped while no stream is
  open still reaches Flow. Flow then stops deciding it and sends no reply: a `child.wait` lets its holds go without
  marking anything reported, a `child.create` keeps a session it already began making (it reports as usual), a
  `child.end` finishes an end it already began. Waiting requests take slots of their own (64), apart from the credential
  helper's 32, so they never hold up a `get`. A Flow restart loses nothing while the caller still waits: the next
  stream carries the request again, and a `child.create` sent twice answers the session the first made. A flowd
  restart drops the open requests with their callers' connections: `wait_for_sessions` asks again by itself, any
  other tool call fails (see tools.md). The kinds: the child-session tools' (`child.*`, see tools.md), `run.report` (`{outcome, summary}`, the
  `report_run` tool of a schedule's session; answered with no data, the usual 120 s hold; one sent again after a Flow
  restart stores the same report again), `deploy` (`{server, project, service, version, id}`, the `deploy` and
  `deploy_status` tools: a target starts a deploy, `id` reads a run, nothing set lists the targets; answered with
  `{text}`, the tool's answer) and `chat.tool` (`{tool, args}`, one call of the Flow chat's tools,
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
  event. `flowd land` (course.md, "Landing") is light and teaches nothing, or one that waits for its turn would keep the
  others from running; it asks for its push itself (`admit` of a `git push` under its call's id). It learns that id with
  op `land` by its pull request and clone (flowd keeps the admitted calls that land one), which gives up the slot of
  what ran before it in that call (`git push && flowd land 7`), then tells its place with it, which
  reaches the host as a `gate.update` with `landing`; with `failed` when it merged nothing, which a pipe would hide. Claude (`sidecar/src/admit.ts`, socket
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
  no docker group: its Docker runs rootless, as itself (see network.md, Ports), so `/etc/flow/flowd.json` and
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
  convenience, not a boundary (see tools.md).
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
  never overwritten in place: running hosts and terminals keep their binary and bundle. The binary is moved into place
  only when the release has none or one with other content (`cmp`; an empty or short one, as a power loss may leave it,
  would else fail every start), by rename, so a running one goes on (Incus refuses to write onto a running executable:
  measured 500 "text file busy"). The release name is the version plus a hash of the flowd binary and the bundle (`Hello.release`): a
  rebuild reporting the same version (an unstamped `dev-<commit>-dirty`) is another release and is delivered,
  the same build after a Flow restart is not (the tar is packed byte-identically). Skipped when `Hello.release`
  matches; after a sandbox start Flow first waits for an already delivered flowd to answer instead of delivering
  again, and for about 10 s on a reconnect to a running sandbox whose recorded release is the current one (a loaded
  one answers late, and a flowd restart drops the open control requests of running turns). A sealed flowd token that no longer opens (a new `BACKEND_SEAL_KEY`) is made again and delivered.

## Sandbox layout

`layout` is the code; the rules:

| Where | What | Why |
|---|---|---|
| work volume `/srv/flow-work/work/<project-dir>/<repo>` | main checkouts | one per project and repository; source of worktrees only; survives a rebuild |
| work volume `/srv/flow-work/work/<project-dir>/.sessions/<name>/<repo>` | worktrees; agent cwd = the one worktree, or the session dir with several or none; an implementer session's `<name>` is empty, its cwd is its orchestrator's; `.scratch` beside the worktrees: files that belong in no repository | spec; processes.md, Agent working directory and Scratch directory; unpushed work survives a rebuild |
| work volume `/srv/flow-work/work/<project-dir>/.checks/flaky-tests.md` | the project's flaky tests (agent 0640 in agent 0750), written whole after each gate run | an agent told to fix them reads it there; a directory, since Claude Code reads one it is handed without asking (events.md); goes with the project directory |
| work volume `/srv/flow-work/chats/<id>` | a Flow chat's directory, its agent's cwd | a chat belongs to no project; tools.md, Flow chat |
| work volume `/srv/flow-work/flow-docs/` | Flow's own docs (root 0644 in root 0755), written by flowd at every start | the chat answers questions about Flow from them; tools.md, Flow chat |
| work volume `/srv/flow-work/sessions/<id>/events.jsonl` | logs | outside work trees: no git noise, survives worktree removal and a rebuild |
| work volume `/srv/flow-work/sessions/<id>/spec.json`, `/srv/flow-work/session-dirs/<project-dir>/<name>` | host spec; which session id owns a session directory | the log is served with no host running; no session adopts another's worktrees; a session resumes after a rebuild |
| work volume `/srv/flow-work/sessions/<id>/attachments/<att>`, `attachments/.pending/<att>` | a session's attachments, an image or a PDF (agent 0640 in agent 0750) | beside the log they belong to; kept on archive like it, removed with it (`DELETE /v1/sessions/{id}/log`) |
| work volume `/srv/flow-work/work/<project-dir>/.history/<yyyy-mm-dd>-<slug>-<id>.md` | an archived session's thread as text (agent 0640 in agent 0750), written by the log drop just before the log goes: head with title, project, branch, recap; then messages, the agent's texts, plans, questions and answers; no tool output, thinking or subagent text; over 1 MiB the middle is left out | provider-neutral, so Claude and OpenCode agents of the project read it alike (the flow note names it); the search (`list_sessions` with `scope` `archived`, the chat's `search_history`) finds a session, this file is what a hit is confirmed in; goes with the project directory |
| work volume `/srv/flow-work/work/<project-dir>/.history/INDEX.md` | the index of those threads (agent 0640): one line per thread file with file name, title, branch, recap, newest first; derived whole from the files' heads at every log drop, so sessions archived before it existed are listed and a retried drop leaves no second line | the fallback for "where did we solve X" when the search is off or finds nothing, and the way to exact terms (an error text, a file name), which a search by meaning misses: a hit is a session's line with its recap, while a grep of the threads over-hits on mentions; a small index can be read whole |
| root fs `/var/lib/flow/jobs/<id>.{log,json}` (root 0700) | setup scripts' logs and results | the result is the marker that a script ran; root's, so no planted link is followed |
| root fs `/var/lib/flow/janitor/docker.json` (root 0600 in root 0700) | per named Docker volume since when no container references it and the live session directory a referencing container belonged to; per network since when no container is attached | Docker keeps no last use of either; on the root filesystem like Docker's objects, so a rebuild loses both together |
| root fs `/var/lib/flow/opencode-drop/<id>` (root 0600 in root 0700) | an empty marker per archived OpenCode session `opencode serve` has not deleted yet | serve was down or refused: a later janitor pass retries from it; lifecycles.md, Janitor |
| root fs `/opt/flow/releases/<v>/`, `/etc/flow/` | flowd, sidecar, config, Claude settings layer | versioned, root-owned |
| home volume `/srv/flow-home/` | `claude/` (`CLAUDE_CONFIG_DIR`), `config/` + `data/` (XDG for OpenCode), `agent-config/` (config sync; beside it, during a clone only, `.agent-config.sync-clone` and the checkout it replaces, `.agent-config.sync-old`: leftovers go at the next sync), `diagram-design/` (that skill's style profiles, `~/.diagram-design` links here), `cache/{go-mod,go-build,golangci-lint,npm}` | one volume, kept apart from the root filesystem so it outlives a rebuild; the build and lint caches live there so a gate in a rebuilt sandbox starts warm (measured: a per-container GOCACHE left every new sandbox compiling ship, the project and the lint analysis cold), both are safe for concurrent use and Go trims unused build-cache entries itself |
| image `/opt/ms-playwright` | Playwright's browsers | the volume is not mounted when the image is built |
| image `/etc/claude-code/.claude/skills` | the skills every session has (`layout.ImageSkills`) | Claude Code's managed directory: a new image brings their latest state, no config sync involved; skills alone publish none |
| tmpfs `/run/flow/` | sockets, `credentials/` (gh hosts.yml, provider env), `session-env/<id>.env` (root 0700: each host unit's EnvironmentFile), `secrets/<id>/<name>` and `secrets/<id>/.pending/<key>` (agent 0600 in agent 0700 directories, root 0711 above: a session's secrets and the values staged for its open secret requests, see credentials.md), `projects.json` (the project list for `list_projects`), `preview.json` (root 0644: scheme, domain, port of preview addresses for `preview`; absent while previews are off, see tools.md), `preview-log/<id>.json` (root 0644 in root 0711: a session's preview request log for `preview`'s `requests`, see tools.md), `egress.json` and `egress-pool.json` (root 0600: the last egress setting Flow pushed, absent while off, and the fake address map; a flowd restart keeps both, see network.md, Sandbox egress) | gone at reboot, never on disk |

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
  decision in architecture.md, "Components").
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
