// An orchestrator session's course: one stamp per step, from what Flow saw,
// and the merge guard. Owned by the course area.
export const course = {
  // A step's marker in the stream and its row on the slip.
  mark: {
    // A step of one repository; an en space each side of the middot.
    inRepo: "{{name}} · {{repo}}",
  },
  st: {
    // A step's version on the slip (plan, spec).
    version: "v{{n}}",
    // A step's passes on the slip, when more than one.
    times: "×{{n}}",
  },
  // The work order: the slip beside the stream, the stations row above it
  // on a narrow pane.
  wo: {
    label: "Work order",
    // The mark where this session works on the order (not on the session
    // the owner talks to).
    here: "this session",
    hereUnit: "this session: {{unit}}",
    // The stations row's short mark.
    hereShort: "here",
    // A unit revealed in the lead's own stream.
    shown: "shown: {{unit}}",
    // The stations row's button, for a screen reader.
    row: "Work order: {{station}}, {{step}}",
    rowPlain: "Work order",
    // The slip's foot: the order's earlier cycles.
    earlier_one: "Earlier: {{count}} cycle",
    earlier_other: "Earlier: {{count}} cycles",
    earlierReleased_one: "Earlier: {{count}} cycle, released {{version}}",
    earlierReleased_other: "Earlier: {{count}} cycles, released {{version}}",
  },
  // The work order slip's four stations.
  station: {
    planning: "Planning",
    workshop: "Workshop",
    inspection: "Inspection",
    shipping: "Shipping",
  },
  // A step's stamp on the slip; done prints its time, done without one
  // this word.
  stamp: {
    done: "done",
    pending: "not yet",
    running: "running",
    you: "you",
    ci: "in CI",
    stale: "stale",
    missing: "missing",
    refused: "refused",
    overridden: "your pass",
  },
  // What a marker's step produced, after its talk. An en space each side of
  // a middot.
  res: {
    round: "Round {{n}}",
    openPreview: "Open preview",
    accepted: "Accepted with the plan",
    rounds_one: "{{count}} round",
    rounds_other: "{{count}} rounds",
    // The plan check's passes, one tab each.
    checkPasses: "Plan check passes",
    checkPass: "Pass {{n}}",
    noObjections: "No objections.",
    why: "why: {{text}}",
    change: "change: {{text}}",
    colUnit: "Unit",
    colTitle: "Title",
    colFiles: "Files",
    colLines: "Lines",
    colTime: "Time",
    unit: "U{{n}}",
    unitsAll_one: "{{count}} unit",
    unitsAll_other: "{{count}} units",
    unitsOf: "{{done}} of {{total}} done",
    // After the sums when a started session's figures are not seen.
    seen: "seen",
    notSeen: "not seen by this host",
    passes: "Code review passes",
    passCount: "Pass {{n}} · {{found}}",
    passClean: "Pass {{n}} · clean",
    passRunning: "Pass {{n}} · running",
    passCut: "Pass {{n}} · cut",
    noFindings: "No findings.",
    noFindingsAt: "The pass at level {{level}} reported none.",
    noFindingsPlain: "The pass reported none.",
    reading: "Reading the diff at level {{level}}",
    readingPlain: "Reading the diff",
    since: "since {{at}}",
    cut: "The output was cut: this list may be incomplete.",
    more_one: "{{count}} more not listed",
    more_other: "{{count}} more not listed",
    findingsNoList_one: "{{count}} finding, none readable",
    findingsNoList_other: "{{count}} findings, none readable",
    run: "Run {{n}}",
    gatePassed: "Gate passed",
    onHead: "on HEAD",
    branchTo: "{{branch}} → {{base}}",
    gateDone: "gate passed",
    mergedBy: "merged by {{method}} {{at}}",
    merged: "merged {{at}}",
    releaseOk: "release command ok",
    // A release no command of the session made: a tag on origin holds the merge.
    releaseTag: "tag found on origin",
    found: "found {{at}}",
    started: "started {{at}}",
    runLink: "run {{id}}",
    // The spec marker of a build started from a spec.
    specFrom: "Planned and approved in its spec session",
    openSpec: "Open spec session",
    sep: " · ",
  },
  // The line in the open marker where the course waits on the owner, and
  // its buttons. A button's label is also the message it sends. An en
  // space each side of a middot.
  wait: {
    mockReview: "Waiting on you · look at the mock",
    plan: "Waiting on you · approve the plan",
    merge: "Waiting on you · merge next",
    release: "Waiting on you · release next",
  },
  // A spec session's plan check read an older plan than the one waiting.
  recheck: {
    line: "{{who}} read v{{read}} · v{{v}} is not checked",
    who: "The check",
    // The answer to the waiting plan that asks for the further check.
    ask: "Check again: send what changed to the same review session, then propose the plan again.",
    fine: "The same reviewer goes on: it still has v{{read}} and its objections, and reads only what changed. You can also approve without it.",
  },
  act: {
    lookGood: "Looks good, write the plan",
    askChanges: "Ask for changes",
    approve: "Approve",
    checkAgain: "Check again",
    mergeRelease: "Merge and release",
    merge: "Merge #{{pr}}",
    mergePlain: "Merge",
    release: "Release",
    // With more than one repository in the cycle: the button names it, so
    // the orchestrator knows which one.
    mergeReleaseIn: "Merge #{{pr}}, then release {{repo}}",
    mergeReleasePlainIn: "Merge, then release {{repo}}",
    mergeIn: "Merge #{{pr}} in {{repo}}",
    mergePlainIn: "Merge {{repo}}",
    releaseIn: "Release {{repo}}",
  },
  // In the composer's bar: on whom the course waits.
  who: {
    you: "waiting on: you",
    nobody: "waiting on: nobody",
    working: "working",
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
    spec: "Spec",
  },
  // A spec session's last marker, kept in the UI (the course has no such
  // step): what builds the approved plan.
  build: {
    name: "Build",
    wait: "Choose what builds it",
    // Before the spec's plan is approved.
    later: "Once the plan is approved",
    // Approved, the spec session still busy: a turn runs, or a message is
    // queued or on its way.
    finishing: "Once the spec session is idle",
    simple: "New session, simple",
    simpleText:
      "One model builds from the spec. On the spec's model, within an hour of this session's last turn, it goes on from its warm context. No steps: you ask for release or deploy when you want them.",
    orchestrated: "New session, orchestrated",
    orchestratedText:
      "An orchestrator briefs units, has them reviewed and takes them to the merge. Worth it for larger work.",
    start: "Start",
    // The choices, for a screen reader.
    choices: "Ways to build it",
    // The marker's fact once a session builds the spec.
    builtIn: "Built in {{title}}",
    built: "Built",
    // A revision's marker: its approved plan goes to the build by itself.
    willSend: "Will be sent to the build session when approved",
    sent: "Sent to the build session",
  },
  state: {
    pending: "not yet",
    running: "Running",
    done: "Stamped",
    stale: "Stale",
    missing: "Missing",
    refused: "Refused",
    overridden: "Overridden by you",
    off: "No gate",
    none: "no plan this round",
    // A repository whose own CI cuts the release once merged.
    ci: "releasing in CI",
  },
  // The marker's fact; the state word when none fits. An en space each
  // side of a middot.
  sm: {
    sep: " · ",
    mockReviewWait: "waiting on you · look at the mock",
    planWait: "waiting on you · approve the plan",
    mergeWait: "waiting on you · #{{pr}} ready",
    mergeWaitNoPr: "waiting on you · merge next",
    // The plan version the last check read; stale: a newer one came since.
    read: "read v{{v}}",
    readStale: "read v{{read}} · the plan is v{{v}}",
    objections_one: "{{count}} objection",
    objections_other: "{{count}} objections",
    unitsOf: "{{done}} of {{total}} done",
    unitsRunningN: "{{count}} running",
    unitsFailedN: "{{count}} failed",
    unitsDoneN: "{{count}} done",
    files_one: "{{count}} file",
    files_other: "{{count}} files",
    lines: "+{{added}}",
    linesBoth: "+{{added}} −{{removed}}",
    passRunning: "pass {{n}} running",
    findings_one: "{{count}} finding",
    findings_other: "{{count}} findings",
    findingsCut: "findings not counted",
    noFindings: "no findings",
    runs_one: "{{count}} run",
    runs_other: "{{count}} runs",
    afterFindings_one: "after {{count}} finding",
    afterFindings_other: "after {{count}} findings",
    gateOn: "passed on HEAD {{commit}}",
    mergedBy: "#{{pr}} merged by {{method}}",
    merged: "#{{pr}} merged",
    commits_one: "{{count}} commit",
    commits_other: "{{count}} commits",
    afterMerge: "after the merge",
    released: "{{version}} · release command ok",
    releaseOk: "release command ok",
    releasedTag: "{{version}} · tag on origin",
    planDone: "approved {{at}}",
    planRunning: "being drafted",
    mockRunning: "being built",
    mockDone: "built {{at}}",
    mockReviewRunning: "awaiting your look",
    mockReviewDone: "accepted with the plan",
    checkDone: "reviewed {{at}}",
    checkMissing: "the review gave no answer",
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
    gateOff: "no pre-push hook",
    mergeDone: "#{{pr}}",
    mergeDoneNoPr: "merged {{at}}",
    mergeRefused: "refused",
    mergeOverridden: "your pass, merge next",
    releaseDone: "started {{at}}",
    deployDone: "deployed {{at}}",
    specApproved: "approved",
  },
  // The refusal card.
  cardTitle_one: "Merge refused: {{count}} stamp missing for {{head}}",
  cardTitle_other: "Merge refused: {{count}} stamps missing for {{head}}",
  // With several repositories: the one the refused merge was in.
  cardTitleIn_one:
    "Merge in {{repo}} refused: {{count}} stamp missing for {{head}}",
  cardTitleIn_other:
    "Merge in {{repo}} refused: {{count}} stamps missing for {{head}}",
  cardTitleInNoHead_one: "Merge in {{repo}} refused: {{count}} stamp missing",
  cardTitleInNoHead_other:
    "Merge in {{repo}} refused: {{count}} stamps missing",
  missingGateIn: "Gate: not passed on {{repo}}'s HEAD",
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
  messageFailed: "The message did not go out. Say it yourself in the chat.",
  // What the card's buttons send to the orchestrator.
  askReviewText:
    "Flow's merge guard refused the merge: no code review ran after the last unit. Run the code review, fix what it finds, push, then merge.",
  askPushText:
    "Flow's merge guard refused the merge: the gate has not passed on HEAD. Push the branch so the pre-push gate runs, then merge.",
  askPushTextIn:
    "Flow's merge guard refused the merge in {{repo}}: the gate has not passed on its HEAD. Push its branch so the pre-push gate runs, then merge.",
  overrideTextIn:
    "I let {{head}} in {{repo}} through Flow's merge guard. Run the merge again.",
  overrideText:
    "I let {{head}} through Flow's merge guard. Run the merge again.",
} as const;
