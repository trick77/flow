# Lessons learned

What went wrong while Flow was built, what was tried and dropped, and what follows from it. Period: 26.11. to
20.12.2026, releases 0.1.0 to 0.1.325. Dates are 2026, numbers are pull requests of this repository.

## Summary

Most rework went into the course: Flow guessed a session's state from what the agent did, instead of reading it from a
source that proves it. The UI comes second, almost only through rebuilds.

1. **Read facts, don't infer them.** Tag, CI run, gate log and remote are the truth, not the command that was seen.
2. **A rule that must hold belongs in code.** Prose in a prompt was skipped or read differently.
3. **Check the assumption first, then build.** Several solutions fell within hours to a constraint that already existed.
4. **Judge a UI direction on a real session before building it.** The course view took eight versions in a week.
5. **Tests wait for events, never for time.** Otherwise the gate turns red under load and every push costs another round.
6. **The mock is the spec.** Builds drifted from the mock the owner had picked; acceptance compares the two side by side.
7. **The owner's goal holds to the end.** Sessions stopped at the pull request, the merge or the release although the
   owner had asked for a deploy.
8. **Fix the siblings too.** A plan survived the idle stop from 16.12., an open question only from 18.12.,
   although the cause was the same.
9. **A view under iteration is one branch and one release.** The factory view went out in 13 pull requests and 13
   releases in five hours, each behind its own gate.

| Area | Incidents | of which reversed or rebuilt |
| --- | --- | --- |
| 1. Course and orchestration | 57 | 11 |
| 2. UI and session view | 45 | 25 |
| 3. Sandbox, image, gate | 34 | 2 |
| 4. Provider adapters and turns | 28 | 3 |
| 5. Tests under load | 22 | 0 |
| 6. Speed | 7 | 0 |
| 7. Egress and secrets | 17 | 2 |
| 8. Cost, figures, diffs | 10 | 0 |
| 9. Release and deploy chain | 10 | 0 |
| 10. Unattended runs and GitHub | 8 | 0 |
| 11. Working with the owner | 20 | 0 |

One incident per cause, even when several pull requests belong to it; picked and sorted by hand, so the figures are
approximate. First place depends on the grouping: course (29) and roles (28) count as one area. Apart, the UI leads.

## Tried and dropped

Solutions that were merged and then taken out or replaced. Read this before proposing one of them again.

| Tried | Lived | Why it was dropped | Instead | PR |
| --- | --- | --- | --- | --- |
| Separate planner, plan reviewer, code reviewer and judge | same day, 8.12. | Each read the code again in a fresh context: 19.5 min to a small request's first plan | The orchestrator plans itself, one reviewer checks the plan's text once | #193, #198, #211 |
| Only Flow's own subagent types in plan mode | 36 min, 6.12. | Sessions without a role define no types, so every subagent call in plan mode was refused | Every launch allowed, the remaining risk is documented | #144, #146 |
| Keeping a turn open for the second provider's background subagents | one day, 29.11. | Had to reconcile with the server at every stream break and stop; review kept finding cases at those two seams | Switched off, later rebuilt on turns the provider starts | #27, #28, #29, #45 |
| Spec sessions on the second provider | one day, 13.12. | Dropped when build and specs became one group | Specs run on one provider | #348, #358 |
| "Continue here" from spec to build | one day, 13.12. | The build hung under a spec whose phase was over | The build is the parent; a simple build forks the spec session and keeps its prompt cache | #350, #358 |
| Archiving started sessions when they finish | 8.12. to 17.12. | They vanished from the sidebar while their build was still open | Own state "ended"; only the owner archives | #207, #414 |
| Permission modes ask, accept edits, full access | until 11.12. | Not offered since 4.12., yet still reachable through the API | plan and auto only | #60, #237, #266 |
| One sandbox per project | until 4.12. | Memory admission, an address pool and one container each, for an isolation shared volumes had already given up | One sandbox for all projects | #71 |
| Stored secrets for sandboxes | 37 min, 15.12. | Meant to reach Flow's own API, which the egress proxy refuses by address on purpose; egress was named as a possible hurdle and never checked. Cost two releases and two migrations, since migrations only run forward | Nothing; removed | #376, #378 |
| A second fold for the sidebar's work line (`host/work.go`, own event and column) | 1.5 h, 15.12. | A copy of the course fold with its own merge rules; two review rounds (10 and 9 findings) were patched in the copy without asking why it existed | One course fold for both | #371, #375 |
| Every 503 and 409 logged at info | 11.12. | Too broad: real errors went quiet too | Only responses a handler marks as routine | #289 |
| Own peak-hour price for one model | 3 h, 8.12. | Would have to be removed once the provider applies it itself | The less exact figure is accepted | #203, #206 |
| "Who pays" next to the cost | same day, 8.12. | The owner knows which credential runs, and mixed use is rare | Cost only, database columns dropped | #189, #204, #205 |
| Effort choice | until 16.12. | Effort levels were measured on one model version, and a model alias moved to the next version under them; the owner chose the agent's default everywhere | The model's default effort | #103, #174, #347, #388 |
| Course as station containers | until 15.12. | Each station sorted by its own rules: a plan check stood above its plan | One timeline in time order, stations as markers | #307, #328, #374 |
| Recap and work order as cards in a column | under a day, 16.12. | On a common laptop pane the recap shrank to a line above the stream; three placements followed | A margin beside the stream | #389, #391, #395, #403 |
| Agent icons | 43 min, 6.12. | Restless in the sidebar, search and pickers | Pills again, later nothing: the provider stands beside the model name | #136, #142, #347 |
| Draft row and project menus for a new session | 1 h, 6.12. | No reason recorded | The sidebar's launcher picks the project | #125, #130 |
| Recap entry list | same day, 6.12. | Added little | The recap text alone | #112, #134 |
| Token estimate while thinking | 4.12. to 6.12. | Only one provider delivered it | A plain indicator | #61, #120 |
| Preview inside the right panel | same day, 5.12. | Could not be found behind the diff toggle, and could not show a plain HTML file | Opens in a browser tab | #74, #79 |
| Warning dot on the log | until 12.12. | Lit up without saying why; most warnings need no action | No dot | #57, #58, #323 |
| A test per rare permutation | until 12.12. | 186.7k test lines against 138k of code; every extension and gate run got expensive | One test per mechanism | #305 |
| Orchestrated build without a preselected composition | one day, 18. to 19.12. | The owner had to pick because nothing showed which model does what | A line under the pickers names the roles, the default is back | #431, #451 |
| A build knows its spec's conversation only on the same model and within an hour | until 19.12. | Meant to save the cache; writing it anew costs a few dollars at most, which the owner finds irrelevant. Plan on the big model, build on a cheaper one lost everything outside the plan | Fork on any model of the provider, for 24 hours | #451 |
| Verdict on a mock only in chat, never as a dialog | 3 h, 19.12. | Overshot: only the moment was wrong, not the dialog | The dialog comes once the mock can be opened | #440, #443 |
| Working sessions in a section of their own above the projects | hours, 18.12. | Took sessions out of their project and hid a project whose sessions all work, its + with it; the fold per project that followed made no sense either | By project they stay where they are, by status Working comes last | #424, #427, #433 |
| Work order beside the stream | 16. to 20.12. | The factory view shows the run, and for a spec the plan is what matters | Factory view for builds, the plan as a page for specs | #389, #403, #459, #475 |
| Step markers in an orchestrator's conversation | hours, 20.12. | Repeated what the factory view shows | The conversation is the talk alone. Accepted loss: the wording of findings and objections is no longer listed there | #473 |
| Pull request list of a session | until 19.12. | Event, command, two routes and columns existed, nothing ever filled them | Removed | #453 |
| "Is this spec built?" worked out in the UI from the builds still listed | about 12 h, 13.12. | Archiving the build brought back the spec pill, "4 of 4" and "Ready" | A frozen field on the server | #355, #358 |
| "Continue here" starting the build turn at once | about 5 h, 14.12. | Released while a parallel session was already planning to remove "Continue here"; it merged that 5 h later | The build forks the spec session | #357, #358 |
| A simple build's spec as its own main row | 14. to 15.12. | The owner had picked it in the mock; a day later asked "welchen sinn macht das?" and no session had written the reason down | Every build nests its specs | #358, #372, #386 |
| `BACKEND_EGRESS_DENY` in `.env` | hours, 11.12. | The owner had to look up the server's own address and could not see why it belongs in a deny list | Flow resolves and blocks its own address, more go into the network page | #288, #296, #456 |

### Dropped before the merge

Never merged, but proposed or built inside a session first.

| Tried | Why it was dropped | Instead |
| --- | --- | --- |
| Archive search as a tool or full-text index | Full-text search finds too much; the second provider loads every tool into the context up front | Archived threads as files in `.history`, searched with grep (#269) |
| Flaky tests fixed with longer timeouts and sleeps, then with timer seams in production code | The owner rejected both: no production change for the sake of a test | Fake clocks and `testing/synctest` |
| Skills link via a temporary name, chown and rename | A chown run as root by name can be redirected | A direct symlink |
| The ship course as its own type | Estimated in hours; reading the code turned it into days, about 2000 lines of state hang on the step logic | Withdrawn a minute after the owner approved it |
| Merging dependency updates only on an unchanged master, `@dependabot rebase` otherwise | Dependabot refuses a rebase request from GitHub Actions | An overlap check on the changed files |
| Previews on a registered domain of their own | Safest against shared cookies, but a second domain, DNS and certificate to run; the owner wanted a subdomain | A subdomain, with a list of cookies that are dropped (#74) |
| The image builder at the lowest CPU and disk priority | The CPU priority is only a tie-breaker in the container manager's share computation; the disk priority writes a weight nothing reads on a default host, and set on a stopped instance it can make the start fail. The agent: "Mein Vorschlag war in dem Punkt falsch." | A soft CPU allowance of 10 %, disk not limited; a build takes 250 s on an idle host (#452) |
| MCP header secrets on the agent's command line, "with a doc sentence" | Readable in the process list; both plan reviewers objected | Handed over at session start (#438) |
| Measuring the prompt cache only for a fork with identical options, then building | The owner: "ich dachte du wolltest noch das caching problem prüfen". The real case lost the cache: 39'642 cached tokens on an identical fork, 11'991 with changed role text or working directory, 0 with one tool removed; a mode change keeps it | Spec sessions carry the build's tools, deploy included, so the fork keeps the cache; the owner: "(leider)" (#358) |
| Letting the egress lock only log for some days first | With "ask" the list grows while working | Locked at once, unknown hosts ask |

## 1. Course and orchestration

The host derived gate, merge, release and deploy from commands, and the agent kept its own view beside it. From 11.12.
every deviation was patched on its own, until the state came from git, tags and CI runs and the agent was told.

### Course: wrong state of gate, merge, release, deploy

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 11.12. | An old gate stamp stayed while a push ran the gate again | A push shows the gate as running | #277 |
| 11.12. | Units counted as done while the implementer was still working | Counted by brief, not by first report | #285 |
| 11.12. | The merge guard acts only in orchestrator sessions; schedule runs merge unchecked. Found while rebasing, never decided | Known, accepted | #262 |
| 12.12. | The approval of a short mock plan passed as the plan approval, the mock run as a unit: the course never left planning | Mock, mock review, plan, plan check as steps; a run that writes only HTML is a mock round | #307 |
| 12.12. | Follow-up work without a new plan mixed the old cycle's stamps with the new one's | The first unit after a merge opens a new round | #328 |
| 12.12. | After a rebase merge the merge guard refused every further merge of the session | Compares content, not commit ids | #326 |
| 12.12. | Commands in a second repository counted for the first and reopened its release | Course and guard per repository | #330 |
| 13.12. | A passed gate fell back to "not yet" after the merge. The first diagnosis blamed a piped push, the second an old UI bundle; a screenshot showed the cause | State is kept at the merge | #333 |
| 13.12. | The first fix for it was too loose: 5 of 7 review findings showed a pass for a commit no gate had seen | Each new test proven to catch its bug by reverting the fix | #333 |
| 13.12. | A push to another repository reset a finished release | The release reads the tags on origin | #345 |
| 13.12. | Flow deployed itself, lost the answer and left the deploy open; a second case followed a day later | A later answer is matched to its start | #339, #367 |
| 13.12. | The first cycle showed the request as "Before this cycle" | Everything before belongs to the first station | #341 |
| 15.12. | The plan check showed as running until the plan was approved | The reviewer's answer ends it | #377 |
| 15.12. | The plan check stood below its plan again: a redesign had deleted the order rule together with its test | An order test on the fold, which survives a redesign | #377 |
| 15.12. | The agent did not know the release was done and wanted a second one | The host tells the agent when the state changes; the wording needed a correction | #380, #383 |
| 16.12. | A failed release was stamped green | The step waits for the CI run and can fail | #401 |
| 16.12. | Units showed +0 lines | Counted from the edit's input | #400 |
| 16.12. | A push piped through `tail` lost its exit code; the merge went ahead on a state no gate had seen | Gate checked by hand afterwards | #394 |
| 16.12. | A short plan for a mock passed as the approved spec plan; the build had nothing to build | Hard guards instead of prose | #402 |
| 18.12. | A clone without the pre-push hook showed the gate as "off"; the guard checked the review alone | State "missing", merge refused | #420 |
| 18.12. | Any call of the deploy tool listed the deploy step, even one that only lists targets or was denied; a project that deploys nowhere kept it open | The step needs a known target | #428 |
| 18.12. | The acceptance check turned stale through a two-line lint fix. Flow sees the commit, not its size | Known; holds nothing up | |
| 19.12. | Two reviews at once, one per worktree: the second overwrote the first, so the merge could open too early | Each is kept; the step ends with the last one, a failed one holds the merge | #451 |
| 19.12. | The merge guard let pushes to master through in ordinary spelling: quoted refspec, `-R` before the verb, a bare `git push`. The first fix had seven more gaps, found by its review | Unclear pushes are refused. Text matching stays open to `sh -c`, variables and API calls; only branch protection on GitHub would be tight | #453 |
| 19.12. | Rebase, push and merge in one turn: after a replay of the log the gate stamp was bound to the commit before the rebase and dropped | The commit comes from the gate run itself | #457 |
| 19.12. | The guards see only shell calls; a merge or push through an MCP tool passes both | Open | #438 |

### Roles, spec and build

Reversals are listed under [Tried and dropped](#tried-and-dropped).

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 9.12. | The plan check ran only for a session's first request | Check before every new plan | #221 |
| 9.12. | A check session's log was gone when it ended | The log lives as long as the main session's | #219 |
| 9./10.12. | Reports of ended or already read sessions started new turns | Reports are withdrawn | #222, #243 |
| 11.12. | The plan check was skipped after 120 s; the plan went to approval unchecked | Wait, retry once, then ask | #283 |
| 12.12. | The session stopped after the release instead of deploying | The release includes the deploy | #331 |
| 13.12. | The first deploy wording ("after every release you start") read as leave to release unasked, and would have redeployed other repositories' services | "A release the owner asked for is deployed too" | #331 |
| 13.12. | In plan mode the mock writer wrote a plan instead of the mock; on 16.12. plan mode refused its edit again | Mode is switched for that call | #353 |
| 13.12. | The spec feature shipped in four pull requests without one run end to end: mock writer in plan mode, second reviewer message, second provider, "continue here" | Fixed later, one case at a time | #347–#351, #402, #410 |
| 13. to 16.12. | Running sessions kept the old behaviour until their host restarted: no deploy tool, old effort, old sidecar | Accepted; a restart is on the review list | #340, #388, #400 |
| 14.12. | Mocks in the worktree blocked the push gate | Own scratch directory | #361 |
| 15.12. | Build sessions had no recap for hours: a recap covers finished turns, a build is one long first turn | Open | |
| 16.12. | Specs named code that no longer existed; the plan reviewer sees no code and passed them | The planner checks every code fact it states | |
| 16.12. | An open plan expired when the host stopped after an idle hour | The plan survives the stop | #396 |
| 17.12. | A build from a spec could hang in plan mode | A build always runs in auto | #410 |
| 18.12. | An open question expired at the idle stop, as plans had until two days before; the first fix covered the plan alone | One mechanism for both | #434 |
| 19.12. | The owner was asked whether a mock is fine before it could be opened. The provider's plan mode wants every turn to end in a question or a plan, and the address stood only in the question | Refused while the mock is written; Preview lists the page by itself | #440, #443 |
| 19.12. | Units that could run at once ran one after the other: the rule was one sentence | The plan lists units in waves, the plan reviewer checks them | #437 |
| 20.12. | Asked whether a plan can be approved unchecked, the agent said no, then found the case: the reviewer cannot be started, the guard counts the attempt | Shown in red | #471 |
| 14.12. | One session extended "Continue here" and released it while another was removing it | The removal won; see [Tried and dropped](#tried-and-dropped) | #357, #358 |
| 15./16.12. | The mandatory second review hit the weekly model limit; the session sat about 8 h until the owner wrote "resume". By then master had rebuilt the sidebar: 4 conflicts, no screenshot after the rebase | Merged as 0.1.246 | #386 |

**From now on:**

- For every step, name the source that proves it. No proof, the step stays open.
- Build must-rules as guards; let the prompt only explain them.
- Always check: second repository, rebase merge, self-deploy, restart, failed run.
- Test an order on the data, never only in the component that draws it.
- Never pipe a push or a gate; its exit code decides the next step.
- A guard that reads shell text is a help against oversight, not a lock. What must be tight is enforced at the remote.
- Derived state must come out the same live and from a replay of the log; test both.
- A guard covers every way to the guarded action: a new tool surface is checked against it before it ships.
- Before extending a feature, look whether a running session is rebuilding or removing it.

## 2. UI and session view

25 of the 45 incidents are rebuilds, not bugs. Much was built and merged before it was judged on a real session. Besides
the rows under [Tried and dropped](#tried-and-dropped):

| Date | What | PR |
| --- | --- | --- |
| 5.12. | An empty diff turned the whole app white; there was no error boundary | #77 |
| 6. to 8.12. | Context figure: the composer's edge, a ring with a percentage, a ring as a button | #96, #100, #194 |
| 8.12. | "Stop all" promised more than it did: changed three times | #181, #183, #186 |
| 9.12. | Long plans and questions opened at their end | #220 |
| 11. to 17.12. | Course view in eight versions: stamps, loops, stations, results, timeline, pills, work order, margin | #274, #290, #307, #328, #374, #379, #389, #403 |
| 11.12. | Layout shift on System and Usage: 0.26 (1440 px) and 0.65 (390 px), measured, then 0 | #292 |
| 12.12. | The view was built unlike the mock the owner had picked. Causes: the mock's core was moved to "a next step", briefs described rules instead of the screen, nobody compared build and mock, a review finding pushed it further away, too much in one pull request. It was reported as shipped while real sessions still ran the old host | #307, #328 |
| 12.12. | A host's description stood in a different place in each list; a second pull request | #312, #320 |
| 13.12. | Plan text styled twice, plus a double frame: about 100 px of text width lost | #332 |
| 14./15.12. | The sidebar's second line was given new content three times; a plan brought back the branch the owner had removed | #356, #371, #381 |
| 15.12. | A test pinned a wrong order rule; each fix session read it as the spec and moved the symptom around it, four commits for four symptoms. The rebuild: +1'498 −5'492 | #370, #374 |
| 15.12. | Projects sorted by creation date, never decided; sorting by activity was too restless. Now the order changes only when the owner starts a session | #373 |
| 15.12. | The build choice showed seconds before it could be clicked | #377 |
| 16.12. | "Copy 1:1" from another app: own icons were used instead of its glyphs; a second pull request and release | #393, #399 |
| 16.12. | A pill "a few pixels" too high measured 0.5 px | #364 |
| 17.12. | Running work stood above the last card; the live line showed internals | #415 |
| 17.12. | A mock's "today" view was drawn from the code, not from the running app, and was wrong | #411 |
| 18.12. | Sending in the chat closes the panel on a tablet | #426 |
| 18.12. | `way.ts` and `Way.tsx` differed only in case: fine in the sandbox, the build broke on macOS and with it every push from there | #428 |
| 18./19.12. | The session being read jumped to another section when it began to work. Held in place, it then stayed under Working after it had ended, and showed below a folded heading | #432, #447 |
| 19.12. | A click on a row selected it and folded its children; hours later picking only selects again | #439, #446 |
| 19.12. | A click into the chat closed it: hidden views stay mounted, and each one's button listened for clicks outside | #442 |
| 20.12. | The factory view needed eleven more pull requests on its first day: "waiting on you" stood there four times, the orchestrator's word was clipped in a side card, planning and stale checks were missing, only the small word "open" could be clicked | #459, #467, #470 to #474, #476 to #478, #480, #482 |
| 20.12. | A fresh build read "working" while nothing on the page moved: the minutes in which the orchestrator splits the work had no step | #478 |
| 20.12. | About 80 separators were set too tight, noticed by the owner again and again | #471 |
| 20.12. | README screenshots, help texts and diagrams still showed the view before | #475, #481 |
| 14.12. | Sidebar redesign: seven mock versions in 45 min. The mock ignored code merged hours before ("Die spec pille haben wir erst gerade wegoptimiert … schaue dir den code an"), showed one of two sidebar views, and invented a parent row ("Ein einfacher build darf kein parent haben.") | #358 |
| 14.12. | A build from a spec demanded a typed message, which then became the session's title. The owner: "which is stupid. Why would you do that?" A leftover, not a decision | #357 |
| 15.12. | Nesting a simple build's specs hid state: an ended or failed revision under a folded build showed nowhere, a pinned spec could no longer be unpinned | #372, #386 |
| 19.12. | The MCP form allowed only lower-case names and wanted "Bearer" typed into the secret field. Neither had a reason ("Das war keine bewusste Idee"); a second pull request and release followed | #438, #444 |
| 19.12. | "Mark done" is hidden, not disabled, on a busy session; the UI and the server judge busy differently | Open |
| 20.12. | The factory's branch went word → icon → removed → chip in 2.5 h; the run card's 40 px time column cut an earlier day to "18.1…" | #467, #468, #470, #474 |

**From now on:**

- First a mock with a real, long session, then pick a direction, then build.
- On a question of principle, look at variants side by side instead of merging them one after the other.
- An indicator must say what to do. Otherwise leave it out.
- The picked mock is the spec. Acceptance is a page with mock and app side by side; each deviation needs the owner's yes.
- Missing data gets built; the picture is not cut to fit. "Done" means seen in a real session.
- The same thing sits in the same place in every view. A dialog appears once it can be clicked.
- A test that pins a UX rule can freeze a wrong one. When fixes circle, question the rule.
- Replacing a view: list what the old one showed, and decide for each item whether it moves or goes.
- Say a thing once per page. A step that takes minutes needs a sign of life.
- A repeated remark on style becomes a test, as the separators did. README, help and diagrams belong to the change.
- A shape the owner picks gets its reason written beside the code; otherwise the next session reverses it.
- Folding children away lifts their unseen end or failure onto the parent.
- An option the owner did not ask for needs a reason, or it stays out.

## 3. Sandbox, image and gate

The sandbox behaved differently from a development machine, and that showed only in use. The slow gate and the move to
one shared sandbox cost the most.

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 28.11. | Host setup blocked IPv6 for every container network and assumed a fixed firewall chain name | Blocked on the sandbox bridge only; setup asks | #7, #8 |
| 28./29.11. | The helper model's key was renamed three times | The library's own names | #14, #17, #18 |
| 3.12. | A gate looked dead for about 10 min: 3-core quota, cold caches, no sign of life | All cores, shared caches, visible run time | #48 |
| 3. to 6.12. | Worktrees, containers, caches and old releases piled up | Archive cleans up, plus a janitor | #55, #83, #111 |
| 5.12. | The move to one sandbox left dead code and settings behind | Two clean-up rounds | #80, #82 |
| 6.12. | A fresh clone had no hook; a push went out without a gate | Setup installs the hook | #108 |
| 6. to 9.12. | The database was instrumented by the race detector: 75 s instead of 9 s. The exception first held in the gate only | Exception for agents too | #107, #232 |
| 6.12. | The agent was root in effect, through the container service | Rootless service; root follows no links | #137, #148, #153 |
| 9./10.12. | Heavy commands should wait for each other, but none was ever held: chains not recognised, threshold too high | Chains are split; threshold 60, then 35, then 30 | #236, #248, #256, #260 |
| 10.12. | PDFs could not be read, other tools were missing | Added to the image | #238 |
| 10.12. | Image built from a stale checkout | The script pulls first | #251 |
| 11. to 17.12. | Migration numbers collided with master: schedules needed four rebases (0049 to 0053), the system page two, egress descriptions one | Rebase and renumber each time | #262, #275, #312 |
| 11. to 17.12. | Extra gate rounds for patch coverage below 75 %, commit subjects over 76 characters, lint and gofmt the implementer never ran | Briefs name the full lint and format run | #287, #340, #392, #405, #409 |
| 12.12. | The test browser was installed, but agents did not find it | Links in the usual places | #314 |
| 12.12. | A duplicate label kept the stack from starting | Label removed | #329 |
| 12. to 17.12. | Push gate measured at 3 to 10 min (3m13s, 3m51s, 4m58s, 6m46s, 9m56s); under load 36 to 45 it passed 15 min | Measured, see section 5 | |
| 13. and 16.12. | A change in ship blocked every push in Flow: first a CI template drift, then new lint rules (G125, G102) on code unchanged since 12.12. Two sessions fixed the same thing in parallel | Fix a blocker that hits every session once, in one place | #340, #392, #393 |
| 13.12. | The UI ships with the server at once, the sandbox host only after an idle restart; running sessions showed a half-new view | Known | |
| 13. and 17.12. | A skill that writes into its own folder dirtied the config checkout; the sync then refused every fast-forward, the global rules stopped updating | The skill's files ignored | |
| 16./17.12. | No live check outside the sandbox: a local server answers every area with `not_implemented`. Settings, chat tools and the plan-check card were checked in a harness, the Flow chat shipped without a run against a real agent | Known | #388, #394, #405, #409 |
| 17.12. | The diagram skill cannot render or export: the image lacked Python Playwright | Python Playwright in the image, on the same browsers | |
| 16.12. | A subagent was told to run the tests three times under the race detector: about 20 min of waiting, although the push runs the whole suite anyway | Changed packages once, the rest is the gate's | #396 |
| 19.12. | The backup held 9.4 GB, almost all of it rebuildable: dependencies and gate output | Left out; git objects stay, unpushed branches live only there | #454 |
| 19.12. | Parallel sessions share one test server. A build without another branch's migrations ran on its database and no session could be created | Agree who installs; only builds that hold every migration applied there | |
| 20.12. | A new rule in ship (the weekday of dependency updates) blocked every push again | Every repository follows by hand | #468 |
| 15./16.12. | Parallel sidebar sessions collided: a rebase and a second gate (5m5s, then 6m36s), the next day 4 conflicts | Rebase each time | #372, #386 |
| 19.12. | The daily image build named a YAML tool by its command name. The distribution's package of that name is a different program and quotes the value, so every nightly run would have published. The first run on the host then refused: the tool was missing, setup only warns. The owner kept it as vital for a build server | The script accepts only the intended tool; installed by hand | #450 |
| 19.12. | The same build: the first review found 9 defects (settings missing in the timer unit, a switched-off timer turned on again by setup, no start timeout, a lock held for good). Fix round 1 refused settings setup had accepted before, and only after the host was already changed. Review 10 findings, follow-up 8; the last fixes and a missing manifest line shipped unreviewed | Round 2 narrowed the refusals and moved them first | #450 |
| 19.12. | A deploy swaps only Flow's image; the timer and host scripts need a root run by hand, and each script change publishes and rebuilds the sandbox once | Known, by design | #450, #452 |
| 19.12. | Extra gate rounds again: a commit subject of 77 characters; lint and format left out by the review-fix round (two commits); master moved under 3 shared files | Rebase and gate again | #438, #456 |
| 19./20.12. | Push gate at 6m2s, 6m50s, 7m35s, 8m24s, 9m18s, 9m46s and once over the 10 min push timeout; AGENTS.md still says about 4 min, and an agent quoted that to the owner | Corrected on 23.12. | #438, #441, #444, #450, #467 |
| 23.12. | Every one of these collisions was answered with "rebase and gate again", so nobody saw the pattern: parallel sessions on the same files race for the merge, and each merge makes the others' gates worthless. One pull request went through three gates after the go. The owner had to point it out | Sessions on the same files land one after another (`flowd land`) | #533 |

**From now on:**

- Check a new tool in the image where the agent looks for it, with the agent's environment.
- Set thresholds after measuring, and log why a decision was made from the start.
- Whatever creates an artifact also says who deletes it.
- A unit brief names the complete check: tests, lint, format, coverage, commit subject.
- Pin the tools of the gate; a bump in ship must not turn every other repository red.
- Check an outside tool or setting in its source before proposing it: a package can share a name with another program, a plausible key can do nothing.
- A change that needs something on the host installs or checks it itself; done is the first run on the host.
- A fix that tightens validation keeps accepting what was accepted before.
- Measure the gate again when its time drifts, and size the push timeout from the measurement.
- The same workaround noted a third time is a defect: look for its cause.

## 4. Provider adapters and turns

Providers start work by themselves, report ends in a different order and change with their versions. The model "one
message, one turn, one end" did not hold.

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 30.11. | Subagents ran in the background; the turn ended before them, cost and files were missing | Calls forced to the foreground | #30 |
| 2.12. | Work the agent started itself belonged to no turn | Own turns with an origin | #40, #41 |
| 2.12. | Thinking blocks were logged empty | Display requested explicitly | #47 |
| 3.12. | After a reconnect, steps counted twice and turns closed early | The old run is recognised | #52 |
| 6.12. | An own client name made the provider answer with a billing error | The SDK's own value | #104 |
| 6.12. | Plans ignored the language setting; the first fix hit the wrong place | The rule names the plan and its file | #105, #123 |
| 7.12. | The rule for background tasks existed three times | One table, typed events | #154, #163 |
| 8. to 10.12. | A message into a running turn lost its usage and could run twice | The stop waits for the result | #209, #246 |
| 10.12. | A foreign result ended the user's turn after 10 ms | The result is matched to its turn | #252 |
| 11.12. | The second provider loads every tool fully into the context, the first on demand | Archive search without a tool | #269 |
| 12.12. | Every deploy during a turn of the second provider cut that turn off | No reconcile before the first environment push | #315 |
| 12.12. | A model's plan is listed at price 0, so its turns show as unpriced; after a new key the provider's server restarts up to 10 min later | Known | #308 |
| 13.12. | Started sessions loaded the lead's tools, which Flow then refused; the first cut also removed tools a started session may use | Lead tools only in top-level sessions | #340 |
| 13. to 15.12. | Every byte of the note and tool texts costs on every request: the note at 604 bytes has no slack, a prompt grew 150 characters instead of 70 | Budgets per tool, enforced by test | #331 |
| 16.12. | A subagent's tool results arrive without `tool_use_result` (0 of 23 against 59 in the main session) | Lines counted from the call's input | #400 |
| 16.12. | A model alias moved to a new version; the effort levels pinned for it had been measured on the old one | No effort set | #388 |
| 17.12. | MCP results above 25'000 tokens are cut; `"properties": null` in a schema can sink the whole tool list | Chat tool budget from 128 to 60 KiB | #409 |
| 17.12. | In auto mode the classifier may decide a call without asking `canUseTool`; a hard limit needs a hook before the tool runs. The subagent tool is now called `Agent` | Hook | #405 |
| 17.12. | The classifier refused merely listing deploy targets as possibly destructive | Known | |
| 17.12. | The second provider refused a unit midway as "high risk" | The unit resumed | |
| 17.12. | "The answer no longer streams": in 94 of 189 answers with thinking, the text came less than 0.3 s after the thinking block. Not Flow | A wait indicator | #416 |
| 19.12. | On the second provider, tool denials did not reach every child session, and withdrawn messages or prompts were lost at a shutdown | Both fixed in the sweep | #453 |
| 19.12. | MCP servers now reach the agent at start; an older agent version ends every session there, even with no server, and has no fallback | Open | #438 |
| 19.12. | An MCP server that asks for input or a sign-in mid-call hangs or fails: such requests are handled nowhere | Open | |
| 19.12. | A running session never picks up a server added later, and cannot see from inside which servers its project has; the agent first looked in the wrong config. The owner: "Warum ist das so? Ich habe es konfiguriert" | Known: a new session after activating | #438 |

**From now on:**

- Record the provider's behaviour first, then build the adapter. Check again at every version.
- If review keeps finding new cases at the same seam, the approach is wrong. Stop instead of patching.
- Remove things everywhere: contract, API, stored values.
- Pin versions, never aliases, where a measurement depends on them.

## 5. Tests under load

From 4. to 13.12. the gate kept turning red without the code under test being wrong. Fixing single tests did not help.
Waiting for the event and a smaller suite did.

| Date | What happened | PR |
| --- | --- | --- |
| 4.12. | UI tests asserted before the effect had run | #69, #70 |
| 5.12. | A shell test and four backend tests depended on machine and scheduling | #76, #92 |
| 6.12. | Four rounds against tests that failed only under load | #118, #119, #127, #138 |
| 6.12. | About 84 supervisor tests failed as root | #124 |
| 7.12. | Two checks at once made every run red. Since then deadlines only guard against hangs | #161, #166, #170 |
| 9./10.12. | Sign-in and composer tests failed with two checks running | #225, #240 |
| 11.12. | Released ports, terminal size, one request too many | #293, #294 |
| 11.12. | The owner, angry about more flaky tests despite written rules, rejected longer timeouts and then timer seams in production code | #294, #301 |
| 11./12.12. | Reproduction needed real load: 8 parallel runs stayed green, a CPU burner plus 16 runs gave about 2 red in 50. One "flake" was a real race | #293, #298 |
| 12.12. | More deadlines and ports, then fake clocks | #298, #301, #303 |
| 12.12. | Suite cut by 55 %: `make check` from 3:40 to 1:17, coverage from 88 to 78 % (Go) and 98 to 86 % (UI) | #305 |
| 12.12. | Five tests with a fixed date would have failed from the next day on; two sessions fixed them in parallel | #332 |
| 13.12. | Two tests failed on the hosted runners and blocked every dependency update: ext4 there reuses a freed inode at once, tmpfs and btrfs don't | #346 |
| 11. to 17.12. | Names of red gate tests were lost in at least five sessions: no gate log, only filtered output kept | |
| 17.12. | The flowd fake ended the stream on a kill, the real flowd keeps it open; that hid a chat stuck at running | #405 |
| 19.12. | Tests failed at random under load or hung for 30 s: the client used the process-wide HTTP connection pool, and another test's server closed its connections | #441 |
| 19.12. | A red gate, taken for a flaky test, was an old bug: a message sent while a release tag was being read went out without the release | #457 |
| 19.12. | Tests called a closed server's port; a parallel test's server took it over, and it showed as a data race in an unrelated test | #441 |
| 19.12. | Three more races found on the way (a row written before the unit stopped, a fake replaying a turn); afterwards 2800 runs green | #441 |
| 19.12. | One listed flake did not reproduce in over 3000 runs; the old message was not kept, and the path logs its errors where the test throws them away | Open |
| 19.12. | A push went red after 10 min; the shortened output lost the test's name once more | Open, #444 |
| 19.12. | Timer and deadline seams in production code were still there 8 days after the owner rejected them | #456 |

Some red tests showed real bugs: lost last lines of output (#166), a missing context limit (#133), a wrong terminal size
(#301), a message without its release (#457).

**From now on:**

- No sleep and no wall-time bound as an assertion. Test time itself with a fake clock.
- One test per mechanism instead of permutations of rare cases.
- Treat a flaky test as a possible product bug first.
- Reproduce under real load before fixing; keep the full output of a red gate.
- Check origin/master first: several flakes proposed for a fix were already fixed there.
- A fake behaves like the real thing on the path under test.
- No process-wide state in a client under test: its own transport, its own port held until the end.
- A path that only logs its errors gets a test that keeps the log; otherwise the next red leaves no trace.

## 6. Speed

Slow was rarely the computing. It was needless work: sending the whole log, waiting out pauses, starting services.

| Date | What was slow | What helped | PR |
| --- | --- | --- | --- |
| 2./3.12. | Opening a session replayed its whole history | A "caught up" signal, last sessions kept in memory | #43, #56 |
| 6.12. | About 3 s until a message to a stopped session showed; 2 s were a poll interval | Poll faster, show the message at once | #94 |
| 10.12. | Composer and header still jumped through old turns | History applied in one step | #250 |
| 10.12. | A mode change started a stopped host | The change is held until the next start | #254 |
| 10.12. | Thinking estimates were 78 % of a long session's events | One per thinking phase | #255 |
| 11.12. | The log went over the wire uncompressed; the first version left out the streams of all things | Compression for streams too | #268, #270 |
| 11.12. | 6.5 s until a long session's last answer | Load the end first: 0.24 s. Waiting cards came a pull request later | #272, #273 |

**From now on:** measure where the time goes first, on a real long session.

## 7. Egress and secrets

The network lock came before it was known what Flow itself and the gate need.

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 6.12. | Secrets could land in the event log in plain text | Masked before writing | #106 |
| 12.12. | Every push asked for the vulnerability scanner's database | Allowed by default | #300 |
| 12.12. | The lock was on, but its status still showed an old check | Check on demand | #302 |
| 12.12. | A rule from a question without a session read "added by hand" | An own column for asked rules | #306 |
| 12.12. | Flow's own preview hosts raised a question, and a yes would not have helped | Allowed without asking | #316 |
| 12.12. | After a rule was removed its hosts still showed as refused | The log goes with the rule | #325 |
| 13.12. | Numbered sibling hosts each needed their own answer (GitHub's job logs: 140 blob hosts). A wildcard on the whole blob domain was refused: anyone can open an account there and move data out. `*` inside the label matches any characters, the owner's choice against the review's warning | A pattern in the first label | #344 |
| 13. to 17.12. | The nightly dependency run could not bump Claude Code three times: the checksum bucket and go.dev answer 403 from the sandbox. Once the sums were computed from the npm binaries instead | Open | #369, #385 |
| 17.12. | Host descriptions come from the helper model and can be steered from inside the sandbox by a host name that sounds trusted; they show unmarked above "always allow" | Open | #312 |
| 17.12. | Sessions started before the lock was switched on have no proxy setting; their traffic shows with no origin | Not fixed, the owner's choice | |
| 12.12. | The lock stayed off through several rounds. `EGRESS_LOCK` is read from the call's environment, not from `.env`, where the settings before it had gone; the script ran through and did not say that it had set no lock | The complete call in one line | |
| 19.12. | Listeners that failed on a settings change opened the direct way out, past deny rules, until a retry | Fails closed | #456 |
| 19.12. | Every session runs as the same user, so any session can read every other's MCP headers; activation per project limits visibility, not access | Known, the owner's choice | #438 |
| 19.12. | The same sweep: the preview's origin check skipped requests without fetch metadata, a deploy to an unlisted target skipped the ownership check, a terminal env file could mint an MCP token, a rotated refresh token was lost at shutdown | Fixed | #453, #456 |
| 19.12. | A read-only API token could read secrets in titles, recaps and run reports; only the session log was masked | One place masks the whole answer | #453 |

**From now on:** walk the whole path by hand before building. Let a new lock ask for what it does
not know. When it fails, it fails closed, and a setup script says what it did not do.

## 8. Cost, figures and diffs

Figures were right in the simple case and wrong as soon as subagents, a resume, a rebase or a long turn came in.

| Date | What was wrong | PR |
| --- | --- | --- |
| 6.12. | After a rebase the diff showed everything that had reached master since | #129 |
| 8.12. | The token total left out subagents and was smaller than the sum of its models | #191 |
| 8./11.12. | The first turn after a resume had no split by model; a second case came three days later | #195, #284 |
| 9.12. | A one-line session showed 101 changed files; after the first fix still +80 −50 instead of +1 −1 | #216, #218 |
| 10.12. | Savings were missing as soon as one turn had no cost | #247 |
| 12./13.12. | The running turn was missing from cost and time | #310, #349 |
| 19.12. | An orchestrated session's spend on the top model was blamed on the orchestrator reading its context again at every wait. Measured on three sessions (35.60 $ on that model): the code review 69 %, writing the orchestrator's cache 18 %, its output 8 %, reading the cache 4 %, waits that ran out about 1 %. The `code-review` skill runs on its caller's model, which nothing showed. It now runs in a subagent on Opus | |
| 20.12. | Summary and cost popover showed different totals for one build: each read the usage on its own, and the summary left out the planning | #476 |
| 20.12. | A subagent's share came from one pot over all models, so a search on a small model cost more than everything that model had used | #476 |
| 13.12. | A merge is recorded only in the course; the pull request metering and the worktree's state never read "merged", so "sessions with a merge" left out implementer sessions | #354 |

What the measurement showed about the prompt cache (Fable 5.2, subscription, from the `costUsd` Claude Code reports; how
the subscription's limit weighs tokens is not known):

- A cache write costs 80 times a read in the main thread (1 h lifetime), 50 times in a subagent (5 min). Output costs
  200 times a read. A large warm context is cheap; a cold one is not.
- A 600 s wait at 186k tokens of context costs 4 to 5 cents and keeps the cache warm. Ending the turn instead saves only
  that, and once a unit takes over an hour the whole context is written again: 1.80 to 3.50 $.
- The same happens when the owner writes to a session after hours, and once after 51 minutes, probably because an MCP
  server had been added in between: a changed tool list loses the cache.
- `turn.ended` tells who spent it: `usage` is the main thread alone, `models` everything. The difference on the session's
  model is work that runs on it unnoticed.
- Opus against Fable on one diff, same level: three of Fable's four findings, all the plain defects; the fourth was a
  question to the owner. One sample, no proof.

**From now on:**

- Check every new figure against a real session with subagents, a resume and a rebase.
- One figure, one function: two places that show it must not compute it twice.
- Split a cost by who spent it before changing anything; the plausible explanation was 1 % of the bill.
- A skill, subagent or tool that calls a model: know which one, and show it.
- Measure the variant that will run, not the cleanest one: the prompt cache needs tools, role text and working
  directory byte for byte the same.

## 9. Release and deploy chain

Release and deploy run through ship, its agent on the server and public registries. Each of them failed at least once,
and each time it looked like Flow.

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 13.12. | Flow's own target read `outside_stacks`; release 0.1.204 was built but not rolled out | Host configuration | |
| 13. to 17.12. | Every self-deploy answers `flowd_unreachable` while Flow restarts; about 45 s later the status says done. Seen in ten sessions, each explained it anew | Expected, not a bug | #339, #367 |
| 13. to 17.12. | A deploy without a release restarts the same image; parallel sessions released the same master, numbers jumped and one run went red over another's tag | Known | #352 |
| 16.12. | The public image registry refused the runners (authentication, then 429) three times; the release failed | ship pulls from a mirror | #397 |
| 17.12. | ship's agent kept its image id from start-up; after a prune every deploy failed, Flow stayed on 0.1.209 while 0.1.210 to 0.1.212 were released. A release cannot fix a deploy | ship deploys by digest; the agent restarted by hand | |
| 14. to 17.12. | Twice the owner saw the old version after a deploy: browser cache | Known | |
| 18. to 20.12. | ship could not release: the vulnerability scan refused a binary copied from another image, for which no fixed build existed | Findings in copied binaries only warn; own code and base image still block | |
| 19./20.12. | The auto-mode classifier blocks the deploy tool. The owner said "merge und release": 73 min on the old version until "Deploy". The unattended dependency run released 0.1.310 and deployed 5 h later. Another session stayed blocked after "deploy" and went through only on "deploy, ich verlange es", 22 min after the release. 23.12.: the unattended run released 0.1.350, never deployed it | A deploy of the version the session released itself skips the classifier; the owner deploys a release with a click, no agent in it | #444, #467 |
| 20.12. | Four red release runs: ship refuses a release whose head is no longer master. Two pull requests merged a minute apart, and dependency updates auto-merged during a run of about 8 min | Dispatched again; no guard | |
| 19./20.12. | 42 releases (0.1.284 to 0.1.325) in about 46 h, one per pull request; 13 on 20.12. for factory and spec page changes alone | | |

**From now on:** a deploy is done when the new version answers, not when the call returns. Anything that runs only
occasionally (a pruned image, a registry limit) is tested before it is relied on. Release on a quiet master; a release
the owner asked for must not depend on a classifier's mood.

## 10. Unattended runs and GitHub

Scheduled runs act without the owner watching. Whatever they misread goes out.

| Date | What went wrong | What fixed it |
| --- | --- | --- |
| 13.12. | A run merged #334, #336, #337 and #343 with a red CI check; it took a local check as the gate | The prompt: the CI check on the exact head commit, never merge past red |
| 13.12. | Dependency PRs were assigned to the owner although green: a 5 s job looked green next to a red gate, and after the first merge the others failed as not mergeable | ship sorts out the noise; the first diagnosis was wrong |
| 13.12. | `@dependabot rebase` sent by GitHub Actions is refused; Dependabot rebases at its next scheduled run, up to a week later | An overlap check instead |
| 13.12. | GitHub reports `mergeable UNKNOWN` right after a merge, not mergeable right after a force-push; the poll intervals were guessed | Known |
| 13.12. | Template copies in 22 repositories needed a rollout for every change; during the rollout one push went to the wrong default branch | A reusable workflow in ship |
| 20.12. | The owner read the red release runs as an unmaintained dependency failing every update; three question rounds searched Flow and ship. The cause was lint rule G125 in another of the owner's repositories, four days after it had blocked Flow | Open; the session ended at an unanswered question |
| 20.12. | The scheduled dependency triage found nothing twice, each run at a full session's base cost; the cost per target cannot be read from inside the sandbox | Known, the owner's choice: build nothing |
| 19./20.12. | Neither dependency run compared the pinned checksums against upstream, and the base image pins could not be checked at all | Open |

Dependabot also closes and reopens pull requests on its own after a merge; a triage run expects that.

## 11. Working with the owner

Found only in the archived sessions: what cost the owner time while talking to the agents.

| What went wrong | Seen |
| --- | --- |
| The owner had to ask for a mock again and again; the agent wrote three plan versions or started the build instead | 11. to 13.12., several sessions |
| The owner said "the goal is deploy" in about a dozen sessions; agents stopped at "push?", "merge?" or "release?" | 12. to 18.12. |
| A bare "y" or "all fine" was read as a yes to several open recommendations, or as decisions the agent had made itself | #364, 16./17.12. |
| Review edge cases went to the owner unfiltered, in jargon, without impact and likelihood; the obvious answer was not proposed | #295, 12. and 17.12. |
| The state came only on request: "released?", "reviewed?", "done?". One unattended release was started and not watched | #278, 11. to 13.12. |
| A cancelled plan approval left the session idle for 72 min | 13.12. |
| Wrong diagnoses before looking: parallel sessions blamed although none touched the file; a contract rebuild proposed where docs/events.md already explained the behaviour | #370, #377 |
| A plan of rules instead of the goal: "an update within a few hours" replaced a list of conditions, and the plan reviewer caught a rule the owner had already rejected | 17.12. |
| "Done" meant two things: the last turn ended, or the sidebar's done shelf; the chat nearly archived sessions still needed. A list capped at 50 without saying so | #418 |
| Claims made without looking: a database the tests never needed, a file "I cannot change" that could be changed at the first try, menus that do not exist | 5./6.12. |
| Files were changed while the owner was copying them to the server by hand; one setting took three commits | 5.12. |
| The reason for a fast-filling usage limit changed with every reply, because the figures of two accounts were mixed and parts of the owner's text were passed over. It was never proven | 19.12. |
| A variant was built while the owner was still choosing between four | #470 |
| Still after the rule: "Y und release deploy", "merge, release, deploy", "ziel ist deploy" after "Soll ich den Branch pushen …?" | #357, #358, #450 |
| A bare "ResuME" was read as the option not recommended: merge now, gap later | #355 |
| In MCP planning the owner overrode three recommendations (document only the manual way, on in every project, two transports); a bare "/mcp" cost a question round. The owner: "Ja also das ist schon sehr unkomfortabel gelöst" | #438 |
| A plan named an outside product the owner had cited as a model. The owner: never name an outside product anywhere, nor that the owner cited one | #438 |
| A risk raised about a control the owner no longer has: "Effort ist doch gar nicht mehr wählbar"; the implementer's model had to be named by the owner and was codified five days later | #358, #451 |
| A plan promised more removal than it delivered; the plan check found it removed a field still needed | #372 |
| "Dafür verbraten wir immer wieder unnötig viel zeit": mocks had been moved out of the worktree by hand four times before the fix | #361 |

**From now on:**

- Once the owner names the goal, the chain runs to it; ask only at a real fork.
- A question to the owner carries impact, likelihood and a recommendation, in plain words.
- Report the end state unasked: merged, released, deployed, with version.
- Read code and docs before estimating or diagnosing; ask for the screenshot first.
- Say what is measured and what is assumed. After a correction, start from the owner's text, not from the old theory.
- A file handed to the owner is final.
- Never name an outside product in a plan, a commit, a pull request or the repository.
- A bare short answer to several options is no choice; ask again.
- A chore done by hand the second time gets fixed for good.

## Patterns across areas

| Pattern | Seen in | Answer |
| --- | --- | --- |
| Symptom patched, not the cause | Course, flaky tests | At the second fix in the same place, stop and question the design |
| Merged too early | Course view, icons, draft row, reviewer roles, spec sessions | Try a mock or a real session first |
| Constraint overlooked | Stored secrets, preview hosts, subagents in plan mode | The plan names the guard or rule it touches |
| Only the simple case built | Second repository, resume, restart, self-deploy, reconnect | These five are a fixed list for every review |
| Same rule in several places | Background tasks, the sidebar's work fold | One definition or shared fixtures |
| Cause not visible | Gate that looked dead, waiting heavy commands, lost gate output | Log why a decision was made |
| A test pins a wrong rule | Course order, plan check order | Test the rule on data; when fixes circle, question the test |
| An outside update blocks everyone | Lint rules from ship, registry limits, a pruned image | Pin versions; fix it once, in one place |
| The goal is lost on the way | Deploy after release, mocks before plans | The owner's goal is the end of the chain |
| Half removed, half finished | A sweep after two weeks (#453, #456) found about 45 mostly small bugs, API fields nothing filled, helpers kept twice and drifting apart | Remove the whole path at once; a sweep after a phase of fast changes |
| Only the success path built | Typed text gone after a failed send, an archive cut short by a reload, clean-up steps skipped when one fails | Walk the failure of each step in the review |
| One sibling fixed | Plan and question at the idle stop, masking in the log but not in titles | Search for the other users of the mechanism before closing |
| The last fix round ships unreviewed | #358, #386, #450, #452 | The acceptance check on the host or the app covers it |
| One release per small pull request | Factory view, sidebar, 42 releases in 46 h | Collect a round of corrections on one branch |
| Sessions work against each other | "Continue here", sidebar rebases | Look at running sessions before touching a shared feature |

## Sources

1860 commits and 482 pull requests up to 20.12.2026, plus the 141 archived sessions of 11. to 20.12. in the project's
`.history` and a selection of the local sessions of 29.11. to 20.12. Pull request texts are the main source; commits were searched for fixes and reversals, the sessions for
what a pull request does not show: corrections, wrong diagnoses, rounds lost. A date is that of the pull request or the
session, not of the day the bug was made. Bugs found before a merge are covered only where a session records them.
