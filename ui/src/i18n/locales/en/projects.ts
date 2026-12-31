// The Projects page. Owned by the projects and settings pages area.
export const projects = {
  title: "Projects",
  lead: "A project groups GitHub repositories and can start without one. All projects share one sandbox; sessions run inside it.",
  add: "Add project",
  empty: "No projects yet.",
  emptyHint:
    "Add one, with the repositories its sessions will work in or without any.",
  loadFailed: "The projects could not be loaded.",
  // The create form.
  createTitle: "Add project",
  close: "Close",
  name: "Name",
  // The name follows the first repository until the owner types one.
  namePlaceholder: "Named after the first repository",
  nameHint: "Shown in the sidebar and in the list of projects.",
  repos: "Repositories",
  create: "Create project",
  creating: "Creating…",
  needName: "Give the project a name.",
  needAddRepo: "Add the repository you typed, or clear the field.",
  // The repository picker (GitHub connected).
  pickRepos: "Choose repositories",
  pickMore: "Add a repository",
  repoSearch: "Search repositories",
  repoSearchPlaceholder: "Search your repositories",
  repoList: "Repositories on GitHub",
  repoLoading: "Loading your repositories…",
  repoSearching: "Searching…",
  repoNoMatch: "No repository matches “{{query}}”.",
  repoNone: "This GitHub connection reaches no repositories.",
  repoShown: "Showing the first {{shown}} of {{total}}. Type to narrow.",
  repoCapped: "GitHub listed the first {{n}}. Type to search all of them.",
  repoCappedMatches: "Showing the first {{n}} matches. Type more to narrow.",
  // A repository the server refuses in a project (its directory rule).
  repoBadDir:
    "Cannot be added: a name starting with a dot, dash or underscore, or longer than 63 characters, cannot be a directory in the sandbox.",
  repoSameDir:
    "Cannot be added next to {{name}}: both would get the same directory.",
  repoListFailed: "The repositories could not be loaded.",
  repoRetry: "Try again",
  repoAddByName: "Add {{name}}",
  // The lock icon's name; public repositories carry no mark.
  repoNotPublic: "not public",
  repoRemove: "Remove {{name}}",
  repoChosen: "Chosen repositories",
  repoMatches_one: "{{n}} repository",
  repoMatches_other: "{{n}} repositories",
  // GitHub not connected (but available) in the form.
  ghOffer:
    "Connect GitHub to choose from your repositories, the ones that are not public included.",
  ghExpired:
    "The GitHub connection has expired. Connect again to choose from your repositories.",
  ghConnect: "Connect GitHub",
  ghConnectAgain: "Connect again",
  ghStarting: "Starting…",
  ghTryAgain: "Try again",
  // The server has no GitHub client id.
  ghUnavailable:
    "Only public repositories work on this installation. The operator enables GitHub with BACKEND_GITHUB_CLIENT_ID.",
  // Adding a public repository by name.
  byName: "Add a public repository by name",
  byNameOr: "Or add a public repository by name",
  byNamePlaceholder: "cli/cli",
  byNameAdd: "Add",
  byNameInvalid: "Use owner/name or a github.com address.",
  byNameTwice: "This repository is chosen already.",
  // Field-level refusals of the create form (invalid_request with a field).
  invalidName: "Give the project a name of at most 64 characters.",
  nameTaken: "A project with this name exists already.",
  invalidRepos:
    "A repository was refused: GitHub does not know it by that name, or this connection cannot reach it.",
  // github_not_connected on a repository: not found as a public one.
  notFoundPublic:
    "A repository was not found among the public ones. If it is not public, connect GitHub first.",
  // The list's columns, with openCount, lastActivity and flaky below.
  colProject: "Project",
  colDeploy: "Deploy",
  // On a narrow screen a row has no columns: the count says what it counts.
  openShort: "{{n}} open",
  // The button that opens a row to them.
  targetsOf: "Deploy targets of {{name}}",
  repoCount_one: "{{n}} repository",
  repoCount_other: "{{n}} repositories",
  reposIn: "Repositories in {{name}}",
  reposEmpty: "No repository",
  // Editing a project's repositories in its settings.
  reposEdit: "Edit the repositories of {{name}}",
  reposDone: "Done",
  repoRemoveConfirm:
    "Remove {{repo}} from {{project}}? Its checkout in the sandbox goes. The repository on GitHub is not touched.",
  repoRemoveArchived_one: "{{n}} archived session that used it is deleted.",
  repoRemoveArchived_other: "{{n}} archived sessions that used it are deleted.",
  repoRemoveAction: "Remove repository",
  created: "Created",
  defaultModel: "Default model",
  defaultModelLabel: "Default model of {{name}}",
  defaultModelNone: "Your default",
  // The project badge's colour; automatic derives one from the project.
  colorLabel: "Badge colour",
  // Tests ship's gate saw red in one run and green in another (listFlakyTests).
  flaky: "Flaky tests",
  flakyLoading: "…",
  flakyFailed: "Not readable",
  flakyNone: "None seen",
  flakyCount_one: "{{n}} test",
  flakyCount_other: "{{n}} tests",
  flakyToggle: "Flaky tests of {{name}}",
  flakyIn: "Flaky tests of {{name}}",
  // A package or test file that failed without a test named (a panic, a
  // timeout outside a test, a file that did not load).
  flakyWhole: "(whole package)",
  flakyRed: "Red in {{red}} of {{runs}} runs",
  flakyLast: "Last red {{date}}",
  colorAuto: "Automatic",
  colorClay: "Clay",
  colorAmber: "Amber",
  colorOlive: "Olive",
  colorGreen: "Green",
  colorTeal: "Teal",
  colorBlue: "Blue",
  colorPurple: "Purple",
  colorRose: "Rose",
  // The project's setup scripts (Project.setup).
  setupRunningLabel: "Setup running",
  setupRunningNote: "The setup scripts of this project are running.",
  setupFailedLabel: "Setup failed",
  setupFailed:
    "Setup failed in {{repos}}. Sessions of this project do not start until the script is fixed or setup runs again.",
  setupFailedAny:
    "Setup failed. Sessions of this project do not start until the script is fixed or setup runs again.",
  retrySetup: "Retry setup",
  // The log of the last setup run, offered while a setup runs and when a
  // setup script failed.
  setupLog: "Setup log",
  hideSetupLog: "Hide setup log",
  setupLogLoading: "Reading the setup log…",
  setupLogFailed: "The setup log could not be read.",
  setupLogEmpty: "The setup log is empty.",
  // The log is read from its end; earlier lines on demand.
  setupLogTruncated_one: "Truncated — showing the last {{n}} line.",
  setupLogTruncated_other: "Truncated — showing the last {{n}} lines.",
  setupLogEarlier: "Load earlier lines",
  setupLogEarlierLoading: "Loading earlier lines…",
  // While a setup runs the log follows it; a failed read is tried again.
  setupLogNewerFailed: "Newer lines could not be read.",
  delete: "Delete",
  // The project's settings, folded away: its row shows how it stands.
  editOf: "Edit {{name}}",
  editDoneOf: "Done editing {{name}}",
  openCount: "Open sessions",
  lastActivity: "Last activity",
  // Renaming in the settings.
  rename: "Rename {{name}}",
  renameLabel: "New name of {{name}}",
  save: "Save",
  saving: "Saving…",
  // Confirmation: what goes, in plain words.
  confirmDelete:
    "Delete {{name}}? Its archived sessions and its files in the sandbox go. The sandbox and the other projects stay. Repositories on GitHub are not touched.",
  confirmDeleteAction: "Delete project",
  cancel: "Cancel",
  // project_has_sessions with the count the app knows.
  openSessions_one:
    "1 session of this project is still open. Archive it first (in its sidebar menu).",
  openSessions_other:
    "{{n}} sessions of this project are still open. Archive them first (in their sidebar menus).",
  // The archived sessions' page: a list only, an archived session does not
  // open.
  archivedTitle: "Archived sessions",
  archivedLead: "Sessions taken out of work, newest first.",
  archivedEmpty: "No archived sessions.",
  archivedAt: "Archived {{at}}",
  archivedLoading: "Loading archived sessions…",
  // The filter over the list and a row's fold for its whole recap.
  archivedFilter: "Filter by title, project, branch or recap",
  archivedFilterLabel: "Filter archived sessions",
  archivedShown: "{{shown}} of {{n}}",
  // Whose sessions the list holds: started by the owner, or by a schedule or
  // a signal.
  archivedOrigin: "Started by",
  archivedOwn: "Own",
  archivedAuto: "Automatic",
  archivedAll: "All",
  // A schedule's sessions that follow each other, folded into one row.
  archivedRuns_one: "{{n}} session",
  archivedRuns_other: "{{n}} sessions",
  archivedNoMatch: "No archived session matches.",
  archivedMore: "More",
  archivedLess: "Less",
};
