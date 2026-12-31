// The Flow chat: the panel behind the speech-bubble icon in every header,
// where the owner asks across all projects and about Flow itself.
export const chat = {
  // The icon button and the panel's name.
  button: "Flow chat",
  title: "Flow chat",
  close: "Close",
  closeTitle: "Close (Esc)",
  // The head's toggle and the recent view's heading.
  recent: "Recent chats",
  newChat: "New chat",
  // The empty panel: one line and what can be asked.
  lead: "Ask across all your projects, or about Flow itself.",
  canProjects: "Your projects",
  canProjectsSub: "Code in every checkout and the threads of archived sessions",
  canFlow: "How Flow works",
  canFlowSub: "Its docs: sessions, sandbox, egress, schedules, releases",
  canState: "What is going on right now",
  canStateSub:
    "Activity, load, costs, schedules, flaky tests, egress, sandbox logs",
  canDiagram: "A diagram",
  canDiagramSub: "Drawn as SVG into the answer",
  // The foot: the question field.
  question: "Question",
  placeholder: "Ask about your projects or Flow…",
  send: "Send",
  stop: "Stop",
  // The recent chats.
  open: "Open",
  kept: "Only the last 5 chats are kept.",
  listFailed: "The chats could not be loaded.",
  when: "{{date}} · {{time}}",
  // The search step's line: its verb, then the count or the place.
  searchedVerb: "Searched",
  searchingVerb: "Searching",
  searchedProjects_one: "{{n}} project",
  searchedProjects_other: "{{n}} projects",
  searchingProject: "{{project}}…",
  archive: "Archive",
  // Under the last question, when its answer failed.
  answerFailed: "The answer failed",
  retry: "Try again",
  // A proposal the chat made (propose_action): a card the owner applies with
  // one click. Its title by action; idea_create names the project.
  propTitle: {
    archive: "Archive sessions",
    settle: "Mark sessions done",
    unsettle: "Reopen sessions",
    seen: "Mark sessions seen",
    pin: "Pin sessions",
    unpin: "Unpin sessions",
    schedule_run: "Run schedules now",
    schedule_enable: "Enable schedules",
    schedule_disable: "Disable schedules",
    schedule_acknowledge: "Acknowledge schedule runs",
    idea_create: "Add ideas to {{project}}",
    idea_done: "Mark ideas done",
    idea_reopen: "Reopen ideas",
    session_create: "Start a session",
  },
  propTitleNoProject: "Add ideas",
  // session_create by its session's kind, once the proposal is loaded.
  propTitleSession: {
    spec: "Start a spec session",
    build: "Start a build session",
  },
  // The apply button's verb, then with the checked count.
  propVerb: {
    archive: "Archive",
    settle: "Mark done",
    unsettle: "Reopen",
    seen: "Mark seen",
    pin: "Pin",
    unpin: "Unpin",
    schedule_run: "Run now",
    schedule_enable: "Enable",
    schedule_disable: "Disable",
    schedule_acknowledge: "Acknowledge",
    idea_create: "Add",
    idea_done: "Mark done",
    idea_reopen: "Reopen",
    session_create: "Start session",
  },
  propApply: "{{verb}} ({{n}})",
  // What an applied item became, for the summary.
  propDone: {
    archive: "archived",
    settle: "marked done",
    unsettle: "reopened",
    seen: "marked seen",
    pin: "pinned",
    unpin: "unpinned",
    schedule_run: "started",
    schedule_enable: "enabled",
    schedule_disable: "disabled",
    schedule_acknowledge: "acknowledged",
    idea_create: "added",
    idea_done: "marked done",
    idea_reopen: "reopened",
    session_create: "started",
  },
  propSummaryAll: "{{n}} {{done}}",
  propSummarySome: "{{ok}} {{done}}, {{failed}} not",
  propAll: "All",
  propOpen: "Open {{title}}",
  // A session on the Done shelf: since when, and for how many whole days.
  propSince: "done since {{date}}",
  propSinceDays: "done since {{date}} · {{n}} d",
  propLoading: "Loading the proposal…",
  propLoadFailed: "The proposal could not be loaded.",
  // Applied, but no results yet: still running, or cut off by a restart.
  propPending: "Applied; the results are not in yet.",
  propCheck: "Check again",
  // Per item after the apply.
  propItemOk: "Done",
  propItemSkipped: "Left out",
  propItemLost: "Has unsaved work: left as it is. Open it to archive it.",
  propItemFailed: "Not done",
  // A session to start (session_create): what it gets, then what became of it.
  propProject: "Project",
  propRepos: "Repositories",
  propNoRepo: "No repository",
  propStarted: "Session started:",
  propCutOff:
    "A start was under way and did not finish here. Start again: it never makes a second session.",
  propGone:
    "The project or a repository of this proposal no longer exists. Ask the chat again.",
};
