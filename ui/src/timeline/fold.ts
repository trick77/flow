import type {
  FileChange,
  MessageOrigin,
  NoticeLevel,
  PermissionDecision,
  PermissionRequested,
  PlanProposed,
  PlanResolved,
  Provider,
  QuestionAsked,
  QuestionResolved,
  SessionStatus,
  TodoItem,
  ToolKind,
  ToolResult,
  ToolStatus,
  TurnOutcome,
  TypedEvent,
} from "../contract/events.gen";
import type { StreamState } from "./state";

// One tool call: tool.started and, once there, its tool.finished.
export interface ToolRow {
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
  // The raw input: all a tool the adapter does not know shows of its call.
  input?: unknown;
  inputTruncated?: boolean;
  // Called by a subagent (parentTool).
  nested: boolean;
  // The subagent or background task this call runs (Claude's
  // system/task_started and system/task_notification).
  task?: ToolTask;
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
export interface RawRow {
  type: "raw";
  key: string;
  provider: Provider;
  name: string;
  raw: unknown;
  rawTruncated: boolean;
  nested: boolean;
}

// One run of the check queue: gate.queued, gate.started, gate.finished.
export interface GateRow {
  type: "gate";
  key: string;
  repo?: string;
  state: "queued" | "started" | "finished";
  position?: number;
  aheadRepo?: string;
  exitCode?: number;
  durationMs?: number;
}

// How a task ended (Claude's task_notification status).
export type TaskStatus = "completed" | "failed" | "stopped";

export interface ToolTask {
  // Runs in the background: the call returned at once, the task goes on.
  background: boolean;
  status?: TaskStatus;
  summary?: string;
}

// A task whose bookend has no tool row to sit on: no tool call announced it,
// or the call sits in an earlier group (a background task that ended later).
export interface TaskRow {
  type: "task";
  key: string;
  description?: string;
  background: boolean;
  status?: TaskStatus;
  summary?: string;
  nested: boolean;
}

export type ActivityRow = ToolRow | GateRow | RawRow | TaskRow;

export interface UserItem {
  type: "user";
  key: string;
  text: string;
  ts: string;
  origin: MessageOrigin;
}

// A group of a turn's activity: the tool, gate and task rows between two of
// the agent's texts. A turn's text splits its activity, so a step always lands
// below the newest text and never pushes it down. The turn's latest group
// carries its clock, "Working for ..." / "Worked for ...".
export interface FoldItem {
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
  rows: ActivityRow[];
}

export interface TextItem {
  type: "text";
  key: string;
  text: string;
  // Still being written (deltas); replaced by the durable assistant.text.
  live: boolean;
}

export interface TodoListItem {
  type: "todo";
  key: string;
  items: TodoItem[];
}

export interface PermissionItem {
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
export interface QuestionItem {
  type: "question";
  key: string;
  request: QuestionAsked;
  // The turn it was asked in: a question is only answerable while it runs.
  turn?: string;
  resolved?: QuestionResolved;
  // Still answerable: no resolution and its turn has not ended.
  open: boolean;
}

// A plan the agent presents for approval (plan.proposed) and its outcome
// (plan.resolved).
export interface PlanItem {
  type: "plan";
  key: string;
  request: PlanProposed;
  turn?: string;
  resolved?: PlanResolved;
  open: boolean;
}

// A message waiting in the session's queue (message.queued until its
// message.dequeued).
export interface QueuedMessage {
  messageId: string;
  text: string;
  origin: MessageOrigin;
}

export interface FilesItem {
  type: "files";
  key: string;
  repo: string;
  files: FileChange[];
}

export interface ResumedItem {
  type: "resumed";
  key: string;
  ts: string;
}

export interface NoticeItem {
  type: "notice";
  key: string;
  code: string;
  level: NoticeLevel;
  params?: Record<string, string>;
}

export type TimelineItem =
  | UserItem
  | FoldItem
  | TextItem
  | TodoListItem
  | PermissionItem
  | QuestionItem
  | PlanItem
  | FilesItem
  | ResumedItem
  | NoticeItem;

// The agent thinks right now: the open turn's latest activity is a thinking
// estimate (Claude's system/thinking_tokens). tokens: its running estimate
// for the current thinking block, when the message carried one.
export interface Thinking {
  tokens?: number;
}

export interface Folded {
  items: TimelineItem[];
  thinking?: Thinking;
  // The latest session.status in the log.
  status?: SessionStatus;
  // A turn.started without its turn.ended.
  turnOpen: boolean;
  // The tool the open turn runs right now, for the working indicator.
  openTool?: ToolRow;
  provider?: Provider;
  // The queue, head first.
  queue: QueuedMessage[];
  // The question waiting for an answer: unresolved and its turn still
  // running. A message typed in the composer answers it.
  pendingQuestion?: QuestionItem;
}

// open: a request of this turn that has no resolution yet. A request whose
// turn ended (an interrupt, a lost turn) can no longer be answered even
// without its resolved event.
export function stillOpen(
  item: { turn?: string; resolved?: unknown },
  ended: ReadonlySet<string>,
): boolean {
  if (item.resolved !== undefined) return false;
  return item.turn === undefined || !ended.has(item.turn);
}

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

// Claude's CLI bookkeeping the timeline does not show (it stays in the log):
// a queued command's lifecycle, a rate limit check that passed (a refusal or
// a warning is a notice), the interrupt marker. Every other provider message
// keeps its generic row: nothing unknown is hidden.
const HIDDEN_PASSTHROUGH = new Set(["command_lifecycle", "rate_limit_event"]);

export function hiddenPassthrough(
  provider: Provider,
  name: string,
  raw: unknown,
): boolean {
  if (provider !== "claude") return false;
  if (HIDDEN_PASSTHROUGH.has(name)) return true;
  return name === "user" && interruptMarker(raw);
}

// THINKING_TOKENS is Claude's live thinking estimate: one indicator for the
// running turn, not a row per message.
export const THINKING_TOKENS = "system/thinking_tokens";

// thinkingTokens is the message's running estimate, when it has a sane one.
function thinkingTokens(raw: unknown): number | undefined {
  const n =
    raw !== null && typeof raw === "object"
      ? (raw as { estimated_tokens?: unknown }).estimated_tokens
      : undefined;
  return typeof n === "number" && Number.isFinite(n) && n >= 0
    ? Math.round(n)
    : undefined;
}

// Claude's bookends of a subagent or background task. The sidecar passes them
// through with parentTool set to the call that started the task; the fold puts
// them on that call's row instead of rows of their own.
export const TASK_STARTED = "system/task_started";
export const TASK_NOTIFICATION = "system/task_notification";

const TASK_STATUSES = new Set<string>(["completed", "failed", "stopped"]);

interface TaskMessage {
  taskId: string;
  toolUseId?: string;
  description?: string;
  background: boolean;
  status?: TaskStatus;
  summary?: string;
  // Housekeeping the SDK asks hosts to keep out of the transcript.
  skip: boolean;
}

const str = (v: unknown): string | undefined =>
  typeof v === "string" && v !== "" ? v : undefined;

// taskMessage reads a task bookend, or nothing when it does not have the shape
// the SDK documents: such a message keeps its generic row.
function taskMessage(name: string, raw: unknown): TaskMessage | undefined {
  if (raw === null || typeof raw !== "object") return undefined;
  const m = raw as Record<string, unknown>;
  const taskId = str(m.task_id);
  if (taskId === undefined) return undefined;
  const out: TaskMessage = {
    taskId,
    toolUseId: str(m.tool_use_id),
    description: str(m.description),
    background: m.is_backgrounded === true,
    skip: m.skip_transcript === true,
  };
  if (name === TASK_NOTIFICATION) {
    if (typeof m.status !== "string" || !TASK_STATUSES.has(m.status)) {
      return undefined;
    }
    out.status = m.status as TaskStatus;
    out.summary = str(m.summary);
  }
  return out;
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

// foldEvents turns a session's stream into timeline items. Pure: the same
// state gives the same items, with keys stable across calls (turn, toolId,
// requestId, blockId or seq), so React keeps each row's local state.
export function foldEvents(state: StreamState): Folded {
  const items: TimelineItem[] = [];
  // Each turn's groups in order, and its clock: turn.started, turn.ended.
  const groups = new Map<string, FoldItem[]>();
  const turns = new Map<
    string,
    {
      running: boolean;
      startedAt?: string;
      durationMs?: number;
      outcome?: TurnOutcome;
    }
  >();
  // Groups an assistant text of their turn followed: closed, the turn's next
  // row opens a new group below that text.
  const closed = new Set<FoldItem>();
  const tools = new Map<string, ToolRow>();
  const toolFold = new Map<ToolRow, FoldItem>();
  // Rows of tasks no tool row carries, and every task's description.
  const taskRows = new Map<string, TaskRow>();
  const taskDescriptions = new Map<string, string>();
  const toolOrder: ToolRow[] = [];
  const perms = new Map<string, PermissionItem>();
  const todos = new Map<string, TodoListItem>();
  const texts = new Map<string, TextItem>();
  const gates: GateRow[] = [];
  const questions = new Map<string, QuestionItem>();
  const plans = new Map<string, PlanItem>();
  const ended = new Set<string>();
  // The queue by message id, in insertion order; the head is moved to the
  // front by rebuilding.
  let queue: QueuedMessage[] = [];
  const out: Folded = { items, turnOpen: false, queue };

  // openFold is the group the event's next row goes into, if there is one
  // yet: its turn's latest group unless a text of the turn followed it.
  const openFold = (e: TypedEvent): FoldItem | undefined => {
    if (e.turn !== undefined) {
      const gs = groups.get(e.turn);
      const f = gs?.[gs.length - 1];
      return f && !closed.has(f) ? f : undefined;
    }
    const last = items[items.length - 1];
    return last?.type === "fold" && last.key.startsWith("fold:")
      ? last
      : undefined;
  };

  // foldFor finds or opens the group for the event's row, where the row
  // sits: a turn's first group is created by its first row, the next one
  // after each text of the turn. Events outside a turn share a group with
  // the turnless rows right before them.
  const foldFor = (e: TypedEvent): FoldItem => {
    const open = openFold(e);
    if (open) return open;
    const f: FoldItem = {
      type: "fold",
      key: `fold:${e.seq ?? items.length}`,
      running: false,
      latest: true,
      rows: [],
    };
    if (e.turn !== undefined) {
      const gs = groups.get(e.turn) ?? [];
      f.key =
        gs.length === 0 ? `turn:${e.turn}` : `turn:${e.turn}:${gs.length + 1}`;
      gs.push(f);
      groups.set(e.turn, gs);
    }
    items.push(f);
    return f;
  };

  // taskRow is the quiet row of a task no tool row in the open group
  // carries: one per task and group, updated by its later bookends.
  const taskRow = (
    e: TypedEvent,
    m: TaskMessage,
    description?: string,
  ): TaskRow => {
    const f = foldFor(e);
    const prev = taskRows.get(m.taskId);
    if (prev && f.rows.includes(prev)) return prev;
    const row: TaskRow = {
      type: "task",
      key: `task:${m.taskId}:${e.seq ?? f.rows.length}`,
      description: description ?? taskDescriptions.get(m.taskId),
      background: m.background,
      nested: false,
    };
    f.rows.push(row);
    taskRows.set(m.taskId, row);
    return row;
  };

  // openGate is the latest gate row of repo that has not finished.
  const openGate = (repo?: string): GateRow | undefined => {
    for (let i = gates.length - 1; i >= 0; i--) {
      const g = gates[i];
      if (g.repo === repo && g.state !== "finished") return g;
    }
    return undefined;
  };
  const addGate = (e: TypedEvent, repo?: string): GateRow => {
    const g: GateRow = {
      type: "gate",
      key: `gate:${e.seq}`,
      repo,
      state: "queued",
    };
    gates.push(g);
    foldFor(e).rows.push(g);
    return g;
  };

  // foldTask puts a task bookend on the row of the call that started the
  // task, when that row is in the group rows go into now; else on a quiet
  // task row there (a late end would be invisible in a folded group above).
  const foldTask = (e: TypedEvent, name: string, m: TaskMessage) => {
    const id = e.parentTool ?? m.toolUseId;
    const tool = id !== undefined ? tools.get(id) : undefined;
    if (m.description !== undefined) {
      taskDescriptions.set(m.taskId, m.description);
    }
    if (name === TASK_STARTED) {
      if (tool) {
        tool.task = { ...tool.task, background: m.background };
        return;
      }
      taskRow(e, m, m.description);
      return;
    }
    if (tool) {
      tool.task = {
        background: tool.task?.background ?? false,
        status: m.status,
        summary: m.summary,
      };
      const f = toolFold.get(tool);
      if (f !== undefined && f === openFold(e)) return;
    }
    const row = taskRow(
      e,
      { ...m, background: m.background || tool?.task?.background === true },
      tool ? (tool.description ?? taskDescriptions.get(m.taskId)) : undefined,
    );
    row.status = m.status;
    row.summary = m.summary;
  };

  // The latest thinking estimate, until the agent does something else.
  let thinking: { turn?: string; tokens?: number } | undefined;

  for (const e of state.events) {
    if (thinking && ACTIVITY_KINDS.has(e.kind)) thinking = undefined;
    switch (e.kind) {
      case "session.started":
        out.provider = e.data.provider;
        break;
      case "session.status":
        out.status = e.data.status;
        break;
      case "message.queued": {
        // The queue holds each id once, where its last message.queued put
        // it: at the head with front, else at the tail.
        const m: QueuedMessage = {
          messageId: e.data.messageId,
          text: e.data.text,
          origin: e.data.origin,
        };
        const rest = queue.filter((q) => q.messageId !== m.messageId);
        queue = e.data.front ? [m, ...rest] : [...rest, m];
        break;
      }
      case "message.dequeued":
        queue = queue.filter((q) => q.messageId !== e.data.messageId);
        break;
      case "message.user":
        // Delivered: no longer waiting, whatever the dequeue said.
        queue = queue.filter((q) => q.messageId !== e.data.messageId);
        items.push({
          type: "user",
          key: `msg:${e.data.messageId}:${e.seq}`,
          text: e.data.text,
          ts: e.ts,
          origin: e.data.origin,
        });
        break;
      case "turn.started": {
        if (e.turn !== undefined) {
          turns.set(e.turn, {
            ...turns.get(e.turn),
            running: true,
            startedAt: e.ts,
          });
        }
        out.turnOpen = true;
        break;
      }
      case "turn.ended": {
        // A turn without a row still shows how long it took: its group,
        // empty, opens here.
        if (e.turn === undefined || !groups.has(e.turn)) foldFor(e);
        if (e.turn !== undefined) {
          turns.set(e.turn, {
            ...turns.get(e.turn),
            running: false,
            durationMs: e.data.durationMs,
            outcome: e.data.outcome,
          });
          ended.add(e.turn);
        }
        out.turnOpen = false;
        break;
      }
      case "assistant.text": {
        const prev = texts.get(e.data.blockId);
        if (prev) {
          prev.text = e.data.text;
          break;
        }
        const t: TextItem = {
          type: "text",
          key: `text:${e.data.blockId}`,
          text: e.data.text,
          live: false,
        };
        texts.set(e.data.blockId, t);
        items.push(t);
        // The agent's own text closes its turn's group; a subagent's text
        // stays inside the activity it belongs to.
        if (e.parentTool === undefined) {
          const open = e.turn !== undefined ? openFold(e) : undefined;
          if (open) closed.add(open);
        }
        break;
      }
      case "tool.started": {
        if (tools.has(e.data.toolId)) break;
        const d = e.data;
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
          input: d.input,
          inputTruncated: d.inputTruncated,
          nested: e.parentTool !== undefined,
        };
        const f = foldFor(e);
        f.rows.push(row);
        tools.set(d.toolId, row);
        toolFold.set(row, f);
        toolOrder.push(row);
        break;
      }
      case "tool.finished": {
        const row = tools.get(e.data.toolId);
        if (row) {
          row.finished = {
            status: e.data.status,
            result: e.data.result,
            durationMs: e.data.durationMs,
            output: e.data.output,
            outputTruncated: e.data.outputTruncated,
            rawResult: e.data.rawResult,
            rawResultTruncated: e.data.rawResultTruncated,
          };
        }
        break;
      }
      case "provider.passthrough": {
        const d = e.data;
        if (
          d.provider === "claude" &&
          d.name === THINKING_TOKENS &&
          d.rawTruncated !== true
        ) {
          thinking = { turn: e.turn, tokens: thinkingTokens(d.raw) };
          break;
        }
        // Checked before foldFor: a hidden message makes no empty fold.
        if (hiddenPassthrough(d.provider, d.name, d.raw)) break;
        if (
          d.provider === "claude" &&
          (d.name === TASK_STARTED || d.name === TASK_NOTIFICATION) &&
          d.rawTruncated !== true
        ) {
          const m = taskMessage(d.name, d.raw);
          if (m !== undefined) {
            if (m.skip) break;
            foldTask(e, d.name, m);
            break;
          }
        }
        thinking = undefined;
        const f = foldFor(e);
        f.rows.push({
          type: "raw",
          key: `raw:${e.seq ?? `${f.key}:${f.rows.length}`}`,
          provider: e.data.provider,
          name: e.data.name,
          raw: e.data.raw,
          rawTruncated: e.data.rawTruncated === true,
          nested: e.parentTool !== undefined,
        });
        break;
      }
      case "permission.requested": {
        if (perms.has(e.data.requestId)) break;
        const p: PermissionItem = {
          type: "permission",
          key: `perm:${e.data.requestId}`,
          request: e.data,
        };
        perms.set(e.data.requestId, p);
        items.push(p);
        break;
      }
      case "permission.resolved": {
        const p = perms.get(e.data.requestId);
        if (p) {
          p.decision = e.data.decision;
          if (e.data.remembered === true) p.remembered = true;
        }
        break;
      }
      case "question.asked": {
        if (questions.has(e.data.requestId)) break;
        const q: QuestionItem = {
          type: "question",
          key: `question:${e.data.requestId}`,
          request: e.data,
          turn: e.turn,
          open: true,
        };
        questions.set(e.data.requestId, q);
        items.push(q);
        break;
      }
      case "question.resolved": {
        const q = questions.get(e.data.requestId);
        if (q) q.resolved = e.data;
        break;
      }
      case "plan.proposed": {
        if (plans.has(e.data.requestId)) break;
        const p: PlanItem = {
          type: "plan",
          key: `plan:${e.data.requestId}`,
          request: e.data,
          turn: e.turn,
          open: true,
        };
        plans.set(e.data.requestId, p);
        items.push(p);
        break;
      }
      case "plan.resolved": {
        const p = plans.get(e.data.requestId);
        if (p) p.resolved = e.data;
        break;
      }
      case "todo.updated": {
        const k = e.turn ?? "";
        const prev = todos.get(k);
        if (prev) {
          prev.items = e.data.items;
          break;
        }
        const t: TodoListItem = {
          type: "todo",
          key: `todo:${e.turn ?? e.seq}`,
          items: e.data.items,
        };
        todos.set(k, t);
        items.push(t);
        break;
      }
      case "files.changed":
        items.push({
          type: "files",
          key: `files:${e.seq}`,
          repo: e.data.repo,
          files: e.data.files,
        });
        break;
      case "session.resumed":
        items.push({ type: "resumed", key: `resumed:${e.seq}`, ts: e.ts });
        break;
      case "notice":
        // provider_session is the host's marker that the provider has the
        // session (docs/architecture.md, "Claude sidecar"), nothing to read.
        if (e.data.code === "provider_session") break;
        items.push({
          type: "notice",
          key: `notice:${e.seq}`,
          code: e.data.code,
          level: e.data.level,
          params: e.data.params,
        });
        break;
      case "gate.queued": {
        const g = openGate(e.data.repo) ?? addGate(e, e.data.repo);
        g.state = "queued";
        g.position = e.data.position;
        g.aheadRepo = e.data.aheadRepo;
        break;
      }
      case "gate.started": {
        const g = openGate(e.data.repo) ?? addGate(e, e.data.repo);
        g.state = "started";
        break;
      }
      case "gate.finished": {
        const g = openGate(e.data.repo) ?? addGate(e, e.data.repo);
        g.state = "finished";
        g.exitCode = e.data.exitCode;
        g.durationMs = e.data.durationMs;
        break;
      }
      default:
        // No row: settings, worktrees, thinking, started sessions, pull
        // requests (later areas).
        break;
    }
  }

  out.queue = queue;
  for (const q of questions.values()) {
    q.open = stillOpen(q, ended);
    if (q.open) out.pendingQuestion = q;
  }
  for (const p of plans.values()) p.open = stillOpen(p, ended);

  for (const b of state.live) {
    if (texts.has(b.blockId)) continue;
    items.push({
      type: "text",
      key: `text:${b.blockId}`,
      text: b.text,
      live: true,
    });
  }

  // Every group of a turn runs with it; the latest carries its clock.
  for (const [turn, gs] of groups) {
    const info = turns.get(turn);
    gs.forEach((f, i) => {
      f.running = info?.running === true;
      f.latest = i === gs.length - 1;
      if (f.latest && info) {
        f.startedAt = info.startedAt;
        f.durationMs = info.durationMs;
        f.outcome = info.outcome;
      }
    });
  }

  // Only for the running turn, and not while its answer streams already.
  if (
    thinking?.turn !== undefined &&
    turns.get(thinking.turn)?.running === true &&
    state.live.length === 0
  ) {
    out.thinking =
      thinking.tokens === undefined ? {} : { tokens: thinking.tokens };
  }

  for (let i = toolOrder.length - 1; i >= 0; i--) {
    const row = toolOrder[i];
    if (toolFold.get(row)?.running === true && !row.finished) {
      out.openTool = row;
      break;
    }
  }
  return out;
}
