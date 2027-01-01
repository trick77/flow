# Lifecycles

What happens to a sandbox, a session and an unattended run from start to end, and who decides it.

**Sandbox.** One instance, `flow-sandbox`. none → `setup` (Incus create from the base image, limits, home
and work volume, NIC on `flowbr0` with its configured address, start,
push flowd, `Hello`, `PUT /v1/env`, clone every project's repos not yet on the work volume, run each `.flow/setup.sh` as a flowd job, see
projects.md, Setup scripts) → `warm` → `stopping` → `stopped` (filesystem kept) → `setup` again on demand (no re-clone, an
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
count is the adapter's task table's; on OpenCode it includes a subagent's own background shell, which has no
stop of its own (`noStop`): a stop cancels the shells of a subagent it stops and leaves an idle subagent's. Bounded
at 24 h without activity, so a count never brought back to 0 pins no host for ever. The count dropping to 0 is
activity, so the session's own period starts again then.
The sandbox stays up; a sandbox that does not run is never started for the rule. The stop is the host's graceful
shutdown: a running turn ends `interrupted` (with its cost when the agent reports its end within 3 s), an open approval `expired` (a later answer is refused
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
A host on a Claude credential the owner replaced since (credentials.md) is stopped by the next message or the next
report of a started session, which then
starts it on the new one with resume; without that, each message would push the idle stop out and keep a session at
the old account's limit. An open turn keeps the host, and so do scheduled work, background tasks and bash-mode runs,
except when the provider refused that credential (limit, sign-in, billing) and has not answered since
(`credentialFailed`): then they go with it. The session's secrets stay. An interrupt, a reply or a setting does not
restart the host.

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
(`orphan instance`), whatever the interval; it never deletes one, since a dev and a production Flow may
share the project. Everything is best effort and logged. `/tmp` and `/var/tmp` are not the janitor's: the image
has systemd-tmpfiles age them (files untouched for 7 and 14 days, `/etc/tmpfiles.d/tmp.conf`).

**Server log.** Flow keeps its own log (`internal/logstore`). `http_request` lines are written for every host but
preview hosts (see previews.md). stderr carries one ECS Logging JSON object per line (ship's `kit/logging`;
`service.name` `flow`, `flow-egress-gate`, in the sandbox `flowd`; attrs without an ECS field under `labels`), redacted
the same way; the table keeps Flow's own names. A tee on the slog handler queues every record from info up (`http_request` only from warn, or every request would push the rest
out) for the `log_records` table, redacted (`internal/redact`, `String`: what `kit/logging` masks on
stderr, then its own forms; together bearer tokens, Basic credentials (in an `Authorization` header, elsewhere only
when they decode to text with a colon, so "basic authentication" stays), `X-Api-Key` values, URL userinfo
(`user:password` in any scheme, without a colon only in http(s): `ssh://git@host` stays), JWTs,
`ghp_`/`gho_`/`ghu_`/`ghs_`/`ghr_`/`github_pat_`/`sk-ant-` tokens, `sk-` + 20 or more characters, Flow's API and signal
tokens only in their exact shape `flow_` or `flowsig_` + 52 base32 characters, so `__Host-flow_session`
stays; a token right behind a JSON escape (`\n`) too), attrs flattened (`a.b`) and capped at 4 KiB per value. Each record has an `area`, the part of the server that
logged it (`credentials`, `helper`, `configsync`, `github`, `sandboxes`, `sessions`, `auth`, `janitor`, default
`server`; a record's own `area` beats its logger's); top-level `project`, `sandbox` and `session` attrs fill columns
of their own. The janitor
tags each pass's records with a `run_id` (`start` after a bring-up). One writer inserts in batches (every second or
256 records) and prunes at start and hourly: 14 days, at most 50 000 rows. The queue holds 4096 records and never
blocks a caller: past it records are dropped, counted, and reported as one `log records dropped` record. Records
logged before the database opens wait in the queue; without `BACKEND_INCUS_URL` there is no database and no writer.
The writer's own failures go to stderr only, never through the tee. The `logs` area serves them: `GET /api/logs` pages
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
(`cleanup_pending` 0) and the final recap pass is closed (`recap_closed` 1), nothing else. A child
needs one thing more: the owner reads it from its parent (a plan check, an implementer's turn) long after
`end_session`, so its log goes only once its own final pass closed (or recaps are off, below) and its parent's `log_dropped` is set; the parent's archive takes its children along, the next sweep drops their logs. Done or `not_found` sets
the row's `log_dropped`. An archive made with recaps off (no helper model) closes its pass itself, so its log is due
at once and a later switch to recaps finds nothing open; a row an earlier run left open keeps its log until a recap
pass closes it, also while recaps are off: one start without the helper model must not delete logs a final pass still
needs. Not so a child's: while recaps are off its open pass does not hold its log, which goes once the parent's went, and
the drop closes the pass, so a later switch to recaps finds no pass open on a log that is gone. Three callers, each re-reading that rule: the archive itself (after the follower ended), the close of the final
recap pass, and `sessions.Service.Sweep` after its cleanups (every bring-up and every `SweepEvery` while warm), which
retries what failed and catches rows archived before the column existed. Beside that rule: a create that failed and is
undone drops its log at once, after its remove in the sandbox worked and its row is gone; one try, a failure only logs,
as no row is left for a sweep to find it by. A sweep drops at most 50 logs, longest
archived first (the next one takes the rest), and stops at the first failure that is not `cleanup_incomplete` (flowd
away, no route, a removal error) with one warning; the rows stay due. `cleanup_incomplete` sets `cleanup_pending`
again, so the next sweep retries the cleanup and then the log. But for that child, never before the final pass closed: that pass closes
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
A host whose log takes no event (a full work volume) ends by itself at once, its open turn without an end in the log
(events.md, "Envelope, ids, ordering"): the next start logs that turn `lost`. A message logged without its turn is
run by the next start that drains the queue, or on its sender's retry, never logged twice. flowd refuses
a start with less than 16 MiB free on the work volume, the API's `work_volume_full`.

**Create cut off.** A create with a first message is idempotent by the message's clientId. Its row says
`create_pending` from the insert until the message went out (or the mirror saw it, or another of the owner's, or
the owner ran a shell command in the session); a message the create holds back for its attachments is the browser's to
send, so that row says it only until the host runs. A create that fails is taken back out, sandbox first, then the row.
The row goes only once the sandbox let go of the session: while flowd cannot be asked (the sandbox stopped included) or
its remove fails, the host may be working on the message and the directory stays claimed, so the row stays, listed, its
create pending; a create without a message has no clientId to repeat, its row is archived with its cleanup pending.
A create that failed before flowd was asked for the session (the bring-up, a setup script) left nothing there: its row
goes at once. One left so or cut off in between (Flow
ended) is finished by the same create again: host start, then the message, which the host takes only once by its id. A
retry that fails leaves the session while its log is ahead of the row or flowd cannot be asked, as the message may be
out. That holds for the owner's, a schedule's and a signal's create, `create_session`, a handoff and each session of a
review round. A row nobody retried for 15 min is taken out like a failed create's, looked at every minute, only while
the sandbox is warm (flowd is asked whether the log holds more than Flow has read), never when the session was used since or its schedule or signal target is still
`pending`: that target's next start is the retry.

**What an archive ends.** The session's host unit with everything in it (the agent and every process it started);
every terminal of the session; for OpenCode, after the session is dropped on serve, the processes in
`flow-opencode.service` whose working directory lies in the session directory; Docker containers whose compose
`working_dir` label or a bind mount lies in the session directory, removed by ID (on a rootless image a daemon that
is starting keeps the archive pending; one stopped or failed with nothing starting it counts as nothing to remove). Volumes and networks stay: they
hang on the compose project name, which two sessions of one repository share (see network.md, Ports). A worktree holding
root-owned files (a container's bind mount wrote them) is removed by flowd as root. Limits: a process or container
with no tie to the session directory (a `docker run` without a bind mount there, a process started elsewhere) is not
found. An idle stop ends only the host unit and the terminals: containers and OpenCode processes stay, since the
session may go on. A cleanup that fails after the host stopped leaves the session archived with its cleanup pending
(a warning in the log), retried at each sandbox start and every 10 minutes while it runs (`Sweep`, never starting
a stopped sandbox for it), one warning per session and failed try.

**Session flags.** The owner pins a session (`pinned`) or sets it aside (`settled_at`) through `PATCH
/api/sessions/{id}`: both touch only the row, never start a sandbox or move `last_activity_at`, and exclude each
other (setting one clears the other; both in one request is `invalid_request`). Set aside is not archived: host,
agent and worktrees stay as they are. Setting aside a session already set aside keeps its `settled_at` (the Done
shelf's age, which `propose_action`'s `settledDays` filters on); taking it back and setting it aside again stamps a
new one. A session that is working, queued or waiting for the
owner (approval, question, plan), or has a child not archived that is, is never set aside: `conflict` (field
`settled`), guarded in the UPDATE itself against a status mirrored meanwhile; a failed one may be. Neither is an approved spec
no build was started from (`specReady`), by the owner or by the server: it is open work, and one the owner drops is
archived. A child (a session another one started, also once that one is archived) belongs to its parent: pinning it, setting it aside or giving it
a title is `conflict` (that field), clearing a flag is not, and it is never marked unseen. The mirror clears `settled_at` on whatever needs the owner: a turn start, a status approval, question, plan
or failed, and an unseen mark the owner has not seen yet (`seen_seq` below the event's seq); a set-aside session
never hides one. Bringing a session back, pinning it, or a seen mark that
clears `unseen` stamps `unsettled_at`; `reopened_at` only the owner taking a set-aside one back. The server sets aside by itself, hourly, a session quiet for
`BACKEND_SESSION_SETTLE_DAYS` days (default 7, 0 off; `sessions.Service.RunSettle`) and announces it. It skips a
child, one that is pinned, unseen, working, queued or waiting for the owner, one whose `unsettled_at` falls within
those days, and a parent while a child of it, not archived, is not idle, done or failed. The sidebar sets aside too, with
an Undo: a session the owner leaves for another one, once it is merged, released and deployed as far as its course has
those steps, seen, and nothing of it waits, runs or is still on offer (`shipped`, `ui/src/sidebar/group.ts`). One the owner
took back (`reopened_at`) stays until it has worked again. Commits ahead of the base count against it only while not
pushed: a rebase merge leaves pushed ones there. A schedule's run that ends
`changed` sets its session aside at once and then marks it seen, and counts on Schedules until its page is opened,
unless the owner took it over or it left something open (`SettleIf`; see "Schedule worker"); a signal's run that ends `changed` sets its
session aside the same way, and while its project may not release and deploy the target counts on Signals until the
owner acknowledges it ("Signals"). The owner's build, once created from a spec,
sets the spec aside (`settleBuilt`, `SettleIf`) and then marks it seen, pinned or not: the settle clears the pin,
as frozen it is a line under its build with no action to unpin; a refusal (busy) or failure is logged and the build starts anyway. A
revision sent to its build is set aside so too (`settleSent`), the send kept on a refusal. Archived sessions are out of
the sidebar's list and come from `GET /api/sessions?archived=true`, each with its `archivedAt`, children left out
(the UI adds `course=false`: it shows no archived session's course).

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
sandbox runs (a title starts nothing) and neither a turn nor a background task runs (a commit racing `git branch -m` could bring the old ref
back, an agent told the branch may push the old name, and a push in the background outlives its turn by the minutes its gate takes, unseen on origin until then; the end of the turn or the last task does it; accepted: a dev server left running keeps the old name, nothing says which task may push once no queued turn started within 3 s, a wait kept in memory only and dropped when a
sandbox stop cuts the turn off),
Flow asks flowd to rename `flow/<name>` to `flow/<slug of the title>` (or its first suffix no other session of the
project is on) (transport.md, Branch
rename) and stores the branches flowd answers on the worktree rows, on the session when all worktrees agree,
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
child is never due while live: its parent's recap covers the work. Archived it gets its final pass like any other
session: that recap is what the archive search finds it by. A closed final pass kicks that search's worker
(`internal/archivesearch`). Archiving opens one final pass (`recap_closed = 0`)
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
helper outage, a failed log read or a failed store stays at 6 h and never drops a stage. A log flowd does not know
moves the cursor without an entry. Rejected: a step before a sandbox stop or rebuild that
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
it to the last N turns; the totals stay the session's. The factory view shows what each run and each role
cost, so a measured turn (one with `work`) splits its cost over its main thread's calls (`own`) and its
subagents. The pots are the provider's reported cost per model, together never above the turn's; price-weighted tokens
only move the split within a pot. What a model's reported tokens weigh beyond the calls seen goes to the turn's forked
skills on that model, else to nobody (a lost turn's spend lands in the next reported one). A background subagent's part
stays unallocated too, so the shares can add up to less than the turn.
Older turns and OpenCode have no `own` and keep the estimate by reported tokens.
A running turn's cost so far is `open`: its `turn.work` entries (open work, `metering_open_work`) at list rate, an
estimate outside the totals; a model without a list rate has no cost there. Every turn end, a lost one too, deletes the
session's open work in the write that records the turn's own: the reported cost replaces the estimate, and a lost turn's
spend lands in the next reported one as before. A `turn.work` that arrives after its turn's end is dropped, so nothing
counts twice.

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
`report_run` before it finishes (see tools.md); the report (`changed` or `nothing`, one sentence, cut to 500 characters) is
kept on the target while it is open, the last of several. The decision model, when there is one, reads in that sentence
whether something of the run stayed undone (`left_open`; course.md, "Course decisions"). Not to be confused with the agent's own timers
(`schedule.updated` in the session log, `SessionSummary.scheduled`, "Session idle" above): those live in the agent
process, a schedule in Flow's database. Limits: 50 schedules, 1 to 100 projects each, a name of 80 characters (empty:
the prompt's first line, without the tabs, control and invisible characters a name is refused for, then the helper
model's, see "Schedule name" below), a prompt of 4000 that with the suffix still fits one log line, interval text of 200.

**Schedule worker.** One loop (`RunSchedules`), a pass at start, then every 30 s and at once after a run the owner
asked for; one pass at a time, a failing step is logged and tried by the next pass. The loop and the rules a signal's
run follows too (slots, when a run is over, its time limit, its outcome, archive and settle) are `internal/runs`';
schedules and signals each supply what differs. In order:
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
  over (a message of the owner's, a pin) stays as it is, `unreported` and `failed` stay in the main list, and so does a
  `changed` one that left something open without a spec session for it (*Left open*). A settle
  is tried once: one that fails leaves the session unseen in the main list, where the owner sees it; there is no retry.
- *Nothing.* A `nothing` target's session is archived (`ArchiveUnlessLossIf`), then marked seen: it shows in the run
  history only. One that is the owner's by then stays as it is, for good, its target `nothing`, by the rule and under
  the lock *Replace* has (an owner's turn under way would be cut off); timers not read since Flow started are read
  first there too, which counts as no try. The report is believed only as far as it can be checked, which is the
  session's local work: an archive check that reached the sandbox and found work proves it wrong, the target flips to `changed` and the owner
  is told. What left the sandbox (a push, a PR, an issue) no check sees; there the agent's word stands. An archive
  that cannot be decided (the sandbox stopped or not reachable) is tried once per pass, 5 times in all
  (`archive_tries`), then flips the same way: a session that cannot be put away follows the `changed` rule, set aside
  and marked seen, and counted on Schedules. Seen is written after the archive, not before.
  `archive_pending` ends with the archive, the flip or a session that stays: a session the owner brings back is not
  archived again.
- *Left open.* `nothing` says that nothing was changed, not that all is well: on 13. and 14.12.2026 the daily pin run
  reported it with a bump the proxy had blocked, and was archived unseen. A sentence read as leaving something undone
  puts "Left open" before the note; a `nothing` target is then told too (its session is archived all the same, the
  note opens the schedule) and counts (`unacknowledged`) until the page was opened, and a flip to `changed` tells
  nothing again. The reading runs beside the report and lands only while the target is open and the sentence is still
  the last one: the run's end never waits for the model, a late yes is dropped. Not a third outcome of `report_run`
  instead: the agent that calls a blocked bump `nothing` would have to judge itself, and tool text is budgeted.
  A `changed` session that left something open stays unseen in the main list, unless its run started a spec session
  for it: on 27.12.2026 a major update blocked by another package went to Done with the note alone, and the owner found
  it by chance. When a later run replaces that session still unseen, its target counts (`unacknowledged`) from then on.
- *Spec.* What stays open and needs a code change with a plan gets a spec session: the first message asks the run's
  agent for one (`create_session`, `kind` `spec`; tools.md, **Handoff**), which plans, waits under "Needs you" and builds
  nothing. The agent starts it, not Flow on *Left open*: it knows the cause and writes the brief, and a deploy blocked
  by a permission or a rebase that takes long is left open too, with nothing to plan. Three limits, checked and taken
  in one statement (`ReserveSpec`): one per target, `BACKEND_SCHEDULE_SPECS` per run over all its projects (default 2,
  0 to 10, 0 = off and the agent is told nothing), and none while an earlier spec session of the schedule in that
  project is neither built nor put away (archived, or on the Done shelf without an approved plan), so an owner who is
  away finds one per project, not one per day. Refused, the
  agent names the matter in its report and the next run may take it up. The matter is still open the day after: the
  first message names the last 10 spec sessions of the schedule in the project with their state (open, built,
  dismissed), and asks for none on a matter among them. That comparison is the agent's judgement, the limits are not.
  The target holds the create's request id (`spec_request`), which is the spec session's `client_id`, and its title,
  which outlives the session. The spec session is the owner's: the run does not wait for it, and neither *Nothing* nor
  *Replace* touches it.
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
  every event, and a session that never stops working would never be given up. After a start of Flow none is given up
  for 5 minutes (one that ended meanwhile still reads as working until its log is mirrored), nor while the agent's
  timers are unread, that for at most the limit counted from the start.
- *Run end.* A run ends once none of its targets is open. A run in which every target failed, manual ones too,
  counts one failure; any other run resets the count. At three in a row Flow disables the schedule
  (`disabled_reason` `failures`), as a statement of its own guarded by `enabled = 1`.
- *No projects.* A deleted project takes its `schedule_projects` row along; a schedule left with none is disabled
  (`no_projects`).
- *Prune.* Once a day (first with the first pass): finished runs older than 90 days or beyond a schedule's newest
  100 go with their targets; one that started a spec session stays the 90 days, or an hourly schedule would forget
  within days what the owner dismissed. A session whose target is gone reads as one no schedule started (`schedule_target_id`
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
first call made (if it made one), its first message sent if it was not ("Create cut off"), never a second. The
worker stops before the other background work at shutdown: its pass starts sessions and sends notes, which the later waits cover.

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

A push may also carry `texts`: Radar's explanation of a vulnerability (`vuln_id`, `plain`, `written_at`). Radar's
language model writes it after the findings went out, so it usually comes in a push of its own with no findings,
which makes no target and starts no session. Flow checks it as it does a finding's strings (`plain` 1000 characters
at most) and keeps one per vulnerability (`signal_texts`; an older `written_at` never replaces a newer one, since a
retried push can arrive after its successor). The detail page shows it under its vulnerability, in every signal that
names it. It never goes into the prompt: a model wrote it from third-party advisories.

One push may name several repositories; its findings group by repository (compared case-insensitively, the first
spelling kept) and per repository they land in one target, in one transaction under a lock that lets one push in at
a time (`signal_settings.last_delivery_at` follows every push):
- A `pending` target takes the new findings, however many pushes bring them.
- No open one: a new target, matched to the oldest non-scratch project that holds the repository
  (`projects.ByRepoFullName`; a repository in two projects belongs to the older one). When no project holds it the
  target is `unmatched`: finished at once, no session, a failed note ("no project holds <repo>") and a place on
  Signals until the owner acknowledges it.
- A `running` target takes none: the findings wait in a fresh `pending` follow-up of that repository, which starts
  when the running one ended. So does a finding whose push arrives while the session is being created: what the prompt
  holds is settled on the target before the create (`signal_findings.in_prompt`), and what missed it moves into a fresh
  follow-up in the transaction that takes the target off `pending` (`StartTarget`, or `Finalize` when the session's
  first turn ended before the create answered). So do findings one message cannot hold (256 KiB encoded, hundreds to
  thousands of them): the prompt takes the oldest that fit, one run after the other works off the rest. No finding is
  lost and none is worked on unseen. The partial unique indexes on (repo) per status keep one running and one pending target per repository at all times.

A target is `pending` → `running` → one of `changed`, `nothing`, `unreported`, `failed`, or `unmatched` at once; it
keeps the project's name and its release and deploy switch as they were at the start, and outlives both its project
and its session. Its session is the owner's create with the one repository the signal names (never every repository
of the project), `opus` (its newest release, see processes.md, Claude models), mode `auto`,
title `Radar: <repo> <vuln id>[ +n]` (further distinct ids counted), first message the prompt below, and the first
message's clientId `signal-<target id>`: a create cut off by a crash is finished by the next one, in the session the
first call made ("Create cut off"). Only
these sessions load the MCP server the signal settings name (entered under Settings → MCP servers, active in no
project — there its tools would sit in sessions that have no radar findings): `get_vulnerability`, `list_findings`,
`list_products` tell the agent what Radar knows. Only these sessions may start a plan-reviewer round
(`create_session` `role: plan-reviewer`, one at a time as a spec session's; the prompt has them wait for it with
`wait_for_sessions`), and the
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
(and, with 10 or more findings, exactly one more at level medium), the merge with `flowd land`, then what
the project's switch says. The switch (Settings → Signals, per project, default off) is the owner's standing word
in the prompt: on, the prompt says "The owner's standing word for this project: merge, release and deploy this fix
without asking." and has the agent release by the repository's conventions, watch the release run (a failed run
deploys nothing) and call `deploy` with the released version on every deployable target (`deploy_status` lists them); off, "Release and deploy
are switched off for this project: stop after the merge and say so in your report." Without that sentence the
owner's standing rule ("release in private repositories only on the owner's word") would hold a session that must
not be asked back. A finding whose `ecosystem` is `compose-image` names a third-party image of the repository's
compose files (`package` its repository, `image` the running ref), and the prompt then carries a paragraph between
the table and the steps: the fix is the tag in every compose file naming the image, taken from the registry (the
same variant's lowest exact tag at or above `fixed in`), the file's pin form kept (a digest replaced by the new
tag's, none added). A registry that does not answer is tried again a few times; a tag that is missing or still cannot
be checked leaves only that row's image as it is: the other rows are fixed, the report names the tag, and only a run
that could fix no row at all opens no PR and reports `nothing`. The report also says whether the deploy reached the
image, which it does only where it installs the release's compose file (a ship-managed stack); elsewhere the host's
compose file still needs the tag.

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
pushes and explanations older than that with no finding left. Every change the page shows is published as `signal.updated` with the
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
  deploy request started counts: the one `deploy` followed to its end, and a later `deploy_status` that reads it done, by its
  id or as its target's last run (without arguments it lists the project's targets). Its runs are kept in
  `session_deploys`, so one whose call a Flow restart cut off (Flow deploying itself) counts too. Anybody else's run
  found there marks nothing: an old one must not make a signal look deployed. One more counts: the session's own latest run
  for a target `failed`, the target there `running/healthy` on the version the start asked for, another than it ran
  before (the container came up after the agent stopped waiting), or on a newer release, whoever's run is its last
  (events.md, the deploy step). Duration (from the target's
  start) and cost (the session's metered turns) go with the end, and the target's plan-reviewer sessions end with
  it. A `changed` target's session is set aside at once (the sidebar's Done shelf) and marked seen, and one note
  goes out with the reported sentence; `failed` and `unreported` send a failed note (the error code, or "ended
  without a report") and stay in the main list; a target whose session the owner archived or deleted while it ran
  ends without a note, `unreported` with `session_removed`. A `changed` without release and deploy is not done for
  the owner: it counts on Signals until acknowledged (see "Signals").
- *Nothing.* A `nothing` target's session is archived (`ArchiveUnlessLossIf`) and marked seen, with no note; one that
  is the owner's by then stays, as with a schedule's. An
  archive whose check finds work proves the report wrong and flips the target to what the work says the run did:
  `changed`, or under the standing word without its deploy `failed` "reported nothing, left work" (the report's rule,
  and with it the count on Signals). One that cannot be
  decided is tried once per pass, five tries in all, and then flips the same way, as a schedule's archive does.
- *Prune.* Once a day (first with the first pass): targets finished more than 90 days ago go with their findings
  (`signal.removed` per signal) and pushes and explanations older than that with no finding left.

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
sandbox does not log every minute; a `Warm` past the 10 s deadline logs only the second time in a row, since a
bring-up after a deploy takes longer (14 s measured). A row is stamped with its tick truncated to the minute, not when the calls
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
