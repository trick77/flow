// An orchestrator session's course: its steps, from what Flow saw, and the
// merge guard. Owned by the course area.
export const course = {
  // A step's marker in the stream.
  mark: {
    // A step of one repository; an en space each side of the middot.
    inRepo: "{{name}} · {{repo}}",
  },
  st: {
    // A step's version (plan, spec).
    version: "v{{n}}",
    // A step's passes, when more than one.
    times: "×{{n}}",
    // A units or fixes step's runs done of all, as the sidebar counts.
    units: "{{done}}/{{total}}",
  },
  // An orchestrated session's finished cycles before the current one.
  earlier_one: "Earlier: {{count}} cycle",
  earlier_other: "Earlier: {{count}} cycles",
  // The four stations a step stands at.
  station: {
    planning: "Planning",
    workshop: "Workshop",
    inspection: "Inspection",
    shipping: "Shipping",
  },
  // The word beside a step that is not done.
  stamp: {
    pending: "not yet",
    running: "running",
    you: "you",
    ci: "in CI",
    stale: "stale",
    open: "open",
    missing: "missing",
    refused: "refused",
    failed: "failed",
    overridden: "your pass",
    // Covered by the owner's word (go), not reached yet.
    next: "next",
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
    // A pass nobody answered, one not every reviewer did, one Flow cannot
    // tell of.
    noAnswer: "The review gave no readable answer.",
    partAnswer: "No objections, but not every reviewer answered.",
    noneRecorded: "No objections recorded.",
    why: "why: {{text}}",
    change: "change: {{text}}",
    // What the plan writer made of an objection (its mark's name).
    taken: "taken",
    rejected: "rejected",
    // Heads a reviewer's objections when its model is not known.
    reviewer: "Reviewer",
    // As many reviewers raised the same point.
    models_one: "{{count}} model",
    models_other: "{{count}} models",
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
  // The line in the open marker where the course waits on the owner. An en
  // space each side of a middot.
  wait: {
    mockReview: "Waiting on you · look at the mock",
    plan: "Waiting on you · approve the plan",
    merge: "Waiting on you · merge next",
    release: "Waiting on you · release next",
    deploy: "Waiting on you · deploy next",
    // A deploy nothing waits on, offered (a session that never deployed).
    deployOffer: "Released · deploy when you want",
    deployOfferMerged: "Merged · deploy when you want",
  },
  // The task alone: in the factory's Next card, whose page says already that
  // it waits on the owner, and for a step that is offered only.
  waitBare: {
    mockReview: "Look at the mock",
    plan: "Approve the plan",
    merge: "Merge next",
    release: "Release next",
    deploy: "Deploy next",
  },
  // How far the owner's word goes from a merge or release wait: the steps
  // still to come as one chain, a Go that sends it. The sub-line says in
  // words what will happen; plain spaces around its middot (small text).
  go: {
    go: "Go",
    how: "How far",
    through: "through {{step}}",
    // The sub-line's parts, in the chain's order.
    merges: "merges #{{pr}}",
    mergesPlain: "merges",
    mergesIn: "merges #{{pr}} in {{repo}}",
    mergesPlainIn: "merges {{repo}}",
    releases: "releases",
    releasesIn: "releases {{repo}}",
    // A release the repository's own CI cuts after the merge.
    ciReleases: "CI releases",
    ciReleasesIn: "CI releases {{repo}}",
    deploys: "deploys",
    deploysTo: "deploys to {{target}}",
    and: ", ",
    // A step the chain holds past the selection.
    offersRelease: "release is offered after",
    offersDeploy: "deploy is offered after",
    sep: " · ",
    // What Go through Deploy sends: nothing on the server starts a turn when
    // a release is out, so the agent stays in its turn to carry it through.
    mergeReleaseDeploy:
      "Merge #{{pr}}, release and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    mergeReleaseDeployPlain:
      "Merge, release and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    mergeReleaseDeployIn:
      "Merge #{{pr}} in {{repo}}, release {{repo}} and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    mergeReleaseDeployPlainIn:
      "Merge {{repo}}, release it and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    // The repository's CI cuts the release.
    mergeDeployCi:
      "Merge #{{pr}} and deploy. Stay in this turn until the deploy is done: wait for the release in CI to finish, then deploy.",
    mergeDeployCiPlain:
      "Merge and deploy. Stay in this turn until the deploy is done: wait for the release in CI to finish, then deploy.",
    mergeDeployCiIn:
      "Merge #{{pr}} in {{repo}} and deploy. Stay in this turn until the deploy is done: wait for {{repo}}'s release in CI to finish, then deploy.",
    mergeDeployCiPlainIn:
      "Merge {{repo}} and deploy. Stay in this turn until the deploy is done: wait for {{repo}}'s release in CI to finish, then deploy.",
    // No release in the cycle.
    mergeDeploy:
      "Merge #{{pr}}, then deploy. Stay in this turn until the deploy is done.",
    mergeDeployPlain:
      "Merge, then deploy. Stay in this turn until the deploy is done.",
    mergeDeployIn:
      "Merge #{{pr}} in {{repo}}, then deploy. Stay in this turn until the deploy is done.",
    mergeDeployPlainIn:
      "Merge {{repo}}, then deploy. Stay in this turn until the deploy is done.",
    releaseDeploy:
      "Release and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    releaseDeployIn:
      "Release {{repo}} and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
    deploy: "Deploy. Stay in this turn until the deploy is done.",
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
    deploy: "Deploy",
    // Go through Release from a merge: the text sent.
    mergeRelease: "Merge and release",
    // Through Merge, or a release alone: the text sent, and the button of a
    // chain of one step.
    merge: "Merge #{{pr}}",
    mergePlain: "Merge",
    release: "Release",
    // With more than one repository in the cycle: the text names it, so the
    // orchestrator knows which one.
    mergeReleaseIn: "Merge #{{pr}}, then release {{repo}}",
    mergeReleasePlainIn: "Merge, then release {{repo}}",
    mergeIn: "Merge #{{pr}} in {{repo}}",
    mergePlainIn: "Merge {{repo}}",
    releaseIn: "Release {{repo}}",
  },
  // The check of a build against its spec's acceptance criteria: its word on
  // each, and its line under a merge that waits (small text: plain spaces
  // around its middots). The ...Text are what the buttons send.
  acc: {
    met: "met",
    not_met: "not met",
    changed: "changed",
    not_checked: "not checked yet",
    extras: "Built, but not in the spec",
    defects: "Seen, but in no criterion",
    screenshot: "Screenshot",
    lead: ": ",
    all: "Show all",
    less: "Show less",
    fix: "Ask for a fix",
    fixText:
      "Bring {{ids}} in line with the approved spec, push, and have the acceptance check run again.",
    again: "Check again",
    againText:
      "Have the acceptance check run again: work came after the last one. Then tell me what it found.",
    check: "Check it",
    checkText:
      "Have the acceptance check run against the approved spec, then tell me what it found.",
  },
  // What a waiting merge's diff shows, under its line: the verdict (look: its
  // parts joined as one sentence, "Adds a dependency."), a row per finding,
  // and on opening a row why it matters (why).
  risk: {
    none: "Nothing delicate in this change.",
    serious: "This build changed its own checks.",
    look: "{{parts}}.",
    part: {
      checks_changed: "changes how it is checked",
      tests_removed: "removes tests",
      dependency_added: "adds a dependency",
    },
    // A row's mark in words, for screen readers.
    srRed: "Serious: ",
    srGold: "Look here: ",
    floor: "Coverage floor lowered from {{from}}\u00a0% to {{to}}\u00a0%",
    patchFloor:
      "Patch coverage floor lowered from {{from}}\u00a0% to {{to}}\u00a0%",
    stepRemoved: "Check step removed: {{name}}",
    raceOff: "Race detector switched off",
    lintOff: "Lint switched off",
    uiOff: "UI checks switched off",
    waiver: "Waiver added: {{name}}",
    gateRemoved: "Gate configuration removed",
    patchSkipped: "Patch coverage switched off by a commit message",
    stepChanged: "Check step changed: {{name}}",
    settingChanged: "Check setting changed: {{name}}",
    testsRemoved_one: "{{removed}} test removed, {{added}} added",
    testsRemoved_other: "{{removed}} tests removed, {{added}} added",
    dependency: "New dependency {{name}} {{to}}",
    dependencyNote:
      "Not in the project before. A version bump of something already used is not shown.",
    files_one: "{{n}} file",
    files_other: "{{n}} files",
    more: "and {{n}} more",
    size: "{{files}}, +{{added}} −{{removed}}",
    fine: "Read from the diff. It holds nothing.",
    why: {
      floor_lowered:
        "The build is checked less strictly than the work before it.",
      step_removed: "One of the checks every push ran is gone.",
      check_off: "A check every push ran no longer runs.",
      waiver_added: "A rule of the gate no longer applies to this path.",
      gate_removed: "Nothing checks a push any more.",
      patch_skipped: "New lines were not held to the coverage rule.",
      checks_changed: "What a push is checked by is different now.",
      tests_removed: "Fewer tests guard this code than before.",
      dependency_added: "Code from outside the project ships with this change.",
    },
  },
  // In the composer's bar: on whom the course waits.
  who: {
    you: "waiting on: you",
    nobody: "waiting on: nobody",
    working: "working",
    // While the owner's word stands: how far it goes.
    workingThrough: "working, through {{step}}",
    // The same on a phone: its pulsing dot says working.
    through: "through {{step}}",
  },
  step: {
    mock: "Mock",
    mock_review: "Mock review",
    plan: "Plan",
    plan_check: "Plan check",
    units: "Build",
    code_review: "Code review",
    fixes: "Fix",
    acceptance: "Acceptance",
    gate: "Gate",
    merge: "Merge",
    release: "Release",
    deploy: "Deploy",
    spec: "Spec",
  },
  // A spec session's Build step, kept in the UI (the course has no such
  // step): the ways to build the approved plan, and where it went.
  build: {
    simple: "One model",
    simpleText:
      "For smaller changes: one agent, you ask for review, merge and release in the chat",
    orchestrated: "Orchestrated",
    orchestratedText:
      "For larger changes: split into parts, code review and spec check run by themselves",
    start: "Start build",
    // The choices, for a screen reader.
    choices: "Ways to build it",
  },
  state: {
    pending: "not yet",
    running: "Running",
    done: "Done",
    stale: "Stale",
    missing: "Missing",
    refused: "Refused",
    overridden: "Overridden by you",
    off: "No gate",
    none: "no plan this round",
    // A repository whose own CI cuts the release once merged, or a release
    // workflow the session dispatched, its run still to end.
    ci: "releasing in CI",
    // The gate's last run on HEAD, or a dispatched release's run.
    failed: "Failed",
  },
  // The marker's fact; the state word when none fits. An en space each
  // side of a middot.
  sm: {
    sep: " · ",
    mockReviewWait: "waiting on you · look at the mock",
    planWait: "waiting on you · approve the plan",
    mergeWait: "waiting on you · #{{pr}} ready",
    mergeWaitNoPr: "waiting on you · merge next",
    // The same at a station of the factory's run.
    mockReviewBare: "look at the mock",
    planBare: "approve the plan",
    mergeBare: "#{{pr}} ready",
    mergeBareNoPr: "merge next",
    // The plan version the last check read; stale: a newer one came since.
    read: "read v{{v}}",
    readStale: "read v{{read}} · v{{v}} is not checked",
    noObjections: "no objections",
    objections_one: "{{count}} objection",
    objections_other: "{{count}} objections",
    // After that count: those the plan writer worked into the plan, and those
    // it gave no verdict on, all of them or some.
    taken: "{{count}} taken",
    notRated: "not rated",
    notRatedN: "{{count}} not rated",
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
    // The acceptance check: the criteria met (of those checked, when one
    // failed), then each that is not, then each not checked.
    acceptAll_one: "{{count}} criterion met",
    acceptAll_other: "all {{count}} criteria met",
    acceptOf: "{{met}} of {{total}} met",
    acceptMet: "{{count}} met",
    acceptOne: "{{id}} {{word}}",
    acceptOpen: "{{count}} to look at",
    acceptUnchecked: "{{count}} not checked yet",
    acceptExtras: "{{count}} not in the spec",
    acceptDefects_one: "{{count}} defect seen",
    acceptDefects_other: "{{count}} defects seen",
    acceptStale: "from before the last changes",
    acceptRunning: "checking the build against the spec",
    acceptMissing: "not checked against the spec",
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
    checkMissing: "a reviewer's answer is missing or unreadable",
    // In the build from that spec: approved all the same.
    checkNone: "v{{v}} was not checked",
    unitsRunning_one: "{{count}} unit started",
    unitsRunning_other: "{{count}} units started",
    unitsDone_one: "{{count}} unit done",
    unitsDone_other: "{{count}} units done",
    reviewDone_one: "{{count}} finding · {{at}}",
    reviewDone_other: "{{count}} findings · {{at}}",
    reviewDoneNoCount: "ran {{at}}",
    reviewMissing: "no review after the last unit",
    // Fixes came after a review with many findings, or one whose output was
    // cut: one more review is due.
    reviewStale_one: "{{count}} finding · fixes not reviewed yet",
    reviewStale_other: "{{count}} findings · fixes not reviewed yet",
    reviewStaleNoCount: "output cut · fixes not reviewed yet",
    fixesUnreviewed: "fixes not reviewed yet",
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
  cardTitle_one: "Merge refused: {{count}} check missing for {{head}}",
  cardTitle_other: "Merge refused: {{count}} checks missing for {{head}}",
  // With several repositories: the one the refused merge was in.
  cardTitleIn_one:
    "Merge in {{repo}} refused: {{count}} check missing for {{head}}",
  cardTitleIn_other:
    "Merge in {{repo}} refused: {{count}} checks missing for {{head}}",
  cardTitleInNoHead_one: "Merge in {{repo}} refused: {{count}} check missing",
  cardTitleInNoHead_other:
    "Merge in {{repo}} refused: {{count}} checks missing",
  missingGateIn: "Gate: not passed on {{repo}}'s HEAD",
  cardBody:
    "Flow stopped the agent's merge and told it what is missing. It waits for the checks or your pass.",
  missingReview: "Code review: none ran after the last unit",
  missingSecondReview:
    "Code review: {{count}} findings, the fixes after it were not reviewed",
  missingSecondReviewCut:
    "Code review: its output was cut, the fixes after it were not reviewed",
  missingGate: "Gate: not passed on {{head}}",
  haveReview: "Code review ran on {{commit}}",
  haveGate: "Gate passed on {{commit}}",
  askReview: "Ask for the code review",
  askSecondReview: "Ask for one more review",
  askPush: "Ask for a new push",
  // Without the commit, which overrideFine names: the side column is narrow.
  override: "Merge anyway, once",
  overrideFine:
    "Your pass holds for {{head}} only and stays on record. A new commit needs the checks again.",
  overrideFailed: "The pass did not reach the session. Try again.",
  messageFailed: "The message did not go out. Say it yourself in the chat.",
  // What the card's buttons send to the orchestrator.
  askReviewText:
    "Flow's merge guard refused the merge: no code review ran after the last unit. Run the code review, fix what it finds, push, then merge.",
  askSecondReviewText:
    "Flow's merge guard refused the merge: the fixes after the code review were not reviewed. Run one more code review of the whole diff at level medium, fix what it finds, push, then merge.",
  askPushText:
    "Flow's merge guard refused the merge: the gate has not passed on HEAD. Push the branch so the pre-push gate runs, then merge.",
  askPushTextIn:
    "Flow's merge guard refused the merge in {{repo}}: the gate has not passed on its HEAD. Push its branch so the pre-push gate runs, then merge.",
  overrideTextIn:
    "I let {{head}} in {{repo}} through Flow's merge guard. Run the merge again.",
  overrideText:
    "I let {{head}} through Flow's merge guard. Run the merge again.",
} as const;
