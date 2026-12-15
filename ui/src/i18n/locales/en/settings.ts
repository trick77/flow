// The Settings page. Owned by the projects and settings pages area.

// EN is an en space, as a literal one trips eslint.
const EN = String.fromCharCode(0x2002);

export const settings = {
  title: "Settings",
  lead: "Applies to every project and session on this server.",
  loadFailed: "The settings could not be loaded.",
  // A setting's row.
  notSet: "Not set",
  close: "Close",
  // Profile.
  profile: "Profile",
  profileHint: "Author of the agents' commits.",
  gitName: "Git name",
  gitNamePlaceholder: "Your name",
  gitEmail: "Git email",
  gitEmailPlaceholder: "name@example.com",
  identityHalf: "Not set: sessions get no git identity",
  identityHint:
    "Sessions get a git identity only when both name and email are set. New sessions get it; running ones keep theirs.",
  save: "Save",
  saving: "Saving…",
  saved: "Saved",
  invalidGitName:
    "Use at most 200 characters, without line breaks or control characters.",
  invalidGitEmail: "Enter an address like name@example.com.",
  // Agent.
  agent: "Agent",
  agentHint: "How agents work with you, in every project.",
  defaultModel: "Default model",
  defaultModelHint:
    "What a new session begins with, in every project without a default of its own. You can still pick another model for each session.",
  defaultModelNone: "No preference",
  // A model, then its agent, as the pickers name it.
  defaultModelOf: `{{model}}${EN}·${EN}{{agent}}`,
  defaultModelUnavailable: "{{model}} (not available)",
  defaultModelUnknown: "{{model}} (not in the catalog)",
  compositionLabel: "Models of an orchestrated session",
  roleOrchestrator: "Orchestrator",
  compositionEffort: "{{model}}, effort {{effort}}",
  agentLanguage: "Agent language",
  agentLanguageHint:
    "What agents talk to you in, whatever the interface language; with no preference, the language you write in. Code, comments, commits, pull requests and everything on GitHub stay in the repository's language. New sessions get it; running ones keep what they started with.",
  langAuto: "No preference",
  langEn: "English",
  // Proper names of the languages: they stay as each names itself.
  langDe: "Deutsch",
  langDeCh: "Deutsch (Schweiz)",
  instructions: "Instructions",
  instructionsNone: "None",
  instructionsPlaceholder: "For example: Run the tests before every commit.",
  instructionsHint:
    "Your standing instructions, added to the system prompt of every new session in every project.",
  instructionsCount: "{{used}} / {{max}} bytes",
  instructionsTooLong:
    "Too long: at most {{max}} bytes, this is {{over}} over. Shorten it to save.",
  invalidInstructions:
    "Not saved: the text holds a control character, such as a terminal escape sequence. Line breaks and tabs are fine; at most {{max}} bytes.",
  configRepo: "Config repository",
  configRepoPlaceholder: "owner/name",
  configRepoHint:
    "Your agent configuration repository. Flow keeps a checkout in the sandboxes and adds its common.md to every new Claude session's instructions.",
  invalidConfigRepo: "Not a GitHub repository (owner/name).",
  configSyncNow: "Sync now",
  configSyncNever: "Not synced yet.",
  configSyncing: "Syncing…",
  configSynced_one: "Synced {{commit}} · {{n}} file · {{time}}",
  configSynced_other: "Synced {{commit}} · {{n}} files · {{time}}",
  // A sync state without its time.
  configSyncedUndated_one: "Synced {{commit}} · {{n}} file",
  configSyncedUndated_other: "Synced {{commit}} · {{n}} files",
  configSyncConflict:
    "The checkout in the sandbox has local changes or commits; Flow left it as it is.",
  configSyncUpstream:
    "Could not fetch the repository. Is the GitHub App installed on it?",
  configSyncNoSandbox: "No sandbox is running. Open a session and sync again.",
  configSyncOldSandbox:
    "The sandbox runs an older Flow. Restart it and sync again.",
  configSyncFailed: "Sync failed.",
  configSyncUsing: "Using {{commit}}.",
  // The sync state in the config repository's row.
  configShortNever: "· not synced yet",
  configShortSyncing: "· syncing…",
  configShortSynced: "· synced {{commit}}",
  configShortFailed: "· sync failed",
  attributionLabel: "Claude attribution",
  attribution: "Add to commits and pull requests",
  attributionHint:
    "When off, they carry no Co-Authored-By trailer or Claude line. New sessions get it; running ones keep what they started with.",
  // Connections.
  connections: "Connections",
  connectionsHint:
    "Secrets stay on this server, encrypted. Flow never shows a stored value again.",
  secretHint:
    "Stored encrypted on this server; it reaches only your own sandboxes.",
  claudeToken: "Claude subscription token",
  claudeTokenHint:
    "Run claude setup-token on any machine and paste the token here. Used by sessions in subscription token mode.",
  anthropicKey: "Anthropic API key",
  anthropicKeyHint: "Used only by sessions in API key mode.",
  deepseekKey: "DeepSeek API key",
  deepseekKeyHint: "Used by OpenCode sessions.",
  xiaomiKey: "Xiaomi MiMo API key",
  xiaomiKeyHint: "Used by OpenCode sessions. Token Plan (Singapore).",
  stored: "Stored",
  notStored: "Not stored",
  storedSince: "Stored {{date}}",
  replace: "Replace",
  add: "Add",
  remove: "Delete",
  removing: "Deleting…",
  cancel: "Cancel",
  storeAction: "Store",
  storing: "Storing…",
  claudeTokenPlaceholder: "Paste the token",
  anthropicKeyPlaceholder: "Paste the key",
  deepseekKeyPlaceholder: "Paste the key",
  xiaomiKeyPlaceholder: "Paste the key",
  invalidSecret:
    "Paste the whole value on one line; at most {{max}} characters.",
  confirmRemove:
    "Delete the stored {{what}}? Sessions that use it stop working until you store another.",
  // The one sandbox.
  sandbox: "Sandbox",
  sandboxHint: "The one sandbox every project and session runs in.",
  sandboxStoppedNote: "A session that sends a message starts it.",
  sandboxUnknown: "The sandbox state is not known yet.",
  sandboxNone: "Not set up",
  sandboxSetup: "Setting up",
  sandboxWarm: "Running",
  sandboxStopping: "Stopping",
  sandboxStopped: "Stopped",
  sandboxFailed: "Failed",
  // An operation runs on the sandbox now (busy).
  sandboxBusySetup: "Setting up…",
  sandboxBusyStopping: "Stopping…",
  sandboxBusyWorking: "Working…",
  sandboxBusyNote: "Start, stop and rebuild return once this is done.",
  // setup or stopping with nothing running: the operation did not finish.
  sandboxStaleSetup: "Setup did not finish",
  sandboxStaleStop: "Stop did not finish",
  sandboxLastUsed: "Last used {{time}}",
  sandboxNeverUsed: "Never used",
  sandboxFlowd: "flowd {{version}}",
  // sandbox_setup_failed here: the log is right below.
  sandboxSetupFailed:
    "A setup script failed. Its setup log says why; fix the script, then retry setup on the project's card.",
  sandboxUpdate: "Update available",
  sandboxOutdatedHint:
    "The sandbox was built from an older base image, or runs older agent CLIs than this Flow release pins. Rebuild it to bring it up to date.",
  sandboxStart: "Start",
  sandboxStop: "Stop",
  sandboxRebuild: "Rebuild",
  confirmRebuild:
    "Rebuild the sandbox? Running turns of every project end. The work stays: checkouts, worktrees and sessions. The sandbox is set up again from the base image and every project's setup scripts run again.",
  confirmRebuildAction: "Rebuild sandbox",
  // Harnesses.
  harnesses: "Harnesses",
  harnessesHint: "The agent CLIs in the sandbox image, pinned by Flow.",
  harnessUpdateHint:
    "Flow never updates it in place: a Flow release bumps the pin, the base image is rebuilt, then Rebuild brings the sandbox up to date.",
  harnessesLoadFailed: "The harnesses could not be loaded.",
  harnessPinned: "Pinned {{version}}",
  harnessSdk: "Agent SDK {{version}}",
  harnessChecked: "checked {{time}}",
  harnessCheckFailed: "upstream check failed",
  harnessUpdate: "Update {{version}} available",
  harnessCurrent: "Up to date",
  harnessUnknown: "Unknown",
  harnessOutdated: "Sandbox outdated",
  harnessRebuild:
    "The sandbox runs an older version than pinned. Rebuild it under Sandbox to bring it up to date.",
  harnessesLoading: "Checking versions…",
  // API tokens.
  tokens: "API tokens",
  tokensHint: "Read-only access for scripts and agents.",
  tokenNew: "New token",
  tokenNewValue: "Read-only, shown once",
  tokenNewHint:
    "A token can read logs, sessions and sandbox journals, and change nothing. Flow shows it once, right after it is created.",
  tokenName: "Name",
  tokenNamePlaceholder: "e.g. log-reader",
  tokenExpires: "Expires",
  tokenExpires30: "30 days",
  tokenExpires90: "90 days",
  tokenExpiresNever: "Never",
  tokenCreate: "Create token",
  tokenCreating: "Creating…",
  invalidTokenName: "Use 1 to 64 characters.",
  invalidTokenExpiry: "Pick 30 days, 90 days or never.",
  tokenCreated:
    'Token "{{name}}" created. Copy it now: Flow shows it only once.',
  tokenSecret: "The new token",
  tokenCopy: "Copy",
  tokenCopied: "Copied",
  tokenCopyFailed: "Copying failed: select the token and copy it by hand.",
  tokenDone: "Done",
  tokenUsage:
    "Send it as Authorization: Bearer <token> on GET requests to {{origin}}/api.",
  tokensLoadFailed: "The tokens could not be loaded.",
  tokensEmpty: "No tokens yet.",
  tokenPrefix: "{{prefix}}…",
  tokenExpired: "expired",
  tokenNever: "never",
  tokenMeta:
    "Created {{created}} · Last used {{lastUsed}} · Expires {{expires}}",
  tokenMetaExpired:
    "Created {{created}} · Last used {{lastUsed}} · Expired {{expires}}",
  tokenRevoke: "Revoke",
  tokenRevoking: "Revoking…",
  confirmRevoke: 'Revoke "{{name}}"? Anything using it gets 401 from now on.',
  // Stored secrets.
  secrets: "Stored secrets",
  secretsHint:
    "Values every session can read as a file in the sandbox, back after a restart without typing them again.",
  secretNew: "New secret",
  secretNewValue: "Stored encrypted, never shown again",
  secretNewHint:
    "Every sandbox gets it as /run/flow/credentials/secrets/<name>, in memory only. Every session of every project can read it. A name in use replaces that secret.",
  secretName: "Name",
  secretNamePlaceholder: "e.g. flow-api-token",
  secretValueLabel: "Value",
  secretShow: "Show",
  secretHide: "Hide",
  secretStore: "Store secret",
  secretStoring: "Storing…",
  invalidSecretName:
    "Lower case letters, digits, '.', '_' and '-', starting with a letter or digit, up to 63.",
  invalidSecretValue:
    "Empty, or too large: one secret takes up to 64 KiB, all together 128 KiB.",
  invalidSecretCount: "Flow keeps at most 64 secrets.",
  secretsLoadFailed: "The secrets could not be loaded.",
  secretsEmpty: "No secrets yet.",
  secretPath: "/run/flow/credentials/secrets/{{name}}",
  secretMeta: "Stored {{created}} · Updated {{updated}}",
  secretDelete: "Delete",
  secretDeleting: "Deleting…",
  confirmSecretDelete:
    'Delete "{{name}}"? Sandboxes drop its file with the next push.',
  // Deploy servers.
  deploy: "Deploy servers",
  deployHint:
    "A deploy agent on a Docker host lets a session deploy a release there; Flow stores only its URL and token.",
  deployLoadFailed: "The deploy servers could not be loaded.",
  deployEmpty: "No deploy server yet.",
  deployAgent: "agent {{version}}",
  deploySeparator: " · ",
  deployNoTargets: "Nothing with a ship.deploy label runs here.",
  deployUnlabeled_one: "{{count}} service without a ship.deploy label",
  deployUnlabeled_other: "{{count}} services without a ship.deploy label",
  deployNoVersion: "–",
  deployNotDeployable: "not deployable: {{reason}}",
  deployReasonNotRunning: "not running",
  deployReasonOutsideStacks: "outside the stacks directory",
  deployReasonFilesOutsideStack: "compose files outside its directory",
  deployLast: "last deploy {{state}}, {{time}}",
  deployLastRunning: "last deploy {{state}}",
  deployNew: "Add a server",
  deployName: "Name",
  deployNamePlaceholder: "web-1",
  deployUrl: "URL",
  deployUrlPlaceholder: "flow.example.org",
  deployToken: "Token",
  deployTokenPlaceholder: "The agent's bearer token",
  deployAdd: "Add",
  deployAdding: "Adding…",
  deployNameTaken: "That name is taken.",
  // Why a server could not be asked, by the server's code.
  deployErrorTokenUnreadable:
    "Its token can no longer be read: remove the server and add it again.",
  deployErrorTokenRefused: "The agent refused the token.",
  deployErrorUnreachable: "The server could not be reached.",
  deployErrorTimeout: "The agent did not answer in time.",
  deployErrorBadStatus: "The agent answered with an error.",
  deployErrorNotAgent: "No deploy agent answers at this URL.",
  deployErrorBadAnswer: "The agent's answer could not be read.",
  deployErrorOther: "The server could not be asked ({{code}}).",
  // Why the add form refuses a field, by the server's code.
  deployInvalidName: "1–64 characters of a–z, 0–9 and -, not starting with -.",
  deployInvalidUrlFormat: "Not a URL.",
  deployInvalidUrlHttps: "Only https is supported.",
  deployInvalidUrlHost: "Needs a host name.",
  deployInvalidUrlPlain: "Must not carry a user, a query or a fragment.",
  deployInvalidTokenLength: "Must be 32 to 4096 characters long.",
  deployInvalidTokenChars:
    "Must not contain spaces, control or non-ASCII characters.",
  deployRemove: "Remove",
  deployRemoving: "Removing…",
  confirmRemoveServer:
    'Remove "{{name}}"? Flow forgets its URL and token; nothing changes on the host.',
  // GitHub.
  github: "GitHub",
  githubUnavailable: "Not available: this server has no GitHub App configured.",
  githubDisconnectedHint:
    "Connect to let agents push and reach private repositories.",
  githubPendingHint: "A connection was started but not confirmed on GitHub.",
  githubConnectedAs: "Connected as {{login}}",
  githubConnected: "Connected",
  githubSince: "since {{date}}",
  githubRenewBy: "renew by {{date}}",
  githubSeparator: " · ",
  githubExpiredHint:
    "The authorization expired. Agents cannot push or reach private repositories until you reconnect.",
  githubConnectedLine: "{{status}}. {{hint}}",
  githubReconnectHint:
    "After accepting new App permissions on GitHub, Reconnect only if agents still get 403.",
  githubPermissionGap:
    "The installation on {{account}} grants {{permission}} {{granted}}; Flow needs {{needed}}.",
  githubPermissionNone: "no access",
  githubLevelRead: "read-only",
  githubLevelWrite: "read and write",
  githubPermActions: "Actions",
  githubPermContents: "Contents",
  githubPermMetadata: "Metadata",
  githubPermPullRequests: "Pull requests",
  githubPermWorkflows: "Workflows",
  githubFixApp: "App permissions",
  githubFixAppHint: "Set it there and save.",
  githubFixInstallation: "Installation",
  githubFixInstallationHint:
    "Accept the permission request at the top of the page.",
  githubInstallationSuspended:
    "GitHub suspended the installation on {{account}}: agents reach none of its repositories.",
  githubFixSuspendedHint: "Unsuspend it there.",
  githubUnknownState: "The connection is in a state this page does not know.",
  pillUnavailable: "Unavailable",
  pillNotConnected: "Not connected",
  pillConnecting: "Connecting",
  pillConnected: "Connected",
  pillReconnect: "Reconnect needed",
  pillError: "Error",
  connect: "Connect",
  starting: "Starting…",
  reconnect: "Reconnect",
  startAgain: "Start again",
  disconnect: "Disconnect",
  disconnecting: "Disconnecting…",
  confirmDisconnect:
    "Disconnect GitHub? Agents can no longer push or reach private repositories. Running sessions keep working with what they already have.",
  // The device flow.
  deviceTitle: "Connect GitHub",
  deviceEnter: "Enter this code on GitHub to connect Flow.",
  deviceCode: "Code to enter on GitHub",
  deviceCopy: "Copy code",
  deviceCopied: "Copied",
  deviceCopyFailed: "Copying failed: select the code and copy it by hand.",
  deviceOpen: "Open GitHub",
  deviceOpenHint: "Opens in a new tab.",
  deviceExpiresIn: "The code expires in {{time}}.",
  deviceTime: "{{minutes}}:{{seconds}}",
  deviceWaiting: "Waiting for your confirmation on GitHub…",
  devicePaused:
    "Paused while this tab is hidden; it goes on when you come back.",
  deviceConnectedAs: "Connected as {{login}}.",
  deviceConnected: "GitHub is connected.",
  deviceDenied: "The connection was denied on GitHub.",
  deviceEnded:
    "This connection attempt is no longer open. Start again to get a new code.",
  deviceExpired: "The code expired before it was confirmed.",
  deviceFailed: "Connecting failed.",
  tryAgain: "Try again",
};
