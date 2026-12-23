// The factory view: an orchestrator session's run, its side column, the
// latest exchange and the switch to the conversation. Owned by the factory area.
export const factory = {
  orchestrator: "Orchestrator",
  started: "Started {{at}}",
  branch: "branch",
  statusWorking: "working",
  statusWaiting: "waiting on you",
  statusDone: "done",
  statusFailed: "failed",
  statusRests: "stopped at {{step}}",
  workingThrough: "working, through {{step}}",
  // The Run card. What stands under a row's name is a line of its own and
  // starts with a capital.
  run: "Run",
  waitingOnYou: "Waiting on you",
  done: "Done",
  doneAt: "Done {{at}}",
  // A bare "33m" beside a time of day reads as 33 minutes ago.
  took: "took {{span}}",
  soFar: "{{span}} so far",
  running: "Running",
  preparing: "Preparing",
  // The orchestrator reads the spec and decides on the units.
  breakdown: "Breakdown",
  splitting: "Splitting the work into units",
  failed: "Failed",
  tokens: "{{n}} tokens",
  unnamedRun: "run",
  // More work a message handed to a unit's session.
  followUp: "Follow-up by message",
  orchestrating: "Orchestrating",
  orchestratingHint:
    "The orchestrator's own work in and between the steps, and your requests",
  betweenSteps: "Between the steps",
  // A mock's cost is in the plan's amount.
  costIn: "cost in {{step}}",
  // A plan's row: its approval has a row of its own.
  proposed: "Proposed",
  // The owner's fixed decisions, a row each between the steps: as given, and
  // as still to give (…Word).
  mockAccepted: "You accepted the mock",
  mockWord: "Your word on the mock",
  planApproved: "You approved the plan",
  planApprovedIn: "You approved Plan v{{n}}",
  planWord: "Your approval",
  buildStarted: "Build started {{at}}",
  goThrough: {
    merge: "You said go through merge",
    release: "You said go through release",
    deploy: "You said go through deploy",
  },
  goWord: "Your go",
  // A merge the owner let past the guard, the steps it lacked.
  letThrough: "You let the merge through",
  letThroughWithout: "You let the merge through without {{steps}}",
  models_one: "{{count}} model",
  models_other: "{{count}} models",
  pages_one: "{{count}} page",
  pages_other: "{{count}} pages",
  noAnswer: "No answer",
  // The Summary card.
  summary: "Summary",
  step: "Step",
  sessions: "Sessions",
  duration: "Duration",
  // The Cost card.
  cost: "Cost",
  couldNotRefresh: "Could not refresh",
  steps: "Steps",
  costByModel: "By model",
  roles: "Who does what",
  // The Next card and the conversation.
  next: "Next",
  asks: "Answer the orchestrator",
  pullOpen: "Pull request #{{number}} is open on GitHub",
  releaseFailed: "The release run failed",
  // An en space each side of a middot.
  stoppedAt: "Stopped at {{step}}\u2002·\u2002reply to go on",
  stopped: "Stopped\u2002·\u2002reply to go on",
  nothingToDo: "Nothing for you to do",
  openConversation: "Open the conversation",
  showPlan: "Show plan",
  // The header's switch between the run and the conversation.
  view: "View",
  viewFactory: "Factory",
  conversation: "Conversation",
  // The orchestrator's latest word, at the station the run stands at.
  latest: "Latest from the orchestrator",
  youAt: "You, {{at}}:",
  // The last wrap-up (release notes, decisions, open), under a later answer.
  wrapUp: "Wrap-up",
};
