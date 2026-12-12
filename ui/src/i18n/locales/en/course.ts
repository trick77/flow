// An orchestrator session's course: one stamp per step, from what Flow saw,
// and the merge guard. Owned by the course area.
export const course = {
  label: "Course",
  stamped: "{{done}} of {{total}}",
  // The station list: a row per station, the session's items inside.
  st: {
    earlier: "Earlier",
    earlierFact: "Before this cycle",
    earlierMerged: "merged #{{pr}}",
    earlierReleased: "released {{version}}",
    label: "{{name}}: {{fact}}",
    round: "round {{n}}",
    passes: "{{n}} passes",
    // The divider before a station's later pass, inside its body.
    roundN: "Round {{n}}",
    passN: "Pass {{n}}",
    // Over the owner's messages, the agent's texts and the cards.
    talk: "Conversation",
    // The station's work line; en spaces around the middot.
    work_one: "Work · {{count}} step",
    work_other: "Work · {{count}} steps",
  },
  // The status box above the composer: where the course stands, the
  // checklist of its stations, the next step as buttons.
  box: {
    label: "Course status",
    complete: "Course complete",
    stations: "Stations · {{done}} of {{total}}",
    lookGood: "Looks good, write the plan",
    merge: "Merge",
    mergeRelease: "Merge and release",
    mergeReleaseConfirm: "Merge and release? Click again",
    release: "Release",
    releaseConfirm: "Release? Click again",
  },
  // What the box's buttons send to the orchestrator.
  boxText: {
    lookGood: "The mock looks good. Write the plan.",
    merge: "Merge the PR.",
    mergeRelease: "Merge the PR, then release.",
    release: "Release.",
  },
  guardOff: "Merge guard off",
  guardOffTitle:
    "The merge guard is off for this project: merges run without the stamps.",
  mode: {
    you: "Waits for you",
    machine: "Waits for the gate",
    work: "Working",
  },
  since: "for {{d}}",
  nowWhy: {
    approval: "A tool call waits for your approval.",
    plan: "The plan waits for your approval.",
    question: "A question waits for your answer.",
    child: "A session the orchestrator started waits for you.",
    refused:
      "Flow refused the merge: a stamp is missing. It waits for the stamp or your pass.",
    stopped:
      "The orchestrator stopped here. The course goes on with your next message.",
    gate: "A git push runs, and the pre-push gate inside it.",
    children:
      "The sessions it started work. The orchestrator goes on with their reports.",
  },
  actor: {
    push: "git push",
    pushWhat: "pre-push gate",
    session: "session",
  },
  step: {
    mock: "Mock",
    mock_review: "Mock review",
    plan: "Plan",
    plan_check: "Plan check",
    units: "Units",
    code_review: "Code review",
    fixes: "Fixes",
    gate: "Gate",
    merge: "Merge",
    release: "Release",
    deploy: "Deploy",
  },
  state: {
    pending: "Not yet",
    running: "Running",
    done: "Stamped",
    stale: "Stale",
    missing: "Missing",
    refused: "Refused",
    overridden: "Overridden by you",
    off: "No gate",
    none: "no plan this round",
  },
  // The station's fact; the state word when none fits.
  sm: {
    planDone: "approved {{at}}",
    planRunning: "being drafted",
    mockRunning: "being built",
    mockDone: "built {{at}}",
    mockReviewRunning: "awaiting your look",
    mockReviewDone: "accepted with the plan",
    checkDone: "reviewed {{at}}",
    unitsRunning_one: "{{count}} unit started",
    unitsRunning_other: "{{count}} units started",
    unitsDone_one: "{{count}} unit done",
    unitsDone_other: "{{count}} units done",
    reviewDone_one: "{{count}} finding · {{at}}",
    reviewDone_other: "{{count}} findings · {{at}}",
    reviewDoneNoCount: "ran {{at}}",
    reviewMissing: "no review after the last unit",
    reviewOverridden: "skipped, your override",
    fixes_one: "{{count}} run after the review",
    fixes_other: "{{count}} runs after the review",
    gateDone: "passed {{at}}",
    gateDoneNoTime: "passed on HEAD",
    gateRunning: "running since {{at}}",
    gateStale: "HEAD moved after the push",
    gatePending: "not pushed yet",
    gateOff: "no pre-push hook",
    mergeDone: "#{{pr}}",
    mergeDoneNoPr: "merged {{at}}",
    mergeRefused: "refused",
    mergeOverridden: "your pass, merge next",
    releaseDone: "started {{at}}",
    deployDone: "deployed {{at}}",
  },
  // The refusal card.
  cardTitle_one: "Merge refused: {{count}} stamp missing for {{head}}",
  cardTitle_other: "Merge refused: {{count}} stamps missing for {{head}}",
  cardBody:
    "Flow stopped the agent's merge and told it what is missing. It waits for the stamps or your pass.",
  missingReview: "Code review: none ran after the last unit",
  missingGate: "Gate: not passed on {{head}}",
  haveReview: "Code review ran on {{commit}}",
  haveGate: "Gate passed on {{commit}}",
  askReview: "Ask for the code review",
  askPush: "Ask for a new push",
  override: "Merge anyway, once for {{head}}",
  overrideFine:
    "Your pass holds for {{head}} only and stays on the stamp. A new commit needs the stamps again.",
  overrideFailed: "The pass did not reach the session. Try again.",
  messageFailed:
    "The message to the orchestrator did not go out. Tell it yourself in the chat.",
  // What the card's buttons send to the orchestrator.
  askReviewText:
    "Flow's merge guard refused the merge: no code review ran after the last unit. Run the code review, fix what it finds, push, then merge.",
  askPushText:
    "Flow's merge guard refused the merge: the gate has not passed on HEAD. Push the branch so the pre-push gate runs, then merge.",
  overrideText:
    "I let {{head}} through Flow's merge guard. Run the merge again.",
} as const;
