# Lessons learned

What went wrong while Flow was built, what was tried and dropped, and what follows from it. Period: 26.11. to
18.12.2026, releases 0.1.0 to 0.1.283. Dates are 2026, numbers are pull requests of this repository.

## Summary

Most rework went into the course: Flow guessed a session's state from what the agent did, instead of reading it from a
source that proves it. The UI comes second, almost only through rebuilds.

1. **Read facts, don't infer them.** Tag, CI run, gate log and remote are the truth, not the command that was seen.
2. **A rule that must hold belongs in code.** Prose in a prompt was skipped or read differently.
3. **Check the assumption first, then build.** Several solutions fell within hours to a constraint that already existed.
4. **Judge a UI direction on a real session before building it.** The course view took eight versions in a week.
5. **Tests wait for events, never for time.** Otherwise the gate turns red under load and every push costs another round.

| Area | Incidents | of which reversed or rebuilt |
| --- | --- | --- |
| 1. Course and orchestration | 31 | 6 |
| 2. UI and session view | 17 | 13 |
| 3. Sandbox, image, gate | 13 | 1 |
| 4. Provider adapters and turns | 13 | 3 |
| 5. Tests under load | 11 | 0 |
| 6. Speed | 7 | 0 |
| 7. Egress and secrets | 7 | 1 |
| 8. Cost, figures, diffs | 6 | 0 |

One incident per cause, even when several pull requests belong to it; picked and sorted by hand, so the figures are
approximate. First place depends on the grouping: course (16) and roles (15) count as one area. Apart, the UI leads.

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
| Stored secrets for sandboxes | 37 min, 15.12. | Meant to reach Flow's own API, which the egress proxy refuses by address | Nothing; removed | #376, #378 |
| Own peak-hour price for one model | 3 h, 8.12. | Would have to be removed once the provider applies it itself | The less exact figure is accepted | #203, #206 |
| "Who pays" next to the cost | same day, 8.12. | The owner knows which credential runs, and mixed use is rare | Cost only, database columns dropped | #189, #204, #205 |
| Effort choice | until 13.12. | No reason recorded | The model's default effort | #103, #174, #347 |
| Course as station containers | until 15.12. | Each station sorted by its own rules: a plan check stood above its plan | One timeline in time order, stations as markers | #307, #328, #374 |
| Recap and work order as cards in a column | under a day, 16.12. | On a common laptop pane the recap shrank to a line above the stream; three placements followed | A margin beside the stream | #389, #391, #395, #403 |
| Agent icons | 43 min, 6.12. | Restless in the sidebar, search and pickers | Pills again, later nothing | #136, #142, #347 |
| Draft row and project menus for a new session | 1 h, 6.12. | No reason recorded | The sidebar's launcher picks the project | #125, #130 |
| Recap entry list | same day, 6.12. | Added little | The recap text alone | #112, #134 |
| Token estimate while thinking | 4.12. to 6.12. | Only one provider delivered it | A plain indicator | #61, #120 |
| Preview inside the right panel | same day, 5.12. | Could not be found behind the diff toggle, and could not show a plain HTML file | Opens in a browser tab | #74, #79 |
| Warning dot on the log | until 12.12. | Lit up without saying why; most warnings need no action | No dot | #57, #58, #323 |
| A test per rare permutation | until 12.12. | 186.7k test lines against 138k of code; every extension and gate run got expensive | One test per mechanism | #305 |

## 1. Course and orchestration

The host derived gate, merge, release and deploy from commands, and the agent kept its own view beside it. From 11.12.
every deviation was patched on its own, until the state came from git, tags and CI runs and the agent was told.

### Course: wrong state of gate, merge, release, deploy

| Date | What went wrong | What fixed it | PR |
| --- | --- | --- | --- |
| 11.12. | An old gate stamp stayed while a push ran the gate again | A push shows the gate as running | #277 |
| 11.12. | Units counted as done while the implementer was still working | Counted by brief, not by first report | #285 |
| 12.12. | After a rebase merge the merge guard refused every further merge of the session | Compares content, not commit ids | #326 |
| 12.12. | Commands in a second repository counted for the first and reopened its release | Course and guard per repository | #330 |
| 13.12. | A passed gate fell back to "not yet" after the merge | State is kept at the merge | #333 |
| 13.12. | A push to another repository reset a finished release | The release reads the tags on origin | #345 |
| 13.12. | Flow deployed itself, lost the answer and left the deploy open; a second case followed a day later | A later answer is matched to its start | #339, #367 |
| 13.12. | The first cycle showed the request as "Before this cycle" | Everything before belongs to the first station | #341 |
| 15.12. | The plan check showed as running until the plan was approved | The reviewer's answer ends it | #377 |
| 15.12. | The agent did not know the release was done and wanted a second one | The host tells the agent when the state changes; the wording needed a correction | #380, #383 |
| 16.12. | A failed release was stamped green | The step waits for the CI run and can fail | #401 |
| 16.12. | Units showed +0 lines | Counted from the edit's input | #400 |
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
| 13.12. | In plan mode the mock writer wrote a plan instead of the mock | Mode is switched for that call | #353 |
| 14.12. | Mocks in the worktree blocked the push gate | Own scratch directory | #361 |
| 16.12. | An open plan expired when the host stopped after an idle hour | The plan survives the stop | #396 |
| 17.12. | A build from a spec could hang in plan mode | A build always runs in auto | #410 |

**From now on:**

- For every step, name the source that proves it. No proof, the step stays open.
- Build must-rules as guards; let the prompt only explain them.
- Always check: second repository, rebase merge, self-deploy, restart, failed run.

## 2. UI and session view

13 of the 17 incidents are rebuilds, not bugs. Much was built and merged before it was judged on a real session. Besides
the rows under [Tried and dropped](#tried-and-dropped):

| Date | What | PR |
| --- | --- | --- |
| 5.12. | An empty diff turned the whole app white; there was no error boundary | #77 |
| 6. to 8.12. | Context figure: the composer's edge, a ring with a percentage, a ring as a button | #96, #100, #194 |
| 8.12. | "Stop all" promised more than it did: changed three times | #181, #183, #186 |
| 9.12. | Long plans and questions opened at their end | #220 |
| 11. to 17.12. | Course view in eight versions: stamps, loops, stations, results, timeline, pills, work order, margin | #274, #290, #307, #328, #374, #379, #389, #403 |
| 14./15.12. | The sidebar's second line was given new content three times | #356, #371, #381 |
| 17.12. | Running work stood above the last card; the live line showed internals | #415 |
| 18.12. | Sending in the chat closes the panel on a tablet | #426 |

**From now on:**

- First a mock with a real, long session, then pick a direction, then build.
- On a question of principle, look at variants side by side instead of merging them one after the other.
- An indicator must say what to do. Otherwise leave it out.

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
| 12.12. | The test browser was installed, but agents did not find it | Links in the usual places | #314 |
| 12.12. | A duplicate label kept the stack from starting | Label removed | #329 |

**From now on:**

- Check a new tool in the image where the agent looks for it, with the agent's environment.
- Set thresholds after measuring, and log why a decision was made from the start.
- Whatever creates an artifact also says who deletes it.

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
| 12.12. | Every deploy during a turn of the second provider cut that turn off | No reconcile before the first environment push | #315 |

**From now on:**

- Record the provider's behaviour first, then build the adapter. Check again at every version.
- If review keeps finding new cases at the same seam, the approach is wrong. Stop instead of patching.
- Remove things everywhere: contract, API, stored values.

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
| 12.12. | More deadlines and ports, then fake clocks | #298, #301, #303 |
| 12.12. | Suite cut by 55 %: `make check` from 3:40 to 1:17, coverage from 88 to 78 % (Go) and 98 to 86 % (UI) | #305 |
| 12.12. | Five tests with a fixed date would have failed from the next day on | #332 |
| 13.12. | Two tests failed on the hosted runners and blocked every dependency update | #346 |

Some red tests showed real bugs: lost last lines of output (#166), a missing context limit (#133), a wrong terminal size
(#301).

**From now on:**

- No sleep and no wall-time bound as an assertion. Test time itself with a fake clock.
- One test per mechanism instead of permutations of rare cases.
- Treat a flaky test as a possible product bug first.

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
| 12.12. | Flow's own preview hosts raised a question, and a yes would not have helped | Allowed without asking | #316 |
| 12.12. | After a rule was removed its hosts still showed as refused | The log goes with the rule | #325 |
| 13.12. | Numbered sibling hosts each needed their own answer | A pattern in the first label | #344 |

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

**From now on:** check every new figure against a real session with subagents, a resume and a rebase.

## Patterns across areas

| Pattern | Seen in | Answer |
| --- | --- | --- |
| Symptom patched, not the cause | Course, flaky tests | At the second fix in the same place, stop and question the design |
| Merged too early | Course view, icons, draft row, reviewer roles | Try a mock or a real session first |
| Constraint overlooked | Stored secrets, preview hosts, subagents in plan mode | The plan names the guard or rule it touches |
| Only the simple case built | Second repository, resume, restart, self-deploy, reconnect | These five are a fixed list for every review |
| Same rule in several places | Background tasks | One definition or shared fixtures |
| Cause not visible | Gate that looked dead, waiting heavy commands | Log why a decision was made |

## Sources

1606 commits and 425 pull requests up to 18.12.2026. Pull request texts are the main source; commits were searched for
fixes and reversals. A date is that of the pull request, not of the day the bug was made. Bugs found before a merge are
not covered.
