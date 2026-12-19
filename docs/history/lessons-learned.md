# Lessons learned

What went wrong while Flow was built, what was tried and dropped, and what follows from it. Period: 26.11. to
18.12.2026, releases 0.1.0 to 0.1.283, plus the cost measurement of 19.12. Dates are 2026, numbers are pull requests of this repository.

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

| Area | Incidents | of which reversed or rebuilt |
| --- | --- | --- |
| 1. Course and orchestration | 43 | 7 |
| 2. UI and session view | 27 | 17 |
| 3. Sandbox, image, gate | 24 | 2 |
| 4. Provider adapters and turns | 24 | 3 |
| 5. Tests under load | 15 | 0 |
| 6. Speed | 7 | 0 |
| 7. Egress and secrets | 11 | 1 |
| 8. Cost, figures, diffs | 7 | 0 |
| 9. Release and deploy chain | 6 | 0 |
| 10. Unattended runs and GitHub | 5 | 0 |
| 11. Working with the owner | 9 | 0 |

One incident per cause, even when several pull requests belong to it; picked and sorted by hand, so the figures are
approximate. First place depends on the grouping: course (23) and roles (20) count as one area. Apart, the UI leads.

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

### Dropped before the merge

Never merged, but proposed or built inside a session first.

| Tried | Why it was dropped | Instead |
| --- | --- | --- |
| Archive search as a tool or full-text index | Full-text search finds too much; the second provider loads every tool into the context up front | Archived threads as files in `.history`, searched with grep (#269) |
| Flaky tests fixed with longer timeouts and sleeps, then with timer seams in production code | The owner rejected both: no production change for the sake of a test | Fake clocks and `testing/synctest` |
| Skills link via a temporary name, chown and rename | A chown run as root by name can be redirected | A direct symlink |
| The ship course as its own type | Estimated in hours; reading the code turned it into days, about 2000 lines of state hang on the step logic | Withdrawn a minute after the owner approved it |
| Merging dependency updates only on an unchanged master, `@dependabot rebase` otherwise | Dependabot refuses a rebase request from GitHub Actions | An overlap check on the changed files |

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

**From now on:**

- For every step, name the source that proves it. No proof, the step stays open.
- Build must-rules as guards; let the prompt only explain them.
- Always check: second repository, rebase merge, self-deploy, restart, failed run.
- Test an order on the data, never only in the component that draws it.
- Never pipe a push or a gate; its exit code decides the next step.

## 2. UI and session view

17 of the 27 incidents are rebuilds, not bugs. Much was built and merged before it was judged on a real session. Besides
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

**From now on:**

- First a mock with a real, long session, then pick a direction, then build.
- On a question of principle, look at variants side by side instead of merging them one after the other.
- An indicator must say what to do. Otherwise leave it out.
- The picked mock is the spec. Acceptance is a page with mock and app side by side; each deviation needs the owner's yes.
- Missing data gets built; the picture is not cut to fit. "Done" means seen in a real session.
- The same thing sits in the same place in every view. A dialog appears once it can be clicked.
- A test that pins a UX rule can freeze a wrong one. When fixes circle, question the rule.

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
| 17.12. | The diagram skill cannot render or export: the image lacks Python Playwright | Open | |

**From now on:**

- Check a new tool in the image where the agent looks for it, with the agent's environment.
- Set thresholds after measuring, and log why a decision was made from the start.
- Whatever creates an artifact also says who deletes it.
- A unit brief names the complete check: tests, lint, format, coverage, commit subject.
- Pin the tools of the gate; a bump in ship must not turn every other repository red.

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

Some red tests showed real bugs: lost last lines of output (#166), a missing context limit (#133), a wrong terminal size
(#301).

**From now on:**

- No sleep and no wall-time bound as an assertion. Test time itself with a fake clock.
- One test per mechanism instead of permutations of rare cases.
- Treat a flaky test as a possible product bug first.
- Reproduce under real load before fixing; keep the full output of a red gate.
- Check origin/master first: several flakes proposed for a fix were already fixed there.
- A fake behaves like the real thing on the path under test.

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

**From now on:** walk the whole path by hand before building. Let a new lock log only at first and derive the list from
that.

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
- Split a cost by who spent it before changing anything; the plausible explanation was 1 % of the bill.
- A skill, subagent or tool that calls a model: know which one, and show it.

## 9. Release and deploy chain

Release and deploy run through ship, its agent on the server and public registries. Each of them failed at least once,
and each time it looked like Flow.

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 13.12. | Flow's own target read `outside_stacks`; release 0.1.204 was built but not rolled out | Host configuration | |
| 13. to 17.12. | Every self-deploy answers `flowd_unreachable` while Flow restarts; about 45 s later the status says done. Seen in ten sessions, each explained it anew | Expected, not a bug | #339, #367 |
| 13. to 17.12. | A deploy without a release restarts the same image; parallel sessions released the same master, numbers jumped and one run went red over another's tag | Known | #352 |
| 16.12. | Docker Hub refused the runners (authentication, then 429) three times; the release failed | ship pulls from a mirror | #397 |
| 17.12. | ship's agent kept its image id from start-up; after a prune every deploy failed, Flow stayed on 0.1.209 while 0.1.210 to 0.1.212 were released. A release cannot fix a deploy | ship deploys by digest; the agent restarted by hand | |
| 14. to 17.12. | Twice the owner saw the old version after a deploy: browser cache | Known | |

**From now on:** a deploy is done when the new version answers, not when the call returns. Anything that runs only
occasionally (a pruned image, a registry limit) is tested before it is relied on.

## 10. Unattended runs and GitHub

Scheduled runs act without the owner watching. Whatever they misread goes out.

| Date | What went wrong | What fixed it |
| --- | --- | --- |
| 13.12. | A run merged #334, #336, #337 and #343 with a red CI check; it took a local check as the gate | The prompt: the CI check on the exact head commit, never merge past red |
| 13.12. | Dependency PRs were assigned to the owner although green: a 5 s job looked green next to a red gate, and after the first merge the others failed as not mergeable | ship sorts out the noise; the first diagnosis was wrong |
| 13.12. | `@dependabot rebase` sent by GitHub Actions is refused; Dependabot rebases at its next scheduled run, up to a week later | An overlap check instead |
| 13.12. | GitHub reports `mergeable UNKNOWN` right after a merge, not mergeable right after a force-push; the poll intervals were guessed | Known |
| 13.12. | Template copies in 22 repositories needed a rollout for every change; during the rollout one push went to the wrong default branch | A reusable workflow in ship |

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

**From now on:**

- Once the owner names the goal, the chain runs to it; ask only at a real fork.
- A question to the owner carries impact, likelihood and a recommendation, in plain words.
- Report the end state unasked: merged, released, deployed, with version.
- Read code and docs before estimating or diagnosing; ask for the screenshot first.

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

## Sources

1606 commits and 425 pull requests up to 18.12.2026, plus the 107 archived sessions of 11. to 18.12. in the project's
`.history`. Pull request texts are the main source; commits were searched for fixes and reversals, the sessions for
what a pull request does not show: corrections, wrong diagnoses, rounds lost. A date is that of the pull request or the
session, not of the day the bug was made. Bugs found before a merge are covered only where a session records them.
