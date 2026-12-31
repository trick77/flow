// The conversation timeline: tool rows, cards, dividers. Owned by the timeline
// area.

// EN is an en space, as a literal one trips the linter.
const EN = String.fromCharCode(0x2002);

export const timeline = {
  label: "Conversation",
  // Above a long session's last turns, shown while the rest loads.
  previewEarlier: "Loading earlier turns…",
  // The arrow above the composer while the view stands away from the end.
  jumpToLatest: "Jump to latest",
  // Where a request that waits on the owner came: the card itself shows
  // last, above the composer.
  trace: {
    plan: "Plan · waiting on you, below",
    question: "Question · waiting on you, below",
    permission: "Permission request · waiting on you, below",
  },
  worked: "Worked for {{duration}}",
  working: "Working for {{duration}}",
  activity: "Activity",
  // Above a turn the agent began by itself: a background task ended or a
  // wake-up fired, no message asked for it.
  selfStarted: "Continued on its own",
  // Above a turn a schedule fired; the time it was due follows.
  triggered: {
    wakeup: "Woke up",
    cron: "Scheduled run",
  },
  triggeredAt: "due {{time}}",
  // A group's size and its failed steps, on its folded line.
  steps_one: "{{n}} step",
  steps_other: "{{n}} steps",
  stepsFailed_one: "{{n}} failed",
  stepsFailed_other: "{{n}} failed",
  // An earlier group's steps that still run (a background subagent).
  stepsRunning_one: "{{n}} running",
  stepsRunning_other: "{{n}} running",
  // The live region: the state of work, announced once per change.
  workState: {
    working: "Working",
    waiting: "Waiting for you",
    done: "Done",
    failed: "Failed",
  },
  // Subagent and background tasks (Claude's task messages).
  taskBackground: "Background task",
  taskRunning: "running in background",
  taskStatus: {
    completed: "finished",
    failed: "failed",
    stopped: "stopped",
    paused: "paused",
    // A later turn runs it again, on a row further down.
    continued: "continued below",
  },
  // A task without an end, on a workflow's row.
  taskStatusRunning: "running",
  // What a task used: tokens (compact, exact on hover) and tool calls.
  taskTokens_one: "{{n}} token",
  taskTokens_other: "{{n}} tokens",
  taskTokensTitle_one: "{{n}} token",
  taskTokensTitle_other: "{{n}} tokens",
  taskToolUses_one: "{{n}} tool use",
  taskToolUses_other: "{{n}} tool uses",
  // Stops just this background task; the turn and other tasks go on.
  taskStop: "Stop",
  taskStopAria: "Stop {{name}}",
  // The stop was taken; the task has not reported its end yet.
  taskStopping: "Stopping…",
  // A workflow script (Claude's Workflow tool).
  workflowRunning: "Running workflow",
  workflowRan: "Ran workflow",
  workflowScript: "Script",
  // Claude's schedule tools: a wake-up, a scheduled prompt, its cancel, the
  // list.
  scheduleTools: {
    wakeup: "Scheduled a wake-up",
    wakeupRunning: "Scheduling a wake-up",
    cronCreate: "Scheduled",
    cronCreateRunning: "Scheduling",
    cronDelete: "Cancelled schedule",
    cronDeleteRunning: "Cancelling schedule",
    cronList: "Listed schedules",
    cronListRunning: "Listing schedules",
  },
  // A wake-up's delay and the time it fires.
  wakeupIn: "in {{duration}}",
  wakeupWhen: "in {{duration}} → {{time}}",
  scheduleRecurring: "recurring",
  scheduleOnce: "once",
  scheduleCount_one: "{{n}} scheduled",
  scheduleCount_other: "{{n}} scheduled",
  scheduleField: {
    reason: "Reason",
    prompt: "Prompt",
    schedule: "Schedule",
    next: "Next run",
    id: "Id",
  },
  // The bar of what the session has scheduled, above the composer.
  scheduleBar: "Scheduled",
  scheduleNext: "next {{time}}",
  // A one-shot in the bar: when it fires, in the owner's time.
  scheduleOnceAt: "Once at {{time}}",
  outcome: {
    interrupted: "interrupted",
    error: "ended with an error",
    lost: "stopped unexpectedly",
  },
  // Between a running subagent and its latest step on the live line.
  stepIn: `${EN}›${EN}`,
  separator: " · ",
  listSeparator: ", ",
  resumedAt: "Session resumed · {{when}}",
  fromParent: "From parent session",
  fromChild: "Report from a started session",
  fromPeer: "From another session",
  fromHandoff: "Handed over from another session",
  fromChat: "From the Flow chat, started with your click",
  // The owner's message without text that starts a build from a spec.
  buildStarted: "Started building the approved spec",
  // The approved spec a session was started from, over its first message;
  // a revision's start; a revision sent to the build.
  specCardKind: "Spec",
  specCardBase: "Starts from spec",
  specCardRevised: "Revised spec",
  specCardApproved: "approved",
  specCardOpen: "Open spec session",
  // Cards for sessions this one started and the reports they sent back.
  childStarted: "Started session",
  childStartedSpec: "Spec session started",
  childStartedBuild: "Build session started",
  childReported: "Report from",
  startedSession: "a started session",
  // The same card for the reply of a session this one wrote to.
  peerReplied: "Reply from",
  otherSession: "another session",
  reportOutcome: {
    done: "Done",
    failed: "Failed",
    needs_user: "Needs you",
  },
  // Tool rows: a verb per tool kind, done and running.
  verbs: {
    read: "Read",
    edit: "Edited",
    write: "Wrote",
    search: "Searched for",
    bash: "Ran",
    web: "Fetched",
    todo: "Updated the todo list",
    subagent: "Subagent",
    mcp: "Called",
    question: "Asked a question",
    plan: "Proposed a plan",
    other: "Used",
  },
  verbsRunning: {
    read: "Reading",
    edit: "Editing",
    write: "Writing",
    search: "Searching for",
    bash: "Running",
    web: "Fetching",
    todo: "Updating the todo list",
    subagent: "Subagent",
    mcp: "Calling",
    question: "Asking a question",
    plan: "Proposing a plan",
    other: "Using",
  },
  // Flow's own MCP tools say what they do instead of "Calling <name>"; a
  // call that did not work, a permission request, a task's step name the
  // tool.
  flowTools: {
    create_session: {
      running: "Starting a session",
      done: "Started a session",
      name: "Start session",
    },
    send_message: {
      running: "Messaging a session",
      done: "Messaged a session",
      name: "Message session",
    },
    get_status: {
      running: "Checking a session",
      done: "Checked a session",
      name: "Session status",
    },
    list_sessions: {
      running: "Listing sessions",
      done: "Listed sessions",
      name: "List sessions",
    },
    wait_for_sessions: {
      running: "Waiting for sessions",
      done: "Waited for sessions",
      name: "Wait for sessions",
    },
    end_session: {
      running: "Ending a session",
      done: "Ended a session",
      name: "End session",
    },
    list_projects: {
      running: "Listing projects",
      done: "Listed projects",
      name: "List projects",
    },
    preview: {
      running: "Opening a preview",
      done: "Opened a preview",
      name: "Preview",
    },
    request_secret: {
      running: "Asking for a secret",
      done: "Asked for a secret",
      name: "Request secret",
    },
    propose_plan: {
      running: "Proposing a plan",
      done: "Proposed a plan",
      name: "Propose plan",
    },
  },
  // Any other MCP tool: its words and the server it comes from.
  mcpTool: "{{tool}} ({{server}})",
  created: "Created",
  searchIn: "in",
  results_one: "{{n}} result",
  results_other: "{{n}} results",
  linesAdded: "+{{n}}",
  linesRemoved: "−{{n}}",
  exitCode: "exit {{code}}",
  toolFailed: "failed",
  toolDenied: "denied",
  // Claude Code refused the call itself; the reason in its own words.
  toolRefused: "Denied by Claude Code: {{reason}}",
  toolInterrupted: "interrupted",
  pullRequest: "pull request #{{n}}",
  // A command the owner ran in bash mode, on the user's side.
  shellLabel: "Your shell command",
  shellExit: "exit {{code}}",
  shellKilled: "killed",
  shellFailed: "failed",
  shellDone: "done",
  shellRunning: "running",
  shellOutput_one: "Output, {{n}} line",
  shellOutput_other: "Output, {{n}} lines",
  shellNoOutput: "No output",
  shellBackground: "in background",
  shellStop: "Stop",
  shellStopAria: "Stop {{command}}",
  thoughtMore: "Show more",
  thoughtLess: "Show less",
  thoughtTruncated: "Shortened: the start and the end of the thinking only.",
  // Generic rows: provider messages and tools nobody maps yet.
  passthrough: "Provider message",
  rawInput: "Input",
  rawResult: "Result",
  rawTruncated: "Shortened: the start of the content only.",
  // A shell call the sandbox's load admission holds until there is room.
  toolHeld: "Waiting for free capacity (place {{n}})",
  // A merge (flowd land) that waits behind other sessions' on the same files.
  toolLanding: "Waiting to land (place {{n}})",
  // Permission card. The agent's own name comes from the common namespace.
  agentUnknown: "The agent",
  permissionTitle: {
    command: "{{agent}} wants to run a command",
    edit: "{{agent}} wants to edit a file",
    write: "{{agent}} wants to create a file",
    read: "{{agent}} wants to read a file",
    web: "{{agent}} wants to open a web page",
    mcp: "{{agent}} wants to use {{tool}}",
    secret: "{{agent}} asks for a secret",
    other: "{{agent}} wants to use {{tool}}",
  },
  approvalNeeded: "Approval needed",
  commandPrompt: "$ ",
  cwdIn: "in",
  modeIs: "mode {{mode}}",
  allowOnce: "Allow once",
  allowAlways: "Allow for this session",
  // The hint when the provider offers no rule: Flow remembers exactly this.
  allowExact: {
    command: "Allow for this session: this exact command",
    file: "Allow for this session: this exact file",
    request: "Allow for this session: this exact request",
  },
  // A request the host allowed by itself from that earlier choice.
  resolvedRemembered: "Allowed for this session (remembered)",
  deny: "Deny",
  resolved: {
    allow_once: "Allowed once",
    allow_always: "Allowed for this session",
    deny: "Denied",
    expired: "Expired",
  },
  // Secret card: a permission request of kind secret. The value goes to the
  // server only, never into an event.
  secretNeeded: "Input needed",
  secretValue: "Value for {{name}}",
  secretValueUnnamed: "Secret value",
  secretShow: "Show",
  secretHide: "Hide",
  secretNote:
    "Stored as a file in the sandbox until this session stops. It never appears in the chat. Spaces and line breaks around it are dropped.",
  secretHandOver: "Hand over",
  secretDecline: "Decline",
  secretNotOpen: "This request is no longer open.",
  // {{name}} is shown in mono.
  secretResolved: {
    provided: "Secret {{name}} provided",
    declined: "Secret {{name}} declined",
  },
  secretResolvedUnnamed: {
    provided: "Secret provided",
    declined: "Secret declined",
  },
  // Question card.
  question: "Question",
  questionsTitle_one: "{{n}} question from {{agent}}",
  questionsTitle_other: "{{n}} questions from {{agent}}",
  questionOther: "Other answer (optional)",
  sendAnswer: "Send answer",
  answerInComposer: "Answer in the composer",
  answered: "Answered",
  questionsAnswered_one: "{{n}} question answered",
  questionsAnswered_other: "{{n}} questions answered",
  // The badge for the option the agent marked "(Recommended)".
  recommended: "Recommended",
  answeredInComposer: "Answered in the composer",
  questionExpired: "Question not answered",
  declineQuestion: "Decline",
  questionDeclined: "Question declined",
  // Plan card.
  plan: "Plan",
  awaitingApproval: "Awaiting approval",
  // A spec session's plan in its conversation, the document on its page.
  planVersion: "Plan v{{n}}",
  planUnits_one: "{{count}} unit",
  planUnits_other: "{{count}} units",
  planCriteria_one: "{{count}} acceptance criterion",
  planCriteria_other: "{{count}} acceptance criteria",
  openSpec: "Open spec",
  planPillApproved: "Approved",
  planPillChanges: "Changes asked",
  planPillExpired: "Not answered",
  copyPlan: "Copy plan",
  // Leads an acceptance criterion's check in a plan.
  acCheck: "Check",
  approvePlan: "Approve plan",
  keepPlanning: "Keep planning",
  planFeedback: "What should the agent change?",
  sendFeedback: "Send feedback",
  cancel: "Cancel",
  planApproved: "Plan approved",
  planApprovedMode: "continues in {{mode}}",
  planRejected: "Kept planning",
  planExpired: "Plan not answered",
  // Files card.
  // The preview card below an agent's text holding a preview address. A
  // port is an identifier: passed raw, never grouped.
  previewPort: "Dev server on port {{port}}",
  previewImages_one: "{{n}} image",
  previewImages_other: "{{n}} images",
  previewFiles_one: "{{n}} file",
  previewFiles_other: "{{n}} files",
  previewOpen: "Open in new tab",
  previewOpenFile: "Open {{label}}",
  previewMore: "+{{n}} more",
  previewCopy: "Copy address",
  // A code block's copy button, an icon alone: its accessible names.
  codeCopied: "Copied",
  codeCopyFailed: "Copy failed",
  codeCopyLabel: "Copy code",
  // Under the owner's message and a turn's last answer.
  copyMessage: "Copy message",
  copyAnswer: "Copy answer",
  readAloud: "Read aloud",
  stopReading: "Stop reading",
  previewStopped: "Not running any more.",
  filesChanged_one: "{{n}} file changed",
  filesChanged_other: "{{n}} files changed",
  filesShowDiff: "Show or hide the diff",
  todos: "Todos",
  todosDone: "{{done}} of {{total}}",
  workingNow: "Working…",
  // No turn runs, a background task of an earlier one still does.
  workingLate: "Running in the background",
  // The same, with how many background tasks run.
  workingLateCount_one: "{{n}} task runs in the background",
  workingLateCount_other: "{{n}} tasks run in the background",
  // The running turn thinks, in place of "Working…".
  thinkingNow: "Thinking…",
  // One sentence per notice code (docs/events.md, "Notice codes"). Codes are
  // free-form strings: an unknown one shows noticeUnknown.
  notices: {
    context_compacted: "The conversation was compacted to free up context.",
    context_compaction_failed: "Compacting the conversation failed.",
    rate_limited: "Rate limited. The agent waits and retries.",
    rate_limit_warning: "The agent is close to its rate limit.",
    api_retry: "The model provider did not answer. Retrying.",
    auth_required: "The agent needs to log in again.",
    provider_error: "The model provider answered with an error.",
    mode_change_failed:
      "The mode could not be changed. The previous one stays.",
    mode_unmapped:
      "The agent switched to a permission mode Flow does not show and did not switch back. It may ask before every action.",
    plan_refused:
      "The agent switched to plan and did not switch back. A build from a spec runs in auto.",
    model_change_failed: "The model could not be changed.",
    effort_change_failed:
      "The effort could not be changed. The previous one stays.",
    draft_too_large: "An agent event was too large to show.",
    request_too_large:
      "A request was too large to show. The agent was told no.",
    sidecar_translate_failed:
      "A message from the agent could not be read. It is shown as received.",
    sidecar_bad_command: "The agent adapter refused a command.",
    sidecar_command_skipped: "The agent adapter skipped a command.",
    sidecar_shutting_down: "The agent is stopping and took no new command.",
    sidecar_busy: "The agent was still busy and did not take the message.",
    sidecar_reply_not_pending:
      "That request was no longer open. The reply was not delivered.",
    github_token_expired:
      "The GitHub token expired. Flow renews it; git and gh fail until then.",
    github_disconnected:
      "A clone or push failed because GitHub is not connected. Connect it in Settings.",
    message_may_not_have_run:
      "The agent stopped during this message. It may not have run, or only in part. Send it again if needed.",
    reply_failed:
      "An answer could not be delivered to the agent. It may still be waiting: stop the turn if nothing moves.",
    interrupt_failed:
      "The stop did not reach the agent. It is still running: stop again.",
    sidecar_attachment_failed:
      "An attachment of the message could not be read. The message was not sent.",
    sidecar_message_dropped:
      "The message did not reach the agent. Send it again.",
    agents_missing:
      "A subagent this session is meant to work with did not start: {{agents}}. Work it would have taken is done without it.",
  },
  // rate_limit_warning, as far as its params tell.
  rateLimit: {
    usedResets: "{{limit}}: {{used}} used, resets {{when}}.",
    used: "{{limit}}: {{used}} used.",
    resets: "{{limit}}: almost used up, resets {{when}}.",
    close: "{{limit}}: almost used up.",
    names: {
      fiveHour: "5-hour limit",
      weekly: "Weekly limit",
      weeklyOpus: "Weekly Opus limit",
      weeklySonnet: "Weekly Sonnet limit",
      weeklyFable: "Weekly Fable limit",
      credits: "Usage credit limit",
      unknown: "Rate limit",
    },
  },
  noticeUnknown: "Notice: {{code}}",
  // A message's files: a thumbnail still loading, the large view's close, a
  // PDF's download under its name.
  attachmentLoading: "Loading {{name}}",
  imageClose: "Close image",
  attachmentDownload: "Download {{name}}",
  // A thumbnail that could not be read for now: a click reads it again.
  attachmentRetry: "Load again",
  attachmentRetryName: "Load {{name}} again",
};
