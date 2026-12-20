// EN is an en space, as a literal one trips eslint.
const EN = String.fromCharCode(0x2002);

// The app shell: header, the start page, sign-in and the account menu.
export const shell = {
  empty: "No sessions yet.",
  emptyHint: "Sessions you start will show up here.",
  newSession: "New session",
  session: "Session",
  crumbSeparator: "/",
  branch: "Branch",
  // The main session's title in the header of a session it started.
  openMain: "Open {{title}}",
  // A built spec's bar in place of the composer, and its ways out.
  frozenBuilt: "This spec is built. Talk to its build session.",
  frozenSuperseded:
    "This spec is superseded by a later revision. Talk to its build session.",
  openBuild: "Open the build",
  openFactory: "Open the factory",
  // A started session's bar in place of the composer: who started it, the
  // session to talk to, and the way there.
  childBuild: "Started by the build. Talk to the build session.",
  childSpec: "Started by the spec. Talk to the spec session.",
  childSpecBuilt: "Started by the spec. Talk to the build session.",
  childOther: "Started by another session. Talk to that session.",
  // Before that sentence once the session is over for good.
  childEnded: "This session has ended.",
  openSpec: "Open the spec",
  revise: "Revise as a new spec",
  openRevision: "Open the revision",
  // The requests of a session it started, in the main session's view.
  childAsks: "{{title}} waits for you",
  // Renaming the open session from its header title.
  rename: "Rename session",
  renameLabel: "Session title",
  renameFailed: "The session was not renamed.",
  signInHint: "Log in to continue.",
  signIn: "Log in",
  signInFailed: "Login did not work. Try again.",
  signOut: "Log out",
  account: "Account: {{name}}",
  plan: "Unlimited Plan",
  // The account menu's items for usage and the server's log page.
  usage: "Usage",
  system: "System",
  log: "Log",
  // The reasons for the dot on the Settings item (and the avatars), joined
  // with ", " when there are several. The sandbox needs a rebuild
  // (Sandbox.outdated):
  settingsAlert: "Sandbox outdated",
  // Unapproved hosts (Network page) that turned up since its Unapproved tab
  // was last seen:
  settingsAlertHosts_one: "{{n}} new unapproved host",
  settingsAlertHosts_other: "{{n}} new unapproved hosts",
  // The rail avatar's tooltip with the dot: the joined reasons.
  settingsWithAlert: "Settings: {{reasons}}",
  // The header's menu button on narrow screens.
  openSidebar: "Open sidebar",
  // The sandbox chip (Projects and Settings headers) and the sandbox
  // notice, by Sandbox.state.
  sandboxChipNone: "No sandbox",
  sandboxChipSetup: "Sandbox setting up",
  sandboxChipWarm: "Sandbox running",
  sandboxChipStopping: "Sandbox stopping",
  sandboxChipStopped: "Sandbox stopped",
  sandboxChipFailed: "Sandbox failed",
  // setup or stopping with nothing running (Sandbox.busy false).
  sandboxChipSetupStale: "Sandbox setup did not finish",
  sandboxChipStopStale: "Sandbox stop did not finish",
  // The step a bring-up or a project's setup runs now (Sandbox.step), with
  // the repository it works on (Sandbox.stepRepo).
  // The chip's title and spoken text while a step runs.
  sandboxChipWithStep: "{{label}}: {{step}}",
  sandboxStepCreate: "Creating the sandbox…",
  sandboxStepStart: "Starting the sandbox…",
  sandboxStepConnect: "Waiting for the sandbox…",
  sandboxStepFlowd: "Updating the sandbox's supervisor…",
  sandboxStepEnv: "Preparing the environment…",
  sandboxStepCheckout: "Fetching {{repo}}…",
  sandboxStepSetupScript: "Running the setup script of {{repo}}…",
  // The sticky notice after the sandbox rebuilt itself (Sandbox.autoUpdate);
  // closing it marks it seen. The body: the agent CLI versions that changed,
  // or a plain sentence, and when the rebuild ran.
  sandboxUpdated: "Sandbox updated",
  sandboxUpdatedVersion: "{{name}} {{from}} → {{to}}",
  sandboxUpdatedRebuilt: "Rebuilt from the new base image",
  sandboxUpdatedBody: "{{what}} · {{time}}",
  // The server runs a newer build than the page's code, and text in a box or
  // an open dialog holds the reload back.
  staleBuild: "Flow was updated",
  staleBuildBody:
    "Reload to run the new version; this page still shows the old one's figures.",
  staleBuildReload: "Reload",
  sandboxUpdateSeenFailed: "Could not mark the update as seen",
  // The header's repositories menu of a session in several repositories.
  repoCount_one: "{{n}} repo",
  repoCount_other: "{{n}} repos",
  reposLabel_one: "{{n}} repository in this session",
  reposLabel_other: "{{n}} repositories in this session",
  reposMenu: "Repositories in this session",
  reposOnBranch: "Worktrees on",
  reposHint: "Select a repository to open its diff",
  repoNoWorktree: "Worktree created with the first message",
  // The header's MCP chip: the servers besides flow, as the agent last
  // reported them; n of m connected.
  mcpChip: "MCP",
  mcpCount: "{{n}}/{{m}}",
  mcpLabel: "MCP servers: {{n}} of {{m}} connected",
  mcpPop: "MCP servers in this session",
  mcpCentral: "central",
  mcpStatusConnected: "Connected",
  mcpStatusFailed: "Failed",
  mcpStatusNeedsAuth: "Needs sign-in",
  mcpStatusPending: "Connecting",
  mcpStatusDisabled: "Disabled",
  mcpStatusUnknown: "Unknown",
  mcpTools_one: "{{n}} tool",
  mcpTools_other: "{{n}} tools",
  // The toggle of the review panel beside the timeline.
  togglePanel: "Toggle diff",
  // The header's plan button: the session's latest plan in the panel.
  togglePlan: "Toggle plan",
  noPlan: "No plan in this session yet",
  // Phones: the panels' toggles in one menu of the session header.
  more: "More actions",
  moreMenu: "Session actions",
  panelItem: "Diff",
  planItem: "Plan",
  projects: "Projects",
  settings: "Settings",
  backToSession: "Back to session",
  // The confirm of an archive that would lose work.
  archive: "Archive session",
  confirmArchive:
    "Archive “{{title}}”? Its worktrees, branches and agent state are deleted, uncommitted, unpushed and ignored files included. The conversation and its attachments are deleted too; only its recap, if it has one, stays in Archived sessions.",
  confirmArchiveAction: "Archive",
  // What the archive would lose, one line per repository, then the session
  // folder; or why nothing could be checked.
  archiveLossRepo: "{{repo}}: {{parts}}",
  archiveChangedFiles_one: "{{n}} changed file",
  archiveChangedFiles_other: "{{n}} changed files",
  archiveUnpushedCommits_one: "{{n}} unpushed commit",
  archiveUnpushedCommits_other: "{{n}} unpushed commits",
  archiveStrayFiles_one: "{{n}} other file in the session folder",
  archiveStrayFiles_other: "{{n}} other files in the session folder",
  // A session without a repository: all its files.
  archiveFiles_one: "{{n}} file in the session folder",
  archiveFiles_other: "{{n}} files in the session folder",
  archiveUnchecked:
    "The sandbox is stopped: unsaved work in it can't be checked and is deleted.",
  archiveIgnored:
    "Ignored files (.env, build output) are not checked and are deleted too.",
  cancel: "Cancel",
  // In place of a session's history while its sandbox does not run.
  sandboxStopped:
    "The sandbox is stopped. This session's history and agent come back when it runs.",
  sandboxFailed:
    "The sandbox failed. Start it again to see this session's history and continue.",
  sandboxStopping: "The sandbox is stopping.",
  sandboxSetupStale:
    "The sandbox did not finish setting up. Start it again to see this session's history and continue.",
  sandboxStopStale:
    "The sandbox did not finish stopping. Start it again to see this session's history and continue.",
  sandboxStarting: "Starting the sandbox…",
  startSandbox: "Start sandbox",
  // The session's recap under the header and its panel.
  recap: "Recap",
  recapUpdated: "Updated {{at}}",
  recapMore: "Show more",
  recapLess: "Show less",
  // The way a session was started, low-key in the recap's meta line: the
  // way, then its model or composition; a click shows what guards it.
  wayLine: "{{way}}{{sep}}{{what}}",
  waySeparator: `${EN}·${EN}`,
  waySpec: "Spec",
  wayAdhoc: "Ad hoc",
  wayPlanned: "Planned",
  wayReviewed: "Reviewed",
  wayTextSpec:
    "A spec session: writes a plan and has it checked, builds nothing.",
  wayTextAdhoc:
    "Built straight from your message on one model. A code review runs when you ask for one.",
  wayTextPlanned:
    "Built on one model from an approved spec. The plan was checked. A code review runs when you ask for one.",
  wayTextReviewed:
    "Built from an approved spec by a composition. The plan was checked; a reviewer of its own reads the code.",
  wayTextReviewedNoSpec:
    "Built by a composition, started before an orchestrated build needed a spec: no plan up front, a reviewer of its own reads the code.",
  wayPlan: "Plan up front",
  wayCheck: "Plan check",
  wayReview: "Code review",
  wayCheckWhere: "in the spec session",
  wayReviewWho: "by a reviewer of its own",
  // For a screen reader, in place of ✓ and –.
  wayYes: "yes",
  wayNo: "no",
  wayRoles: "Roles",
  wayRoleModel: "Model",
  wayRoleOrchestrator: "Orchestrator",
  wayRoleImplementer: "Implementer",
  wayRolePlanReviewer: "Plan reviewer",
  wayRoleCodeReview: "Code review",
  wayRoleAcceptance: "Acceptance",
  wayRoleExplore: "Explore",
  wayRoleSpecWriter: "Spec writer",
  waySpecSession: "spec session",
  wayRoleOther: "Other",
  wayOtherAgents: "agents without a role",
  waySubagent: "subagent",
  wayOwnSession: "own session per unit",
  // In place of a part that failed to render; the button renders it again.
  panelBroken: "The diff could not be shown.",
  viewBroken: "This view could not be shown.",
  sidebarBroken: "The sidebar could not be shown.",
  tryAgain: "Try again",
  // The last resort when the whole app fails to render.
  appBroken: "Flow could not be shown.",
  reload: "Reload",
};
