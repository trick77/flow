// An orchestrator session's course: one stamp per step, from what Flow saw,
// and the merge guard. Owned by the course area.
export const course = {
  label: "Course",
  stamped: "{{done}} of {{total}} stamped",
  guardOff: "Merge guard off",
  guardOffTitle:
    "The merge guard is off for this project: merges run without the stamps.",
  round: "round {{n}}",
  step: {
    plan: "Plan",
    mock: "Mock",
    plan_check: "Plan check",
    units: "Units",
    code_review: "Code review",
    fixes: "Fixes",
    gate: "Gate",
    merge: "Merge",
    release: "Release",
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
  },
  // The step's short line in the strip; the state word when none fits.
  sm: {
    planDone: "approved {{at}}",
    planRunning: "being drafted",
    mockRunning: "awaiting your look",
    mockDone: "accepted with the plan",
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
  },
  // The popover's rows.
  fact: "Fact",
  source: "Source",
  commit: "Commit",
  time: "Time",
  level: "Level",
  nothingYet: "Nothing seen yet.",
  sourceOf: {
    plan: "Your plan approval",
    mock: "An HTML page the orchestrator wrote before the approval",
    plan_check: "The plan-reviewer run",
    units: "Implementer runs since the approval",
    code_review: "The code-review skill call and its end",
    fixes: "Implementer runs after the review",
    gate: "git: the branch's remote ref at HEAD, with a pre-push hook installed",
    merge: "The merge command and its exit",
    release:
      "The release command and its exit (a workflow run, a release or tag push); not the run on GitHub",
  },
  why: {
    fixes:
      "Fixes after the review are shown, not reviewed again: one review per build.",
    gateStale: "Commits came after this push. The gate never saw HEAD.",
    gateOff:
      "The repository has no pre-push hook, so a push runs no gate. Only the review is required.",
  },
  footnote:
    "A stamp is what Flow saw: your approvals, the agent's tool calls with their result, git. Never what the agent says it did.",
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
