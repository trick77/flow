// The composer: input, agent and model picker, permission modes, queue, and
// the start of a new session. Owned by the composer area.
export const composer = {
  placeholder: "Message",
  send: "Send message",
  queue: "Queue message",
  stop: "Stop the running turn",
  stopLabel: "Stop",
  stopBackground: "Stop background work",
  queued: "Queued",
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
  // Images attached to the next message.
  attach: "Attach images",
  attachDrop: "Drop images to attach",
  attachRemove: "Remove {{name}}",
  attachStranded:
    "Images can't be sent with a shell command or an answer. Remove them first.",
  attachTooMany: "At most 10 images per message.",
  attachNotImage: "That file is not an image this browser can read.",
  attachTooLarge: "That image stays above 3.7 MB even when scaled down.",
  attachTotalTooLarge: "Images of one message may total 20 MB at most.",
  // The session's first message and its images are still being sent.
  firstSending: "Sending the first message…",
  // The context window's ring before the send button.
  contextLabel: "Context window",
  contextUsage: "{{used}} of {{limit}} tokens in context",
  modePlan: "Plan",
  modeAsk: "Ask",
  modeAcceptEdits: "Accept edits",
  modeAuto: "Auto",
  modeFullAccess: "Full access",
  modePlanHint: "Read and propose, no edits or commands",
  modeAskHint: "Approve every edit and command",
  modeAcceptEditsHint: "Edits apply, commands still ask",
  modeAutoHint: "Safe commands run, risky ones ask",
  modeAutoHintOpencode: "Nothing asks. Sandbox limits still apply",
  modeFullAccessHint: "Nothing asks. Sandbox limits still apply",
  // The model and mode pickers.
  model: "Model",
  modelOf: "Model: {{agent}}, {{model}}",
  // The model button's name with the effort section in its menu; name is
  // modelOf's text.
  modelEffortOf: "{{name}}, effort: {{effort}}",
  mode: "Permission mode",
  modeOf: "Permission mode: {{mode}}",
  modeCapped: "Capped by the parent session",
  modelNextTurn: "Applies to the next turn",
  // The effort picker: how much the agent thinks before it answers.
  effort: "Effort",
  effortOf: "Effort: {{effort}}",
  effortDefault: "Agent default",
  effortDefaultHint: "The agent's own level for the model",
  effortLow: "Low",
  effortMedium: "Medium",
  effortHigh: "High",
  effortXhigh: "Extra high",
  effortMax: "Max",
  effortLowered: "A model without a level runs it lower",
  settingsFailed: "The change was not applied.",
  // Starting a new session.
  newTitle: "New session",
  project: "Project",
  projectOf: "Project: {{name}}",
  startQuestion: "What should we work on in <name>{{project}}</name>?",
  startHint:
    "Each repository gets a worktree from its default branch, on one new branch, when you start.",
  repos: "Repositories in this session",
  reposNone: "Pick at least one repository.",
  // A project with one repository: nothing to choose.
  workingIn: "Working in {{repo}}",
  // More repositories than chips fit: the menu button and its menu.
  repoPicked_one: "{{picked}} of {{n}} repository",
  repoPicked_other: "{{picked}} of {{n}} repositories",
  // The menu button's name; picked is repoPicked's text.
  reposOf: "Repositories in this session: {{picked}}",
  repoSearch: "Search repositories",
  repoSearchPlaceholder: "Search repositories",
  repoSearchNone: "No repository matches.",
  repoAll: "Select all",
  repoNone: "Select none",
  // A long project menu.
  projectSearch: "Search projects",
  projectSearchPlaceholder: "Search projects",
  projectSearchNone: "No project matches.",
  startPlaceholder: "Describe the task",
  // The new session's send button, naming where it starts.
  startIn: "Start in {{project}}",
  starting: "Starting…",
  // Under the first message while the server makes the session.
  startingSession: "Starting the session…",
  // Under a session's composer: the project its agent works in.
  runsIn: "Runs in {{project}}",
  agentUnavailable: "Not signed in",
  agentNoKey: "No key stored",
  noAgent:
    "No agent can run yet: store a Claude token, an Anthropic API key or a DeepSeek API key in Settings.",
  openSettings: "Open Settings",
  noIdentity:
    "No git identity: the agent's commits will fail until git name and email are both set.",
  openProfile: "Settings → Profile",
  noProject:
    "Create a project first: a session works in a project's repositories.",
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
  // Before the model in the model picker (wide screens only).
  agentPrefix: "{{agent}} · ",
  authSubscriptionToken: "Subscription token",
  authSubscriptionLogin: "Subscription login",
  authApiKey: "API key",
  orchestratedPlans: "An orchestrated session plans first",
};
