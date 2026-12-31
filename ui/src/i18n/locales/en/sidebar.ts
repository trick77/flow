// The session sidebar: sections, grouping, statuses, the session search.
// Owned by the sidebar area.
export const sidebar = {
  label: "Sessions",
  listLabel: "Session list",
  newSession: "New session",
  // New session's popup: the project to start it in.
  launcherLabel: "New session in project",
  launcherPlaceholder: "New session in…",
  launcherRecent: "Recent",
  launcherAll: "All projects",
  launcherNone: "No project matches.",
  // Below a project's own repositories: a session in all of them.
  launcherAllRepos: "All {{n}}",
  launcherBothRepos: "Both",
  launcherOpen_one: "{{n}} open session",
  launcherOpen_other: "{{n}} open sessions",
  // Its last entry; scratchName is the project it makes (numbered once
  // taken: scratch 2).
  launcherScratch: "New scratch project",
  launcherScratchHint: "No repository, an empty folder",
  scratchName: "scratch",
  // The pill's word for any scratch project; may diverge from scratchName.
  scratchKind: "scratch",
  // The notice in its place while a session start runs.
  scratchWhileStarting: "A session is starting. Try again once it has started.",
  search: "Search sessions",
  // The search button's tooltip, with the platform's shortcut.
  searchTitle: "Search sessions ({{shortcut}})",
  shortcutMac: "⌘K",
  shortcutOther: "Ctrl+K",
  searchPlaceholder: "Search by title, project, branch or recap",
  searchEsc: "Esc",
  searchRecent: "Recent sessions",
  searchMatches_one: "{{n}} match",
  searchMatches_other: "{{n}} matches",
  // More matches than the palette lists.
  searchMatchesFirst: "First {{shown}} of {{n}} matches",
  searchMatchesLabel: "Matching sessions",
  searchNone: "No session matches.",
  searchNoSessions: "No sessions yet.",
  // The palette's projects, each starting a new session in it.
  searchProjects: "Projects",
  // The palette's archived matches; one opens the archived page.
  searchArchived: "Archived",
  searchArchivedAt: "Archived {{at}}",
  searchArchivedMore_one: "{{n}} more in Archived",
  searchArchivedMore_other: "{{n}} more in Archived",
  groupLabel: "Group sessions",
  groupByStatus: "By status",
  groupByProject: "By project",
  // The section, grouped by project, of sessions whose project is not known.
  otherProjects: "Other",
  // Collapsing the sidebar to its icon rail, and the drawer on narrow screens.
  collapse: "Collapse sidebar",
  expand: "Expand sidebar",
  closeSidebar: "Close sidebar",
  railLabel: "Sessions (compact)",
  railSession: "{{project}}: {{title}}",
  railSessionStatus: "{{project}}: {{title}} ({{status}})",
  // An idle row's last activity less than a minute ago.
  timeNow: "now",
  sectionNeeds: "Needs you",
  // The first line of Needs you while network questions are open: it brings
  // their banner into focus.
  asksWaiting_one: "Network: {{n}} host waiting",
  asksWaiting_other: "Network: {{n}} hosts waiting",
  sectionWorking: "Working",
  sectionDone: "Unseen",
  sectionIdle: "Seen",
  // Sessions the owner pinned: above the sections, in both groupings.
  sectionPinned: "Pinned",
  // The shelf of settled sessions at the end, folded until opened.
  sectionSettled: "Done",
  empty: "Nothing here",
  // Below a list cut to its loud rows and the first quiet ones.
  showMore_one: "Show {{n}} more",
  showMore_other: "Show {{n}} more",
  showLess: "Show less",
  // A project head's count, as its tooltip.
  sessionCount_one: "{{n}} session",
  sessionCount_other: "{{n}} sessions",
  // The chevron of a row with lines under it: a build's specs, started
  // sessions, units run as subagents.
  showChildren: "Show specs, sessions and units",
  hideChildren: "Hide specs, sessions and units",
  // A unit run as a subagent, on its line under its build: what a done one
  // left (its files, how long it ran), and its title when it has none.
  unitFiles_one: "{{n}} file",
  unitFiles_other: "{{n}} files",
  unitDone: "{{files}} · {{time}}",
  unitUntitled: "Unit",
  // Below a build's specs: its superseded ones, folded.
  olderSpecs_one: "Show {{n}} older spec",
  olderSpecs_other: "Show {{n}} older specs",
  hideOlderSpecs: "Hide older specs",
  // On a row's last line while they are folded: the most urgent one
  // running (what its turn does, else its title), and how many others run.
  busyChild: "↳ {{title}}",
  busyMore: "+{{n}}",
  // A row's second line (lineTwo): what the session waits for (a question is
  // its own text), or a word per status when the text is not known.
  waitsPlan: "Plan: {{text}}",
  waitsApproval: "Allow: {{text}}",
  waitsQuestionBare: "Asks a question",
  waitsPlanBare: "Plan ready",
  waitsApprovalBare: "Needs approval",
  waitsReply: "Asks in its reply",
  // The merge that waits, then the steps one word of the owner can take on.
  waitsMerge: "Merge #{{pr}}",
  waitsMergeRelease: "Merge #{{pr}}, release",
  waitsMergeDeploy: "Merge #{{pr}}, deploy",
  waitsMergeReleaseDeploy: "Merge #{{pr}}, release, deploy",
  // After it, never cut: what the merge's diff shows (course namespace, risk).
  // A box of its own, which would drop a plain space in front.
  mergeLook: "\u00a0· look first",
  mergeSerious: "\u00a0· changed its checks",
  // A steered course's step: its station and
  // step (course namespace), the units done, the wait on the owner, the stamp
  // for a step that wants a look. Plain spaces round the middot: rail text.
  station: "{{station}} · {{step}}",
  stationUnits: "{{station}} · {{step}} {{done}} of {{total}}",
  stationWaits: "{{station}} · {{step}} waits on you",
  stationStamp: "{{station}} · {{step}} {{stamp}}",
  // While the owner's word stands and the session works: how far it goes.
  stationThrough: "{{station}} · {{step}}, through {{through}}",
  // Its running turn: how long it runs (after what it does, in the helper
  // model's few words, once there are some), messages queued behind it,
  // background tasks running.
  liveTurn: "Working {{time}}",
  liveTurnNew: "Just started",
  liveSeparator: " · ",
  liveQueued: "{{n}} queued",
  liveBg_one: "{{n}} bg task",
  liveBg_other: "{{n}} bg tasks",
  // Where the work stands: the last deploy, else the repository that tells
  // most: a red gate on HEAD, the release, the merge, the pull request,
  // commits not pushed or pushed without one, nothing ahead. The tooltip
  // names the deploy's target or the repository.
  workDeployFailed: "Deploy {{v}} failed",
  workDeployFailedBare: "Deploy failed",
  workDeploying: "Deploying {{v}}",
  workDeployingBare: "Deploying",
  workDeployed: "Deployed {{v}}",
  workDeployedBare: "Deployed",
  workReleased: "Released {{v}}",
  workReleasedBare: "Released",
  workGateFailed: "Gate failed: {{step}}",
  workGateFailedBare: "Gate failed",
  workMerged: "PR #{{pr}} merged",
  workMergedBare: "Merged",
  workPullUnpushed: "PR #{{pr}} · commits not pushed",
  workPullOpen: "PR #{{pr}} open",
  workUnpushed_one: "{{n}} commit not pushed",
  workUnpushed_other: "{{n}} commits not pushed",
  workPushed_one: "{{n}} commit pushed, no PR",
  workPushed_other: "{{n}} commits pushed, no PR",
  workClean: "No changes",
  workTitle: "{{repo}}: {{text}}",
  // Work in several repositories: how many more have some.
  moreRepos_one: "+{{n}} repo",
  moreRepos_other: "+{{n}} repos",
  noRepo: "No repository",
  // What a row's session works in, in a project with several repositories.
  rowRepos_one: "{{n}} repo",
  rowRepos_other: "{{n}} repos",
  rowReposAll: "all repos",
  // A folded project head: what its hidden rows hold, the most urgent kind.
  foldedNeeds_one: "{{n}} needs you",
  foldedNeeds_other: "{{n}} need you",
  foldedWorking_one: "{{n}} working",
  foldedWorking_other: "{{n}} working",
  foldedUnseen_one: "{{n}} unseen",
  foldedUnseen_other: "{{n}} unseen",
  // Grouped by project: a project's "+" button, and the list without any
  // project.
  newSessionIn: "New session in {{project}}",
  noProjects: "No projects yet.",
  addProject: "Add a project",
  loading: "Loading sessions…",
  statusApproval: "Approval",
  statusQuestion: "Question",
  statusPlan: "Plan",
  statusWorking: "Working",
  statusQueued: "Check queue",
  statusDone: "Done",
  statusFailed: "Failed",
  statusIdle: "Idle",
  // A started session that is over for good, before the time.
  childEnded: "Ended",
  // A steered course waits on the owner while no turn runs.
  statusWaits: "Waiting",
  // A spec session whose plan the owner approved, in place of the time.
  statusReady: "Ready",
  branch: "Branch",
  // A session with activity the owner has not seen (its title is bold).
  unseen: "New activity",
  // A session that has prompts scheduled to run later (wake-ups, crons).
  scheduled: "Has scheduled prompts",
  // A row's actions menu (its button on hover or focus; always on touch).
  pin: "Pin",
  unpin: "Unpin",
  rename: "Rename",
  settle: "Mark done",
  unsettle: "Reopen",
  archiveRow: "Archive",
  rowActions: "Session actions",
  // The rename dialog a row's Rename opens.
  renameTitle: "Rename session",
  renameLabel: "Session title",
  save: "Save",
  cancel: "Cancel",
  renameFailed: "The session was not renamed.",
  // The notice after a row's action, undoable for a while: its title line
  // (Undo, Dismiss and a failure's title: notify namespace).
  noticePinned: "Pinned",
  noticeUnpinned: "Unpinned",
  noticeSettled: "Marked done",
  noticeUnsettled: "Reopened",
  noticeArchived: "Archived",
  // An archive that takes a build's group along: its specs and the
  // sessions they started.
  noticeArchivedGroup_one: "{{title}} with {{n}} session",
  noticeArchivedGroup_other: "{{title}} with {{n}} sessions",
  // The sidebar's last entry, opening the archived sessions' page (its
  // strings: projects namespace).
  archived: "Archived sessions",
  // The entry above it, opening the schedules page, and what its number
  // counts: unseen sessions a schedule started, changed runs whose session
  // Flow set aside, and failed runs without one.
  schedules: "Schedules",
  schedulesAttention_one: "{{n}} schedule run to look at",
  schedulesAttention_other: "{{n}} schedule runs to look at",
  // A session a schedule started (not "scheduled": its own timers).
  fromSchedule: "Started by a schedule",
  // The entry below it, opening the signals page, and what its number
  // counts: the signals that wait for the owner until they are acknowledged.
  signals: "Signals",
  signalsAttention_one: "{{n}} signal to look at",
  signalsAttention_other: "{{n}} signals to look at",
  // A session a signal an outside scanner pushed started.
  fromSignal: "Started by a Radar signal",
  // The rail's icons for the projects page and the server's log page.
  projects: "Projects",
  log: "Log",
  usage: "Usage",
  system: "System",
  // The sandbox notice's actions (its state: shell namespace). Details and
  // Settings open the Settings page.
  sandboxStart: "Start",
  sandboxDetails: "Details",
  sandboxSettings: "Settings",
};
