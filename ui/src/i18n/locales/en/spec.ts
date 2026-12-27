// The spec view: a spec session's plan as a page, what waits on the owner and
// the plan check beside it, and the switch to the conversation. Owned by the
// spec area.
export const spec = {
  // The header's switch, and the dot on the side that waits on the owner.
  view: "View",
  viewSpec: "Spec",
  conversation: "Conversation",
  waits: "waiting on you",
  // The page's head.
  kind: "Spec",
  kindRevision: "Revision",
  version: "Version {{n}}",
  versionAt: "Version {{n}}, {{at}}",
  approvedAt: "approved {{at}}",
  branch: "Branch",
  statusWorking: "working",
  statusWaiting: "waiting on you",
  statusApproved: "approved",
  statusBuilt: "built",
  statusSuperseded: "superseded",
  statusFailed: "failed",
  statusIdle: "not approved",
  // What the version changed.
  changed: "Changed since version {{n}}",
  changedPlain: "Changed since the version before",
  shortened: "Only shortened since version {{n}}",
  shortenedPlain: "Only shortened since the version before",
  // The Next card.
  next: "Next",
  nothingToDo: "Nothing for you to do",
  asks: "Answer in the conversation",
  stopped: "Stopped\u2002·\u2002reply to go on",
  openConversation: "Open the conversation",
  // Where the plan went.
  builtBy: "Built by",
  revisionOf: "Revision of",
  willSend: "Goes to the build once approved",
  sent: "Sent to the build",
  // The plan check.
  check: "Plan check",
  reviewer: "Reviewer",
  objections_one: "{{count}} objection",
  objections_other: "{{count}} objections",
  noObjections: "no objections",
  noAnswer: "no readable answer",
  reading: "reading",
  why: "Why",
  change: "Change",
  read: "Read version {{n}}",
  readStale: "Read version {{n}}, the plan has changed since",
  unread: "A reviewer gave no readable answer",
};
