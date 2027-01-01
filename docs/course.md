# The course of an orchestrated task

The steps between the owner's request and the merge, what Flow checks of them, and what a model reads.

"Course" is the code's name for this; the UI never shows the word. To the owner say "process" (German "Ablauf"),
"phases" ("Phasen") for its four stations Planning, Workshop, Inspection and Shipping, and call a single step by its
name (plan check, merge).

## How an orchestrated task runs

What happens between the owner's request and the merge, in order. The wording the agents follow is
`host/claude/roles.go`; the stamps of the steps are the course's ("Course and merge guard"). Which model runs where:
processes.md, Session role.

1. **Plan.** The orchestrator plans itself from what its `Explore` subagent (Read, Grep, Glob, Bash) found;
   what only the owner can decide, it asks before writing the plan. A plan of more than one unit lists its units in
   a table: unit, files (exact paths), needs (the units it waits for). Units that share no file and need none of
   each other form a wave. A session built from an approved spec does not plan: the spec is its plan, carries the
   same table, and the session takes its waves from it.
2. **Plan check.** Before the plan goes to the owner (`ExitPlanMode`) a `plan-reviewer` reads the plan's text
   alone, no tools, and answers `OBJECTIONS: n` (`internal/adapterkit`; a bare list of objections is read too): a subagent in `orchestrated`, in the other
   compositions a round of started sessions, one per OpenCode model with a stored key, all reading the same plan at
   once (tools.md, Review sessions). The reviewers also check the waves: units of one wave that share a file or
   need another's result, units run one after another that could share a wave. Each reviewer's objections are
   judged one by one, one raised twice counts once; those that hold are worked in; no plan is proposed unchecked.
   The orchestrator states its verdict on each objection, taken or rejected and why, in a `VERDICTS:` block at
   the end of the plan, and Flow shows it with the objection, not in the plan (events.md, `objections`). A plan without
   it is proposed all the same, its objections shown as not rated: a verdict informs the owner, it holds no approval.
   The course's plan check is one pass per round: it ends once every session of the round answered (missing when one
   gave no readable answer, its objections kept per reviewer), names the round's first model, and messages to the
   round's sessions side by side in one turn are one pass.
3. **Briefs.** One brief per unit of work, one unit is one commit: Goal, Files (the exact paths, nothing else may
   be touched), Change, Constraints, Check (one command), Report (CHANGED / CHECK / OPEN).
4. **Implementation.** In `orchestrated` the `implementer` subagent takes one brief per call and writes the code in
   the orchestrator's own worktree (the spec session's for an orchestrator forked from its spec session); it never
   commits — the orchestrator runs the Check itself and commits. In `orchestrated-opencode` and `orchestrated-mimo`
   the implementers are sessions the orchestrator starts, each working in the orchestrator's worktrees (the spec
   session's for a forked orchestrator) the same way, never committing (tools.md, Implementer sessions). The units of
   one wave run at once, the rest one after another (a plan without a table, a spec approved before it: units on
   disjoint files that need nothing of each other run at once); while any unit runs there is no commit and no
   repo-wide check. A file several units would touch (route table, API spec, lockfile, generated code, golden,
   locale) is a unit of its own before the wave, or after it when it needs the units' code: parallel implementers
   share one worktree, each would see the others' half-done changes to it and its Check would go red from foreign
   work. When no unit's Check needs that file (a golden), it is in no unit's brief instead:
   the plan names it and its command below the table, the orchestrator runs that one command itself before every
   full check and again when a later fix changes its source, and once the last wave has reported commits the result
   as a commit of its own. A session started with no role is a unit that runs on its own while the orchestrator goes
   on: its own worktree and branch, its own turns, visible to the owner; its report arrives as a message, and once
   its work is merged or pushed the orchestrator ends it.
5. **Code review.** Once per worktree with changes, Claude Code's own `code-review` skill, run by the `code-reviewer`
   subagent on its model (the findings all go back
   as one brief). 10 or more findings over the worktrees, or a cut output: after the fixes one more review of the
   whole diff, every one of those worktrees (or once from where they were merged into one), at level medium; Flow's
   merge guard refuses the merge until it ended ok and names the worktrees still missing.
   Once all is merged it is owed no more; a second pull request with fixes still owes it.
   Never a third; the fixes of a review with fewer get no new one.
6. **Acceptance** (from an approved spec that names acceptance criteria). The review's fixes committed, before the
   push: an `acceptance-reviewer` subagent, in every composition, reads the spec and the diff and answers per
   criterion `met`, `not_met`, `changed` or `not_checked` with its evidence, then what was built beyond the spec
   (`internal/adapterkit`). Where the repository's `AGENTS.md` says how under "Driving the UI", it opens the changed UI
   for the criteria with a visible result, at most 10 minutes, a screenshot the proof; elsewhere it only reads (guessing
   its way into an unknown app costs time and brings false alarms). A defect it sees that no criterion names is told to
   the owner, never sent back: the build would grow past its spec. The orchestrator starts it and acts on it but does not judge: it wrote the briefs, so it
   would miss again what they miss. The spec comes word for word from the host (`.scratch/spec.md` in the session
   directory, written at every turn's start from the log, a revision's once approved), never as the orchestrator's
   account of it. What is not met goes back as one brief, then one more check, never a third; the rest is told to
   the owner.
7. **Gate and merge.** The repository's gate (ship's pre-push hook) must have passed per repository (`check.ran`;
   its flaky tests are in `.checks/flaky-tests.md`). The work lands through one pull request per repository: the
   merge guard refuses `gh pr merge` and a push to the default branch alike while a stamp of the review or the gate
   is missing. The merge is `flowd land` ("Landing"), which runs the gate itself when it is needed again.

## Landing

Sessions of one project rebased, gated and merged on their own. When one merged, the green gate of another that
touches the same files was worth nothing, and it gated again (PR #533, 23.12.2026: three gates between the owner's go
and the merge). `/opt/flow/bin/flowd land <pr>` (`internal/land`), run in the pull request's worktree, lands them one
after another:

- The queue is a directory in the clone's git directory (`flow-land/`), the one place every session's worktree of the
  project shares. A landing takes a numbered ticket with the files it changes and waits while a lower one shares a file
  with it, or a directory of numbered migrations (their numbers clash though no file does). What shares nothing passes.
- The worktree is on the pull request's branch, or on the one that branch was renamed to since the push (its reflog
  says so); a push goes to the pull request's name.
- Its turn: when the default branch took nothing of its files since the fork and HEAD is what the pull request holds, it
  merges at once, with no gate; where HEAD has a `ship.yaml` it first asks for a passing gate run on that HEAD on
  record (`docs/events.md`, `check.ran`), since the hook may be younger than the push, and ends without one, naming
  `make check` on the committed tree. Otherwise it rebases, pushes through the hook, looks again and merges that very
  commit (`--match-head-commit`). A merge past the queue (by hand, from another machine, `gh pr merge`) costs another round, at
  most three.
- What it merges is the HEAD it was called with (or its rebase): a commit or checkout in the worktree while it waits
  ends it, nobody reviewed that. So does a pull request closed, made a draft or retargeted meanwhile, and a
  head the branch never had, which a push would drop.
- A conflict, a migration number the default branch took meanwhile, a red gate, uncommitted changes, a missing hook: it
  ends with the reason and gives its place up. The agent repairs and lands again, at the end of the queue.
- A landing stopped while GitHub merges asks once more (5 s) before it says "not merged". A pull request merged already
  counts as landed when its head is this worktree's HEAD: landing again makes up for a word that got lost. With any
  other head it ends with the reason. Each such landing is a new merge for the course: after the release, it asks for
  another.
- A ticket counts while its process holds the file's lock. The kernel drops that with the process, so a landing killed
  while it waits or gates holds nobody up; no sign of life, and a place in the queue has no timeout. flowd has no part
  in the order: it restarts with every update of Flow, the landings go on.
- What could hang has a deadline, so no landing keeps its place for good: 2 min for each `git` or `gh` call (a fetch is
  tried 4 times, each try with its own), 30 min for the push that runs the gate, counted from its admission on. Past
  that the push's process group gets SIGTERM (git's end does not end its hook) and SIGKILL after 10 s, and the landing
  ends with the reason. One that waits says once when the landing ahead of it has had its turn for more than 45 min,
  with its pid, and goes on waiting: stopping it is the agent's or the owner's call.
- Accepted: a file the branch uses but does not touch may have changed on the default branch without a new gate, as
  before; two Flow projects on one repository are two clones, so two queues; a machine outside Flow is not in it.
- Seen: the call's row, the line below the timeline and the list of background tasks say "Waiting to land (place 2)"
  (`gate.queued` with `landing`; the landing tells flowd over `flowd.sock`, op `land`). No estimate: the gate's time
  hangs on the load.
- Why a command and no tool: one sentence in the note for both providers, nothing in the tool list, and a wait that
  costs no tokens. Sessions agreeing among themselves would have cost turns, and one that stopped would hold the rest.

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
- `flowd land` needs the review alone: the gate runs in it, and its end stamps gate and merge on the commit it rebased
  to. Without a hook to run, or on a HEAD pushed with no gate run on record, it is refused like any merge.
- The check: the sidecar's PreToolUse Bash hook matches merge-ish commands only (`gh pr merge`, `flowd land`, `git push`
  to the default branch, `git push --no-verify`; fixture `contract/fixtures/merge.jsonl`, read by Go and Node) and asks the
  host over its socket (`course_check`). A push that names no branch (`git push`, `git push origin HEAD`) merges
  where the default branch is checked out: a clone below the session directory stands on it, a session worktree on
  the session's. Where nobody can tell the branch (a directory in no known worktree, `git checkout -`) the push counts
  as one of the default branch; the refusal says to name the branch. Both sides split a command line at quoted separators too, on purpose: an apostrophe in a heredoc or a
  comment must not hide the commands after it; what that cuts apart (`X="a;b" git push`) is read a second time. Only what is text for sure is left out: a heredoc
  (quoted delimiter, read by a plain `cat` or `tee`, or a `git commit -m "$(cat <<'EOF' …)"`) and a commit's quoted
  message with no expansion in it (`git commit -m "…"`), unless the commit's output is piped on: git prints the
  subject, and a shell would run it. Agents write tests and notes that way, and a merge named in one was refused, its card standing until the gate passed. A script written
  so and run in the same line is not seen, like any script. The host reads git at that moment, so a unit and a merge in the same turn
  are judged on the commits as they are. Claude Code runs matching PreToolUse hooks side by side, so the check runs
  beside load admission, not before it.
  A push with the hooks path moved by configuration (`core.hooksPath` by `git -c`, git's environment or a `git config`
  before it in the line) counts as `--no-verify`.
- Fail closed: an unreachable host, a hook past 30 s or a git read that fails denies the merge. A clone below the
  session directory that a merge or a push to any branch names is identified before the decision, its default branch
  may be one no known repository has; while git cannot be read there in time the command is refused, no
  `course.refused` logged, and the agent told to run it again. Where there is no repository yet (the line clones it
  first) it is refused the same way, and the agent told to push in a second command. Only sessions started
  with a guard socket (orchestrators, spec sessions) carry the hook; every other command never asks. A spec session's
  host lets every merge through at once (no review or gate in its course): its spec guard refuses them.
- The deploy hook asks the host too (`deploy_check` with target and `version`, answer `{deploy: {released}}`), in
  every session with the deploy tool and a release step (its own `deploySocket`, no guard needed): whether it deploys
  a release this session made. All of it has to hold: a command of the session dispatched the run and printed no
  other run's address, no merge came after it, the target's image (as the last `deploy_status` list named it) is
  `ghcr.io/<owner>/<repo>` of the run's repository (`Fold.OwnReleases`; not a `-suffix` image, which may be another
  repository's), and, read at that moment, the run succeeded and the version's tag is the only version tag on the
  commit it ran on.
  Never from the release step or its `version`: a tag that holds the merge closes the step while the run still builds
  or after it failed, and may be another session's. A `gh release create` or a pushed tag has no run to ask, so it is
  not covered. It opens a door and closes none, so a failure answers no.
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
  and questions (one in a question is a link there, no preview card). From then on the dialog is wanted at once; the mock review begins with it,
  else with the turn's end. Kept in the sidecar's memory: a restart forgets it.
- Per repository: gate, merge and release are kept per repository, every other step once for the session. Sessions
  routinely work in more than one (a flow session also changing trick77/ship, the base all projects build on); with
  all of it on the first repository, another repository's merge reopened a done release and the guard refused a merge
  against the wrong repository's gate. A command counts for the repository it runs in: `tool.finished.cwd` through
  the command's `cd <dir>`, `git -C <dir>`, `gh … -R owner/name`; a directory is a worktree's, a clone below the
  session directory the host found (its own clone), or else the first repository's (`docs/events.md`, Repositories).
  What names a target in a way not followed makes it unknown, never the first repository's: `pushd`/`popd`,
  `--git-dir`, `GIT_DIR`, `env -C`, and `GH_REPO` for a `gh` without `-R` or a pull request's URL.
- The guard checks the code review for the session and the gate only for the repository the command merges in; where
  that is unknown, every repository's with commits of its own. A clone without a pre-push hook reads gate `off` only
  when the repository has no gate (no `ship.yaml` in HEAD; read from HEAD, so an uncommitted deletion does not
  count): the guard then checks only the review. With `ship.yaml` in HEAD the gate is `missing`, whatever another
  repository's hook did, and the guard refuses with the `make hooks` hint. A hook alone proves nothing either, it may
  be younger than the push: with `ship.yaml` in HEAD a pushed HEAD needs a passing, clean gate run on record (one of
  ship's records, or the mark the host keeps of a taken one; `docs/events.md`, `check.ran`), else the gate is
  `missing` too and the refusal names `make check` on the committed tree, since pushing again moves nothing and runs
  no gate. Short of that the owner's override per commit is the only way past, and the merge it lets through keeps
  the gate `missing`, never `done`: no gate ran. A committed deletion of `ship.yaml` reads `off` again; it shows in
  the pull request's diff.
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
- The diff's risk (`work[].risk`: checks weakened, tests removed, dependencies added, the size) never reaches the guard
  either. The host reads it by fixed rules, no model, after each of its git reads: HEAD against its fork point from the
  BaseRef the push state is read against. It does not fetch for it: commits of the default branch the ref does not know
  yet count as the branch's until the next fetch. A failed read leaves it out, which is not `none`; the guard's own read
  only takes what is remembered. The list is narrow by the owner's decision: measured on 582 commits, migrations,
  `AGENTS.md` and touched areas were noise.
- The owner's pass: `course.override {head}` holds for that commit; a new commit needs the stamps again. It is keyed
  on the HEAD of the repository the command merges in (unknown: the first with commits of its own).
- The guard is a default, not a setting: the owner's pass is the one way past it, per commit.
- The session page is one timeline in time. In a spec session each pass of a step (`course.spans`) sets a marker where
  it began: a divider with its start, the step, its fact, what it took and its model, in the factory view's look: done is
  grey, a colour says where to look (blue works, gold waits, red failed). A marker folds its section, the items
  up to the next marker; open by default are the newest one and those holding something from the owner's last word on.
  Only a step's newest result shows, where its pass made it. What waits on the owner leaves a trace where it came and
  shows last. A course without spans (none begun, an older host) sets no markers.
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
  own, with each reviewer's model and objections. Without a spec its plan check row stands before the plan's (a
  check runs before the plan it belongs to is approved); the step a course stands at goes by the course's own order.
  After the approval of the spec's plan the view puts a Breakdown of its own, no
  step of the course: from the spec to the first step that begins, while the orchestrator reads and splits the work
  and the units are still pending. A check that read an older version ("stale") holds nothing
  up, after the approval either; a plan approved though its reviewers could not be started reads "missing". The
  planning cost stands at its steps and is part of the total: the reviewers at the plan check, the rest of the spec
  group (the spec sessions, reviewers without a line) at the plan, since one conversation writes mock and plan and
  its cost is not split over steps (a mock that ran says so); with no spec session listed, all of it on a Plan
  row before the approval; the view's costs are the cost popover's, one reading for both. A build step's cost is its
  runs' alone; the orchestrator's own model calls, in and between the steps, are all in "Orchestrating" in the side
  column's Cost (Steps, Orchestrating and earlier cycles make the total; under the run they hung below the
  orchestrator's word, away from the steps). While it works between the steps, a row "Orchestrating" without a cost
  stands on the thread, and only then;
  a step the orchestrator does itself (Gate, Merge, the Breakdown) shows no model and no cost. Why: the owner wants the
  orchestrator's cost in one place only (owner: "'orchestrator' soll dort gar nie erscheinen"). A step with no known
  cost shows none. A started session links to the one that started it.
  The sidebar row of a steered course says the station and the step it stands at, its wait on the owner as a wait.
- While a turn runs, the factory view and the cost popover show an estimate (≈): the turn's calls measured so far at
  list rate (`open`; `docs/lifecycles.md`, Session usage), each at the row its measured cost lands on at the turn's
  end. Why: Claude reports cost per turn and an orchestrator builds in one turn, so finished steps stood without a cost
  for the whole build (owner: "Es gibt immer noch abschnitte ohne kosten"). A model without a list rate shows none until
  the turn ends.
- The factory view has a row for each decision of the owner's without which the process does not go on: a mock accepted,
  a plan approved, a go (`course.updated` `decisions`: it stays after the go ended), a merge let through (once given
  only). A row is given (with its time), waiting ("Waiting on you", only while that very word is asked: a question, a
  permission or a refused merge waits at the step's own row) or coming, and has no cost: no model works there.
  Why: the owner wants to see where a human decision is needed. The build's spec step and the mock review are no step
  rows there, their decisions stand in their place; the plan's row says "Proposed", the decision row after it that it
  was approved. The go still to give stands before the first of merge, release and deploy that the go in force does not
  reach, after that step when it failed: what went wrong comes first, then the word it needs. A go that ended without
  its merge keeps its row and a new one is wanted. A merge let through wants none, nor
  does a step under way or a release the CI cuts.
- The owner's go: one control sends "go through merge / release / deploy" as a message whose `go` the course keeps
  (`course.updated` `go`), so the covered steps still open read "next". A record for the UI only: the
  agent reads the text, the note and the guard never read it. It holds while the turn begun after its message can
  still carry it out and ends with that turn: nothing starts a turn when a tag lands or a deploy ends, so a go left
  standing after it would promise what nobody does. It ends sooner with its target step done
  (deploy: every target the session began), a covered step failed (merge refused, one deploy failed), HEAD off the
  commit the owner saw before the merge, the owner's next message (with a go: the new one) or a new cycle. All
  from the log, so a restart folds the same. The head binds through what the log shows: a go whose head a
  `commits.added` already passed takes no force (queued behind a turn that committed);
  inside its turn `commits.added` comes only with the end facts, so the host holds git against the head itself (each
  read after a push or merge, the guard's read before a merge, and the last read when the go comes) and logs
  `course.moved`, which the fold judges again. A message with a go is never steered into a running turn: it waits
  for its own. Through deploy only where the agent is offered the deploy tool and the project has a target on a
  deploy server labelled `ship.deploy=true` (`deployable`, as Flow read the targets for the host's start: a target added or gone later counts
  from the host's next start); the deploy step itself shows only once `deploy` or `deploy_status` was called there,
  or an answer of theirs named a target the host's start did not know.
- Not a security boundary. The host and the agent run as the same uid, so the agent can reach the host socket, and
  the guard is a lock on the standard paths only: a merge through the terminal, `gh api` or a renamed binary passes.
  It catches the agent forgetting a step, not an agent working around it.

## Course decisions

The course's transitions are the agent's: it decides from its role text whether a step is done, what comes next, when
to ask the owner and when to go back; Flow only stamps what it saw and refuses the merge. Most planning transitions
are facts since the spec session (the owner's approval, the reviewer's `OBJECTIONS:` block). A decision model reads
one thing, asked as `open_decision`: does the agent wait for the owner after the reply a turn ended with. It is
`BACKEND_DECISION_MODEL`, asked through llmwire (one yes/no question per call, answered with the probability of a yes;
`internal/decide`). Optional: without a model no question is asked and no session gets `asksOwner`; the log says so
once, at start. Every threshold and wording here is measured with `gpt-6-luna` only.

A probability of 0.85 or more writes the turn's end to `sessions.owner_ask_seq`, and the summary says
`asksOwner` while that is still the last turn's end, so the sidebar and the factory view call the owner for a question
asked in plain text, and the push note of that turn's end says "has a question" (projects.md, "Notifications"). An
undecided answer, a refusal or a failed call shows nothing. A display only: no step, guard or note to the agent hangs
on it.

The model reads only a reply that ends with a question (`closingQuestion`): its last paragraph is prose, no list item,
heading, table, quote or code, not right below a report's section title ("Open"), and holds a question mark. Nearly every final report lists leftovers, and one put as a
question ("should the head get a total after all?") reads as a question to the owner whatever the wording asked:
decision 707 said 0.99 the day its wording was fixed. So a list calls nobody, by its form. Measured on the 455 replies
kept until 23.12.2026: of 166 sure answers 74 stay, all with a question at the end; 92 go, among them 36 of the 38
with a block of leftovers and all four known false alarms, but also real requests without a closing question ("1ab, 2a
is enough"). For those the agents are told to use the question tool (`adapterkit.FlowNote`), which needs no reading.

Up to three narrow questions make the reading, the highest answer counts, a sure yes ends the asking: must the owner
reply before the work goes on, does the reply put a question to them, did the agent give up its task. One wording for
all of it failed on one side or the other. Yes is a question or options in the reply itself, or work that stands
still without the owner's word. No is a task
reported done with leftovers listed, a "your decision" among them too: asked as "does it leave a decision", every
such list called the owner, and a deployed build waited for good on a side question from its spec session. The course
cannot answer it instead: after a deploy the owner asks on in the same session, and those replies ask back. The
wording is checked against `internal/decisions/testdata/replies` (`yes-*`, `no-*`; `no-closing-*` never reach the model;
a wrong reading seen live becomes a case) by the real model, never in the gate, in `backend/` with its key set:
`BACKEND_DECISIONS_LIVE=1 BACKEND_DECISION_MODEL=gpt-6-luna go test ./internal/decisions/ -run TestOpenDecisionLive -v`. Green cases are not enough for
a new wording: read the saved replies again too. Two wordings passed or nearly passed the cases and called the owner
for a push still in its gate, or for plain leftovers.

A second question belongs to no course: `run_left_open` reads the sentence a scheduled run reports
(`decisions.RunLeftOpen`, sure from 0.85; what it does: lifecycles.md, Schedules, *Left open*). No row here: the run
keeps its sentence, the log the probability (`schedule report read`). Its cases are `testdata/runs.txt`, its live test
`TestRunLeftOpenLive`; `BACKEND_DECISIONS_RUNS` names a file of real sentences to read with them. Measured on the 82
sentences kept until 23.12.2026: all 7 that left something undone at 0.97 or more, one false alarm (nothing to do, but
an update run of Dependabot's own had failed). A wording that spares that one took a real one down to 0.85.

Why no other question about a turn: the first 444 decisions (15. to 21.12.2026) also read the owner's reply to a mock, a change
of scope in a build and an implementer's report. 203 of 221 were clear, while of the 11
sure answers to `scope_change` 10 read Flow's own merge button as a change of the spec. No transition can rest on
that, and an answer that shows nothing is not worth its call.

- Asked at the end of each turn whose last text ends with a question, about that text, in any session the owner talks to, spec
  or build, from a spec or not. Workers' sessions are not observed: their replies reach their parent.
- Server only (`internal/decisions`): one more meter in the follower's fan-out (`sessions.Meters`). Observe never
  fails and never waits: a question is a row (`course_decisions`, unique by session and seq, so a replayed
  event asks nothing twice), queued (64, two asked at a time, 60 s each); a full queue records it `failed`
  `dropped`. Sessions' hosts stay untouched: no key and no OpenAI egress in the sandbox.
- Up to 6000 characters of the text, redacted (`redact.String`), go to OpenAI; a longer one keeps its first 2000
  and its end, where a reply puts its conclusion. Every call is a helper call in the ledger (task = the
  question; one past its deadline too, class `timeout`; only one cut off by the shutdown is not), its cost the input
  tokens at $0.10/1M (read 2026-12-13; cached input at the same rate until its own price is known: an upper bound).
- The row keeps that text (`input`): session logs are dropped at archive, and an answer nobody can reread cannot be
  checked. The observer blanks it 90 days after the ask (`TextDays`, at start and daily, without the key too), so
  session text does not outlive the check; the answer itself stays.
- In memory per session (dropped at `Forget`): the turn's last text and the last event taken in, so an event the
  follower hands on again is taken once. Questions still unanswered at a server restart are closed `failed`
  `interrupted` when the next process starts, before it asks anything.
- `GET /api/course-decisions` (token-readable) lists the answers with the texts they read.
