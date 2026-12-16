# Idea: show an orchestrated session as a factory floor

Status: idea with mocks. The stamps, the merge guard and the four stations (as the work order slip) are built;
the floor itself is not, no plan exists for it.

## Problem

An orchestrated task always runs the same course: plan, plan check, build, code review, fixes, gate, merge,
release, open points into the next plan. Today the owner reads the whole chat to learn which phase a session is
in, and cannot tell whether a step such as the code review really ran. Most of the orchestrator's text is not
what the owner needs in this mode. The owner needs: where is the order, who talks to whom, who holds which task
and for how long, what waits for me.

Every coarse phase can loop in itself. Planning is mock, mock review, plan, plan check, clear open questions. Mock
and mock review are their own steps, looped in rounds until the owner accepts the mock with the final plan: plan
mode cannot write files, so a mock is built by a subagent under a short plan of its own, or by the orchestrator
itself. Review loops through fixes and a second review.

## Two proposals

### A. Phase strip on today's UI

`mocks/phase-strip.html`. Keeps the chat as the main view and adds:

1. the sidebar row shows the phase where the branch stands today
2. started sessions under the row are grouped by phase, each with its outcome
3. a phase strip above the timeline (variant B: a chip that opens a panel)
4. phase dividers in the timeline
5. a step opens its session, the session names its step

The mock bar switches between today and new, the two variants and twelve scenarios.

### B. Factory floor

`mocks/factory-floor.html`. A second view beside the chat (`Floor | Chat`):

- Four stations in a loop: Planning, Workshop, Inspection, Shipping. The station that holds the order is
  marked. Arrows run around the outside; the step from Shipping back to Planning is dotted, it is only taken
  when open points remain. A rework path leads from Inspection back to the Workshop.
- In the middle: the owner's office, the control room with the orchestrator, and the work order with one stamp
  per step.
- Every agent is a figure with name, role, current task and a clock. A line with a speech bubble shows who
  talks to whom right now.
- Side panel: what waits for the owner (with answer buttons), who works now, who said what to whom.
- The composer stays: it addresses the orchestrator, or the selected figure when that figure is a session.
- Scenario "Inspection skipped": the order reached Shipping without a code review. The stamp is missing and
  the owner is offered "Run the code review first".

Both mocks load the fonts from `ui/src/fonts` by relative path: open them from the checkout.

## Principle

A stamp is what Flow saw (started sessions, messages between them, tool calls, commits, approvals), never the
agent's own word. A step the agent only claims gets no stamp.

## Built: course stamps and merge guard

The stamps without the floor are built (`docs/architecture.md` "Course and merge guard", mock
`mocks/merge-guard.html`): the station list as the session's content, a refusal card.
Stamps come from the orchestrator's own log (the `code-review` Skill call, plan approval, implementer runs) and from
git at check time for the gate; no agent declaration, no MCP budget. Mock round = a cycle's first implementer runs
that write only HTML; mock accepted = the next plan proposal or approval.

The course is the session page's content ("Process first", mock `mocks/session-views.html`; the drawings that
lost are in `mocks/course-views.html`): a row per station in the parts Plan, Build, Ship, each opening to the
timeline items logged since its span began, a second pass in the same row. Open by default: the current station
and any holding a card that waits on the owner. A status box docked on the composer says where the course stands,
on whom it waits (the owner, the gate, or agents at work) and lists the stations as a checklist; while the owner is
waited on and no turn runs it offers the next step as buttons (mock accepted, merge, release; release asks twice).
A complete course folds it to one line.

The floor's four stations and its work order are built as the work order slip (`mocks/work-order.html`,
`docs/architecture.md` "Course and merge guard"): one slip per order, the same on the spec, the build and every
session they start, its steps under Planning, Workshop, Inspection, Shipping. Inspection holds the code review and
the gate, Shipping only the steps the owner's go carries (merge, release, deploy). The four replace the strip's three
phases (Plan, Code, Ship); a station is one of the four, what the paragraph above calls one is a step's pass. The
session the owner talks to is the lead, the others read-only. The sidebar row carries no bars or dots: its second line names station and step in the
slip's words ("Workshop · Units 1 of 2", "Shipping · Merge #372 waits on you").

## Open before a plan

- **Counts** such as "7 of 12 fixed" still need a declaration by the agent, which costs MCP budget.
- **Composition without sessions.** Where the orchestrator works with subagents, the figures have no session
  to open.
- **Floor as start view or second view** of an orchestrated session.
- **Plan approval and question cards** need more room than the side card; an overlay over the floor is not
  mocked.
- **Unit count during planning** is not observable. Units only show once their sessions start, as benches in
  the Workshop.
- **Proposal A** drops the branch from the orchestrated sidebar row.
- **Names.** The figures carry tool names (Crane, Torch, Gauge, …). A crime-family theme and film characters
  were tried and dropped: a hierarchy does not map onto a loop, and neither fits the product name.

## Known flaws in the floor mock

- Checked at 1440 px only; narrow widths are not handled.
- The order chip reads "PR #812" in Planning, before a pull request exists.
- The label "open points become the next order" sits in the gap between the rooms, not at its arrow.
- Unused CSS from earlier rounds (belt, crate, gate, truck) is still in the file.
