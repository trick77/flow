import type {
  Attachment,
  ContextUsage,
  FileChange,
  McpServerState,
  MessageOrigin,
  MessageSpec,
  NoticeLevel,
  OpenBlock,
  PassthroughDisplay,
  PermissionDecision,
  PermissionMode,
  PermissionRequested,
  PlanProposed,
  PlanResolved,
  Provider,
  ProviderPassthrough,
  QuestionAsked,
  QuestionResolved,
  ReportOutcome,
  ScheduleItem,
  SessionKind,
  SessionStatus,
  TaskEnded,
  TaskKind,
  TaskStarted,
  TaskUpdated,
  TodoItem,
  ToolKind,
  ToolOrigin,
  ToolResult,
  ToolStatus,
  TurnOrigin,
  TurnOutcome,
  TurnTrigger,
  TypedEvent,
} from "../contract/events.gen";
import type {
  Course,
  CourseMockFile,
  CourseSpan,
  CourseStepId,
} from "../api/types.gen";
import { stepKey } from "../course/model";
import { resultData, resultPrint } from "../course/results/data";
import type { PreviewGroup } from "../preview/PreviewButton";
import {
  fileLabel,
  findLinks,
  isImagePath,
  parsePreviewLink,
} from "../preview/previewLink";
import { sameLine, type StreamState } from "./state";

// Every item and row knows its place in the log: the seq of the event that
// created it, or of the last event with a seq before it (an event may lack
// one); absent when no event before it had one. Set once, never changed.
interface Placed {
  seq?: number;
}

// One tool call: tool.started and, once there, its tool.finished.
export interface ToolRow extends Placed {
  type: "tool";
  key: string;
  toolId: string;
  name: string;
  kind: ToolKind;
  path?: string;
  command?: string;
  pattern?: string;
  url?: string;
  description?: string;
  // The subagent type its call asked for.
  agentType?: string;
  // The raw input: all a tool the adapter does not know shows of its call.
  input?: unknown;
  inputTruncated?: boolean;
  // Called by a subagent (parentTool).
  nested: boolean;
  // The tool.started envelope's time, for a running call's clock.
  startedAt?: string;
  // The call returns at once and its task runs on (ToolStarted.background).
  background?: boolean;
  // That subagent's call, when it has a row: its work goes on while the
  // subagent's does.
  parent?: string;
  // The subagent or background task this call runs (Claude's
  // system/task_started and system/task_notification).
  task?: ToolTask;
  // user: a command the owner ran in bash mode, not the agent's call. Its
  // row is a group of its own, outside any turn.
  origin?: ToolOrigin;
  // A user command's run (its tool.started's cmd, the shell.run command id)
  // what a stop of just this command names.
  runId?: string;
  // A user command exited while processes it started still run; a later
  // tool.finished without detached says they are gone.
  detached?: boolean;
  // Set once a user command was detached, never cleared: its final end
  // repeats the first one's duration, which is not how long the leftovers
  // ran.
  wasDetached?: boolean;
  // The sandbox's load admission holds the call before it runs: its place
  // in the queue, 1 runs next (gate.queued with its toolId, until its
  // gate.started or its end).
  held?: number;
  // The call merges a pull request (flowd land) and waits behind other
  // sessions' landings: its place, 1 lands next. It runs, often in the
  // background with its call finished, so it says something only while the
  // call or its task runs (landingPlace).
  landing?: number;
  // Claude Code itself refused the call, and why.
  refused?: string;
  finished?: {
    status: ToolStatus;
    result?: ToolResult;
    durationMs?: number;
    output?: string;
    outputTruncated?: boolean;
    rawResult?: unknown;
    rawResultTruncated?: boolean;
  };
}

// A provider message the adapter does not map (provider.passthrough): its
// name and the message as received. Nothing an agent emits is invisible.
export interface RawRow extends Placed {
  type: "raw";
  key: string;
  provider: Provider;
  name: string;
  raw: unknown;
  rawTruncated: boolean;
  nested: boolean;
}

// Where a task stands: absent while it runs; how it ended (Claude's
// task_notification status), or paused (task_updated); continued: a later
// turn runs it again on a row of its own.
type TaskStatus = "completed" | "failed" | "stopped" | "paused" | "continued";

// What a task has used so far (Claude's task_progress and task_notification
// usage): tokens, tool calls, run time.
export interface TaskUsage {
  tokens?: number;
  toolUses?: number;
  durationMs?: number;
}

// Claude's task_type of a workflow script (the Workflow tool).
const WORKFLOW_TASK = "local_workflow";

// What a task row shows besides its status, a call's row and a quiet row
// alike.
interface TaskFacts {
  // The provider's task id: a stop of just this task names it.
  taskId: string;
  // Claude's task_type (local_workflow, local_bash, local_agent, ...).
  taskType?: string;
  // A workflow's name (task_started's workflow_name, else its description).
  workflowName?: string;
  // The task_started envelope's time: a running task's clock.
  startedAt?: string;
  usage?: TaskUsage;
  // The agent offers no stop for this task (task.started's noStop).
  noStop?: boolean;
}

export interface ToolTask extends TaskFacts {
  // Runs in the background: the call returned at once, the task goes on.
  background: boolean;
  // Not activity (the SDK's ambient: watchers, housekeeping): no spinner, no
  // step, not running work.
  ambient: boolean;
  status?: TaskStatus;
  summary?: string;
}

// A task no tool call of its turn announced: what it was asked and how it
// stands. Its later bookends update this row wherever it sits.
export interface TaskRow extends TaskFacts, Placed {
  type: "task";
  key: string;
  description?: string;
  background: boolean;
  ambient: boolean;
  status?: TaskStatus;
  summary?: string;
  nested: boolean;
}

// The task fields a message may set or clear, on either kind of row.
const OPTIONAL_TASK_FIELDS = [
  "status",
  "summary",
  "taskType",
  "workflowName",
  "startedAt",
  "usage",
  "noStop",
] as const satisfies readonly (keyof ToolTask & keyof TaskRow)[];

// taskRuns: a background task (a call's or a row of its own) still runs: no
// end yet, and not ambient work.
export function taskRuns(t: ToolTask | TaskRow | undefined): boolean {
  return t?.background === true && !t.ambient && t.status === undefined;
}

// landingPlace is the place of a call that still waits to land.
export function landingPlace(row: ToolRow): number | undefined {
  return row.finished === undefined || taskRuns(row.task)
    ? row.landing
    : undefined;
}

// isWorkflow: the task runs a workflow script.
export function isWorkflow(t: ToolTask | TaskRow | undefined): boolean {
  return t?.taskType === WORKFLOW_TASK;
}

// What a running background task is: a shell command, a Monitor watch, a
// workflow script, a subagent, or an OpenCode job of another kind.
export type BackgroundKind = "shell" | "monitor" | "workflow" | "agent" | "job";

// A background task that still runs (taskRuns on its row), turn open or not;
// with foreground, the open turn's subagent call.
export interface BackgroundTask {
  taskId: string;
  // The key of the row that shows this task in the transcript.
  rowKey: string;
  kind: BackgroundKind;
  // workflowName ?? description ?? command ?? taskId.
  label: string;
  // The Bash/Monitor command of the call that started it.
  command?: string;
  // The task_started envelope's time.
  startedAt?: string;
  // The newest task_progress: its last tool and summary.
  activity?: { tool?: string; text?: string };
  // Its place while it waits to land (landingPlace).
  landing?: number;
  toolUses?: number;
  // Its output can be read: task.started's output, else a shell or a Monitor
  // watch.
  hasOutput: boolean;
  // The agent offers no stop for this task.
  noStop?: boolean;
  provider?: string;
  // The open turn's foreground subagent call: not in the counted set, ends
  // with its call or its turn, no stop of its own.
  foreground?: true;
  // The subagent type its call asked for.
  agentType?: string;
}

// A subagent's text (assistant.text with parentTool): under its subagent's
// row with the steps it narrates, not a step itself.
export interface NoteRow extends Placed {
  type: "note";
  key: string;
  text: string;
  nested: true;
}

// The agent's own thinking (assistant.thinking) in its turn's group: not a
// step, and it closes no group.
export interface ThoughtRow extends Placed {
  type: "thought";
  key: string;
  text: string;
  // text is the head and the tail of a longer block.
  truncated?: boolean;
}

export type ActivityRow = ToolRow | RawRow | TaskRow | NoteRow | ThoughtRow;

export interface UserItem extends Placed {
  type: "user";
  key: string;
  text: string;
  ts: string;
  origin: MessageOrigin;
  // The sending session for origin parent_session, child_report,
  // peer_session and handoff.
  fromSession?: string;
  // The images sent along, absent when there are none.
  attachments?: Attachment[];
  // The approved spec the session was started from: only on its first
  // message.
  spec?: MessageSpec;
}

// This session started another one (child.started).
export interface ChildStartedItem extends Placed {
  type: "child-started";
  key: string;
  session: string;
  title: string;
  repos: string[];
  mode: PermissionMode;
  // Set only for a handoff.
  kind?: SessionKind;
}

// A session this one started or wrote to reported back (child.reported).
export interface ChildReportedItem extends Placed {
  type: "child-reported";
  key: string;
  session: string;
  title?: string;
  outcome: ReportOutcome;
  summary?: string;
  // The reply of a session this one wrote to but did not start.
  peer?: boolean;
}

// A group of a turn's activity: the tool and task rows between two of
// the agent's texts, messages read inside the turn, resolved plans or
// resolved questions. Each of them splits the turn's activity, so a step always lands below the newest of them and
// never pushes it down. A plan or question splits only once resolved: while
// it is open, a row (a call sent along with it) joins the group above it if
// that group is still open; after a text or another card's resolution it
// opens one below the open card. The card's own call always sits above its
// card, whenever it comes. A permission card does not split (one group per
// approval would cut a turn into one-step groups). A subagent's step and text
// land under its subagent's row, in that row's group (a subagent's text
// without that row splits like the agent's). The turn's latest group carries
// its clock, "Working for ..." / "Worked for ...".
export interface FoldItem extends Placed {
  type: "fold";
  key: string;
  // The turn runs (every group of it: rows still spin).
  running: boolean;
  // The turn's latest group: the one with the clock and the outcome.
  latest: boolean;
  // turn.started's time, for the running clock.
  startedAt?: string;
  durationMs?: number;
  outcome?: TurnOutcome;
  // The agent began this turn by itself: its first group says so, as no
  // user message stands above it.
  selfStarted?: boolean;
  // With selfStarted: the schedule that fired it (a wake-up, a scheduled
  // prompt) and when it was due, when the adapter said so.
  trigger?: TurnTrigger;
  scheduledFor?: string;
  rows: ActivityRow[];
}

export interface TextItem extends Placed {
  type: "text";
  key: string;
  text: string;
  // Still being written (deltas); replaced by the durable assistant.text.
  live: boolean;
  // When the durable block was written; a live one has none.
  ts?: string;
  // The turn's last answer, once the turn ended: it shows its time.
  endsTurn?: boolean;
}

export interface TodoListItem extends Placed {
  type: "todo";
  key: string;
  items: TodoItem[];
}

export interface PermissionItem extends Placed {
  type: "permission";
  key: string;
  request: PermissionRequested;
  decision?: PermissionDecision;
  // remembered: the host allowed it by itself, from the owner's earlier
  // "allow for this session" on this exact request.
  remembered?: boolean;
}

// The agent's questions (question.asked) and, once there, how they were
// resolved (question.resolved).
export interface QuestionItem extends Placed {
  type: "question";
  key: string;
  request: QuestionAsked;
  // When it was asked.
  ts?: string;
  // The turn it was asked in.
  turn?: string;
  resolved?: QuestionResolved;
  // Still answerable: no resolution and no other turn has started since. It
  // outlives its own turn: a host stopped with the question open ends the
  // turn, and the answer starts the session again.
  open: boolean;
}

// A plan the agent presents for approval (plan.proposed) and its outcome
// (plan.resolved).
export interface PlanItem extends Placed {
  type: "plan";
  key: string;
  request: PlanProposed;
  turn?: string;
  resolved?: PlanResolved;
  // Still answerable: no resolution and no other turn has started since. It
  // outlives its own turn: a host stopped with the plan open ends the turn,
  // and the answer starts the session again.
  open: boolean;
}

// A step's marker: where a pass of a course step began, often before the
// course.updated that named it. seq is its place, no later than the group of
// the call it stands above; passes are told apart by their span's. course is the snapshot as
// of the pass's last change while it was its step's newest.
export interface MarkerItem extends Placed {
  type: "marker";
  key: string;
  seq: number;
  span: CourseSpan;
  course: Course;
}

// A step's result as one course.updated changed it (resultPrint), at that
// event's seq or above the call that ran then; the snapshot holds what it showed then.
export interface ResultItem extends Placed {
  type: "result";
  key: string;
  seq: number;
  step: CourseStepId;
  repo?: string;
  at: string;
  course: Course;
}

// A message waiting in the session's queue (message.queued until its
// message.dequeued).
export interface QueuedMessage {
  messageId: string;
  text: string;
  origin: MessageOrigin;
  attachments?: Attachment[];
  // Handed into the running turn, not read yet.
  steer?: boolean;
  // Origin child_report: the report this message delivers.
  report?: {
    session: string;
    title?: string;
    outcome: ReportOutcome;
    peer?: boolean;
  };
  // A revision's approved spec sent to the build: no text of its own.
  revision?: { title: string; version?: number };
}

export interface FilesItem extends Placed {
  type: "files";
  key: string;
  repo: string;
  files: FileChange[];
  // The turn's totals over all files: added and removed whenever the event
  // carries them (the host sets them on every event). totalFiles alone says the
  // event cut the list short.
  totalFiles?: number;
  added?: number;
  removed?: number;
}

export interface ResumedItem extends Placed {
  type: "resumed";
  key: string;
  ts: string;
}

export interface NoticeItem extends Placed {
  type: "notice";
  key: string;
  code: string;
  level: NoticeLevel;
  params?: Record<string, string>;
}

// A preview the agent handed the owner: the addresses of this session's
// preview hosts in its text, below that text (withPreviews). ports: dev
// servers, one entry per distinct address (port and to); files: port 0, the
// files of the session's directory (to: path, query and fragment; title: the
// agent's link text; image: Flow can show it itself; version: its text's
// time, a file named again may be another picture).
export interface PreviewItem extends Placed {
  type: "preview";
  key: string;
  // Its text's time.
  ts?: string;
  ports: { port: number; to: string; url: string }[];
  files: {
    label: string;
    to: string;
    url: string;
    title?: string;
    image: boolean;
    version: string;
  }[];
}

export type TimelineItem =
  | PreviewItem
  | UserItem
  | FoldItem
  | TextItem
  | TodoListItem
  | PermissionItem
  | QuestionItem
  | PlanItem
  | FilesItem
  | ResumedItem
  | NoticeItem
  | ChildStartedItem
  | ChildReportedItem
  | MarkerItem
  | ResultItem;

// The agent thinks right now: the open turn's latest activity is a thinking
// estimate (a pass-through with display thinking). A marker without data.
export type Thinking = Record<string, never>;

// THINKING is the one marker every fold hands out: the same object, so the
// memoized items it reaches re-render only when it comes or goes.
const THINKING: Thinking = {};

// The tool kinds that may change a worktree (Folded.fileTouches).
const FILE_TOUCHES: ReadonlySet<ToolKind> = new Set(["edit", "write", "bash"]);

// One compaction of the main conversation, from its context_compacted notice.
export interface Compaction {
  // The notice's seq.
  seq: number;
  // The notice's ts.
  ts: string;
  // "auto" | "manual" as the provider names it.
  trigger?: string;
  preTokens?: number;
  postTokens?: number;
}

// TurnWork is the open turn's work so far: its tool calls (subagents' own
// included) and the tokens its subagent tasks reported. tokens is absent
// when no task reported any; the main conversation's tokens are not in it.
export interface TurnWork {
  tools: number;
  tokens?: number;
}

export interface Folded {
  items: TimelineItem[];
  thinking?: Thinking;
  // The latest session.status in the log.
  status?: SessionStatus;
  // A turn.started without its turn.ended.
  turnOpen: boolean;
  // Who started the open turn (turn.started's origin, user when absent);
  // undefined while no turn is open.
  turnOrigin?: TurnOrigin;
  // The origin of the message that started the open turn (the host steers
  // only into the owner's); undefined while no turn is open, in a turn the
  // provider began, or when the log holds no such message.
  turnFrom?: MessageOrigin;
  // The running turn's turn.started time, for the working indicator's clock.
  turnStartedAt?: string;
  // What the open turn did so far, before its cost arrives with its end.
  turnWork?: TurnWork;
  // The tool the open turn runs right now, for the working indicator.
  openTool?: ToolRow;
  // The open turn's running foreground calls: no background launch, no
  // call whose task runs on, no subagent's own calls.
  runningTools?: readonly ToolRow[];
  // A background task still runs whose turn is over: the session's work goes
  // on with no turn showing it.
  lateWork: boolean;
  // Every background task still running, in start order, turn open or not.
  backgroundTasks: BackgroundTask[];
  // The open turn's running foreground subagent calls, in start order: not
  // the counted set. Absent when none runs.
  foregroundAgents?: readonly BackgroundTask[];
  // The stream still reads the log back to where the session stood when it
  // was opened (StreamState.replayTo).
  replay: boolean;
  // The stream has read the log back to where the session stood when it was
  // opened. Not !replay: replay stays true on an idle session once read back
  // (lastSeq == replayTo), so it never marks the end of the read-back.
  caughtUp: boolean;
  // The stream said it has read the log to its end (stream.caught_up), or the
  // state came back remembered: the transcript is there, no quiet gap to
  // wait for before showing it.
  ended: boolean;
  // The stream itself said stream.caught_up (a remembered state does not
  // count): what it read up to here is read back, not news.
  readBack: boolean;
  // The last durable seq folded: the reveal times its quiet gap on it, so
  // live text deltas do not count as the read-back going on.
  readSeq: number;
  // Frames of a read-back are held back (StreamState.reading): the reveal
  // waits for them rather than showing what stands before them.
  reading: boolean;
  provider?: Provider;
  // The queue, head first.
  queue: QueuedMessage[];
  // The question waiting for an answer: unresolved and no other turn has
  // started since. A message typed in the composer answers it.
  pendingQuestion?: QuestionItem;
  // A command the owner ran in bash mode has not exited: the composer's stop
  // button kills it. Processes an exited one left running (a dev server
  // started with &) do not count: only their row's own stop ends them.
  shellRunning: boolean;
  // What the agent has scheduled in the session: the last schedule.updated
  // snapshot; empty or absent, nothing.
  schedule?: readonly ScheduleItem[];
  // The session's MCP servers: the last mcp.status snapshot; absent before
  // the agent reported any.
  mcp?: readonly McpServerState[];
  // The main conversation's context window as last reported.
  context?: ContextUsage;
  // The main conversation's compactions, in log order.
  compactions: Compaction[];
  // The compaction the context as last reported still comes from.
  compactedNow?: Compaction;
  // How many edit, write and bash calls (the agent's or the owner's) have
  // finished: each may have changed the worktree, so an open diff panel
  // reads again when it grows. No file event exists before turn end.
  fileTouches: number;
}

// Logs before ProviderPassthrough.display only, down to legacyDisplay: the
// adapter says now which messages get no row and which one is the indicator.
//
// Claude Code's interrupt marker: the user message it records when a turn is
// stopped. The turn's outcome says so already.
const INTERRUPT_MARKERS = new Set([
  "[Request interrupted by user]",
  "[Request interrupted by user for tool use]",
]);

function interruptMarker(raw: unknown): boolean {
  if (raw === null || typeof raw !== "object") return false;
  const content = (raw as { message?: { content?: unknown } }).message?.content;
  const texts =
    typeof content === "string"
      ? [content]
      : Array.isArray(content) && content.length > 0
        ? content.map((b: unknown) =>
            b !== null &&
            typeof b === "object" &&
            (b as { type?: unknown }).type === "text" &&
            typeof (b as { text?: unknown }).text === "string"
              ? (b as { text: string }).text
              : null,
          )
        : [];
  return (
    texts.length > 0 &&
    texts.every((t) => t !== null && INTERRUPT_MARKERS.has(t.trim()))
  );
}

const HIDDEN_PASSTHROUGH = new Set(["command_lifecycle", "rate_limit_event"]);

// Claude Code itself refused a call (its classifier, a safety check): the
// reason goes on the call's row.
const PERMISSION_DENIED = "system/permission_denied";

function refusal(raw: unknown): { toolId: string; reason: string } | undefined {
  if (raw === null || typeof raw !== "object") return undefined;
  const r = raw as Record<string, unknown>;
  const reason = r.decision_reason || r.message;
  return typeof r.tool_use_id === "string" && typeof reason === "string"
    ? { toolId: r.tool_use_id, reason }
    : undefined;
}

// BOOKKEEPING are Claude Code's messages the sidecar passed on as rows before
// it knew them (it hides them now, passthroughDisplay): no row in those logs
// either.
const BOOKKEEPING = new Set([
  "system/permission_check_status",
  "system/background_tasks_changed",
  "system/vcs_state_changed",
  "system/code_change_published",
  PERMISSION_DENIED,
]);

// THINKING_TOKENS is Claude's live thinking estimate.
export const THINKING_TOKENS = "system/thinking_tokens";

// legacyDisplay is the display of a pass-through without the field, by
// Claude's message names. Frozen: today's sidecar sets display on every one.
function legacyDisplay(d: ProviderPassthrough): PassthroughDisplay | undefined {
  if (d.provider !== "claude") return undefined;
  if (d.name === THINKING_TOKENS) return "thinking";
  if (
    HIDDEN_PASSTHROUGH.has(d.name) ||
    (d.name === "user" && interruptMarker(d.raw))
  ) {
    return "hidden";
  }
  return undefined;
}

// Claude's task messages: the bookends of a subagent or background task and
// the patches in between. The sidecar passes them through with parentTool set
// to the call that started the task (task_updated names none); the fold puts
// them on that call's row, or on one quiet row per task.
export const TASK_STARTED = "system/task_started";
export const TASK_NOTIFICATION = "system/task_notification";
const TASK_UPDATED = "system/task_updated";
// A running task's progress: its usage so far. Like a patch, it never opens
// a row.
export const TASK_PROGRESS = "system/task_progress";

const TASK_MESSAGES = new Set([
  TASK_STARTED,
  TASK_NOTIFICATION,
  TASK_UPDATED,
  TASK_PROGRESS,
]);

// patchLike: the message changes a task the fold already shows; it opens no
// row of its own.
const patchLike = (name: string) =>
  name === TASK_UPDATED || name === TASK_PROGRESS;

// task_notification's end states.
const TASK_ENDS = new Set<string>(["completed", "failed", "stopped"]);

// task_updated's patch statuses as a row shows them: running clears the
// status, killed is the notification's stopped.
const PATCH_STATUSES = new Map<string, TaskStatus | "running">([
  ["pending", "running"],
  ["running", "running"],
  ["completed", "completed"],
  ["failed", "failed"],
  ["killed", "stopped"],
  ["paused", "paused"],
]);

interface TaskMessage {
  taskId: string;
  // One run of the task: a resumed task keeps its id and gets a new run.
  runId?: string;
  toolUseId?: string;
  description?: string;
  // Only when the message says so: task_started, a patch's is_backgrounded.
  background?: boolean;
  // Not activity; skip: housekeeping the SDK asks hosts to keep out of the
  // transcript (always ambient too).
  ambient: boolean;
  skip: boolean;
  // running: it runs (again); absent: no change.
  status?: TaskStatus | "running";
  summary?: string;
  // Only on task_started.
  taskType?: string;
  workflowName?: string;
  // On task_progress and task_notification.
  usage?: TaskUsage;
  // Only on task_progress: its last_tool_name and summary.
  activity?: { tool?: string; text?: string };
  // Only on OpenCode's job/started: the job's kind (shell, subagent, ...).
  jobKind?: string;
  // Only on a typed task.started: what the task is, whether its output can
  // be read, whether it can be stopped, and whether it goes on on its row.
  kind?: TaskKind;
  output?: boolean;
  noStop?: boolean;
  resumed?: boolean;
}

const str = (v: unknown): string | undefined =>
  typeof v === "string" && v !== "" ? v : undefined;

const count = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isFinite(v) && v >= 0
    ? Math.round(v)
    : undefined;

// taskUsage reads the SDK's usage {total_tokens, tool_uses, duration_ms}.
function taskUsage(v: unknown): TaskUsage | undefined {
  if (v === null || typeof v !== "object") return undefined;
  const u = v as Record<string, unknown>;
  const out: TaskUsage = {};
  const tokens = count(u.total_tokens);
  const toolUses = count(u.tool_uses);
  const durationMs = count(u.duration_ms);
  if (tokens !== undefined) out.tokens = tokens;
  if (toolUses !== undefined) out.toolUses = toolUses;
  if (durationMs !== undefined) out.durationMs = durationMs;
  return Object.keys(out).length > 0 ? out : undefined;
}

// taskMessage reads a task message, or nothing when it does not have the
// shape the SDK documents: such a message keeps its generic row.
function taskMessage(name: string, raw: unknown): TaskMessage | undefined {
  if (raw === null || typeof raw !== "object") return undefined;
  const m = raw as Record<string, unknown>;
  const taskId = str(m.task_id);
  if (taskId === undefined) return undefined;
  const out: TaskMessage = {
    taskId,
    runId: str(m.run_id),
    toolUseId: str(m.tool_use_id),
    ambient: m.ambient === true || m.skip_transcript === true,
    skip: m.skip_transcript === true,
  };
  switch (name) {
    case TASK_STARTED:
      out.description = str(m.description);
      out.taskType = str(m.task_type);
      if (out.taskType === WORKFLOW_TASK) {
        // Its row's name: the script's name, else what it was asked.
        out.workflowName = str(m.workflow_name) ?? out.description;
      }
      // Absent on some task types: a resumed run keeps what the task was.
      if (typeof m.is_backgrounded === "boolean") {
        out.background = m.is_backgrounded;
      } else if (out.taskType === WORKFLOW_TASK) {
        // A workflow always runs in the background: its call returns at
        // once with the task id ("Workflow launched in background").
        out.background = true;
      }
      out.status = "running";
      return out;
    case TASK_NOTIFICATION:
      if (typeof m.status !== "string" || !TASK_ENDS.has(m.status)) {
        return undefined;
      }
      out.status = m.status as TaskStatus;
      out.summary = str(m.summary);
      out.usage = taskUsage(m.usage);
      return out;
    case TASK_PROGRESS: {
      out.usage = taskUsage(m.usage);
      const tool = str(m.last_tool_name);
      const text = str(m.summary);
      if (tool !== undefined || text !== undefined) {
        out.activity = {};
        if (tool !== undefined) out.activity.tool = tool;
        if (text !== undefined) out.activity.text = text;
      }
      return out;
    }
    default: {
      // task_updated: the patch fields the SDK defines that a row shows.
      const p = m.patch;
      if (p === null || typeof p !== "object" || Array.isArray(p)) {
        return undefined;
      }
      const patch = p as Record<string, unknown>;
      if (patch.status !== undefined) {
        const s =
          typeof patch.status === "string"
            ? PATCH_STATUSES.get(patch.status)
            : undefined;
        if (s === undefined) return undefined;
        out.status = s;
      }
      if (typeof patch.is_backgrounded === "boolean") {
        out.background = patch.is_backgrounded;
      }
      out.description = str(patch.description);
      out.summary = str(patch.error);
      return out;
    }
  }
}

// OpenCode's background jobs, as its adapter reports them: a job that went
// to the background and its end. parentTool names the call that started the
// job when the adapter knows it. They fold into the same rows as Claude's
// background tasks.
export const JOB_STARTED = "job/started";
const JOB_ENDED = "job/ended";

const JOB_MESSAGES = new Set([JOB_STARTED, JOB_ENDED]);

// jobMessage reads a job message as the task message of Claude's it stands
// for (its name included), or nothing when its raw does not have the
// adapter's shape: such a message keeps its generic row.
function jobMessage(
  name: string,
  raw: unknown,
  parentTool: string | undefined,
): { name: string; m: TaskMessage } | undefined {
  if (raw === null || typeof raw !== "object") return undefined;
  const r = raw as Record<string, unknown>;
  const taskId = str(r.id);
  if (taskId === undefined) return undefined;
  const m: TaskMessage = {
    taskId,
    toolUseId: parentTool,
    ambient: false,
    skip: false,
  };
  if (name === JOB_STARTED) {
    m.description = str(r.title);
    m.jobKind = str(r.kind);
    m.background = true;
    m.status = "running";
    return { name: TASK_STARTED, m };
  }
  if (typeof r.status !== "string" || !TASK_ENDS.has(r.status)) {
    return undefined;
  }
  m.status = r.status as TaskStatus;
  return { name: TASK_NOTIFICATION, m };
}

// typedStart reads task.started as task_started. It carries no run id: the
// adapter resolved runs, a further run says resumed.
function typedStart(d: TaskStarted): TaskMessage {
  const m: TaskMessage = {
    taskId: d.taskId,
    description: d.title,
    background: d.background,
    ambient: d.ambient === true,
    skip: false,
    status: "running",
    taskType: d.kind === "workflow" ? WORKFLOW_TASK : undefined,
    workflowName: d.name,
    kind: d.kind,
    output: d.output,
  };
  if (d.noStop === true) m.noStop = true;
  if (d.resumed === true) m.resumed = true;
  return m;
}

// typedUpdate reads task.updated as a patch with progress. over: the task's
// row shows an end; the update then only adds its summary and usage, and
// that the task is ambient.
function typedUpdate(d: TaskUpdated, over: boolean): TaskMessage {
  const m: TaskMessage = {
    taskId: d.taskId,
    ambient: d.ambient === true,
    skip: false,
    summary: d.summary,
    usage: d.usage,
  };
  if (over) return m;
  m.description = d.title;
  m.background = d.background;
  if (d.state !== undefined) {
    m.status = d.state === "paused" ? "paused" : "running";
  }
  if (d.activity !== undefined) m.activity = d.activity;
  return m;
}

// typedEnd reads task.ended as task_notification.
function typedEnd(d: TaskEnded): TaskMessage {
  return {
    taskId: d.taskId,
    ambient: false,
    skip: false,
    status: d.status,
    summary: d.summary,
    usage: d.usage,
  };
}

// What the fold knows of one task across its messages and groups.
interface TaskRecord {
  runId?: string;
  // The row it shows on: its call's, or its own quiet one.
  row?: ToolRow | TaskRow;
  description?: string;
  background: boolean;
  ambient: boolean;
  skip: boolean;
  // A new host ended its row (session.resumed): a start that follows says
  // the task outlived the host, and runs on that row again.
  resumed?: boolean;
  taskType?: string;
  workflowName?: string;
  // The current run's start and usage.
  startedAt?: string;
  usage?: TaskUsage;
  // The current run's newest progress.
  activity?: { tool?: string; text?: string };
  // An OpenCode job (jobMessage), and its kind when the adapter said it.
  job?: boolean;
  jobKind?: string;
  // A typed task.started's kind, output and noStop.
  kind?: TaskKind;
  output?: boolean;
  noStop?: boolean;
}

// backgroundKind: what a task is: its typed kind, else from its type, its
// call and its job kind.
function backgroundKind(
  rec: TaskRecord,
  row: ToolRow | TaskRow,
): BackgroundKind {
  if (rec.kind !== undefined) return rec.kind;
  if (rec.taskType === "local_bash") {
    return row.type === "tool" && row.name === "Monitor" ? "monitor" : "shell";
  }
  if (rec.taskType === WORKFLOW_TASK) return "workflow";
  if (rec.job) {
    if (rec.jobKind === "shell") return "shell";
    if (rec.jobKind === "subagent") return "agent";
    return "job";
  }
  return "agent";
}

// callCommand is the command of a task's call: the row's own, else its
// input's (a Monitor call the adapter does not know).
function callCommand(row: ToolRow | TaskRow): string | undefined {
  if (row.type !== "tool") return undefined;
  if (row.command !== undefined && row.command !== "") return row.command;
  const input = row.input;
  if (input === null || typeof input !== "object") return undefined;
  return str((input as Record<string, unknown>).command);
}

function backgroundTask(
  taskId: string,
  rec: TaskRecord,
  row: ToolRow | TaskRow,
  provider: Provider | undefined,
): BackgroundTask {
  const kind = backgroundKind(rec, row);
  const command = callCommand(row);
  const description =
    rec.description ?? (row.type === "tool" ? str(row.description) : undefined);
  const t: BackgroundTask = {
    taskId,
    rowKey: row.key,
    kind,
    label: rec.workflowName ?? description ?? command ?? taskId,
    hasOutput: rec.output ?? (kind === "shell" || kind === "monitor"),
  };
  if (rec.noStop === true) t.noStop = true;
  if (command !== undefined) t.command = command;
  if (rec.startedAt !== undefined) t.startedAt = rec.startedAt;
  if (rec.activity !== undefined) t.activity = rec.activity;
  if (rec.usage?.toolUses !== undefined) t.toolUses = rec.usage.toolUses;
  if (provider !== undefined) t.provider = provider;
  if (row.type === "tool" && row.agentType !== undefined) {
    t.agentType = row.agentType;
  }
  const landing = row.type === "tool" ? landingPlace(row) : undefined;
  if (landing !== undefined) t.landing = landing;
  return t;
}

// startMs orders running tasks by their start; one without a start first.
function startMs(t: BackgroundTask): number {
  const ms = t.startedAt !== undefined ? Date.parse(t.startedAt) : NaN;
  return Number.isNaN(ms) ? 0 : ms;
}

// sameTasks: two lists hold the same entries in the same order.
function sameTasks(a: BackgroundTask[], b: BackgroundTask[]): boolean {
  return a.length === b.length && a.every((t, i) => t === b[i]);
}

// Kinds that show the agent doing something else than thinking: an estimate
// before them is over.
const ACTIVITY_KINDS = new Set<string>([
  "assistant.text",
  "assistant.thinking",
  "tool.started",
  "tool.finished",
  "permission.requested",
  "question.asked",
  "plan.proposed",
  "turn.ended",
]);

interface TurnInfo {
  running: boolean;
  startedAt?: string;
  durationMs?: number;
  outcome?: TurnOutcome;
  // turn.started's origin was provider.
  selfStarted?: boolean;
  trigger?: TurnTrigger;
  scheduledFor?: string;
}

// How far the stream has read the log: the Folded fields of the same names.
type ReadState = Pick<
  Folded,
  "replay" | "caughtUp" | "ended" | "readBack" | "readSeq" | "reading"
>;

interface Folder {
  apply(e: TypedEvent): void;
  snapshot(live: OpenBlock[], read: ReadState): Folded;
}

// readPositive reads a notice param, free-form text, as a number above 0.
function readPositive(value: unknown): number | undefined {
  const n = typeof value === "string" ? Number(value) : NaN;
  return Number.isFinite(n) && n > 0 ? n : undefined;
}

// rateLimitStep is how urgent a rate limit warning is: 0, then 1 from 90% and
// 2 from 95% used; undefined when it is too early to show. The percent is
// rounded, as the row shows it.
function rateLimitStep(params: NoticeItem["params"]): number | undefined {
  const share =
    readPositive(params?.utilization) ??
    readPositive(params?.surpassedThreshold);
  if (share === undefined) return 0;
  const percent = Math.round(share * 100);
  // The agent warns from 25% of a week's limit when the pace is high.
  if (percent < 70) return undefined;
  return percent >= 95 ? 2 : percent >= 90 ? 1 : 0;
}

// createFolder folds a log event by event. Each snapshot hands out new
// objects only for the items and rows an event changed since the last one;
// the rest are the same objects as before, so the view skips them.
function createFolder(): Folder {
  const items: TimelineItem[] = [];
  // A report delivery's cards stand for its child_report message, which
  // makes no bubble of its own. The host logs the message first, then the
  // cards (reportBubble: the message's bubble until its first card replaces
  // it); older logs hold the cards first (reportCards: cards in a row since
  // the last other item).
  let reportCards = 0;
  let reportBubble: TimelineItem | undefined;
  // Each turn's groups in order, and its clock: turn.started, turn.ended.
  const groups = new Map<string, FoldItem[]>();
  const turns = new Map<string, TurnInfo>();
  const foldTurn = new Map<FoldItem, string>();
  // Groups an assistant text, a message read inside the turn, a resolved plan
  // or a resolved question of their turn followed: closed, the turn's next row opens a new group below it.
  const closed = new Set<FoldItem>();
  const tools = new Map<string, ToolRow>();
  // Places of held calls whose tool.started is not logged yet: flowd and the
  // adapter write to the log apart, so a hold may come first.
  const heldEarly = new Map<string, Pick<ToolRow, "held" | "landing">>();
  // Subagents' texts on their subagent's row, by block id.
  const notes = new Map<string, NoteRow>();
  // Thinking rows by block id.
  const thoughts = new Map<string, ThoughtRow>();
  const rowFold = new Map<ActivityRow, FoldItem>();
  // A row's subagent call (parentTool), when that call has a row.
  const rowParent = new Map<ActivityRow, string>();
  // Calls not returned yet, for the working indicator.
  const openTools = new Set<ToolRow>();
  // The owner's bash mode commands: each one's own group, and those that
  // have not finished.
  const shellFolds = new Set<FoldItem>();
  const openShells = new Set<ToolRow>();
  const tasks = new Map<string, TaskRecord>();
  const perms = new Map<string, PermissionItem>();
  const todos = new Map<string, TodoListItem>();
  const texts = new Map<string, TextItem>();
  // Each running turn's latest answer, by turn ("" without one); marked
  // when the turn ends, so the time does not hop while it runs.
  const lastText = new Map<string, TextItem>();
  const questions = new Map<string, QuestionItem>();
  const plans = new Map<string, PlanItem>();
  // Shown plans and questions by their own call's tool id.
  const cardCalls = new Map<string, QuestionItem | PlanItem>();
  const ended = new Set<string>();
  // The turn started last, by id ("" without one); undefined before any.
  let startedLast: string | undefined;
  // The highest rate limit step shown, by limit and reset time.
  const rateLimitShown = new Map<string, number>();
  // The queue by message id, in insertion order; the head is moved to the
  // front by rebuilding.
  let queue: QueuedMessage[] = [];
  let status: SessionStatus | undefined;
  let provider: Provider | undefined;
  let turnOpen = false;
  let turnOrigin: TurnOrigin | undefined;
  // The origin of the message that started the open turn; set by a message
  // read while no turn is open, so it may lead its turn.started.
  let turnFrom: MessageOrigin | undefined;
  let openTurn: string | undefined;
  // The open turn's work so far: its tool calls and the tasks it started.
  let turnTools = 0;
  const turnCalls = new Set<string>();
  const turnTasks = new Set<string>();
  // The tokens of a turn's task's earlier runs in that turn, by task.
  const turnTaskPast = new Map<string, number>();
  // The open turn while no group of it follows a message read inside it.
  let bubbleTurn: string | undefined;
  // The group a turn without a turn id started; its end ends that group,
  // wherever later items put it.
  let turnlessFold: FoldItem | undefined;
  // The latest thinking estimate's turn, until the agent does something else.
  let thinking: { turn?: string } | undefined;
  // The last schedule.updated snapshot.
  let schedule: readonly ScheduleItem[] | undefined;
  // The last mcp.status snapshot.
  let mcp: readonly McpServerState[] | undefined;
  // The main conversation's context window: the last report wins.
  let context: ContextUsage | undefined;
  // Replaced, never changed: snapshots hold it.
  let compactions: Compaction[] = [];
  let compactedNow: Compaction | undefined;
  let fileTouches = 0;
  // The course's step markers and results in seq order, kept apart from
  // items and merged in by seq (snapshot). Markers stay once seen: the
  // host's span list drops its oldest. Per step: its result's print, the
  // data its newest result shows and that result.
  let marks: (MarkerItem | ResultItem)[] = [];
  const markerSig = new Map<string, string>();
  const prints = new Map<string, string>();
  const datas = new Map<string, string>();
  const results = new Map<string, ResultItem>();
  // The last seq seen: an item or row an event without one creates takes it.
  let seqNow: number | undefined;
  // stamp gives a new item or row its place in the log (Placed).
  const stamp = <T extends Placed>(x: T): T => {
    if (seqNow !== undefined && x.seq === undefined) x.seq = seqNow;
    return x;
  };
  // The adapter reports a compaction's own figure after its notice, rounded.
  const reportContext = (c: ContextUsage) => {
    context = c;
    const post = compactedNow?.postTokens;
    if (post === undefined || c.tokens !== Math.round(post)) {
      compactedNow = undefined;
    }
  };

  // Items and rows changed since the last snapshot, and what each snapshot
  // handed out.
  const dirty = new Set<object>();
  const snaps = new Map<object, TimelineItem | ActivityRow>();
  let liveSnaps = new Map<string, TextItem>();
  // The background task list last handed out, and each entry by the row
  // snapshot it was built from.
  let bgPrev: BackgroundTask[] = [];
  const bgSnaps = new WeakMap<object, BackgroundTask>();
  // The same for the foreground subagents.
  let fgPrev: BackgroundTask[] = [];
  const fgSnaps = new WeakMap<object, BackgroundTask>();

  const touchRow = (row: ActivityRow) => {
    dirty.add(row);
    const f = rowFold.get(row);
    if (f) dirty.add(f);
  };

  // syncTurn gives every group of a turn its running state, the latest one
  // the clock, the first one whether the agent began the turn by itself.
  const syncTurn = (turn: string) => {
    const info = turns.get(turn);
    const gs = groups.get(turn) ?? [];
    gs.forEach((f, i) => {
      const latest = i === gs.length - 1;
      const next = {
        running: info?.running === true,
        latest,
        startedAt: latest ? info?.startedAt : undefined,
        durationMs: latest ? info?.durationMs : undefined,
        outcome: latest ? info?.outcome : undefined,
        selfStarted: i === 0 && info?.selfStarted ? true : undefined,
        trigger: i === 0 && info?.selfStarted ? info.trigger : undefined,
        scheduledFor:
          i === 0 && info?.selfStarted ? info.scheduledFor : undefined,
      };
      if (
        f.running !== next.running ||
        f.latest !== next.latest ||
        f.startedAt !== next.startedAt ||
        f.durationMs !== next.durationMs ||
        f.outcome !== next.outcome ||
        f.selfStarted !== next.selfStarted ||
        f.trigger !== next.trigger ||
        f.scheduledFor !== next.scheduledFor
      ) {
        Object.assign(f, next);
        if (next.trigger === undefined) delete f.trigger;
        if (next.scheduledFor === undefined) delete f.scheduledFor;
        dirty.add(f);
      }
    });
  };

  // openFold is the group the event's next row goes into, if there is one
  // yet: its turn's latest group unless a text, a message read inside the
  // turn, a resolved plan or a resolved question of the turn followed it.
  const openFold = (e: TypedEvent): FoldItem | undefined => {
    if (e.turn !== undefined) {
      const gs = groups.get(e.turn);
      const f = gs?.[gs.length - 1];
      return f && !closed.has(f) ? f : undefined;
    }
    const last = items[items.length - 1];
    // An owner's command keeps its group to itself.
    return last?.type === "fold" && !foldTurn.has(last) && !shellFolds.has(last)
      ? last
      : undefined;
  };

  // closeTurnFold closes the turn's open group, so the turn's next row opens
  // a new group below everything shown so far. It opens no group itself: with
  // nothing after it, no empty group shows. Rows already in the closed group
  // stay there and update there. With a card, only a group above that card is
  // closed: one that opened below it already sits where the next rows belong.
  const closeTurnFold = (turn: string | undefined, card?: TimelineItem) => {
    if (turn === undefined) return;
    const gs = groups.get(turn);
    const open = gs?.[gs.length - 1];
    if (open === undefined || closed.has(open)) return;
    if (card !== undefined && items.indexOf(open) > items.indexOf(card)) {
      return;
    }
    closed.add(open);
  };

  // mainCall: a call of the agent's own that its turn waits for: no
  // subagent's, no background launch.
  const mainCall = (row: ActivityRow): row is ToolRow =>
    row.type === "tool" &&
    !row.nested &&
    row.background !== true &&
    !(row.task !== undefined && taskRuns(row.task));

  // spokenBelow: the owner's or the agent's word, or the owner's command,
  // stands below the group. What comes now belongs after it.
  const spokenBelow = (f: FoldItem): boolean => {
    for (let i = items.length - 1; i >= 0 && items[i] !== f; i--) {
      const it = items[i];
      if (it.type === "user" || it.type === "text") return true;
      if (it.type === "fold" && shellFolds.has(it)) return true;
    }
    return false;
  };

  // oldestRunning is the main call of the open turn that has run longest,
  // of those nothing was said below.
  const oldestRunning = (): ToolRow | undefined => {
    if (openTurn === undefined || turns.get(openTurn)?.running !== true) {
      return undefined;
    }
    for (const row of openTools) {
      const f = rowFold.get(row);
      if (f === undefined || foldTurn.get(f) !== openTurn) continue;
      if (mainCall(row) && !spokenBelow(f)) return row;
    }
    return undefined;
  };

  // groupFrom is the row's group, made to begin with the row and the
  // thoughts that led to it: what stood before them moves to a new group
  // above, closed. The group keeps its key, so one the owner opened stays
  // open around what runs. A self-started turn's first group leaves its
  // cause line above even without a row before.
  const groupFrom = (row: ActivityRow): FoldItem | undefined => {
    const f = rowFold.get(row);
    const turn = f && foldTurn.get(f);
    if (f === undefined || turn === undefined) return undefined;
    let at = f.rows.indexOf(row);
    while (at > 0 && f.rows[at - 1].type === "thought") at--;
    if (at === 0 && f.selfStarted !== true) return f;
    const gs = groups.get(turn)!;
    const before: FoldItem = {
      type: "fold",
      key: `turn:${turn}:${gs.length + 1}`,
      running: f.running,
      latest: false,
      rows: f.rows.splice(0, at),
    };
    if (f.seq !== undefined) before.seq = f.seq;
    if (f.rows[0].seq !== undefined) f.seq = f.rows[0].seq;
    for (const r of before.rows) rowFold.set(r, before);
    items.splice(items.indexOf(f), 0, before);
    gs.splice(gs.indexOf(f), 0, before);
    foldTurn.set(before, turn);
    closed.add(before);
    dirty.add(before);
    dirty.add(f);
    syncTurn(turn);
    return f;
  };

  // foldFor finds or opens the group for the event's row, where the row
  // sits: a turn's first group is created by its first row (by turn.started
  // for a turn the agent began), the next one after each text, message read
  // inside the turn, resolved plan and resolved question of it. Events outside a turn share a group with
  // the turnless rows right before them.
  const foldFor = (e: TypedEvent): FoldItem => {
    const open = openFold(e);
    if (open) return open;
    const f = stamp<FoldItem>({
      type: "fold",
      key: `fold:${e.seq ?? items.length}`,
      running: false,
      latest: true,
      rows: [],
    });
    items.push(f);
    if (e.turn !== undefined) {
      const gs = groups.get(e.turn) ?? [];
      f.key =
        gs.length === 0 ? `turn:${e.turn}` : `turn:${e.turn}:${gs.length + 1}`;
      gs.push(f);
      if (bubbleTurn === e.turn) bubbleTurn = undefined;
      groups.set(e.turn, gs);
      foldTurn.set(f, e.turn);
      syncTurn(e.turn);
    }
    return f;
  };

  // foldAbove is the group for a card's own call that arrives after its card
  // (the host shows a held request before the call comes through): the
  // turn's last group above the card, closed or not, else a new one right
  // before the card. It reopens nothing: the turn's next rows go where they
  // would go without the call.
  const foldAbove = (turn: string, card: QuestionItem | PlanItem): FoldItem => {
    const at = items.indexOf(card);
    const gs = groups.get(turn) ?? [];
    let i = gs.length;
    while (i > 0 && items.indexOf(gs[i - 1]) > at) i--;
    if (i > 0) return gs[i - 1];
    const f = stamp<FoldItem>({
      type: "fold",
      key: `turn:${turn}:${card.key}`,
      running: false,
      latest: false,
      rows: [],
    });
    items.splice(at, 0, f);
    gs.unshift(f);
    groups.set(turn, gs);
    foldTurn.set(f, turn);
    closed.add(f);
    syncTurn(turn);
    return f;
  };

  // descends: the row was called, at any depth, by the subagent call id.
  const descends = (row: ActivityRow, id: string): boolean => {
    for (let p = rowParent.get(row); p !== undefined;) {
      if (p === id) return true;
      const pr = tools.get(p);
      p = pr ? rowParent.get(pr) : undefined;
    }
    return false;
  };

  // addRow puts the event's row where it belongs: a subagent's step right
  // under its subagent's row and the steps already there, in that row's
  // group wherever it is; any other row at the end of the open group.
  const addRow = (e: TypedEvent, row: ActivityRow) => {
    const parent =
      e.parentTool !== undefined ? tools.get(e.parentTool) : undefined;
    let f: FoldItem;
    let at: number;
    if (parent) {
      // Every row went through addRow: the call's row has its group.
      f = rowFold.get(parent)!;
      at = f.rows.indexOf(parent) + 1;
      while (at < f.rows.length && descends(f.rows[at], parent.toolId)) at++;
      rowParent.set(row, parent.toolId);
      if (row.type === "tool") row.parent = parent.toolId;
    } else {
      f = foldFor(e);
      at = f.rows.length;
    }
    if (row.key === "") {
      row.key = `${row.type}:${e.seq ?? `${f.key}:${f.rows.length}`}`;
    }
    stamp(row);
    f.rows.splice(at, 0, row);
    rowFold.set(row, f);
    dirty.add(f);
  };

  const rowTurn = (row: ActivityRow): string | undefined => {
    const f = rowFold.get(row);
    return f ? foldTurn.get(f) : undefined;
  };

  // endTask gives a task's row an end when it shows none (paused is none):
  // a run that is over spins nowhere.
  // true when it ended the row.
  const endTask = (row: ToolRow | TaskRow, status: TaskStatus): boolean => {
    const cur = row.type === "tool" ? row.task : row;
    if (cur === undefined) return false;
    if (cur.status !== undefined && cur.status !== "paused") return false;
    if (row.type === "tool") row.task = { ...cur, status };
    else row.status = status;
    touchRow(row);
    return true;
  };
  const endTasks = () => {
    for (const rec of tasks.values()) {
      if (rec.row && endTask(rec.row, "stopped")) rec.resumed = true;
    }
  };

  // foldTask puts a task message on the task's row: the row of the call
  // that started it, else the task's quiet row, wherever either sits. A
  // start without a call opens a quiet row once per turn, and the row of an
  // earlier turn ends as continued below; an end without any row opens one
  // too. A patch never opens a row and is not a step. A message of an
  // earlier run than the one shown is late and changes nothing. false: the
  // fold has no task to apply it to (a patch of a task it never saw), the
  // caller shows it as it is. job: the message is OpenCode's job report
  // (jobMessage), the only kind whose task outlives the host.
  const foldTask = (
    e: TypedEvent,
    name: string,
    m: TaskMessage,
    job = false,
  ): boolean => {
    let rec = tasks.get(m.taskId);
    // The SDK promises that a task's run ids sort, by plain string
    // comparison, in the order the runs opened (run_id in sdk.d.ts).
    if (rec?.runId !== undefined && m.runId !== undefined) {
      if (m.runId < rec.runId) return true;
    }
    if (rec === undefined) {
      if (patchLike(name)) return false;
      rec = { background: false, ambient: false, skip: false };
      tasks.set(m.taskId, rec);
    }
    // A new run runs again: the end and summary shown were the last run's.
    const rerun =
      rec.runId !== undefined && m.runId !== undefined && m.runId !== rec.runId;
    if (m.runId !== undefined) rec.runId = m.runId;
    // A new run counts from its own start.
    if (rerun || name === TASK_STARTED) {
      // The turn's figure never shrinks: an earlier run's tokens stay in it.
      const past = rec.usage?.tokens;
      if (past !== undefined && turnTasks.has(m.taskId)) {
        turnTaskPast.set(m.taskId, (turnTaskPast.get(m.taskId) ?? 0) + past);
      }
      rec.usage = undefined;
      rec.startedAt = undefined;
      rec.activity = undefined;
    }
    if (m.activity !== undefined) rec.activity = m.activity;
    if (job) rec.job = true;
    if (m.jobKind !== undefined) rec.jobKind = m.jobKind;
    if (name === TASK_STARTED) {
      rec.startedAt = e.ts;
      // The open turn's task: its call is one of the turn's, or unknown.
      const call = m.toolUseId ?? e.parentTool;
      if (turnOpen && (call === undefined || turnCalls.has(call))) {
        turnTasks.add(m.taskId);
      }
      if (m.taskType !== undefined) rec.taskType = m.taskType;
      if (m.workflowName !== undefined) rec.workflowName = m.workflowName;
      if (m.kind !== undefined) {
        rec.kind = m.kind;
        rec.output = m.output;
        rec.noStop = m.noStop;
      }
    }
    if (m.usage !== undefined) rec.usage = { ...rec.usage, ...m.usage };
    if (name === TASK_STARTED) {
      rec.skip = m.skip;
      rec.ambient = m.ambient;
    } else if (!(m.skip && rec.row !== undefined)) {
      // A shown task stays as it is shown: the flag only keeps a row from
      // opening.
      rec.skip ||= m.skip;
      rec.ambient ||= m.ambient;
    }
    if (m.background !== undefined) rec.background = m.background;
    if (m.description !== undefined) rec.description = m.description;
    if (rec.skip && rec.row === undefined) return true;

    const id = e.parentTool ?? m.toolUseId;
    const call = id !== undefined ? tools.get(id) : undefined;
    // A call row shows one task: a second task under the same call (a
    // subagent's own shell, under the subagent's call) gets a row of its
    // own, nested under that call, and keeps it.
    const taken =
      call?.task !== undefined && call.task.taskId !== m.taskId
        ? call
        : undefined;
    const tool = taken === undefined ? call : undefined;
    let row: ToolRow | TaskRow | undefined =
      tool ?? (rec.row !== taken ? rec.row : undefined);
    // A job start for a job a new host ended runs on the row it ended on:
    // OpenCode's jobs run in its server and outlive the host; so does a typed
    // start without a call that exists. A Claude task that starts again is a
    // new run, which shows in its own turn. A typed start says it itself
    // (resumed).
    const revived =
      name === TASK_STARTED &&
      (m.resumed === true ||
        (rec.resumed === true &&
          (job || (m.kind !== undefined && call === undefined))));
    rec.resumed = undefined;
    // A run started in a later turn shows there, not on last turn's row.
    if (
      name === TASK_STARTED &&
      !tool &&
      !revived &&
      row &&
      rowTurn(row) !== e.turn
    ) {
      row = undefined;
    }
    if (row === undefined) {
      if (patchLike(name)) return true;
      // A step of its own: the thinking before it is over.
      if (!rec.ambient) thinking = undefined;
      row = {
        type: "task",
        // Without a seq, the row's place in the group addRow puts it in.
        key: `task:${m.taskId}:${e.seq ?? foldFor(e).rows.length}`,
        taskId: m.taskId,
        background: rec.background,
        ambient: rec.ambient,
        nested: taken !== undefined,
      };
      if (rec.description !== undefined) row.description = rec.description;
      addRow(taken !== undefined ? { ...e, parentTool: taken.toolId } : e, row);
    }
    // The task moved on to another row (a later turn's, a later call's):
    // the one it leaves says so.
    if (rec.row !== undefined && rec.row !== row) endTask(rec.row, "continued");
    rec.row = row;
    const cur = rerun ? undefined : row.type === "tool" ? row.task : row;
    const next: ToolTask = {
      taskId: m.taskId,
      background: rec.background,
      ambient: rec.ambient,
      status:
        m.status === undefined
          ? cur?.status
          : m.status === "running"
            ? undefined
            : m.status,
      summary: patchLike(name)
        ? (m.summary ?? cur?.summary)
        : name === TASK_STARTED
          ? undefined
          : m.summary,
      taskType: rec.taskType,
      workflowName: rec.workflowName,
      startedAt: rec.startedAt,
      usage: rec.usage,
      noStop: rec.noStop === true ? true : undefined,
    };
    for (const k of OPTIONAL_TASK_FIELDS) {
      if (next[k] === undefined) delete next[k];
    }
    if (row.type === "tool") {
      row.task = next;
    } else {
      for (const k of OPTIONAL_TASK_FIELDS) delete row[k];
      Object.assign(row, next);
      if (rec.description !== undefined) row.description = rec.description;
    }
    touchRow(row);
    return true;
  };

  // userShell: the event starts or ends a command the owner ran in bash mode.
  const userShell = (e: TypedEvent): boolean =>
    (e.kind === "tool.started" && e.data.origin === "user") ||
    (e.kind === "tool.finished" && tools.get(e.data.toolId)?.origin === "user");

  // place puts a marker or result in seq order, a new one after those of
  // its seq, a changed one in its old place. A result stays in the section
  // of the pass that made it: after its own step's marker of its seq, else
  // before another step's (the snapshot that ends a check begins the plan
  // again).
  const place = (m: MarkerItem | ResultItem) => {
    const at = marks.findIndex((x) => x.key === m.key);
    marks = [...marks];
    if (at >= 0) {
      marks[at] = m;
      return;
    }
    const own = m.type === "result" && stepKey({ id: m.step, repo: m.repo });
    const ownMark = (x: MarkerItem | ResultItem) =>
      x.type === "marker" &&
      stepKey({ id: x.span.step, repo: x.span.repo }) === own;
    const from = marks.findIndex((x) => x.seq === m.seq && ownMark(x)) + 1;
    const i = marks.findIndex(
      (x, n) =>
        n >= from &&
        (x.seq > m.seq ||
          (own !== false &&
            x.seq === m.seq &&
            x.type === "marker" &&
            !ownMark(x))),
    );
    marks.splice(i < 0 ? marks.length : i, 0, m);
  };

  const markerKey = (sp: CourseSpan) =>
    `marker:${stepKey({ id: sp.step, repo: sp.repo })}:${sp.seq}`;

  // foldCourse takes a course snapshot: a marker for each pass not seen
  // before, the newest pass of a step kept up with its step, and a result
  // for each step whose result changed (resultPrint). Both stand above the
  // call that runs: what runs is always the lowest.
  const foldCourse = (c: Course, seq: number, ts: string) => {
    const run = oldestRunning();
    // A result came, or a pass whose call has no group to begin.
    let close = false;
    // aboveCall is the seq a new pass's marker takes: that of the group that
    // begins with the pass's first call, or with the running one when that
    // came before.
    const aboveCall = (s: number): number => {
      const gs = openTurn === undefined ? undefined : groups.get(openTurn);
      const own = gs?.[gs.length - 1]?.rows.find(
        (r) => !rowParent.has(r) && (r.seq ?? -1) >= s,
      );
      const from = (own?.seq ?? Infinity) < (run?.seq ?? Infinity) ? own : run;
      const group = from && groupFrom(from);
      if (group === undefined) close = true;
      return Math.min(s, group?.seq ?? Infinity);
    };
    const newest = new Map<string, CourseSpan>();
    for (const sp of c.spans ?? []) {
      const k = stepKey({ id: sp.step, repo: sp.repo });
      if ((newest.get(k)?.seq ?? -1) < sp.seq) newest.set(k, sp);
    }
    for (const sp of c.spans ?? []) {
      const k = stepKey({ id: sp.step, repo: sp.repo });
      const key = markerKey(sp);
      const step = c.steps.find((s) => stepKey(s) === k);
      const latest = newest.get(k) === sp;
      const sig = latest
        ? JSON.stringify([sp, step, step && resultData(c, step)])
        : JSON.stringify(sp);
      const had = marks.find((m) => m.key === key) as MarkerItem | undefined;
      if (had !== undefined && markerSig.get(key) === sig) continue;
      if (had !== undefined && !latest && had.span.end === sp.end) continue;
      markerSig.set(key, sig);
      place({
        type: "marker",
        key,
        seq: had?.seq ?? aboveCall(sp.seq),
        span: sp,
        course: latest || had === undefined ? c : had.course,
      });
    }
    for (const s of c.steps) {
      const k = stepKey(s);
      const print = resultPrint(c, s);
      if (print === undefined) continue;
      const had = results.get(k);
      if (print === prints.get(k)) {
        // The same result, changed on the way: its newest place shows it.
        const data = JSON.stringify(resultData(c, s));
        if (had !== undefined && data !== datas.get(k)) {
          datas.set(k, data);
          const r = { ...had, course: c };
          results.set(k, r);
          place(r);
        }
        continue;
      }
      prints.set(k, print);
      datas.set(k, JSON.stringify(resultData(c, s)));
      const r: ResultItem = {
        type: "result",
        key: `result:${k}:${seq}`,
        seq: Math.min(seq, (run && groupFrom(run)?.seq) ?? Infinity),
        step: s.id,
        at: ts,
        course: c,
      };
      if (s.repo !== undefined) r.repo = s.repo;
      results.set(k, r);
      place(r);
      close = true;
    }
    // What the agent does next shows below all this: in the group a running
    // call has there. With none running, in the group of the call the newest
    // pass began with unless a result came below it, else in a new one.
    if (close && run === undefined) closeTurnFold(openTurn);
  };

  const apply = (e: TypedEvent) => {
    // The owner's own command is not the agent doing something.
    if (thinking && ACTIVITY_KINDS.has(e.kind) && !userShell(e)) {
      thinking = undefined;
    }
    const itemsBefore = items.length;
    if (e.seq !== undefined) seqNow = e.seq;
    switch (e.kind) {
      case "session.started":
        provider = e.data.provider;
        break;
      case "session.status":
        status = e.data.status;
        break;
      case "message.queued": {
        // The queue holds each id once, where its last message.queued put
        // it: at the head with front, else at the tail.
        const m: QueuedMessage = {
          messageId: e.data.messageId,
          text: e.data.text,
          origin: e.data.origin,
        };
        if (e.data.attachments?.length) m.attachments = e.data.attachments;
        if (e.data.steer) m.steer = true;
        if (e.data.report !== undefined) {
          const { session, title, outcome, peer } = e.data.report;
          m.report = { session, outcome };
          if (title !== undefined) m.report.title = title;
          if (peer) m.report.peer = true;
        }
        if (e.data.spec?.revision === "approved") {
          m.revision = { title: e.data.spec.title };
          if (e.data.spec.version !== undefined && e.data.spec.version > 0) {
            m.revision.version = e.data.spec.version;
          }
        }
        const rest = queue.filter((q) => q.messageId !== m.messageId);
        queue = e.data.front ? [m, ...rest] : [...rest, m];
        break;
      }
      case "message.dequeued":
        queue = queue.filter((q) => q.messageId !== e.data.messageId);
        break;
      case "message.user":
        // The message that starts a turn comes just before its turn.started
        // (a steered one Claude Code began a turn for too); one read inside
        // an open turn is not its, as on the host.
        if (!turnOpen) turnFrom = e.data.origin ?? "user";
        // Delivered: no longer waiting, whatever the dequeue said.
        if (queue.some((q) => q.messageId === e.data.messageId)) {
          queue = queue.filter((q) => q.messageId !== e.data.messageId);
        }
        // Flow's own line to the agent for a plan or question answered after
        // its turn ended: the card's resolved line is the record.
        if (
          e.data.origin === "plan_reply" ||
          e.data.origin === "question_reply"
        )
          break;
        // A report delivery right after its report cards (older logs): the
        // cards already say who reported and what.
        if (e.data.origin === "child_report" && reportCards > 0) {
          reportCards = 0;
          break;
        }
        {
          const u: TimelineItem = stamp<UserItem>({
            type: "user",
            key: `msg:${e.data.messageId}:${e.seq}`,
            text: e.data.text,
            ts: e.ts,
            origin: e.data.origin,
            ...(e.data.fromSession !== undefined
              ? { fromSession: e.data.fromSession }
              : {}),
            ...(e.data.attachments?.length
              ? { attachments: e.data.attachments }
              : {}),
            ...(e.data.spec !== undefined ? { spec: e.data.spec } : {}),
          });
          items.push(u);
          // Its cards follow it: the first one takes the bubble's place.
          if (e.data.origin === "child_report") reportBubble = u;
          // Read inside the open turn: the turn's next step lands below it.
          if (openTurn !== undefined) {
            closeTurnFold(openTurn);
            bubbleTurn = openTurn;
          }
        }
        break;
      case "turn.started": {
        const sameTurn =
          turnOpen && e.turn !== undefined && e.turn === openTurn;
        // A delivery's cards come before its turn.started.
        reportBubble = undefined;
        reportCards = 0;
        // The message above began this turn: it was not read in another one.
        bubbleTurn = undefined;
        // A new turn marks only its own texts, not one written before it.
        if (!sameTurn) lastText.delete(e.turn ?? "");
        // A plan or question of another turn left without a resolution (a
        // log from before the host wrote one here) can no longer be answered.
        startedLast = e.turn ?? "";
        for (const card of [...plans.values(), ...questions.values()]) {
          if (card.open && card.turn !== undefined && card.turn !== e.turn) {
            card.open = false;
            dirty.add(card);
          }
        }
        const self = e.data.origin === "provider";
        // Only a turn the agent began has a schedule behind it.
        const trigger = self ? e.data.trigger : undefined;
        const scheduledFor =
          trigger !== undefined ? e.data.scheduledFor : undefined;
        if (e.turn !== undefined) {
          turns.set(e.turn, {
            ...turns.get(e.turn),
            running: true,
            startedAt: e.ts,
            selfStarted: self ? true : undefined,
            trigger,
            scheduledFor,
          });
          syncTurn(e.turn);
          // No user message stands above a turn the agent began: its first
          // group opens here and says so above all the turn writes.
          if (e.data.origin === "provider") foldFor(e);
          openTurn = e.turn;
        } else {
          // The envelope does not require a turn id: without one the turn
          // is the turnless group it starts or continues.
          const f = foldFor(e);
          f.running = true;
          f.startedAt = e.ts;
          if (self) f.selfStarted = true;
          if (trigger !== undefined) f.trigger = trigger;
          if (scheduledFor !== undefined) f.scheduledFor = scheduledFor;
          dirty.add(f);
          turnlessFold = f;
        }
        // The open turn's start written again keeps its work so far.
        if (!sameTurn) {
          turnTools = 0;
          turnCalls.clear();
          turnTasks.clear();
          turnTaskPast.clear();
        }
        turnOpen = true;
        turnOrigin = e.data.origin ?? "user";
        if (self) turnFrom = undefined;
        break;
      }
      case "turn.ended": {
        heldEarly.clear();
        const last = lastText.get(e.turn ?? "");
        if (last) {
          last.endsTurn = true;
          dirty.add(last);
          lastText.delete(e.turn ?? "");
        }
        // A turn without a row still shows how long it took: its group,
        // empty, opens here. So does one with no row since a message read
        // inside it: the turn's end stands below that bubble.
        if (e.turn === undefined) {
          const f = turnlessFold ?? foldFor(e);
          f.running = false;
          f.durationMs = e.data.durationMs;
          f.outcome = e.data.outcome;
          dirty.add(f);
          turnlessFold = undefined;
          // The turn's todo list is done: the next one is a new list.
          todos.delete("");
        } else if (!groups.has(e.turn) || bubbleTurn === e.turn) {
          foldFor(e);
        }
        // Lost: the host that ran the turn is gone, and its tasks with it.
        if (e.data.outcome === "lost") endTasks();
        if (e.turn !== undefined) {
          turns.set(e.turn, {
            ...turns.get(e.turn),
            running: false,
            durationMs: e.data.durationMs,
            outcome: e.data.outcome,
          });
          syncTurn(e.turn);
          ended.add(e.turn);
          if (openTurn === e.turn) openTurn = undefined;
          // No card closes here: a plan or question outlives its turn, and
          // only the next turn.started closes one left unanswered.
        }
        if (e.data.context !== undefined) reportContext(e.data.context);
        turnOpen = false;
        turnOrigin = undefined;
        turnFrom = undefined;
        break;
      }
      case "assistant.text": {
        const prev = texts.get(e.data.blockId);
        if (prev) {
          prev.text = e.data.text;
          dirty.add(prev);
          break;
        }
        const note = notes.get(e.data.blockId);
        if (note) {
          note.text = e.data.text;
          touchRow(note);
          break;
        }
        // A subagent's text goes under its subagent's row, with the steps it
        // narrates: none of them lands above it.
        const parent =
          e.parentTool !== undefined ? tools.get(e.parentTool) : undefined;
        if (parent) {
          const n: NoteRow = {
            type: "note",
            key: `note:${e.data.blockId}`,
            text: e.data.text,
            nested: true,
          };
          notes.set(e.data.blockId, n);
          addRow(e, n);
          break;
        }
        const t: TextItem = {
          type: "text",
          key: `text:${e.data.blockId}`,
          text: e.data.text,
          live: false,
          ts: e.ts,
        };
        texts.set(e.data.blockId, t);
        // A subagent's text without its row is no answer; a text of a turn
        // already ended waits for no end.
        if (
          e.parentTool === undefined &&
          (e.turn === undefined || !ended.has(e.turn))
        ) {
          lastText.set(e.turn ?? "", t);
        }
        items.push(stamp(t));
        // Text closes its turn's group: the next step lands below it.
        closeTurnFold(e.turn);
        break;
      }
      case "assistant.thinking": {
        // A subagent's thinking makes no row: the adapters no longer log it,
        // but older logs hold it, often 200 KB per session.
        if (e.parentTool !== undefined) break;
        // Claude sessions started before thinking display was requested
        // logged empty thinking text: those show nothing.
        if (e.data.text.trim() === "") break;
        const truncated = e.data.truncated === true;
        const prev = thoughts.get(e.data.blockId);
        if (prev) {
          prev.text = e.data.text;
          prev.truncated = truncated;
          touchRow(prev);
          break;
        }
        // In the turn's open group; it closes no group, the turn's next step
        // lands right below it.
        const row: ThoughtRow = {
          type: "thought",
          key: `thought:${e.data.blockId}`,
          text: e.data.text,
          truncated,
        };
        thoughts.set(e.data.blockId, row);
        addRow(e, row);
        break;
      }
      case "tool.started": {
        if (tools.has(e.data.toolId)) break;
        const d = e.data;
        // The open turn's own calls and its subagents' (by their parent
        // call), not the owner's commands nor an earlier turn's tasks'.
        if (
          turnOpen &&
          d.origin !== "user" &&
          (e.parentTool === undefined
            ? e.turn === undefined || e.turn === openTurn
            : turnCalls.has(e.parentTool))
        ) {
          turnCalls.add(d.toolId);
          turnTools++;
        }
        const row: ToolRow = {
          type: "tool",
          key: `tool:${d.toolId}`,
          toolId: d.toolId,
          name: d.name,
          kind: d.kind,
          path: d.path,
          command: d.command,
          pattern: d.pattern,
          url: d.url,
          description: d.description,
          agentType: d.agentType,
          input: d.input,
          inputTruncated: d.inputTruncated,
          nested: e.parentTool !== undefined,
          startedAt: e.ts,
          background: d.background || undefined,
          origin: d.origin,
        };
        stamp(row);
        const early = heldEarly.get(d.toolId);
        if (early !== undefined) {
          Object.assign(row, early);
          heldEarly.delete(d.toolId);
        }
        // The owner's command: a group of its own where it arrives, never
        // inside a turn's, whatever runs meanwhile (the host writes it
        // turnless).
        if (d.origin === "user") {
          if (e.cmd !== undefined) row.runId = e.cmd;
          // A running turn's next rows go below the command, not into its
          // group above it.
          for (const [turn, info] of turns) {
            if (info.running) closeTurnFold(turn);
          }
          const f = stamp<FoldItem>({
            type: "fold",
            key: `shell:${d.toolId}`,
            running: false,
            latest: false,
            rows: [row],
          });
          items.push(f);
          shellFolds.add(f);
          rowFold.set(row, f);
          dirty.add(f);
          tools.set(d.toolId, row);
          openShells.add(row);
          break;
        }
        // A plan's or question's own call goes above its card, whenever it
        // comes; one that came first is there already.
        const card =
          e.parentTool === undefined ? cardCalls.get(d.toolId) : undefined;
        const cardTurn = card?.turn ?? e.turn;
        if (card && cardTurn !== undefined) {
          const f = foldAbove(cardTurn, card);
          f.rows.push(row);
          rowFold.set(row, f);
          dirty.add(f);
        } else {
          addRow(e, row);
        }
        tools.set(d.toolId, row);
        openTools.add(row);
        break;
      }
      case "tool.finished": {
        const row = tools.get(e.data.toolId);
        if (row) {
          // A detached command finishes twice: counted once.
          if (!row.finished && FILE_TOUCHES.has(row.kind)) fileTouches++;
          row.finished = {
            status: e.data.status,
            result: e.data.result,
            durationMs: e.data.durationMs,
            output: e.data.output,
            outputTruncated: e.data.outputTruncated,
            rawResult: e.data.rawResult,
            rawResultTruncated: e.data.rawResultTruncated,
          };
          delete row.held;
          touchRow(row);
          openTools.delete(row);
          // Leftover processes of the owner's command still run: its row
          // stays open until its final tool.finished (a host's end ends it
          // too), the composer's stop no longer counts it.
          if (e.data.detached && row.origin === "user") {
            row.detached = true;
            row.wasDetached = true;
          } else {
            delete row.detached;
            openShells.delete(row);
          }
        }
        break;
      }
      case "provider.passthrough": {
        const d = e.data;
        // "row" and a value not known here go on to the rows below.
        const display = d.display ?? legacyDisplay(d);
        if (display === "thinking") {
          thinking = { turn: e.turn };
          break;
        }
        if (d.provider === "claude" && d.name === PERMISSION_DENIED) {
          const r = refusal(d.raw);
          const row = r && tools.get(r.toolId);
          if (row) {
            row.refused = r.reason;
            touchRow(row);
          }
        }
        // Checked before a group is found: a hidden message makes no empty
        // fold.
        if (display === "hidden") break;
        if (d.provider === "claude" && BOOKKEEPING.has(d.name)) break;
        // A progress cut short cannot be read; the next one, or the task's
        // end, says the same and more: no raw row for it.
        if (
          d.provider === "claude" &&
          d.name === TASK_PROGRESS &&
          d.rawTruncated === true
        ) {
          break;
        }
        // Task and job pass-throughs (taskMessage, jobMessage, and the three
        // conditions here): the path for logs written before the typed
        // task.started, task.updated and task.ended. Both fold into the same
        // task record by taskId.
        if (
          d.provider === "claude" &&
          TASK_MESSAGES.has(d.name) &&
          d.rawTruncated !== true
        ) {
          const m = taskMessage(d.name, d.raw);
          if (m !== undefined && foldTask(e, d.name, m)) break;
        }
        if (
          d.provider === "opencode" &&
          JOB_MESSAGES.has(d.name) &&
          d.rawTruncated !== true
        ) {
          const j = jobMessage(d.name, d.raw, e.parentTool);
          if (j !== undefined && foldTask(e, j.name, j.m, true)) break;
        }
        thinking = undefined;
        addRow(e, {
          type: "raw",
          // Set by addRow from the seq, else the row's place.
          key: "",
          provider: d.provider,
          name: d.name,
          raw: d.raw,
          rawTruncated: d.rawTruncated === true,
          nested: e.parentTool !== undefined,
        });
        break;
      }
      // The typed task events: the same task messages, so the same rows. A
      // typed event never makes a raw row.
      case "task.started":
        foldTask(e, TASK_STARTED, typedStart(e.data));
        break;
      case "task.updated": {
        const row = tasks.get(e.data.taskId)?.row;
        const cur = row?.type === "tool" ? row.task : row;
        const over = cur?.status !== undefined && cur.status !== "paused";
        foldTask(e, TASK_UPDATED, typedUpdate(e.data, over));
        break;
      }
      case "task.ended":
        foldTask(e, TASK_NOTIFICATION, typedEnd(e.data));
        break;
      case "permission.requested": {
        if (perms.has(e.data.requestId)) break;
        const p: PermissionItem = {
          type: "permission",
          key: `perm:${e.data.requestId}`,
          request: e.data,
        };
        perms.set(e.data.requestId, p);
        items.push(stamp(p));
        break;
      }
      case "permission.resolved": {
        const p = perms.get(e.data.requestId);
        if (p) {
          p.decision = e.data.decision;
          if (e.data.remembered === true) p.remembered = true;
          dirty.add(p);
        }
        break;
      }
      case "question.asked": {
        if (questions.has(e.data.requestId)) break;
        const q: QuestionItem = {
          type: "question",
          key: `question:${e.data.requestId}`,
          request: e.data,
          ts: e.ts,
          turn: e.turn,
          // Open until resolved or another turn starts, its own turn's end
          // or not; one logged after its turn ended and another began never
          // was.
          open:
            e.turn === undefined ||
            !ended.has(e.turn) ||
            startedLast === undefined ||
            startedLast === e.turn,
        };
        questions.set(e.data.requestId, q);
        // While it is open, the turn's rows still join the group above it,
        // as long as that group is open (a text or another card's
        // resolution closes it; the next rows then open one below the card).
        items.push(stamp(q));
        if (e.data.toolId !== undefined) cardCalls.set(e.data.toolId, q);
        break;
      }
      case "question.resolved": {
        const q = questions.get(e.data.requestId);
        if (q) {
          // Resolved, whatever the outcome: the steps after it land below
          // the card, like after a text. Only the first resolution splits.
          if (q.resolved === undefined) closeTurnFold(e.turn ?? q.turn, q);
          q.resolved = e.data;
          q.open = false;
          dirty.add(q);
        }
        break;
      }
      case "plan.proposed": {
        if (plans.has(e.data.requestId)) break;
        const p: PlanItem = {
          type: "plan",
          key: `plan:${e.data.requestId}`,
          request: e.data,
          turn: e.turn,
          // Open until resolved or another turn starts, its own turn's end
          // or not; one logged after its turn ended and another began never
          // was.
          open:
            e.turn === undefined ||
            !ended.has(e.turn) ||
            startedLast === undefined ||
            startedLast === e.turn,
        };
        plans.set(e.data.requestId, p);
        // While it is open, the turn's rows still join the group above it,
        // as long as that group is open (as for a question).
        items.push(stamp(p));
        if (e.data.toolId !== undefined) cardCalls.set(e.data.toolId, p);
        break;
      }
      case "plan.resolved": {
        const p = plans.get(e.data.requestId);
        if (p) {
          // Decided, whatever the outcome (approved, kept planning): the
          // steps after it land below the card, like after a text. Only the
          // first resolution splits.
          if (p.resolved === undefined) closeTurnFold(e.turn ?? p.turn, p);
          p.resolved = e.data;
          p.open = false;
          dirty.add(p);
        }
        break;
      }
      case "todo.updated": {
        const k = e.turn ?? "";
        const prev = todos.get(k);
        if (prev) {
          prev.items = e.data.items;
          dirty.add(prev);
          break;
        }
        const t: TodoListItem = {
          type: "todo",
          // Without a turn or seq, the list's place in the timeline.
          key: `todo:${e.turn ?? e.seq ?? items.length}`,
          items: e.data.items,
        };
        todos.set(k, t);
        items.push(stamp(t));
        break;
      }
      case "files.changed": {
        const f: FilesItem = {
          type: "files",
          key: `files:${e.seq}`,
          repo: e.data.repo,
          files: e.data.files,
        };
        if (e.data.totalFiles !== undefined) f.totalFiles = e.data.totalFiles;
        if (e.data.added !== undefined) f.added = e.data.added;
        if (e.data.removed !== undefined) f.removed = e.data.removed;
        items.push(stamp(f));
        break;
      }
      case "session.resumed":
        // A new host: the agent process that ran the tasks so far is gone.
        endTasks();
        // The owner's commands went with it, a detached one's leftovers too:
        // the old host killed them on its stop and no final tool.finished
        // comes. Output and exit code a detached one had stay.
        for (const row of openShells) {
          row.finished = { ...row.finished, status: "interrupted" };
          delete row.detached;
          touchRow(row);
        }
        openShells.clear();
        // Claude's schedules live in its process (session-only): they died
        // with the old host, whether or not its empty snapshot was written.
        schedule = undefined;
        items.push(
          stamp<ResumedItem>({
            type: "resumed",
            key: `resumed:${e.seq}`,
            ts: e.ts,
          }),
        );
        break;
      case "schedule.updated":
        // A full snapshot: it replaces the last one.
        schedule = e.data.items;
        break;
      case "mcp.status":
        // A full snapshot of the session's servers; a subagent's report
        // would not be the session's.
        if (e.parentTool === undefined) mcp = e.data.servers;
        break;
      case "context.updated":
        // A subagent's own window is not the session's.
        if (e.parentTool === undefined) reportContext(e.data);
        break;
      case "notice":
        // provider_session is the host's marker that the provider has the
        // session (docs/processes.md, Claude sidecar), nothing to read.
        if (e.data.code === "provider_session") break;
        // The agent warns again at every further percent.
        if (e.data.code === "rate_limit_warning") {
          const p = e.data.params;
          const step = rateLimitStep(p);
          if (step === undefined) break;
          // Without a reset time a step would silence the limit for good.
          if (p?.resetsAt) {
            const limit = `${p.rateLimitType ?? ""}|${p.resetsAt}`;
            if (step <= (rateLimitShown.get(limit) ?? -1)) break;
            rateLimitShown.set(limit, step);
          }
        }
        if (
          e.data.code === "context_compacted" &&
          e.parentTool === undefined &&
          e.seq !== undefined
        ) {
          const p = e.data.params;
          const c: Compaction = { seq: e.seq, ts: e.ts };
          const pre = readPositive(p?.preTokens);
          const post = readPositive(p?.postTokens);
          if (p?.trigger) c.trigger = p.trigger;
          if (pre !== undefined) c.preTokens = pre;
          if (post !== undefined) c.postTokens = post;
          compactions = [...compactions, c];
          compactedNow = c;
        }
        {
          const n = stamp<NoticeItem>({
            type: "notice",
            key: `notice:${e.seq}`,
            code: e.data.code,
            level: e.data.level,
            params: e.data.params,
          });
          // Above the call that runs, like the course's markers and results.
          const run = oldestRunning();
          const g = run && groupFrom(run);
          if (g) {
            // In the group's place: items stay in seq order for the marks.
            if (g.seq !== undefined) n.seq = g.seq;
            items.splice(items.indexOf(g), 0, n);
          } else {
            items.push(n);
            closeTurnFold(openTurn);
          }
        }
        break;
      case "gate.queued": {
        // A shell call the load admission holds: its own row says so, once
        // it is there; one that waits to land runs already.
        const row = tools.get(e.data.toolId);
        if (!row) {
          heldEarly.set(
            e.data.toolId,
            e.data.landing
              ? { landing: e.data.position }
              : { held: e.data.position },
          );
        } else if (e.data.landing) {
          row.landing = e.data.position;
          touchRow(row);
        } else if (!row.finished) {
          row.held = e.data.position;
          touchRow(row);
        }
        break;
      }
      case "gate.started": {
        heldEarly.delete(e.data.toolId);
        const row = tools.get(e.data.toolId);
        const wait = e.data.landing ? "landing" : "held";
        if (row?.[wait] !== undefined) {
          delete row[wait];
          touchRow(row);
        }
        break;
      }
      case "child.started":
        items.push(
          stamp<ChildStartedItem>({
            type: "child-started",
            key: `child-started:${e.seq}`,
            session: e.data.session,
            title: e.data.title,
            repos: e.data.repos,
            mode: e.data.mode,
            ...(e.data.kind !== undefined ? { kind: e.data.kind } : {}),
          }),
        );
        break;
      case "child.reported": {
        // The delivery logged right before its cards makes no bubble.
        if (
          reportBubble !== undefined &&
          items[items.length - 1] === reportBubble
        ) {
          items.pop();
          snaps.delete(reportBubble);
          dirty.delete(reportBubble);
        }
        reportBubble = undefined;
        const r: ChildReportedItem = {
          type: "child-reported",
          key: `child-reported:${e.seq}`,
          session: e.data.session,
          outcome: e.data.outcome,
        };
        if (e.data.title !== undefined) r.title = e.data.title;
        if (e.data.summary !== undefined) r.summary = e.data.summary;
        if (e.data.peer) r.peer = true;
        items.push(stamp(r));
        break;
      }
      case "course.updated":
        foldCourse(e.data, e.seq ?? seqNow ?? 0, e.ts);
        break;
      default:
        // No row: settings, worktrees, the started session's own
        // session.reported, pull requests (later areas).
        break;
    }
    // Report cards stand for the delivery that follows them only while
    // nothing else came in between.
    if (e.kind === "child.reported") reportCards++;
    else if (items.length > itemsBefore) reportCards = 0;
  };

  const emitRow = (r: ActivityRow): ActivityRow => {
    const prev = snaps.get(r) as ActivityRow | undefined;
    if (prev && !dirty.has(r)) return prev;
    const next = { ...r };
    snaps.set(r, next);
    return next;
  };
  const emit = (i: TimelineItem): TimelineItem => {
    const prev = snaps.get(i) as TimelineItem | undefined;
    if (prev && !dirty.has(i)) return prev;
    const next: TimelineItem =
      i.type === "fold" ? { ...i, rows: i.rows.map(emitRow) } : { ...i };
    snaps.set(i, next);
    return next;
  };

  const snapshot = (live: OpenBlock[], read: ReadState): Folded => {
    const out: Folded = {
      items: items.map(emit),
      turnOpen,
      queue,
      compactions,
      fileTouches,
      status,
      provider,
      lateWork: false,
      backgroundTasks: bgPrev,
      shellRunning: [...openShells].some((r) => !r.detached),
      ...read,
    };
    if (schedule !== undefined && schedule.length > 0) out.schedule = schedule;
    if (mcp !== undefined) out.mcp = mcp;
    if (context !== undefined) out.context = context;
    if (compactedNow !== undefined) out.compactedNow = compactedNow;
    if (turnOrigin !== undefined) out.turnOrigin = turnOrigin;
    if (turnOpen && turnFrom !== undefined) out.turnFrom = turnFrom;
    if (turnOpen) {
      const work: TurnWork = { tools: turnTools };
      for (const id of turnTasks) {
        const rec = tasks.get(id);
        // Housekeeping is no subagent: not counted.
        if (rec === undefined || rec.ambient || rec.skip) continue;
        const past = turnTaskPast.get(id);
        const now = rec.usage?.tokens;
        if (past === undefined && now === undefined) continue;
        work.tokens = (work.tokens ?? 0) + (past ?? 0) + (now ?? 0);
      }
      out.turnWork = work;
    }
    const nextLive = new Map<string, TextItem>();
    for (const b of live) {
      if (texts.has(b.blockId) || notes.has(b.blockId)) continue;
      let t = liveSnaps.get(b.blockId);
      if (t?.text !== b.text) {
        // A live block has no event of its own: the last seq when it first
        // showed, kept while it grows.
        const seq = t?.seq ?? seqNow;
        t = {
          type: "text",
          key: `text:${b.blockId}`,
          text: b.text,
          live: true,
        };
        if (seq !== undefined) t.seq = seq;
      }
      nextLive.set(b.blockId, t);
      out.items.push(t);
    }
    liveSnaps = nextLive;
    dirty.clear();
    // The course's markers and results stand before the first item of their
    // seq or later.
    if (marks.length > 0) {
      const merged: TimelineItem[] = [];
      let j = 0;
      for (const it of out.items) {
        const seq = it.seq ?? -Infinity;
        while (j < marks.length && marks[j].seq <= seq) merged.push(marks[j++]);
        merged.push(it);
      }
      out.items = merged.concat(marks.slice(j));
    }

    for (const q of questions.values()) {
      if (q.open) out.pendingQuestion = snaps.get(q) as QuestionItem;
    }
    if (openTurn !== undefined && turns.get(openTurn)?.running === true) {
      out.turnStartedAt = turns.get(openTurn)?.startedAt;
    }
    // Only for the running turn, and not while its answer streams already.
    if (
      thinking?.turn !== undefined &&
      turns.get(thinking.turn)?.running === true &&
      live.length === 0
    ) {
      out.thinking = THINKING;
    }
    const runningTools: ToolRow[] = [];
    const fg: BackgroundTask[] = [];
    for (const row of openTools) {
      const f = rowFold.get(row);
      const turn = f && foldTurn.get(f);
      // A call of an ended turn is no turn's open tool any more. A turnless
      // group that runs no turn now may run one later: its call waits.
      if (turn !== undefined && ended.has(turn)) {
        openTools.delete(row);
        continue;
      }
      if (f?.running !== true) continue;
      const snap = snaps.get(row) as ToolRow;
      out.openTool = snap;
      if (
        row.background !== true &&
        !row.nested &&
        !(row.task !== undefined && taskRuns(row.task))
      ) {
        runningTools.push(snap);
        const task = row.kind === "subagent" ? row.task : undefined;
        const rec = task && tasks.get(task.taskId);
        if (
          task !== undefined &&
          rec?.row === row &&
          task.status === undefined &&
          !task.ambient
        ) {
          let a = fgSnaps.get(snap);
          if (a === undefined || a.provider !== provider) {
            a = {
              ...backgroundTask(task.taskId, rec, row, provider),
              foreground: true,
              hasOutput: false,
            };
            fgSnaps.set(snap, a);
          }
          fg.push(a);
        }
      }
    }
    if (runningTools.length > 0) out.runningTools = runningTools;
    fg.sort((a, b) => startMs(a) - startMs(b));
    if (!sameTasks(fg, fgPrev)) fgPrev = fg;
    if (fgPrev.length > 0) out.foregroundAgents = fgPrev;
    // One record per task: a background task that runs on while no turn
    // of its row does.
    for (const rec of tasks.values()) {
      const row = rec.row;
      if (row === undefined || rowFold.get(row)?.running === true) continue;
      if (taskRuns(row.type === "tool" ? row.task : row)) {
        out.lateWork = true;
        break;
      }
    }
    // Every task still running, turn open or not. An entry is rebuilt only
    // when its row's snapshot is new; an unchanged list is the same array.
    const bg: BackgroundTask[] = [];
    for (const [taskId, rec] of tasks) {
      const row = rec.row;
      if (row === undefined) continue;
      if (!taskRuns(row.type === "tool" ? row.task : row)) continue;
      const snap = snaps.get(row) ?? row;
      let t = bgSnaps.get(snap);
      if (t === undefined || t.provider !== provider) {
        t = backgroundTask(taskId, rec, row, provider);
        bgSnaps.set(snap, t);
      }
      bg.push(t);
    }
    bg.sort((a, b) => startMs(a) - startMs(b));
    if (!sameTasks(bg, bgPrev)) bgPrev = bg;
    out.backgroundTasks = bgPrev;
    return out;
  };

  return { apply, snapshot };
}

// shownSchedule is the snapshot the session view shows above the composer:
// none while the session's row says nothing is scheduled (scheduled, the
// sidebar's clock). A host that ended without a new one starting (a stop, a
// crash) leaves its last snapshot in the log; the row knows it is gone.
export function shownSchedule(
  folded: Folded,
  scheduled: boolean | undefined,
): readonly ScheduleItem[] | undefined {
  return scheduled === true ? folded.schedule : undefined;
}

// hostGone is the fold of a session whose agent process is gone without an
// event to say so (a sandbox that stopped between turns): its tasks without
// an end show stopped, as after a lost turn, and no work runs late. Not part
// of the fold: the log does not know it.
export function hostGone(folded: Folded): Folded {
  const open = (s?: TaskStatus) => s === undefined || s === "paused";
  const stop = (r: ActivityRow): ActivityRow => {
    if (r.type === "task" && open(r.status)) return { ...r, status: "stopped" };
    if (r.type === "tool" && r.task && open(r.task.status)) {
      return { ...r, task: { ...r.task, status: "stopped" } };
    }
    // The owner's command went with the process that ran it.
    if (r.type === "tool" && r.origin === "user" && !r.finished) {
      return { ...r, finished: { status: "interrupted" } };
    }
    // Its leftover processes too: killed with it, as after session.resumed.
    if (r.type === "tool" && r.origin === "user" && r.detached && r.finished) {
      const { detached: _, ...rest } = r;
      return { ...rest, finished: { ...r.finished, status: "interrupted" } };
    }
    return r;
  };
  const items = folded.items.map((i) => {
    if (i.type !== "fold") return i;
    const rows = i.rows.map(stop);
    return rows.some((r, k) => r !== i.rows[k]) ? { ...i, rows } : i;
  });
  // Claude's schedules are session-only: they went with the process.
  const { schedule: _, foregroundAgents: __, ...rest } = folded;
  return {
    ...rest,
    items,
    lateWork: false,
    backgroundTasks: [],
    shellRunning: false,
  };
}

const NO_TASKS: readonly BackgroundTask[] = Object.freeze([]);

// The tasks the composer's chip lists: the running background tasks and the
// open turn's foreground subagent calls. None while the sandbox is down.
export function chipTasks(
  folded: Folded,
  down: boolean,
): readonly BackgroundTask[] {
  if (down) return NO_TASKS;
  const { backgroundTasks, foregroundAgents = NO_TASKS } = folded;
  const ids = new Set(backgroundTasks.map((t) => t.taskId));
  const fg = foregroundAgents.filter((t) => !ids.has(t.taskId));
  if (fg.length === 0) return backgroundTasks;
  return [...backgroundTasks, ...fg].sort((a, b) => startMs(a) - startMs(b));
}

// previewLinks is a text's addresses of the session's preview hosts (short:
// the session's short id), each once, in the order they appear; a file named
// several times has the first title given. Fenced code counts: agents put
// addresses there too.
function previewLinks(
  text: string,
  short: string,
  version: string,
): Pick<PreviewItem, "ports" | "files"> {
  const ports: PreviewItem["ports"] = [];
  const files: PreviewItem["files"] = [];
  for (const { url, title } of findLinks(text)) {
    const link = parsePreviewLink(url, short);
    if (!link) continue;
    const { port, to } = link;
    if (port === 0) {
      let file = files.find((f) => f.to === to);
      if (!file) {
        const image = isImagePath(to);
        file = { label: fileLabel(to), to, url, image, version };
        files.push(file);
      }
      if (title !== undefined) file.title ??= title;
    } else if (!ports.some((p) => p.port === port && p.to === to)) {
      ports.push({ port, to, url });
    }
  }
  return { ports, files };
}

// previewOf is the preview card for an agent's text (previewLinks); null
// without an address.
function previewOf(text: TextItem, short: string): PreviewItem | null {
  const { ports, files } = previewLinks(text.text, short, text.ts ?? text.key);
  if (ports.length === 0 && files.length === 0) return null;
  const card: PreviewItem = {
    type: "preview",
    key: `preview:${text.key}`,
    ports,
    files,
  };
  // The card stands where its text does.
  if (text.seq !== undefined) card.seq = text.seq;
  if (text.ts !== undefined) card.ts = text.ts;
  return card;
}

// The preview card of each text seen, per short id: an unchanged text keeps
// its card object, so the card does not re-render.
const previewCache = new WeakMap<TextItem, Map<string, PreviewItem | null>>();

function cachedPreview(text: TextItem, short: string): PreviewItem | null {
  let m = previewCache.get(text);
  if (m === undefined) {
    m = new Map();
    previewCache.set(text, m);
  }
  let p = m.get(short);
  if (p === undefined) {
    p = previewOf(text, short);
    m.set(short, p);
  }
  return p;
}

// withPreviews puts a preview card below each of the agent's finished texts
// that hands the owner an address of the session's preview hosts (short:
// the session's short id, which the log does not know). Not part of the
// fold: the agent's preview tool leaves no event of its own a card could
// come from (OpenCode's arrives as code, without its input), its address in
// the text does under both agents. folded itself when there is none.
export function withPreviews(folded: Folded, short: string): Folded {
  if (short === "") return folded;
  let items: TimelineItem[] | undefined;
  folded.items.forEach((item, i) => {
    const card =
      item.type === "text" && !item.live ? cachedPreview(item, short) : null;
    if (card === null) {
      items?.push(item);
      return;
    }
    items ??= folded.items.slice(0, i);
    items.push(item, card);
  });
  return items ? { ...folded, items } : folded;
}

// previewGroups lists the session's files by what named them: first the mock
// rounds' written pages (mocks, the course's), newest round first: a later
// round may touch only some of them. Then a group per preview card and per
// question naming files on the session's preview host (short: its short id),
// newest first. A path is in its first group alone; at: when it was written;
// latest: of the newest that names files, gone with its group when the mocks
// hold them all: the one before is not the newest for that.
// The mocks come from what Flow saw: an agent that does not write the address
// in its text left the header's list empty. So did one that wrote it into its
// question alone.
export function previewGroups(
  items: readonly TimelineItem[],
  mocks: readonly CourseMockFile[] = [],
  short = "",
): PreviewGroup[] {
  const out: PreviewGroup[] = [];
  const seen = new Set<string>();
  type Named = readonly Omit<PreviewItem["files"][number], "url">[];
  const add = (group: Omit<PreviewGroup, "files">, named: Named) => {
    const files: PreviewGroup["files"] = [];
    for (const { to, label, title, image, version } of named) {
      if (seen.has(to)) continue;
      seen.add(to);
      files.push({
        label,
        path: to,
        ...(title !== undefined && { title }),
        image,
        version,
      });
    }
    if (files.length > 0) out.push({ ...group, files });
  };
  add(
    { key: "mocks" },
    [...mocks]
      .sort((a, b) => b.round - a.round)
      .flatMap(({ open, to, round }) =>
        open || to === undefined
          ? []
          : [
              {
                to,
                label: fileLabel(to),
                image: isImagePath(to),
                version: `round-${round}`,
              },
            ],
      ),
  );
  let latest = true;
  const addAnswer = ({ key, ts }: PreviewItem | QuestionItem, named: Named) => {
    if (named.length === 0) return;
    add(
      { key, ...(ts !== undefined && { at: ts }), ...(latest && { latest }) },
      named,
    );
    latest = false;
  };
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.type === "preview") {
      addAnswer(item, item.files);
    } else if (item.type === "question" && short !== "") {
      addAnswer(
        item,
        item.request.questions.flatMap(
          (q) => previewLinks(q.text, short, item.ts ?? item.key).files,
        ),
      );
    }
  }
  return out;
}

// ShownPlan is what the header's plan button shows: a plan proposed in this
// session, or the approved one a message carried into it (a build's spec, a
// revision sent to it later).
export interface ShownPlan {
  key: string;
  text: string;
  item?: PlanItem;
  spec?: MessageSpec;
}

// shownPlan is the newest of both: a build from a spec never proposes a plan
// of its own, the one it works by came with a message.
export function shownPlan(
  items: readonly TimelineItem[],
): ShownPlan | undefined {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.type === "plan")
      return { key: item.key, text: item.request.plan, item };
    if (item.type === "user" && item.spec)
      return { key: item.key, text: item.spec.plan, spec: item.spec };
  }
  return undefined;
}

// latestPlan is the newest plan this session proposed, open or decided.
export function latestPlan(
  items: readonly TimelineItem[],
): PlanItem | undefined {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.type === "plan") return item;
  }
  return undefined;
}

// The folder of each log seen, by its first event: a stream's next state
// appends to the same events, so only the new ones are folded.
const folders = new WeakMap<
  TypedEvent,
  { folder: Folder; events: readonly TypedEvent[] }
>();

// extendsLog: events starts with exactly the events folded before (the
// first is the cache's key). A stream's states share their line of appends
// (sameLine): then the length and the last event folded tell it; any other
// array is compared event by event.
function extendsLog(
  events: readonly TypedEvent[],
  seen: readonly TypedEvent[],
): boolean {
  const n = seen.length;
  if (events.length < n) return false;
  if (n === 0) return true;
  if (events[n - 1] !== seen[n - 1]) return false;
  if (sameLine(events, seen)) return true;
  for (let i = n - 2; i > 0; i--) {
    if (events[i] !== seen[i]) return false;
  }
  return true;
}

// foldEvents turns a session's stream into timeline items, with keys stable
// across calls (turn, toolId, requestId, blockId or seq), so React keeps each
// row's local state. The same state gives equal items; a state that extends
// the last one folded only its new events, and items no new event touched
// are the very objects of the call before.
export function foldEvents(state: StreamState): Folded {
  const { events } = state;
  const readBack = state.caughtUp === true;
  const read: ReadState = {
    replay:
      state.replayTo !== undefined &&
      state.lastSeq <= state.replayTo &&
      !readBack,
    caughtUp:
      readBack ||
      state.replayTo === undefined ||
      state.lastSeq >= state.replayTo,
    // A remembered state shows at once; the live region still waits for the
    // stream's own caught_up.
    ended: readBack || state.restored === true,
    readBack,
    readSeq: state.lastSeq,
    reading: state.reading === true,
  };
  const first = events[0];
  if (first === undefined) return createFolder().snapshot(state.live, read);
  let c = folders.get(first);
  if (c === undefined || !extendsLog(events, c.events)) {
    c = { folder: createFolder(), events: [] };
    folders.set(first, c);
  }
  for (let i = c.events.length; i < events.length; i++) {
    c.folder.apply(events[i]);
  }
  c.events = events;
  return c.folder.snapshot(state.live, read);
}
