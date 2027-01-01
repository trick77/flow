# Projects, profile and notifications

What the owner changes on projects and the profile, and what tells the owner that a session needs them.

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
  works in a fork of an archived spec (a worker of an orchestrator fork, two hops, processes.md, Fork; decided in the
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
  harness bump, see transport.md, Work volume): it stops every session unit, deletes the instance (the row keeps its id and
  flowd token), and a background bring-up creates it from the base image, re-attaches the home and work volumes,
  delivers Flow's release (flowd, sidecar bundle), then runs every repository's `.flow/setup.sh` again (the job
  results were on the root filesystem). Checkouts, worktrees, logs and claims stay on the work volume; sessions
  resume as after a sandbox stop (architecture.md, "Failures"). Lost: running processes, the sandbox's Docker data (images,
  containers, volumes under `/home/flow/.local/share/docker`, on the root filesystem; compose stacks must be started again), anything else on the root
  filesystem. No session needs to be archived; the UI asks for confirmation because running turns end. Archived
  sessions' pending cleanups run at the bring-up as after any stop (`sessions.Service.Sweep`).
- **Sandbox API.** Sandbox state is global: `GET /api/sandbox` plus start, stop, rebuild, marking its self-rebuild
  notice seen, setup-log and journal below it, no longer `Project.sandbox`; per-project setup status stays on
  `Project`. The UI's sandbox controls sit
  in Settings, not in a project's row; the Projects and Settings headers carry its chip, the sidebar's foot a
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
  independent of the janitor) re-reads the image under the sandbox's lock and, the moment being good, makes the
  replacement `flow-sandbox-next` beside the running sandbox, without the lock (unpacking the image is about 30 s, half
  of a rebuild; the swap about 4 s), judges the moment anew, records the run and drops the instance as Rebuild does;
  the bring-up renames the replacement instead of creating an instance. It has no NIC until then (Incus refuses an
  address a second instance holds, stopped ones too). A moment gone meanwhile leaves it for a later pass (or a rebuild
  by hand, which takes it too); it is made again when the image moved on or Flow restarted (its create may have been cut
  off), and deleted by the first pass that finds the sandbox on the current image. One that cannot be made
  leaves the sandbox running on its old image, whatever the cause (also no room for two root filesystems: only a
  Rebuild by hand, which drops first, helps there); every later pass tries again. While the switch is off or the sandbox is not warm no pass cleans up. Good is: the owner's switch on (`sandboxAutoUpdate`, Settings, on by
  default), the sandbox warm (a stopped or failed one is never started or touched for it) and nothing working — no
  session, main or child, with a working turn or in the queue, no send on its way and no host start (a send may start the host for
  minutes while the row is still idle), no background task of a session active within the last 24 h, no timer or
  wakeup of an agent's own (a `/loop`; not known yet after Flow's start counts as one), no chat with an answer being
  produced, no schedule target pending or
  holding a slot. A turn a sandbox stop cut off (failed, its `turn_started_at` kept) runs nowhere and never blocks
  it. Nothing is stopped for it and there is no hard upper bound while something
  works: the passes skip and the image waits, for a `/loop` up to 30 days (owner decision; by hand it goes at any
  time). What the by-hand rebuild loses, this one loses too: an open approval
  expires (an open plan or question stays open for the owner's answer), and the owner's Bash runs, a background task
  nobody looked at for a day, dev servers and previews and the Docker data die with the instance. By hand the agent's
  timers and every background task die as well. A schedule's slot that comes due during one is not lost: its session's create waits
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
  and a new run (a change from another script increments the counter, so one put back to an earlier content runs
  again instead of answering its kept result); the old result stays as history. A failed checkout (repository gone, access revoked)
  marks the repository failed with its hash cleared, so its first working checkout runs the script. "Retry setup"
  (`POST /api/projects/{projectId}/setup/retry`, conflict when nothing failed) increments the counter of the failed
  repositories: a new job id, a new run, no rebuild needed. `Project.setup` (`state` the worst repository's,
  `repos[]`) follows each change through `project.updated`. Each bring-up asks flowd for every repository's current
  job: after a create or Rebuild the results are gone (they were on the root filesystem) and every script runs again
  under the same id; otherwise flowd only answers. A bring-up takes up to 6 projects in at once (one after another
  cost about 0.9 s a repository in waiting alone), each script with its share of one script's memory limit and at
  least 4 GiB (less memory: fewer at once), so together they stay within the sandbox's; a retry gets the full limit. Jobs of a project run in project order, one at a time, under the
  project's lock, never the sandbox's (a new project's clones and scripts never hold up the others): `PUT /v1/jobs/{id}`, then
  `GET /v1/jobs/{id}` every 100 ms for the first 3 s, then every 2 s (no call waits for the script, so the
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
  blocked until the script's hash changes or the owner retries. `getSetupLog` reads the jobs in project order, the
  ended ones first, then the first one still running (line numbers after a growing part would shift under a reader),
  without the sandbox's lock (a bring-up holds it): a header line per repository (`== owner/name (project): … ==`, a project's row keeps its own parts by it),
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
  session, so it sees the state of the last sync. The image brings skills of its own
  (`layout.ImageSkills`, latest at every build), which win over one of the same name here. Memory and skills are linked; settings are not synced. Trap: since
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
  keeps those of its first start (processes.md, Owner preferences). The standing instructions are one text of at most 4000 bytes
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
  owner, catalog default (Claude's is Opus), skipping a value no available provider offers. Never the model used last:
  one build on Fable must not move the next one there. A spec session
  begins on Fable instead, on Opus once the account's weekly Fable limit is used to 90 % or refuses (read each time the
  form shows; no report counts as room), whatever the stored defaults; a pick by hand stands over it. On an API key,
  which has no such limit, or without that model in the catalog the order above holds. A simple build from a Fable spec
  begins on Opus, any other on the spec's model; an orchestrated one on a composition by the order above, else the
  first available. Under the pickers of an orchestrated build a line names which model does what (`WhoDoes`).

## Notifications

Web Push to the owner's browsers (`internal/notify`, `internal/webpush`), one switch per kind on the profile:
- **needs you** (`notifyNeedsYou`): a session's status turns `approval` (a secret request says so), `question` or
  `plan`, or it turns `done` on a reply that asks the owner in plain text (`asksOwner`, course.md, "Course
  decisions"; the sidebar's rule: not while background tasks of its own run, nor for an approved spec); sent urgent.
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
(lifecycles.md, Schedules): the session's `done` or `failed` note is dropped while its target runs and, after,
while the session's status is still the one the target ended on, and one schedule note goes per target that ended
`changed`, `unreported` or `failed`, a flip from `nothing` to `changed` included; `nothing` sends one only when it
left something undone (lifecycles.md, *Left open*), a target whose session the owner archived or deleted while it was
open none. Title: the schedule's name and the project's; body: the reported sentence, "Left open: " before it when it
says so, else a fixed one (no report, or the failure with its error code). It opens the session and shares its tag, or
opens `/schedules/<id>` for a `nothing` and for a target that failed before it had a session. No kind of
its own: a failed target goes under `notifyTurnFailed`, any other under `notifyTurnDone`. It is sent when the
target ends, also by the reconcile after a restart, so it has no 2 minute rule. A session the owner takes further
after its run sends its own notes again.

A session a signal started is the same, its end told by the signal (lifecycles.md, Signals) instead: one note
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
is announced between queued turns. The decision model reads the reply meanwhile (p99 about 3 s): its yes makes the
note a `needs you` that quotes the reply's end, where the question stands; an answer after the 3 s changes nothing,
no second note follows. Flow may stop within the 3 s: after its start a session that rests on an unseen `done`
younger than 2 minutes once its log is followed again gets that note, held the same way, without the duration.
Nothing stored says whether it was told before the stop, so one that was comes twice (same tag, it replaces the
first). A row that cannot be read keeps a held note for the next try, 5 times. A repeated status,
a refused mirror, `Reconcile`'s repair at startup and a failed state that stays failed send nothing. The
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
tab's report that it left, else a look every 15 s) it is delivered if the session still waits with that status (or
rests on that reply) and is not archived, else forgotten. When Flow stops it is delivered under the same condition
at once, tab present or not: nothing stored would bring it back after the start (a stop waits 5 s for the
deliveries; a crash loses it). Other notes are dropped. The signing key (VAPID) is derived from
`BACKEND_SEAL_KEY`: a changed key orphans every
subscription (each is dropped at its next send), and dev mode without the variable has push off. An endpoint is
accepted only on the browser vendors' push hosts (Google, Mozilla, Apple, Microsoft). Every session shares the one
owner: notifications isolate nothing between sessions.
