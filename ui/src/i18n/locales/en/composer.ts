// EN is an en space, as a literal one trips the linter.
const EN = String.fromCharCode(0x2002);

// The composer: input, agent and model picker, permission modes, queue, and
// the start of a new session. Owned by the composer area.
export const composer = {
  placeholder: "Describe a task or ask a question",
  specPagePlaceholder: "Ask about the spec or say what to change",
  // The factory view: the page shows many agents, this box reaches one.
  orchestratorPlaceholder: "Message the orchestrator",
  send: "Send message",
  queue: "Queue message",
  // While a turn runs: the message goes into it, or waits until after it.
  steer: "Send to the running turn",
  queueInstead: "Queue for after the turn",
  // The send button's tooltip while a turn runs; send is one of the above.
  sendKeys: "{{send}} (Enter), interrupt & send (Ctrl+Enter)",
  stop: "Stop the running turn",
  stopTitle: "Stop the running turn (Esc)",
  stopLabel: "Stop",
  stopBackground: "Stop background work",
  queued: "Queued",
  // Handed into the running turn, not read yet.
  queuedSteer: "Sent to the running turn · read after its current step",
  // A started session's report: the host delivers it, the owner cannot
  // send or remove it.
  queuedReport: "Report · delivered when the turn ends",
  // Likewise the reply of a session this one wrote to.
  queuedReply: "Reply · delivered when the turn ends",
  // The sender line of a queued message another session sent.
  queuedFromPeer: "From another session",
  // The sender line of a revision's approved spec queued for the build.
  queuedRevision: "Revised spec",
  queueLabel: "Queued messages",
  // How many images a queued message carries.
  queuedImages_one: "{{n}} image",
  queuedImages_other: "{{n}} images",
  sendNow: "Interrupt & send",
  remove: "Remove",
  // Send now while a foreground command has run for a while: asked first.
  interruptRunning:
    "A command has been running for {{duration}}. Interrupt it?",
  interruptAction: "Interrupt & send",
  interruptConfirmLabel: "Confirm interrupt",
  cancel: "Cancel",
  // While the agent waits on a question, the composer answers it.
  answerPlaceholder: "Answer the question",
  answer: "Send answer",
  // Bash mode: "!" first runs the text as a shell command in the sandbox.
  bashPlaceholder: "Run a shell command  (Esc to leave)",
  runShell: "Run shell command",
  runLabel: "Run",
  stopShell: "Stop the shell command",
  // The "+" button's menu of what can be added to the message.
  actions: "Add to message",
  // Files attached to the next message.
  attach: "Attach images or PDFs",
  attachDrop: "Drop images or PDFs to attach",
  attachRemove: "Remove {{name}}",
  attachStranded:
    "Attachments can't be sent with a shell command. Remove them first.",
  attachTooMany: "At most 10 attachments per message.",
  attachNotImage:
    "That file is neither an image this browser can read nor a PDF.",
  attachTooLarge: "That image stays above 3.7 MB even when scaled down.",
  attachTotalTooLarge: "Attachments of one message may total 20 MB at most.",
  attachPdfTooLarge: "That PDF is larger than 15 MB.",
  // The session's first message and its images are still being sent.
  firstSending: "Sending the first message…",
  // The list of Flow's commands, open while the box holds a lone "/…".
  slashLabel: "Commands",
  slashIdea: "Keep a thought for the project, the agent never sees it",
  // "/idea …" typed into the box: kept for the project, not sent. In the
  // box's bar while typing, on the send button, under the box once kept.
  ideaFor: "Idea for {{project}}",
  ideaForNone: "Idea for this project",
  ideaStays: "stays in Flow, the agent never sees it",
  ideaSave: "Save idea",
  ideaSaved: "Idea saved for {{project}}",
  ideaSavedNone: "Idea saved",
  // A notice's title, over the idea's text: it could not be kept, and the
  // box it was typed into is gone.
  ideaNotSaved: "This idea was not saved",
  // The project's ideas under the new session's box.
  ideasOf: "Ideas for {{project}}",
  ideasHint: "Click one to put it into the box",
  ideasHintSpec: "The start of a spec",
  ideasDone: "Done",
  ideaUse: "Put into the box",
  // An open idea's button: into the box, for a build or a spec session.
  ideaTake: "Use",
  ideaTakeSpec: "Spec this",
  ideaDone: "Mark as done",
  ideaReopen: "Open again",
  ideaEdit: "Edit",
  ideaEditLabel: "Idea",
  ideaDelete: "Delete",
  // The context window's ring, last of the bar's left group after the "+" and
  // the cost icon.
  contextLabel: "Context window",
  contextUsage: "{{used}} of {{limit}} tokens in context",
  // The ring's name; usage is contextUsage's text.
  contextOpen: "Context window: {{usage}}",
  // Its popover.
  // "normally": with auto-compact off the limit is the model's window and nothing compacts.
  contextSentenceCalm:
    "{{used}} of {{limit}} tokens. At the limit the conversation is normally compacted.",
  contextSentenceWarn:
    "{{used}} of {{limit}} tokens. The limit is near; the conversation is normally compacted there.",
  contextSentenceFull:
    "{{used}} of {{limit}} tokens. The limit is all but reached; a compaction normally follows.",
  contextSentenceNoLimit: "No limit is known right now.",
  contextSentenceNoLimitUsed: "{{used}} tokens. No limit is known right now.",
  contextSentenceCompacted:
    "{{used}} of {{limit}} tokens, compacted from {{before}}.",
  contextSentenceOpenCode:
    "{{used}} of {{limit}} tokens, the model's limit. OpenCode compacts the conversation some way below it.",
  contextCompactions_one: "{{n}} compaction",
  contextCompactions_other: "{{n}} compactions",
  contextNoCompactions: "No compactions",
  contextPerTurn: "Per turn",
  contextChartTop: "full height: the limit",
  contextChartLabel_one:
    "Context at the end of {{n}} turn, {{share}} at the last",
  contextChartLabel_other:
    "Context at the end of {{n}} turns, {{share}} at the last",
  // The last turn reported no context.
  contextChartLabelBare_one: "Context at the end of {{n}} turn",
  contextChartLabelBare_other: "Context at the end of {{n}} turns",
  contextChartCaption: "Context at the end of each turn",
  // More turns than the chart draws.
  contextChartCaptionLast: "Context at the end of the last {{n}} turns",
  contextCompactedMark: "compacted",
  contextOpenCodeDrops:
    "OpenCode does not report its compactions. Where the curve drops, it compacted.",
  contextLoading: "Loading the turns…",
  contextNoTurns: "No turn has ended yet.",
  contextNoContext: "The turns reported no context.",
  contextTipTurn: `Turn {{n}}${EN}·${EN}{{time}}`,
  contextTipContext: "Context",
  contextTipOf: "{{used}} of {{limit}}",
  contextTipShare: "Share",
  contextTipCompacted: "Compacted",
  contextTipFromTo: "{{before}} → {{after}}",
  modePlan: "Plan",
  modeAuto: "Auto",
  modePlanHint: "Read and propose, no edits or commands",
  modePlanHintNoApproval:
    "No file edits. No approval step: switch the mode to go on",
  modeAutoHint: "Safe commands run, risky ones ask",
  modeAutoHintNothingAsks: "Nothing asks. Sandbox limits still apply",
  // The model and mode pickers.
  model: "Model",
  modelOf: "Model: {{model}}, {{agent}}",
  mode: "Permission mode",
  modeOf: "Permission mode: {{mode}}",
  modeCapped: "Capped by the parent session",
  modeFromSpec: "A build from a spec runs in auto",
  modelNextTurn: "Applies to the next turn",
  // The effort levels (a composition's roles): how much the agent thinks
  // before it answers.
  effortDefault: "Agent default",
  effortLow: "Low",
  effortMedium: "Medium",
  effortHigh: "High",
  effortXhigh: "Extra high",
  effortMax: "Max",
  settingsFailed: "The change was not applied.",
  // Starting a new session.
  newTitle: "New session",
  startQuestion: "What should we work on in <name>{{project}}</name>?",
  startHint:
    "Each repository gets a worktree from its default branch, on one new branch, when you start.",
  // A Claude build from a spec: it forks the spec session, or starts cold.
  startHintFromSpec:
    "Within a day of the spec's last turn, the build knows the whole conversation and goes on in its worktrees. Later, or with other repositories, it gets the plan and new worktrees.",
  startHintNoRepo: "No repository: the session works in an empty folder.",
  // One repository picked of several, and none yet.
  startHintOneRepo:
    "It gets a worktree from its default branch, on a new branch, when you start.",
  startHintPickRepo: "Which repository is it about?",
  repos: "Repositories in this session",
  // A project with one repository: nothing to choose.
  workingIn: "Working in {{repo}}",
  // The choice of all of them, and the ways to choose otherwise.
  repoBoth: "Both",
  repoEvery: "All {{n}}",
  repoSeveral: "Pick several",
  repoOne: "Pick one",
  repoNoneOnPurpose: "No repository",
  // A start without a choice.
  repoFirst: "Pick a repository first. Your text stays.",
  // More repositories than chips fit: the menu button and its menu.
  repoPick: "Pick repositories",
  repoPicked_one: "{{picked}} of {{n}} repository",
  repoPicked_other: "{{picked}} of {{n}} repositories",
  // The menu button's name; picked is repoPicked's text.
  reposOf: "Repositories in this session: {{picked}}",
  repoSearch: "Search repositories",
  repoSearchPlaceholder: "Search repositories",
  repoSearchNone: "No repository matches.",
  repoAll: "Select all",
  repoNone: "Select none",
  startPlaceholder: "Describe the task",
  // The new session's send button, naming where it starts.
  startIn: "Start in {{project}}",
  // The kind of a new session: a spec session plans (and mocks), a build
  // session writes code.
  kindLabel: "Kind of session",
  kindSpec: "Spec",
  kindBuild: "Build",
  kindSpecHint:
    "Reads and asks, writes a mock when the spec needs one. Commits nothing. Ends with a checked spec you can build from.",
  kindBuildHint:
    "Writes code. From a ready spec, or straight from your message.",
  // The kind diagrams: one key per SVG text line. SVG text does not wrap;
  // the diagrams' geometry is verified for exactly these strings. Changing
  // one means re-fitting and re-verifying the geometry.
  // Overview: the two ways from a message to shipped.
  kindDiaOrderTitle: "From your message to shipped",
  kindDiaOrderDesc:
    "Planned first, your message goes to Planning, a spec session that ends in a ready spec you approve. From there an orchestrated build passes three more stations: Workshop, Inspection, whose findings go back to the Workshop as fixes, and Shipping; a change of scope goes back to Planning. A build with one model, straight from your message or from a ready spec, is one conversation without stations, in which you ask for review, merge and release.",
  kindDiaOrderSpecFirst: "SPEC FIRST",
  kindDiaOrderDirect: "AD HOC",
  kindDiaOrderFixes: "FIXES",
  kindDiaOrderScope: "SCOPE CHANGE",
  kindDiaOrderStation: "STATION",
  kindDiaOrderMessage: "Your message",
  kindDiaOrderPlanning1: "a spec session: mock,",
  kindDiaOrderPlanning2: "plan, plan check",
  kindDiaOrderReadySpec: "Ready spec",
  kindDiaOrderReadySpecSub: "you approve",
  kindDiaOrderWorkshopSub: "units, fixes",
  kindDiaOrderInspection1: "code review,",
  kindDiaOrderInspection2: "acceptance, gate",
  kindDiaOrderShipping1: "merge, release,",
  kindDiaOrderShipping2: "deploy",
  kindDiaOrderOneModel: "One conversation",
  kindDiaOrderOneModelSub: "you ask for review, merge, release",
  kindDiaOrderShipped: "Shipped",
  kindDiaOrderLegend: "LEGEND",
  kindDiaOrderLegendOneModel: "one model",
  kindDiaOrderLegendOrchestrated: "orchestrated",
  kindDiaOrderLegendShared: "planning, for either",
  // Planning: inside a spec session.
  kindDiaSpecTitle: "Planning: inside a spec session",
  kindDiaSpecDesc:
    "The Planning station is a spec session: an optional mock and your review of it, which can send the mock back for a revision, then the plan written by the session's model and one check by other models, whose objections go back into the plan. It ends in a ready spec once you approve; your changes send the plan back before that.",
  kindDiaSpecRevise: "REVISE",
  kindDiaSpecObjections: "OBJECTIONS",
  kindDiaSpecChanges: "YOUR CHANGES",
  kindDiaSpecMock: "Mock",
  kindDiaSpecMock1: "only when the",
  kindDiaSpecMock2: "spec needs one",
  kindDiaSpecMockReview: "Mock review",
  kindDiaSpecMockReviewSub: "you",
  kindDiaSpecPlan: "Plan",
  kindDiaSpecPlan1: "split into units,",
  kindDiaSpecPlan2: "what runs at once",
  kindDiaSpecPlanCheck: "Plan check",
  kindDiaSpecPlanCheckSub: "other models, once",
  kindDiaSpecReadySpec: "Ready spec",
  kindDiaSpecReadySpecSub: "you approve",
  kindDiaSpecLegend: "LEGEND",
  kindDiaSpecOptional: "optional",
  // Factory floor: an orchestrated build, lanes by who works.
  kindDiaOrchTitle: "The factory floor: an orchestrated build",
  kindDiaOrchDesc:
    "The orchestrator takes the ready spec, reads from it which units there are and which run at once, and briefs a builder in the Workshop for each unit, independent units at the same time, checks and commits each result, and after the last unit hands the whole change to the inspector for one code review. A builder writes the fixes, then an inspector checks the result against the spec's acceptance criteria; what is not met goes back to a builder once. The gate runs on push, a red one needs a fix; merge, release and deploy follow on your go.",
  kindDiaOrchLaneOrchestrator: "ORCHESTRATOR",
  kindDiaOrchLaneBuilders: "BUILDERS",
  kindDiaOrchLaneInspector: "INSPECTOR",
  kindDiaOrchNextUnit: "NEXT UNITS",
  kindDiaOrchLastUnit: "LAST UNIT",
  kindDiaOrchNotMet: "NOT MET",
  kindDiaOrchRed: "RED",
  kindDiaOrchReadySpec: "Ready spec",
  kindDiaOrchBreakdown: "Breakdown",
  kindDiaOrchBreakdown1: "which units,",
  kindDiaOrchBreakdown2: "what runs at once",
  kindDiaOrchBrief: "Brief the units",
  kindDiaOrchBriefSub: "one brief each",
  kindDiaOrchCheck: "Check, commit",
  kindDiaOrchCheckSub: "one commit each",
  kindDiaOrchGate: "Gate",
  kindDiaOrchGateSub: "checks on push",
  kindDiaOrchShip: "Merge, release",
  kindDiaOrchShip1: "and deploy",
  kindDiaOrchShip2: "on your go",
  kindDiaOrchBuild: "Build the units",
  kindDiaOrchBuild1: "independent ones",
  kindDiaOrchBuild2: "at the same time",
  kindDiaOrchFixes: "Fix",
  kindDiaOrchFixes1: "one brief,",
  kindDiaOrchFixes2: "reviewed if 10+",
  kindDiaOrchReview: "Code review",
  kindDiaOrchReviewSub: "once, whole change",
  kindDiaOrchAcceptance: "Acceptance",
  kindDiaOrchAcceptanceSub: "against the spec",
  // The panel behind the (i) beside the kind switch: a tab per diagram, the
  // tab's general sentences under it, or the selected box's detail.
  kindInfoOpen: "What Spec and Build mean",
  kindInfoTitle: "Spec or Build",
  kindInfoClose: "Close",
  kindInfoTabs: "What to show",
  kindInfoTabOrder: "Overview",
  kindInfoTabSpec: "Planning",
  kindInfoTabOrch: "Factory floor",
  kindInfoHint: "Select a box for more.",
  kindInfoWho: "Who",
  kindInfoWhat: "What happens",
  kindInfoYou: "You",
  kindInfoBack: "Back",
  kindInfoBackLabel: "Back to the overview",
  // The general sentences; <b> marks the bold part.
  kindInfoOrderGeneral1:
    "Plan first in a <b>spec session</b>, or build straight from your message. A spec's mocks come along into the build.",
  kindInfoOrderGeneral2:
    "<b>With one model</b> it is a plain conversation without stations: you ask for review, merge and release in the chat.",
  kindInfoOrderGeneral3:
    "<b>Orchestrated</b>, from a ready spec, the task passes the stations: builders build, inspectors check, Flow records each step.",
  kindInfoSpecGeneral1:
    "A spec session <b>is the Planning station</b>: it reads the code, asks you, writes the plan and has it checked.",
  kindInfoSpecGeneral2:
    "It commits and pushes nothing; mock files are all it writes. You choose the model; the checkers follow.",
  kindInfoSpecGeneral3:
    "Approved, the plan is a <b>ready spec</b> to build from. Its mocks go along into the build.",
  kindInfoOrchGeneral1:
    "Orchestrated, <b>the factory is staffed</b>: an orchestrator runs the floor, builders build, inspectors check.",
  kindInfoOrchGeneral2:
    "<b>The builders:</b> Claude subagents (Claude only), or separate DeepSeek or MiMo sessions (Mixed), cheaper.",
  kindInfoOrchGeneral3:
    "<b>You</b> come in for questions, permissions, a change of scope, and the go. Only the orchestrator commits.",
  // Overview: the boxes' details.
  kindInfoOrderMessageName: "Your message",
  kindInfoOrderMessageWho: "You.",
  kindInfoOrderMessageWhat:
    "It starts a spec session or a build. A spec session shows its plan as a page, an orchestrated build its whole run, each with the conversation one click away; a build with one model is the conversation.",
  kindInfoOrderMessageYou:
    "Pick Spec to plan first, or Build to have one model start on the code straight away. An orchestrated build needs a ready spec.",
  kindInfoOrderOneModelName: "One conversation",
  kindInfoOrderOneModelWho: "The session's model.",
  kindInfoOrderOneModelWhat:
    "One agent writes the code, on a new branch in a worktree, straight from your message or from a ready spec. No stations and no steps to pass; the sidebar says where its work stands, such as an open pull request.",
  kindInfoOrderOneModelYou:
    "Ask for a code review, the merge and the release in the chat: none of them runs by itself. Pick the mode: {{plan}} (read and propose, no edits or commands) or {{auto}} (safe commands run, risky ones ask). A build from a spec runs in {{auto}}.",
  kindInfoOrderPlanningName: "Planning",
  kindInfoOrderPlanningWho: "A spec session: one model writes, others check.",
  kindInfoOrderPlanningWhat:
    "Reads the code and asks you. Writes a mock when the spec needs one, then the plan; other models read the plan once and object. Commits and pushes nothing.",
  kindInfoOrderPlanningYou:
    "Choose the model; the checkers follow from it. Review the mock, approve the plan. The Planning tab shows the steps.",
  kindInfoOrderReadySpecName: "Ready spec",
  kindInfoOrderReadySpecWho: "You.",
  kindInfoOrderReadySpecWhat:
    "The approved plan. It sits under the Build composer as a ready spec: Build from this. Its mocks come along into the build. A change of scope during a build comes back to you as a spec revision.",
  kindInfoOrderReadySpecYou:
    "Approve it. Then build it with one model, or orchestrated. Only orchestrated does the code review run by itself.",
  kindInfoOrderWorkshopName: "Workshop",
  kindInfoOrderWorkshopWho: "Builders, briefed by an orchestrator.",
  kindInfoOrderWorkshopWhat:
    "The code is written here, unit by unit or several at once, on a new branch in a worktree. The fixes from the Inspection are built here too. The Factory floor tab shows the steps.",
  kindInfoOrderWorkshopYou:
    "Answer questions and permissions when they come up.",
  kindInfoOrderInspectionName: "Inspection",
  kindInfoOrderInspectionWho: "Inspectors, and the repo's own checks.",
  kindInfoOrderInspectionWhat:
    "The code review reads the whole change once, when the last unit is committed and the check is green; its findings go back to the Workshop as fixes. After 10 or more findings it reads the whole change once more. Then the result is checked against the spec's acceptance criteria. Gate: the repo's own checks, run on push.",
  kindInfoOrderShippingName: "Shipping",
  kindInfoOrderShippingWho: "The orchestrator, Flow's merge guard, and you.",
  kindInfoOrderShippingWhat:
    "Merge: Flow's merge guard looks first and stops a merge whose code review or gate is missing. Release and deploy run only on your word.",
  kindInfoOrderShippingYou:
    "One control gives the go: through merge, release or deploy. Your pass is the way past a stopped merge.",
  kindInfoOrderShippedName: "Shipped",
  kindInfoOrderShippedWho: "The agent, on your word.",
  kindInfoOrderShippedWhat:
    "Merged, released or deployed, as far as your word reached. An orchestrated build shows when each step was done; new work after its merge opens a new cycle.",
  // Planning: the boxes' details.
  kindInfoSpecMockName: "Mock",
  kindInfoSpecMockWho: "The spec session.",
  kindInfoSpecMockWhat:
    "A static UI mock. Written when you ask for one, or when the spec cannot be judged without seeing it. Mock files are all a spec session writes.",
  kindInfoSpecMockYou: "Ask for one if you want to see it first.",
  kindInfoSpecMockReviewName: "Mock review",
  kindInfoSpecMockReviewWho: "You.",
  kindInfoSpecMockReviewWhat:
    "You look at the mock. It can go back for another round.",
  kindInfoSpecMockReviewYou: "Ask for changes, or let it go on to the plan.",
  kindInfoSpecPlanName: "Plan",
  kindInfoSpecPlanWho: "The session's model.",
  kindInfoSpecPlanWhat:
    "Reads the code and asks you, then writes the plan: the spec. Larger work it splits into units and says which can be built at the same time.",
  kindInfoSpecPlanYou:
    "Answer its questions. The model is the one choice you make here.",
  kindInfoSpecPlanCheckName: "Plan check",
  kindInfoSpecPlanCheckWho:
    "Other models. They follow from the writer's model and are not a choice.",
  kindInfoSpecPlanCheckWhat:
    "Read the plan once and object. The writer works in what holds.",
  kindInfoSpecPlanCheckYou:
    "Nothing to do. After a change to the plan you can ask them to check again.",
  kindInfoSpecReadySpecName: "Ready spec",
  kindInfoSpecReadySpecWho: "You.",
  kindInfoSpecReadySpecWhat:
    "Approved, the plan is a ready spec under the Build composer: Build from this. The session has committed and pushed nothing. A spec can be revised later.",
  kindInfoSpecReadySpecYou:
    "Approve, or say what to change: the plan is revised and comes back to you. Approved, build it: with one model, or orchestrated.",
  // Factory floor: the boxes' details. The compositions' names come from
  // the common namespace.
  kindInfoOrchReadySpecName: "Ready spec",
  kindInfoOrchReadySpecWho:
    "You approved it; the orchestrator takes it from here.",
  kindInfoOrchReadySpecWhat:
    "An orchestrated build starts only from a ready spec. The spec is its plan: no planning and no plan check again. Its mocks come along.",
  kindInfoOrchReadySpecYou:
    "Pick it under the composer (Build from this) and staff the factory: Orchestrated · Claude only, Mixed (DeepSeek) or Mixed (MiMo).",
  kindInfoOrchBreakdownName: "Breakdown",
  kindInfoOrchBreakdownWho: "The orchestrator.",
  kindInfoOrchBreakdownWhat:
    "Reads the spec and lays out the work. A plan of several units lists them in a table, checked along with the plan: which files each touches, what it needs, so which can run at once. Without a table the orchestrator decides that itself.",
  kindInfoOrchBriefName: "Brief the units",
  kindInfoOrchBriefWho:
    "The orchestrator: Claude, with one context for the whole build.",
  kindInfoOrchBriefWhat:
    "Writes one brief per unit; units that do not touch each other go out together. A read-only scout searches the code for it. A fix or the next unit on the same code goes to the same builder.",
  kindInfoOrchBriefYou:
    "A small correction you give is followed. A change of scope comes back to you as a spec revision.",
  kindInfoOrchBuildName: "Build the units",
  kindInfoOrchBuildWho:
    "A builder per unit. Claude only: a Claude subagent in the orchestrator's session. Mixed: a separate session on OpenCode with DeepSeek or MiMo, in the orchestrator's worktree, cheaper.",
  kindInfoOrchBuildWhat:
    "Each writes one unit from its brief, against the spec and its mocks. Units that do not touch each other are built at the same time. A builder never commits.",
  kindInfoOrchBuildYou: "Answer questions and permissions when they come up.",
  kindInfoOrchCheckName: "Check, commit",
  kindInfoOrchCheckWho: "The orchestrator.",
  kindInfoOrchCheckWhat:
    "Checks each result and commits it: one brief, one commit. Only the orchestrator commits. Then the next units, until the last one is in.",
  kindInfoOrchReviewName: "Code review",
  kindInfoOrchReviewWho: "The inspector.",
  kindInfoOrchReviewWhat:
    "One code review of the whole change, once: when the last unit is committed and the check is green.",
  kindInfoOrchFixesName: "Fix",
  kindInfoOrchFixesWho: "A builder writes them; the orchestrator commits them.",
  kindInfoOrchFixesWhat:
    "The findings go to a builder in one brief. A second review only after 10 or more findings. What the acceptance check finds not met and what a red gate shows is fixed here too.",
  kindInfoOrchAcceptanceName: "Acceptance",
  kindInfoOrchAcceptanceWho:
    "A second inspector, who has seen none of the work.",
  kindInfoOrchAcceptanceWhat:
    "Checks the result against the spec's acceptance criteria, one by one, when the spec has any. What is not met goes back to a builder once, then it checks once more.",
  kindInfoOrchAcceptanceYou:
    "See every criterion with its evidence before the merge. The check informs you, it never holds the merge.",
  kindInfoOrchGateName: "Gate",
  kindInfoOrchGateWho: "The repo's own checks.",
  kindInfoOrchGateWhat:
    "They run on push, when the orchestrator pushes the finished change.",
  kindInfoOrchShipName: "Merge, release, deploy",
  kindInfoOrchShipWho: "The orchestrator on your word, and Flow's merge guard.",
  kindInfoOrchShipWhat:
    "Flow's merge guard stops a merge whose code review or gate is missing. Release and deploy run only on your word. Flow records each step as it sees it happen.",
  kindInfoOrchShipYou:
    "Say how far: one control sends go through merge, release or deploy. Your pass is the way past a stopped merge.",
  // A build's ready specs under the box: the project's approved spec
  // sessions, one picked goes into the box as the session's spec.
  readySpecs: "Ready specs",
  readySpecsHint: "Approved, to build from",
  specBuild: "Build from this",
  specInBox: "In the box",
  fromSpecChip: "From spec: {{title}}",
  fromSpecRemove: "Take out the spec {{title}}",
  // A revision of a built spec: a spec session that starts from it.
  reviseChip: "Revises: {{title}}",
  reviseRemove: "Do not revise {{title}}",
  revisePlaceholder: "What should change in the spec?",
  reviseQuestion: "What should change in <name>{{title}}</name>?",
  reviseIn: "Write the revision",
  // The plan is the task: a message only adds to it.
  fromSpecPlaceholder: "Anything to add? (optional)",
  // With images: they go in a message, which needs text.
  fromSpecImagesPlaceholder: "Say what the images are for",
  // The model menu's note while no spec is picked: its compositions are
  // disabled.
  compositionsNeedSpec: "Orchestrating starts from a ready spec",
  // An orchestrated build was asked for, and no composition can run.
  compositionNone:
    "No composition is available. Connect its agents in Settings, or pick one model and ask for the review yourself.",
  // Under the pickers: which model does what in the orchestrated build chosen.
  whoOrchestrates: "{{model}} orchestrates",
  whoBuilds: "{{model}} builds",
  whoReviews: "{{model}} reviews the code",
  whoAccepts: "{{model}} checks acceptance",
  specQuestion: "What needs a spec in <name>{{project}}</name>?",
  specPlaceholder: "Describe what the spec should cover",
  specIn: "Write a spec in {{project}}",
  specModels:
    "No compositions here: one model writes the spec, another checks it.",
  // Fixed for a spec session, shown where Build has the mode picker.
  specTools: "Writes mocks, no commit, no push",
  specToolsTitle: "Fixed for a spec session",
  specNoModel:
    "No model can write a spec right now: the model that reads it needs a key in Settings.",
  starting: "Starting…",
  // Under the first message while the server makes the session.
  startingSession: "Starting the session…",
  agentUnavailable: "Not logged in",
  agentNoKey: "No key stored",
  noAgent:
    "No agent can run yet: store a Claude token, an Anthropic API key, a DeepSeek API key or a Xiaomi MiMo API key in Settings.",
  openSettings: "Open Settings",
  noIdentity:
    "No git identity: the agent's commits will fail until git name and email are both set.",
  openProfile: "Settings → Profile",
  // Above a new build's box, after 15 min of high CPU pressure.
  sandboxBusy: "Sandbox busy for the last 15 min. Checks will be slower.",
  sandboxBusyWorking_one:
    "Sandbox busy for the last 15 min, {{count}} session working. Checks will be slower.",
  sandboxBusyWorking_other:
    "Sandbox busy for the last 15 min, {{count}} sessions working. Checks will be slower.",
  noProject: "Create a project first: a session runs in a project.",
  newScratch: "New scratch project",
  projectsLoading: "Loading projects…",
  projectsFailed: "The projects could not be loaded.",
  // After a start whose answer did not arrive (the session may exist).
  startLostChecking: "Checking whether the session started…",
  startLost:
    "If the session started, it is in the list now. Sending again does not start it twice.",
  openProjects: "Open Projects",
  catalogLoading: "Loading agents…",
  catalogFailed: "The agents could not be loaded.",
  retry: "Try again",
  claudeAuth: "Claude credential",
  claudeAuthOf: "Claude credential: {{auth}}",
  authSubscriptionToken: "Subscription token",
  authSubscriptionLogin: "Subscription login",
  authApiKey: "API key",
  // Background tasks and foreground subagents: the chip in the bar while any
  // runs, and its popover.
  // The chip names them by kind: "1 shell · 2 workflows".
  bgShell_one: "{{n}} shell",
  bgShell_other: "{{n}} shells",
  bgMonitor_one: "{{n}} monitor",
  bgMonitor_other: "{{n}} monitors",
  bgWorkflow_one: "{{n}} workflow",
  bgWorkflow_other: "{{n}} workflows",
  bgAgent_one: "{{n}} agent",
  bgAgent_other: "{{n}} agents",
  bgJob_one: "{{n}} job",
  bgJob_other: "{{n}} jobs",
  // Between the kinds of the chip: en spaces around the middot.
  bgSeparator: `${EN}·${EN}`,
  bgChipLabel: "Running tasks: {{summary}}",
  bgRunning_one: "{{n}} running",
  bgRunning_other: "{{n}} running",
  bgStopAll: "Stop all",
  bgStopAllAria: "Stop all background tasks",
  bgStop: "Stop {{name}}",
  bgKind: {
    shell: "Shell",
    monitor: "Monitor",
    workflow: "Workflow",
    agent: "Agent",
    job: "Job",
  },
  bgToolUses_one: "· {{n}} tool use",
  bgToolUses_other: "· {{n}} tool uses",
  // A started session's row opens its view.
  bgOpenSession: "Open {{name}}",
  // A shell or Monitor row opens its output in the popover.
  bgLanding: "Waiting to land (place {{n}})",
  bgShowOutput: "Show output of {{name}}",
  bgBack: "Back to running tasks",
  bgOutputLabel: "Output of {{name}}",
  bgOutputLoading: "Reading output…",
  bgNoOutput: "No output yet",
  bgOutputUnavailable: "Output is not available in this sandbox yet",
  bgOutputFailed: "The output could not be read",
  bgEnded: "Ended",
  // The session's cost popover.
  usageOpen: "Session cost",
  usageTitle: "Session cost",
  usageLoading: "Loading the cost…",
  usageEmpty: "No turn has ended yet.",
  usageApiCost: "API cost",
  // A lower bound, as shown in a row.
  usageAtLeastFigure: "≥ {{amount}}",
  // An amount no provider reported.
  usageNone: "–",
  // Between items on a line.
  usageSep: `${EN}·${EN}`,
  usageNotReported: "Not reported",
  usageTurns_one: "{{n}} turn",
  usageTurns_other: "{{n}} turns",
  usageWorking: "{{duration}} working",
  usageTokensFact: "{{n}} tokens",
  // The turns and the time beside it are this session's alone.
  usageTokensFactAll: "{{n}} tokens with started sessions",
  // The spec and build group is in it: the same figure in each of its sessions.
  usageTokensFactGroup: "{{n}} tokens with spec and build",
  // What the composition saved against one model for everything: an estimate.
  usageSavedAmount: "≈ {{amount}}",
  usageSavedThan: "less than all on {{model}}",
  usageSavedShare: "−{{share}}",
  usageSavedHint:
    "An estimate: the same tokens at {{model}}'s list price. One model would have used other tokens and cached differently.",
  // Turns without a full cost per model are left out of both sides.
  usageSavedSkipped_one: "without {{n}} turn lacking a full cost",
  usageSavedSkipped_other: "without {{n}} turns lacking a full cost",
  usageUnreported_one:
    "{{n}} turn ended without a reported cost. The total is a lower bound.",
  usageUnreported_other:
    "{{n}} turns ended without a reported cost. The total is a lower bound.",
  // No turn's cost was reported: there is no total.
  usageUnreportedAll_one: "{{n}} turn ended without a reported cost.",
  usageUnreportedAll_other: "{{n}} turns ended without a reported cost.",
  // The open turn: one message's whole answer, every step and subagent of it.
  usageRunningTitle: "Running turn",
  usageRunningFor: "{{duration}} so far",
  usageRunningTools_one: "{{n}} tool call",
  usageRunningTools_other: "{{n}} tool calls",
  // Only the subagents report tokens while the turn runs.
  usageRunningTokens: "≥ {{n}} tokens in subagents",
  usageRunningTurn: "Its cost comes when it ends.",
  // Its model has a list rate.
  usageRunningEstimate:
    "Its cost so far is an estimate; the reported one comes when it ends.",
  // A turn ended and no read brought it, here and in the context popover.
  usageStale: "The last turn may still be missing here.",
  usageByModel: "By model",
  usageByModelCols: `tokens${EN}·${EN}cost`,
  usageModelTurns: "{{n}} of {{of}} turns",
  usageModelSessions_one: "{{n}} other session",
  usageModelSessions_other: "{{n}} other sessions",
  usageUnattributed: "Not attributed to a model",
  usageTokens: "Tokens",
  usageTokensTotal: "{{n}} in total",
  usageAllModels: "All models",
  usageShowModel: "Show the tokens of {{model}}",
  // After the share, shown large.
  usageCacheShare:
    "of what the models read came from the cache: {{read}} of {{prompt}} prompt tokens.",
  usageSessions: "Sessions",
  usageThisSession: "This session",
  usageRoleOrchestrator: "Orchestrator",
  usageRoleImplementer: "Implementer",
  usageRolePlanReviewer: "Plan reviewer",
  usageRoleReviewer: "Reviewer",
  usageRoleStarted: "Started session",
  usageRoleSpec: "Spec",
  usageRoleRevision: "Spec revision",
  usageRoleBuild: "Build",
  usageUntitled: "Untitled session",
  usageNotInTotal: "Not in the total",
  usageHelperCalls: "Flow's own calls",
  usageHelperNote_one: "{{n}} call · {{tokens}} tokens",
  usageHelperNote_other: "{{n}} calls · {{tokens}} tokens",
  usageHelperHint:
    "Titles, recaps and commit text, charged to the helper model's key.",
};
