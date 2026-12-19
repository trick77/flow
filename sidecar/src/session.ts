// Session drives one Claude Code session through the SDK in streaming-input
// mode and relays between it and the host: commands in, drafts out. It
// decides nothing itself; the permission callback waits for the owner's
// reply without a timeout of its own.

import { createHash, randomUUID } from "node:crypto";

import type {
  CanUseTool,
  PermissionResult,
  Query,
  SDKMessage,
  SDKUserMessage,
  Options,
} from "@anthropic-ai/claude-agent-sdk";

import { Admission } from "./admit.js";
import { BashCwds } from "./cwds.js";
import { loadImages, type ImageBlock } from "./attachments.js";
import type {
  Attachment,
  Effort,
  EventDraft,
  McpServerState,
  PermissionMode,
  PermissionResolved,
  PlanResolved,
  QuestionResolved,
  MessageOrigin,
  TurnEnded,
  TurnStarted,
  TurnTrigger,
  TypedCommand,
  WhenBusy,
} from "./contract/events.gen.js";
import {
  buildOptions,
  chatPermission,
  type StartAgent,
  type StartSpec,
} from "./options.js";
import {
  mcpStates,
  sameStates,
  withLastDetails,
  type ReportedServer,
} from "./mcpstatus.js";
import { toSDKMode, fromSDKMode } from "./modes.js";
import {
  answeredAll,
  BAD_SECRET_REQUEST,
  badSecretRequest,
  LATE_DECLINED,
  permissionResult,
  planResult,
  questionResult,
  requestDraft,
  requestKind,
  type RequestKind,
  type ToolRequest,
} from "./requests.js";
import { Schedules } from "./schedules.js";
import { obj, str } from "./util.js";
import {
  answeredMessages,
  messageName,
  notice,
  passthrough,
  Translator,
  type Turn,
} from "./translate.js";

export type QueryFn = (params: {
  prompt: AsyncIterable<SDKUserMessage>;
  options: Options;
}) => Query;

export interface SessionDeps {
  query: QueryFn;
  // emit resolves false when the draft could not be written (too large).
  emit: (d: EventDraft) => Promise<boolean>;
  log: (msg: string) => void;
  // record gets every raw SDK message and callback (recorder mode).
  record?: (entry: Record<string, unknown>) => void;
  env: Record<string, string | undefined>;
  stderr: (data: string) => void;
  now?: () => number;
  // interruptGraceMs: how long a turn may take to end after interrupt()
  // before the sidecar ends it itself and closes the query.
  interruptGraceMs?: number;
  // setTimer runs fn after ms and returns its cancel; setTimeout by default
  // (tests fire it by hand).
  setTimer?: (fn: () => void, ms: number) => () => void;
}

// EXPIRY_CHECK_MS: the longest wait of the schedule expiry timer; it looks
// again then (setTimeout cannot wait the 30 days a cron lives).
const EXPIRY_CHECK_MS = 60 * 60 * 1000;

// MAX_ANSWERED bounds the requests remembered as answered (markAnswered).
export const MAX_ANSWERED = 256;

// ROW_WAIT_MS: how long a request waits for its tool row.
const ROW_WAIT_MS = 1000;

// HELD_WAIT_MS: how long a steered message stays held with no turn open and
// no word of Claude Code's about it. HELD_CLOSE_MS: how long a shutdown waits
// for the word about the last ones before it closes the query.
const HELD_WAIT_MS = 30_000;
const HELD_CLOSE_MS = 1000;

function setTimer(fn: () => void, ms: number): () => void {
  const t = setTimeout(fn, ms);
  return () => clearTimeout(t);
}

// Channel is the SDK's prompt stream: user messages pushed as turns start.
class Channel<T> implements AsyncIterable<T> {
  private items: T[] = [];
  private waiters: ((r: IteratorResult<T>) => void)[] = [];
  private closed = false;

  push(v: T): void {
    if (this.closed) return;
    const w = this.waiters.shift();
    if (w) w({ value: v, done: false });
    else this.items.push(v);
  }

  close(): void {
    this.closed = true;
    for (const w of this.waiters.splice(0)) w({ value: undefined, done: true });
  }

  [Symbol.asyncIterator](): AsyncIterator<T> {
    return {
      next: () => {
        const v = this.items.shift();
        if (v !== undefined) return Promise.resolve({ value: v, done: false });
        if (this.closed)
          return Promise.resolve({ value: undefined, done: true });
        return new Promise((resolve) => this.waiters.push(resolve));
      },
      return: () => {
        this.close();
        return Promise.resolve({ value: undefined, done: true });
      },
    };
  }
}

interface RunningTurn extends Turn {
  cmd: string;
  startedAt: number;
  // own is the uuid of the message that began the turn (none for a provider's
  // turn); begun: Claude Code works on it. A turn stopped before that gets no
  // result.
  own?: string;
  begun: boolean;
  // queued: Claude Code said (command_lifecycle) it holds own; until own
  // began, a result unstamped for it answers something else (unstarted).
  queued?: boolean;
  // restop: stopped before own began, and Claude Code would not drop it; it
  // is interrupted again when it starts.
  restop?: boolean;
}

// OWNER_ORIGINS: the messages that are the owner's own word.
const OWNER_ORIGINS: ReadonlySet<MessageOrigin> = new Set<MessageOrigin>([
  "user",
  "plan_reply",
  "question_reply",
]);

// Held is a steered message the agent has not read yet.
interface Held {
  // uuid is new for every push: Claude Code ignores a message whose uuid it
  // has cancelled, and one taken back is sent again.
  uuid: string;
  messageId: string;
  cmd: string;
  // mockSeen: the owner wrote it (not another session), after that many
  // writes of the mock.
  mockSeen?: number;
  // pushed: it left for Claude Code; before that it waits for the messages
  // ahead of it whose attachments are read.
  pushed: boolean;
  // queued: Claude Code said it has it, and starts a turn for it when the
  // running one ends without reading it.
  queued: boolean;
  // taking: the request to cancel it that waits for its answer.
  taking?: Promise<void>;
}

// QueueControl is what the Query object can do that its types leave out.
interface QueueControl {
  // cancelAsyncMessage resolves false for a message it cannot cancel (any
  // more): read, being read, or not queued yet.
  cancelAsyncMessage(uuid: string): Promise<boolean>;
}

function queueControl(q: Query): QueueControl {
  return q as unknown as QueueControl;
}

// BackgroundTask is one entry of background_tasks_changed: the run, so a
// synthetic end matches the run the UI shows, and ambient (not activity:
// watchers, housekeeping), which no stop ends.
interface BackgroundTask {
  id: string;
  runId?: string;
  ambient: boolean;
}

interface Pending {
  req: ToolRequest;
  kind: RequestKind;
  // shown: its draft is out, so the owner can answer it.
  shown: boolean;
  // main: the main thread's request, not a subagent's.
  main: boolean;
  // mockWrites: the mock's writes when it was asked; an answer to it is none
  // to a mock written since.
  mockWrites: number;
  resolve: (r: PermissionResult) => void;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// messageUUID is the uuid the SDK user message carries (and its result
// echoes): the message id when it is a UUID, else one derived from the
// command id, so it never depends on this process.
export function messageUUID(messageId: string, cmd: string): string {
  if (UUID.test(messageId)) return messageId.toLowerCase();
  const h = createHash("sha256").update(`flow-message:${cmd}`).digest("hex");
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-5${h.slice(13, 16)}-${((parseInt(h[16], 16) & 3) | 8).toString(16)}${h.slice(17, 20)}-${h.slice(20, 32)}`;
}

// WAKEUP_SOURCES maps command_lifecycle's wakeup_source to the trigger of
// the turn it begins: loop_wakeup is a ScheduleWakeup's, schedule_wakeup a
// session cron's (CronCreate, /loop).
const WAKEUP_SOURCES: Record<string, TurnTrigger> = {
  loop_wakeup: "wakeup",
  schedule_wakeup: "cron",
};

// Trigger is what fired the next turn Claude Code begins by itself.
interface Trigger {
  command: unknown;
  trigger: TurnTrigger;
  scheduledFor?: string;
}

const END_SESSION = "mcp__flow__end_session";

// LEAD_ONLY is the flow tools a subagent of any type, Claude Code's own too,
// never calls, each with the reason it reads when refused.
const LEAD_ONLY: ReadonlyMap<string, string> = new Map([
  [END_SESSION, "Only the lead ends sessions."],
  ["mcp__flow__deploy", "Only the lead deploys."],
]);

// PLAN_FROM_SUBAGENT is the reason a subagent of a session with a role reads
// when its ExitPlanMode is refused.
const PLAN_FROM_SUBAGENT =
  "Only the lead proposes a plan. Return yours as your answer.";

// isLeadCall: a flow tool call an orchestrator makes to run its started
// sessions: start a plan review session, wait, look at one, end one. The role
// value is one of create_session's (backend/internal/mcp).
function isLeadCall(toolName: string, input: Record<string, unknown>): boolean {
  if (toolName === "mcp__flow__wait_for_sessions") return true;
  if (toolName === "mcp__flow__get_status") return true;
  if (toolName === END_SESSION) return true;
  return (
    toolName === "mcp__flow__create_session" && input.role === "plan-reviewer"
  );
}

const SEND_MESSAGE = "mcp__flow__send_message";

// reviewCreates: the main thread's create_session calls with role
// plan-reviewer in m, by tool use id. Main thread only: a subagent's call is
// one the session itself never made.
function reviewCreates(m: SDKMessage): string[] {
  if (m.type !== "assistant" || m.parent_tool_use_id !== null) return [];
  const content = obj(m.message)?.content;
  if (!Array.isArray(content)) return [];
  const ids: string[] = [];
  for (const v of content as unknown[]) {
    const b = obj(v);
    if (b?.type !== "tool_use" || b.name !== "mcp__flow__create_session")
      continue;
    const id = str(b.id);
    if (id !== undefined && obj(b.input)?.role === "plan-reviewer")
      ids.push(id);
  }
  return ids;
}

// STILL_OPEN and STILL_OPEN_MANY are Flow's refusals of a spec session's
// further plan-reviewer create while its review round is open, as the tool
// server prints them (backend/internal/sessions/children.go, childCreate;
// "code: detail"): they name the open review sessions, one or several
// separated by ", ".
const STILL_OPEN =
  /\btoo_many_sessions: your review session (\S+) is still open: send_message to it with what changed, then wait_for_sessions/;
const STILL_OPEN_MANY =
  /\btoo_many_sessions: your review sessions (\S+(?:, \S+)+) are still open: send_message to each with what changed, then wait_for_sessions with all of them/;

// SESSION_LINE is a session line backend/internal/mcp writes (infoLine):
// the id, then the quoted title.
const SESSION_LINE = /^(\S+) "/;

// createResult is the result m carries for the create_session call callId:
// undefined when it carries none, else the review sessions it names: those
// it started, the first word of each leading session line, or, for an
// error, the open ones STILL_OPEN or STILL_OPEN_MANY name; empty for any
// other error or a text of another shape.
function createResult(m: SDKMessage, callId: string): string[] | undefined {
  if (m.type !== "user" || m.parent_tool_use_id !== null) return undefined;
  const content = obj(m.message)?.content;
  if (!Array.isArray(content)) return undefined;
  for (const v of content as unknown[]) {
    const b = obj(v);
    if (b?.type !== "tool_result" || b.tool_use_id !== callId) continue;
    let text = str(b.content);
    if (Array.isArray(b.content)) {
      const first = obj(b.content[0]);
      if (first?.type === "text") text = str(first.text);
    }
    if (b.is_error === true) {
      const one = STILL_OPEN.exec(text ?? "")?.[1];
      if (one !== undefined) return [one];
      return STILL_OPEN_MANY.exec(text ?? "")?.[1].split(", ") ?? [];
    }
    return startedSessions(text ?? "");
  }
  return undefined;
}

// startedSessions: the ids of the session lines a successful create's text
// starts with; for a text that starts with none, its first word.
function startedSessions(text: string): string[] {
  const ids: string[] = [];
  for (const line of text.trimStart().split("\n")) {
    const id = SESSION_LINE.exec(line)?.[1];
    if (id === undefined) break;
    ids.push(id);
  }
  if (ids.length > 0) return ids;
  const first = text.trimStart().split(/\s/, 1)[0];
  return first ? [first] : [];
}

// REPORT_RUN is offered only to a session a schedule started
// (backend/internal/mcp).
const REPORT_RUN = "mcp__flow__report_run";

const INTERRUPTED = "Interrupted by the user.";
const CANCELLED = "The request was cancelled.";
const TOO_LARGE = "The request was too large to show to the user.";
// ATTACHMENT_FAILED: the errorCode of a turn whose message's attachments
// could not be read.
const ATTACHMENT_FAILED = "attachment_failed";

// ContextAskReason is what made the session ask for the context limit: a
// query's init, a compaction or a model change.
type ContextAskReason = "init" | "compact" | "model";

// Change is one settings.set value of a setting on its way to the SDK. before
// is the value to put back if the SDK refuses it; next is a later change of
// the same setting, which a refusal then leaves standing.
interface Change<T> {
  before: T;
  next?: Change<T>;
}

// follow records a change of a setting whose value is before now, after last.
function follow<T>(last: Change<T> | undefined, before: T): Change<T> {
  const c: Change<T> = { before };
  if (last !== undefined) last.next = c;
  return c;
}

export class Session {
  private readonly deps: SessionDeps;
  private readonly spec: StartSpec;
  private readonly translator: Translator;
  private readonly now: () => number;
  private mode: PermissionMode;
  private modeCap: PermissionMode | undefined;
  private model: string | undefined;
  // effort: default (Claude Code's own) when the start named none.
  private effort: Effort;
  private resumeNext: boolean;
  private q: Query | undefined;
  // modeDrift: the query that reported an SDK mode Flow has no mode for
  // (default, acceptEdits, bypassPermissions, dontAsk), and how far Flow went about it: putting Flow's mode
  // back (reasserting), told the owner after the SDK answered that with such
  // a mode again (reported). Cleared when the SDK reports or answers a mode
  // Flow has.
  private modeDrift:
    { q: Query; state: "reasserting" | "reported" } | undefined;
  // admission: the query's load admission tickets (admit.ts), with an
  // admitSocket.
  private admission: Admission | undefined;
  // cwds: where each Bash call runs, from its hook to its tool.finished.
  private readonly cwds = new BashCwds();
  // contextLimit: where the conversation compacts (or the model's window),
  // as Claude Code last answered; a new query keeps it until its own answer.
  private contextLimit: number | undefined;
  // contextAsks numbers the getContextUsage asks. contextAnswered is the
  // latest ask whose answer was taken: an earlier one that answers later is
  // stale. contextModelAsk is the ask after the latest model change: those
  // before it asked about the old model.
  private contextAsks = 0;
  private contextAnswered = 0;
  private contextModelAsk = 0;
  // contextFailed: the query whose ask failed and was logged; its further
  // failures are not (init comes with every turn).
  private contextFailed: Query | undefined;
  // mcp: the MCP report state of the running query. A new query starts with
  // nothing sent, so a fresh agent start reports again. asks numbers the
  // mcpServerStatus() asks, answered is the latest one taken: an earlier ask
  // answering later is stale.
  private mcp:
    | {
        q: Query;
        last: McpServerState[];
        asks: number;
        answered: number;
        initSeen: boolean;
      }
    | undefined;
  private input: Channel<SDKUserMessage> | undefined;
  private pump: Promise<void> | undefined;
  private turn: RunningTurn | undefined;
  // held: the steered messages not read yet, by uuid. Each leaves with one
  // draft that says where it went (read, giveBack). heldCancel stops the
  // timer of watchHeld, heldWaiters wait until none is held.
  private readonly held = new Map<string, Held>();
  private heldCancel: (() => void) | undefined;
  private heldWaiters: (() => void)[] = [];
  // lifecycles: Claude Code sends command_lifecycle frames.
  private lifecycles = false;
  // background: the background tasks Claude Code runs right now, as its last
  // background_tasks_changed listed them.
  private background: BackgroundTask[] = [];
  // taskStarts: what a task's system/task_started said that the list does
  // not: the call that started it (the UI shows the task on that call's row)
  // and whether it is ambient. Dropped with the task's end.
  private readonly taskStarts = new Map<
    string,
    { toolUseId?: string; ambient: boolean }
  >();
  // endedTasks: tasks whose own task_notification came while the list still
  // holds them (it lags the end): they get no second end when the query
  // goes. An id leaves with the task's last list entry.
  private readonly endedTasks = new Set<string>();
  private active: Pending | undefined;
  private readonly queue: Pending[] = [];
  private readonly answered = new Set<string>();
  private idleWaiters: (() => void)[] = [];
  // Tool rows out in the running turn, and the request held for its row.
  private readonly startedTools = new Set<string>();
  private holding: Pending | undefined;
  private holdTimer: ReturnType<typeof setTimeout> | undefined;
  private interruptTimer: ReturnType<typeof setTimeout> | undefined;
  // stopping: the session is ending now.
  private stopping = false;
  private closing: Promise<void> | undefined;
  // settingsChain passes settings.set changes (and a mode re-assert) to
  // settingsQuery one after another, so the SDK ends in the mode asked last;
  // each step catches its own errors, so a failed one never stops
  // the next. A new query starts a new chain: one left waiting on a gone
  // query holds nothing up.
  private settingsChain: Promise<void> = Promise.resolve();
  private settingsQuery: Query | undefined;
  // mockWriting: the mock-writer runs (their Agent call's tool_use_id) the
  // SDK left plan for, acceptEdits (mockWriterStart); mockOpened resolves once
  // that mode is set.
  private mockWriting = new Set<string>();
  private mockOpened: Promise<void> = Promise.resolve();
  // mockWrites counts the mock files' writes, mockSeen those before the
  // owner's last message or answer arrived: more writes than that, and the owner has
  // not answered the mock (mockDialogHook). Kept across turns: a report of
  // another session or Claude Code itself may start the next one.
  private mockWrites = 0;
  private mockSeen = 0;
  // deliveryChain passes user messages waiting for their attachments' files
  // to the prompt stream in order; deliveries counts those still on it.
  private deliveryChain: Promise<void> = Promise.resolve();
  private deliveries = 0;
  // The latest change of each setting still on the chain.
  private modeChange: Change<PermissionMode> | undefined;
  private modelChange: Change<string | undefined> | undefined;
  private effortChange: Change<Effort> | undefined;
  // The start check of the subagents, per query: agentsChecked once a
  // comparison completed, agentsChecking while one runs. lostAgents are the
  // defined subagents it found missing (the hook reads them);
  // agentsReported the sets of missing names a notice already went out for,
  // across queries.
  private agentsChecked = false;
  private agentsChecking = false;
  private lostAgents: ReadonlySet<string> = new Set();
  private readonly agentsReported = new Set<string>();
  // schedules: what the session has scheduled, as the last Stop hook and the
  // tool results since tell.
  private readonly schedules: Schedules;
  // A spec session's review sessions: reviewCalls its open plan-reviewer
  // creates, reviewSessions the ones the last successful create started (one
  // per reviewer model) or the last refused one named. Kept by this process
  // alone: a restarted sidecar knows none until such a create, so its
  // send_message asks the owner again.
  private readonly reviewCalls = new Set<string>();
  private reviewSessions = new Set<string>();
  // trigger: the schedule command_lifecycle said fired a command, until the
  // turn Claude Code begins for it takes it or the command completes.
  private trigger: Trigger | undefined;
  // progressCancel: the timer that lets a held task_progress out once its
  // interval is over.
  private progressCancel: (() => void) | undefined;
  // expiryCancel: the timer for the next schedule to expire.
  private expiryCancel: (() => void) | undefined;

  constructor(spec: StartSpec, deps: SessionDeps) {
    this.spec = spec;
    this.deps = deps;
    this.now = deps.now ?? Date.now;
    this.schedules = new Schedules(this.now);
    this.mode = spec.mode;
    this.modeCap = spec.modeCap;
    this.model = spec.model;
    this.effort = spec.effort ?? "default";
    this.resumeNext = spec.resume;
    // A fork's first start continues a conversation, and the SDK its totals
    // (sdk.d.ts, total_cost_usd: "a resumed or forked session continues from
    // the total its transcript saved"): the spec session's are its baseline.
    const continues = spec.resume || spec.forkOf !== undefined;
    this.translator = new Translator({
      cwd: spec.cwd,
      ...(spec.claudeAuth !== undefined && { claudeAuth: spec.claudeAuth }),
      modeCap: () => this.modeCap,
      resumed: continues,
      mode: () => this.mode,
      contextLimit: () => this.contextLimit,
      bashCwd: (id) => this.cwds.take(id),
      ...(continues
        ? spec.priorCostUsd !== undefined && { priorCostUsd: spec.priorCostUsd }
        : { priorCostUsd: 0 }),
      ...(spec.priorModelUsage !== undefined && {
        priorModelUsage: spec.priorModelUsage,
      }),
      now: this.now,
    });
  }

  // handle applies one command of a sidecar kind; host.shutdown goes to
  // shutdown instead. It never blocks the reader: what takes time
  // (interrupt, mode changes) runs on its own.
  handle(c: TypedCommand): void {
    if (this.stopping) {
      void this.emit(
        notice("sidecar_shutting_down", "warning", { kind: c.kind }),
        c.id,
      );
      if (c.kind === "message.send" && c.data.whenBusy === "steer")
        this.handBack(c.data.messageId);
      return;
    }
    switch (c.kind) {
      case "message.send":
        this.send(
          c.id,
          c.data.messageId,
          c.data.text,
          c.data.attachments ?? [],
          c.data.whenBusy,
          // A late question declined comes as a message too, and is no answer.
          OWNER_ORIGINS.has(c.data.origin) &&
            !(
              c.data.origin === "question_reply" &&
              c.data.text === LATE_DECLINED
            ),
        );
        return;
      case "message.remove":
        for (const h of this.held.values()) {
          if (h.messageId === c.data.messageId) void this.takeBack(h);
        }
        return;
      case "turn.interrupt":
        if (c.data.taskId !== undefined) void this.stopTask(c.data.taskId);
        else void this.interrupt(c.data.background === true);
        return;
      case "permission.reply":
        this.settle(c.id, "permission", c.data.requestId, (req) => {
          const r = permissionResult(req, c.data);
          if (r.behavior === "deny") this.turn?.denied.add(req.toolUseID);
          return r;
        });
        return;
      case "question.reply":
        this.settle(c.id, "question", c.data.requestId, (req, asked) => {
          if (c.data.declined) this.turn?.denied.add(req.toolUseID);
          const r = questionResult(req, c.data);
          if (answeredAll(req, r))
            this.mockSeen = Math.max(this.mockSeen, asked.mockWrites);
          return r;
        });
        return;
      case "plan.reply":
        this.settle(c.id, "plan", c.data.requestId, (req) => {
          if (c.data.decision === "approved" && c.data.mode !== undefined) {
            this.mode = c.data.mode;
          }
          return planResult(req, c.data);
        });
        return;
      case "settings.set":
        if (c.data.modeCap !== undefined) this.modeCap = c.data.modeCap;
        this.settings(c.id, c.data.mode, c.data.model, c.data.effort);
        return;
      default:
        void this.emit(
          notice("sidecar_command_skipped", "warning", { kind: c.kind }),
          c.id,
        );
    }
  }

  private emit(d: EventDraft, cmd?: string): Promise<boolean> {
    if (cmd !== undefined) d.cmd = cmd;
    this.translator.emitted(d);
    return this.deps.emit(d);
  }

  private send(
    cmd: string,
    messageId: string,
    text: string,
    attachments: Attachment[],
    whenBusy: WhenBusy | undefined,
    owner: boolean,
  ): void {
    if (whenBusy === "steer") {
      // A repeated command: the message is on its way already.
      if ([...this.held.values()].some((h) => h.messageId === messageId))
        return;
      if (this.turn === undefined || this.turn.provider === true) {
        // The turn it was meant for ended while it was on its way. The host
        // knows of no turn it could start or join here: it goes back.
        this.handBack(messageId);
        return;
      }
      // One with images is not pushed into a turn: it waits as queued.
      if (attachments.length === 0)
        this.steer(this.turn, cmd, messageId, text, owner);
      else this.handBack(messageId);
      return;
    }
    const uuid = messageUUID(messageId, cmd);
    if (this.turn?.provider === true) {
      // The host started this message's turn before it read the announcement
      // of the turn Claude Code began itself, and dropped the announcement:
      // both sides now mean the same turn. Claude Code pulls the message into
      // it and stamps its one result with this uuid.
      if (owner) this.mockSeen = this.mockWrites;
      this.turn.uuids = new Set([uuid]);
      this.turn.cmd = cmd;
      this.turn.provider = false;
      // What Claude Code does until it reads the message is not for it.
      this.turn.own = uuid;
      this.turn.unread = uuid;
      this.turn.begun = false;
      // The owner's message did not ask for the stop the provider turn got:
      // its result ends the turn as it comes, and the grace that would close
      // the query is off.
      this.turn.interrupted = false;
      if (this.interruptTimer !== undefined) clearTimeout(this.interruptTimer);
      this.interruptTimer = undefined;
      this.deliver(this.turn, cmd, messageId, uuid, text, attachments, true);
      return;
    }
    if (this.turn !== undefined) {
      void this.emit(notice("sidecar_busy", "error", { messageId }), cmd);
      return;
    }
    if (owner) this.mockSeen = this.mockWrites;
    const turn = this.openTurn(uuid, cmd);
    // A steered message Claude Code has not read is ahead of this one.
    if (this.held.size > 0) turn.unread = uuid;
    this.deliver(turn, cmd, messageId, uuid, text, attachments, false);
  }

  // openTurn opens the turn of a user message.
  private openTurn(uuid: string, cmd: string): RunningTurn {
    const turn: RunningTurn = {
      uuids: new Set([uuid]),
      cmd,
      startedAt: this.now(),
      interrupted: false,
      denied: new Set(),
      own: uuid,
      begun: false,
    };
    this.turn = turn;
    // A schedule's command no turn took yet is not this turn's cause.
    this.trigger = undefined;
    return turn;
  }

  // steer hands a message into the open turn: Claude Code reads it after the
  // running step, or in a turn of its own when the turn is past its last one.
  // A turn that is being stopped, or whose query is gone, takes none.
  private steer(
    turn: RunningTurn,
    cmd: string,
    messageId: string,
    text: string,
    owner: boolean,
  ): void {
    const uuid = randomUUID();
    const h: Held = {
      uuid,
      messageId,
      cmd,
      ...(owner && { mockSeen: this.mockWrites }),
      pushed: false,
      queued: false,
    };
    this.held.set(uuid, h);
    const push = () => {
      if (this.held.get(uuid) !== h) return;
      if (turn.interrupted || this.input === undefined) {
        this.giveBack(h);
        return;
      }
      h.pushed = true;
      this.push(uuid, text, []);
    };
    if (this.deliveries === 0) {
      push();
      return;
    }
    this.deliveries++;
    this.deliveryChain = this.deliveryChain.then(() => {
      this.deliveries--;
      push();
    });
  }

  // giveBack tells the host a steered message went unread: it is the host's
  // again. Nothing when the message already left held.
  private giveBack(h: Held): void {
    if (this.held.get(h.uuid) !== h) return;
    this.dropHeld(h);
    this.handBack(h.messageId);
  }

  private handBack(messageId: string): void {
    void this.emit({ kind: "message.queued", data: { messageId } });
  }

  // dropHeld: the fate of a steered message is known. Its caller sends the
  // one draft that tells it.
  private dropHeld(h: Held): void {
    this.held.delete(h.uuid);
    if (this.held.size > 0) return;
    this.heldCancel?.();
    this.heldCancel = undefined;
    for (const w of this.heldWaiters.splice(0)) w();
  }

  // takeBack gives a steered message back once Claude Code dropped it. One it
  // cannot drop stays held: its frames say where it went, or watchHeld does.
  private takeBack(h: Held): Promise<void> {
    h.taking ??= this.cancelHeld(h).finally(() => {
      h.taking = undefined;
    });
    return h.taking;
  }

  private async cancelHeld(h: Held): Promise<void> {
    if (this.q === undefined || !h.pushed) {
      this.giveBack(h);
      return;
    }
    if (await this.cancel(this.q, h.uuid)) this.giveBack(h);
    else if (this.turn === undefined) this.watchHeld();
  }

  // cancel has Claude Code drop a message it has not read; false when it did
  // not.
  private async cancel(q: Query, uuid: string): Promise<boolean> {
    return (await this.tryCancel(q, uuid)) === true;
  }

  // tryCancel is cancel that tells a refusal (false: not in Claude Code's
  // queue, being read or not there yet) from a failure (undefined).
  private async tryCancel(
    q: Query,
    uuid: string,
  ): Promise<boolean | undefined> {
    try {
      return await queueControl(q).cancelAsyncMessage(uuid);
    } catch (err) {
      this.deps.log(`cancelling message ${uuid} failed: ${errorText(err)}`);
      return undefined;
    }
  }

  // watchHeld: no turn runs and Claude Code has the say about the steered
  // messages still held. It starts them or drops them; one it says nothing
  // about goes back after HELD_WAIT_MS, as the host starts nothing meanwhile.
  private watchHeld(): void {
    this.heldCancel?.();
    this.heldCancel = undefined;
    if (this.held.size === 0) return;
    this.heldCancel = (this.deps.setTimer ?? setTimer)(() => {
      this.heldCancel = undefined;
      // A turn runs again: its end looks at them.
      if (this.turn !== undefined) return;
      for (const h of [...this.held.values()]) {
        this.deps.log(`no word about message ${h.messageId}: given back`);
        if (this.q !== undefined) void this.cancel(this.q, h.uuid);
        this.giveBack(h);
      }
    }, HELD_WAIT_MS);
  }

  // noHeld resolves once no steered message is held, after ms at the latest.
  private async noHeld(ms: number): Promise<void> {
    if (this.held.size === 0) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    await new Promise<void>((resolve) => {
      this.heldWaiters.push(resolve);
      timer = setTimeout(resolve, ms);
    });
    clearTimeout(timer);
  }

  // read: the agent read a steered message, in the open turn or, with none
  // open, in one Claude Code began for it.
  private async read(h: Held): Promise<void> {
    this.dropHeld(h);
    if (h.mockSeen !== undefined)
      this.mockSeen = Math.max(this.mockSeen, h.mockSeen);
    const turn = this.turn;
    if (turn === undefined) {
      const own = this.openTurn(h.uuid, h.cmd);
      own.begun = true;
      // A session that ends stops it at once (shutdown).
      own.interrupted = this.stopping;
      await this.emit({
        kind: "turn.started",
        data: { messageId: h.messageId },
      });
      return;
    }
    turn.uuids.add(h.uuid);
    if (turn.provider === true) {
      // As a message that joins it in send: the result is stamped now.
      turn.cmd = h.cmd;
      turn.provider = false;
    }
    await this.emit({
      kind: "message.user",
      data: { messageId: h.messageId },
    });
  }

  // noteBegun: m may show that Claude Code works on the turn's own message.
  // Its frames name the messages they are about; from a Claude Code that
  // sends no command_lifecycle, the agent's output counts too.
  private noteBegun(m: SDKMessage): void {
    const raw = m as Record<string, unknown>;
    if (raw.type === "command_lifecycle") this.lifecycles = true;
    const turn = this.turn;
    if (turn?.own === undefined || turn.begun) return;
    if (raw.type === "command_lifecycle") {
      if (raw.state === "queued" && raw.command_uuid === turn.own)
        turn.queued = true;
      turn.begun = raw.state === "started" && raw.command_uuid === turn.own;
      if (turn.begun && turn.restop === true && this.q !== undefined) {
        // It reached Claude Code after the stop's interrupt: stopped now.
        turn.restop = false;
        const q = this.q;
        q.interrupt().catch((err: unknown) =>
          this.deps.log(`interrupt failed: ${errorText(err)}`),
        );
      }
      return;
    }
    turn.begun =
      answeredMessages(m).includes(turn.own) ||
      (!this.lifecycles &&
        turn.unread === undefined &&
        (m.type === "assistant" || m.type === "stream_event") &&
        m.parent_tool_use_id === null);
  }

  // steered follows the steered messages through Claude Code's frames.
  private async steered(m: SDKMessage): Promise<void> {
    this.noteBegun(m);
    if (m.type === "result") {
      // Held still: the frame that says it was read was missed.
      for (const uuid of answeredMessages(m)) {
        const h = this.held.get(uuid);
        if (h !== undefined) await this.read(h);
      }
      return;
    }
    const raw = m as Record<string, unknown>;
    if (raw.type !== "command_lifecycle") return;
    const uuid = raw.command_uuid;
    if (typeof uuid !== "string") return;
    if (raw.state === "started" && this.turn?.unread === uuid)
      this.turn.unread = undefined;
    if (
      raw.state === "cancelled" &&
      this.turn?.own === uuid &&
      !this.turn.begun
    ) {
      // The turn's own message will not run: no result comes. (One that runs
      // is reported cancelled too when it is stopped, and its result follows.)
      this.turn.interrupted = true;
      await this.lost();
      return;
    }
    const h = this.held.get(uuid);
    if (h === undefined) return;
    switch (raw.state) {
      case "queued":
        h.queued = true;
        return;
      case "started":
        await this.read(h);
        return;
      case "cancelled":
        this.giveBack(h);
        return;
      case "completed": {
        // Read, though nothing said so before.
        const late = this.turn === undefined;
        await this.read(h);
        const turn = this.turn;
        if (!late || turn === undefined) return;
        this.endTurn();
        const data: TurnEnded = {
          outcome: turn.interrupted ? "interrupted" : "completed",
          durationMs: this.now() - turn.startedAt,
        };
        await this.emit({ kind: "turn.ended", data });
        return;
      }
    }
  }

  // settleHeld: a turn ended with its result. One Claude Code has queued
  // stays held, as Claude Code starts its turn by itself; any other, and
  // every one after a stop, is taken back.
  private settleHeld(stopped: boolean): void {
    for (const h of [...this.held.values()]) {
      if (stopped || !h.queued) void this.takeBack(h);
    }
  }

  // stopQuery interrupts Claude Code and cancels the steered messages it has
  // not read, so none starts a turn by itself; what Claude Code queued itself
  // (a task's end, a wake-up) stays. The requests go out ahead of the
  // interrupt: after it Claude Code starts the next message at once. One that
  // was about to be read then could not be cancelled, but after the interrupt.
  // turn is the one the stop ends: its own message goes too while it has not
  // begun. True when no result is to be waited for: Claude Code dropped that
  // message, or the cancel failed and nothing tells. A refusal leaves it
  // running; one that came before the message reached Claude Code's queue is
  // asked again once the interrupt lists it there.
  private async stopQuery(q: Query, turn?: RunningTurn): Promise<boolean> {
    const pushed = [...this.held.values()].filter((h) => h.pushed);
    const taken: Promise<unknown>[] = pushed.map((h) => this.takeBack(h));
    const own = turn?.own !== undefined && !turn.begun ? turn.own : undefined;
    const ownCancel =
      own !== undefined ? this.tryCancel(q, own) : Promise.resolve(false);
    taken.push(ownCancel);
    let still: string[] = [];
    try {
      still = (await q.interrupt())?.still_queued ?? [];
    } catch (err) {
      this.deps.log(`interrupt failed: ${errorText(err)}`);
    }
    await Promise.all(taken);
    for (const h of pushed) {
      if (this.held.get(h.uuid) === h && still.includes(h.uuid))
        await this.takeBack(h);
    }
    if (own === undefined) return false;
    let dropped = await ownCancel;
    if (dropped === false && still.includes(own) && !turn?.begun)
      dropped = await this.tryCancel(q, own);
    return dropped !== false;
  }

  // deliver pushes the message into the prompt stream, its images first. The
  // files are read before; messages leave in the order they came, so one
  // without attachments waits for the reads of those before it. A message
  // whose images cannot be read, or whose turn was stopped meanwhile, is not
  // sent and its turn ends here. The pushed message is neither
  // logged nor recorded: it carries the image bytes.
  private deliver(
    turn: RunningTurn,
    cmd: string,
    messageId: string,
    uuid: string,
    text: string,
    attachments: Attachment[],
    merged: boolean,
  ): void {
    const push = (images: ImageBlock[]) => {
      this.ensureQuery();
      this.push(uuid, text, images);
    };
    if (attachments.length === 0 && this.deliveries === 0) {
      push([]);
      return;
    }
    const loaded = loadImages(this.spec.attachmentsDir, attachments).then(
      (images) => ({ images }),
      (err: unknown) => ({ err }),
    );
    this.deliveries++;
    // Until it is pushed, no result ends the turn (see Turn.unsent).
    turn.unsent = (turn.unsent ?? 0) + 1;
    this.deliveryChain = this.deliveryChain.then(async () => {
      try {
        const r = await loaded;
        turn.unsent = (turn.unsent ?? 1) - 1;
        // The turn ended while the files were read (the query was lost, a
        // shutdown): the message never reached the agent, and the owner is
        // told so. It is not sent again.
        if (this.turn !== turn) {
          await this.emit(
            notice("sidecar_message_dropped", "warning", { messageId }),
            cmd,
          );
          return;
        }
        // Stopped while the files were read: the message is not sent. No
        // result of Claude Code's ends the turn (no query yet, an idle one, or
        // a provider turn whose unstamped result no longer belongs to it), so
        // it ends here, before the grace would close the query.
        if (turn.interrupted || this.stopping) {
          turn.interrupted = true;
          await this.lost();
          return;
        }
        if ("err" in r) {
          await this.undeliverable(turn, cmd, messageId, r.err, merged);
          return;
        }
        push(r.images);
      } catch (err) {
        this.deps.log(`message ${messageId} not delivered: ${errorText(err)}`);
      } finally {
        this.deliveries--;
      }
    });
  }

  private push(uuid: string, text: string, images: ImageBlock[]): void {
    this.input?.push({
      type: "user",
      message: {
        role: "user",
        content:
          images.length === 0 ? text : [...images, { type: "text", text }],
      },
      parent_tool_use_id: null,
      uuid: uuid as SDKUserMessage["uuid"],
    });
  }

  // undeliverable fails the turn of a message whose attachments could not
  // be read, the way a query that cannot start does.
  private async undeliverable(
    turn: RunningTurn,
    cmd: string,
    messageId: string,
    err: unknown,
    merged: boolean,
  ): Promise<void> {
    this.deps.log(`message ${messageId} not sent: ${errorText(err)}`);
    await this.emit(
      notice("sidecar_attachment_failed", "error", {
        messageId,
        reason: errorText(err),
      }),
      cmd,
    );
    if (this.turn !== turn) return;
    const q = this.q;
    await this.lost(ATTACHMENT_FAILED);
    if (merged && q !== undefined) {
      // The provider turn ran on and stood for this message, which never
      // reached it: it is stopped. Its result, unstamped, ends no turn of
      // the owner's.
      await this.stopQuery(q);
    }
  }

  private ensureQuery(): void {
    if (this.q !== undefined) return;
    this.startedTools.clear();
    const input = new Channel<SDKUserMessage>();
    const admission =
      this.spec.admitSocket !== undefined
        ? new Admission(this.spec.admitSocket)
        : undefined;
    this.admission = admission;
    // A call waiting for the owner holds no admission ticket (admit.ts). A
    // chat's calls never reach that: chatPermission decides each one here,
    // before the admission wrapper, which must not be able to bypass it.
    const canUseTool: CanUseTool = (toolName, toolInput, opts) => {
      if (this.spec.chat === true) {
        return Promise.resolve(
          chatPermission(this.spec.cwd, toolName, toolInput),
        );
      }
      const ask = () => this.canUseTool(toolName, toolInput, opts);
      if (admission === undefined) return ask();
      return admission.prompted(opts.toolUseID, opts.signal, ask);
    };
    const options = buildOptions(this.spec, {
      ...(admission !== undefined && { admission }),
      cwds: this.cwds,
      resume: this.resumeNext,
      mode: this.mode,
      ...(this.model !== undefined && { model: this.model }),
      effort: this.effort,
      canUseTool,
      lostAgents: () => this.lostAgents,
      sessionCrons: (crons) => this.sessionCrons(crons),
      mockWriter: {
        start: (id) => this.mockWriterStart(id),
        end: (id) => this.mockWriterEnd(id),
        open: () => this.mockWriting.size > 0,
        wrote: () => {
          this.mockWrites++;
        },
        unseen: () => this.mockWrites > this.mockSeen,
      },
      env: this.deps.env,
      stderr: this.deps.stderr,
    });
    this.input = input;
    try {
      this.q = this.deps.query({ prompt: input, options });
    } catch (err) {
      this.deps.log(`query failed to start: ${errorText(err)}`);
      this.input = undefined;
      input.close();
      admission?.close();
      this.admission = undefined;
      void this.lost();
      return;
    }
    const q = this.q;
    this.mcp = { q, last: [], asks: 0, answered: 0, initSeen: false };
    this.pump = this.consume(q, input, admission);
  }

  private async consume(
    q: Query,
    input: Channel<SDKUserMessage>,
    admission: Admission | undefined,
  ): Promise<void> {
    try {
      for await (const m of q) {
        await this.message(m, q);
      }
    } catch (err) {
      this.deps.log(`query ended with an error: ${errorText(err)}`);
    }
    input.close();
    // The process is gone, its commands and background tasks with it.
    admission?.close();
    if (this.admission === admission) this.admission = undefined;
    const ended: { task: BackgroundTask; toolUseId?: string }[] = [];
    if (this.q === q) {
      this.q = undefined;
      this.input = undefined;
      this.cancelRequests(CANCELLED);
      this.startedTools.clear();
      // The next query starts in Flow's mode.
      this.mockWriting.clear();
      // The background tasks went with the process. One that reported its
      // own end already has it, and an ambient one shows no run to end.
      for (const task of this.background) {
        const start = this.taskStarts.get(task.id);
        if (this.endedTasks.has(task.id)) continue;
        if (task.ambient || start?.ambient === true) continue;
        ended.push({ task, toolUseId: start?.toolUseId });
      }
      this.background = [];
      this.taskStarts.clear();
      this.endedTasks.clear();
      // A re-created query is checked again: its Claude Code process loads
      // the definitions anew.
      this.agentsChecked = false;
      this.agentsChecking = false;
      this.lostAgents = new Set();
      // Schedules live in the process: they went with it.
      this.schedules.clear();
      this.trigger = undefined;
      this.translator.endQuery();
      this.mcp = undefined;
      this.progressCancel?.();
      this.progressCancel = undefined;
    }
    // None of them reports its own end now: each gets one here, or the UI
    // would show it running (and a stop for it) with nothing behind it. They
    // go before the end of a turn still open, so they land inside it; one
    // that cannot be written keeps neither the next one nor the turn's end
    // from going out.
    for (const { task: t, toolUseId } of ended) {
      try {
        await this.emit(
          passthrough(
            "system/task_notification",
            {
              type: "system",
              subtype: "task_notification",
              task_id: t.id,
              ...(t.runId !== undefined && { run_id: t.runId }),
              ...(toolUseId !== undefined && { tool_use_id: toolUseId }),
              status: "stopped",
              summary: "",
              synthetic: true,
            },
            toolUseId,
          ),
        );
      } catch (err) {
        this.deps.log(`task ${t.id} end not written: ${errorText(err)}`);
      }
    }
    await this.publishSchedules();
    await this.lost();
  }

  // sessionCrons takes the Stop hook's list of everything scheduled.
  private async sessionCrons(crons: unknown[]): Promise<void> {
    this.deps.record?.({ callback: "Stop", session_crons: crons });
    this.schedules.crons(crons);
    await this.publishSchedules();
  }

  // publishSchedules writes the schedule list when it changed since the
  // last one written.
  private async publishSchedules(): Promise<void> {
    const items = this.schedules.take();
    if (!this.stopping) this.armExpiry();
    if (items === undefined) return;
    try {
      await this.emit({ kind: "schedule.updated", data: { items } });
    } catch (err) {
      this.deps.log(`schedule list not written: ${errorText(err)}`);
    }
  }

  // armExpiry sets the timer for the next schedule Claude Code drops
  // without saying so (Schedules.expire); at most EXPIRY_CHECK_MS ahead, as a
  // timer cannot wait 30 days.
  private armExpiry(): void {
    this.expiryCancel?.();
    this.expiryCancel = undefined;
    const at = this.schedules.nextExpiry();
    if (at === undefined) return;
    const ms = Math.min(Math.max(0, at - this.now()), EXPIRY_CHECK_MS);
    this.expiryCancel = (this.deps.setTimer ?? setTimer)(() => {
      this.expiryCancel = undefined;
      this.schedules.expire();
      void this.publishSchedules();
    }, ms);
  }

  // armProgress sets the timer for the earliest held task_progress, unless
  // one is set already (it sets the next when it fires).
  private armProgress(): void {
    if (this.progressCancel !== undefined) return;
    const due = this.translator.progressDue();
    if (due === undefined) return;
    this.progressCancel = (this.deps.setTimer ?? setTimer)(
      () => {
        this.progressCancel = undefined;
        void this.flushProgress();
      },
      Math.max(0, due - this.now()),
    );
  }

  // flushProgress writes the held task_progress pass-throughs whose interval
  // is over.
  private async flushProgress(): Promise<void> {
    for (const d of this.translator.flushProgress()) {
      try {
        await this.emit(d);
      } catch (err) {
        this.deps.log(`task progress not written: ${errorText(err)}`);
      }
    }
    if (!this.stopping) this.armProgress();
  }

  // lifecycle follows command_lifecycle, which Claude Code sends around a
  // command it runs. A started one a schedule fired names the schedule
  // (wakeup_source) before the turn begins; the turn takes it. The turn's
  // own messages do not name the command, so a trigger no turn took is
  // dropped once a result passes: it would label an unrelated later turn.
  private lifecycle(m: SDKMessage): void {
    const raw = m as Record<string, unknown>;
    if (raw.type === "result") {
      this.trigger = undefined;
      return;
    }
    if (raw.type !== "command_lifecycle") return;
    if (raw.state === "completed") {
      if (this.trigger?.command === raw.command_uuid) this.trigger = undefined;
      return;
    }
    if (raw.state !== "started" || typeof raw.wakeup_source !== "string") {
      return;
    }
    const trigger = Object.hasOwn(WAKEUP_SOURCES, raw.wakeup_source)
      ? WAKEUP_SOURCES[raw.wakeup_source]
      : undefined;
    if (trigger === undefined) return;
    const t: Trigger = { command: raw.command_uuid, trigger };
    if (
      typeof raw.scheduled_for === "number" &&
      Number.isFinite(raw.scheduled_for)
    ) {
      const d = new Date(raw.scheduled_for);
      if (!Number.isNaN(d.getTime())) t.scheduledFor = d.toISOString();
    }
    this.trigger = t;
  }

  // message takes m from q's stream: a late one from a query already replaced
  // reports no mode for the new one.
  private async message(m: SDKMessage, q: Query): Promise<void> {
    this.deps.record?.({ message: m });
    if (m.type === "system" && m.subtype === "init") {
      // The session exists now: a restarted query resumes it.
      this.resumeNext = true;
    }
    if (m.type === "system") {
      this.trackTask(m);
      this.admission?.taskMessage(m);
      if (m.subtype === "init" || m.subtype === "status") {
        this.sdkModeReported(q, m.permissionMode);
      }
    }
    this.admission?.toolResults(m);
    this.mockWriterResults(m);
    this.lifecycle(m);
    await this.steered(m);
    if (
      this.turn === undefined &&
      !this.stopping &&
      this.translator.selfStarted(m)
    ) {
      // Claude Code began a turn by itself (a background task ended, a
      // wake-up): announced before any draft of it, so the host opens a turn
      // and the result can end it. The request status tells, not init: init
      // comes at the start of every turn, the user's too, while the status
      // names the messages it answers.
      this.turn = {
        uuids: new Set(),
        cmd: "",
        startedAt: this.now(),
        interrupted: false,
        denied: new Set(),
        provider: true,
        begun: true,
      };
      // A schedule that fired the command names the turn's cause.
      const data: TurnStarted = { origin: "provider" };
      const t = this.trigger;
      this.trigger = undefined;
      if (t !== undefined) {
        data.trigger = t.trigger;
        if (t.scheduledFor !== undefined) data.scheduledFor = t.scheduledFor;
      }
      await this.emit({ kind: "turn.started", data });
    }
    // Only the lifecycle of the turn's own message tells that it waits
    // (noteBegun ran in steered): any other frame, or none, says nothing.
    const turn = this.turn;
    if (turn !== undefined) {
      turn.unstarted = turn.queued === true && !turn.begun;
    }
    let t;
    try {
      t = this.translator.translate(m, this.turn);
    } catch (err) {
      // A message the mapping chokes on is shown as is; the turn goes on.
      this.deps.log(`translating ${messageName(m)} failed: ${errorText(err)}`);
      t = {
        drafts: [
          notice("sidecar_translate_failed", "warning", {
            name: messageName(m),
          }),
          passthrough(messageName(m), m, undefined, "row"),
        ],
        endsTurn: false,
      };
    }
    let turnEnded = false;
    for (const d of t.drafts) {
      // The host sends the next message as soon as it reads turn.ended: the
      // turn is over here before that line goes out, and the messages given
      // back are the host's again.
      if (d.kind === "turn.ended" && t.endsTurn) {
        this.settleHeld(this.turn?.interrupted === true);
        this.endTurn();
        turnEnded = true;
      }
      if (d.kind === "session.settings") {
        const mode = (d.data as { mode?: PermissionMode }).mode;
        // A build from a spec does not take plan: sdkModeReported puts auto
        // back, the owner sees no plan in between.
        if (this.planRefused(mode)) continue;
        if (mode !== undefined) this.mode = mode;
      }
      if (
        d.kind === "session.started" &&
        this.planRefused((d.data as { mode?: PermissionMode }).mode)
      ) {
        (d.data as { mode?: PermissionMode }).mode = this.mode;
      }
      await this.emit(d);
      if (d.kind === "tool.started")
        this.toolStarted((d.data as { toolId: string }).toolId);
    }
    if (!this.stopping) this.armProgress();
    // A schedule tool's result changes the list at once, right after its
    // own drafts.
    let changed = false;
    try {
      changed = this.schedules.observe(m);
    } catch (err) {
      this.deps.log(`schedule tracking failed: ${errorText(err)}`);
    }
    if (changed) await this.publishSchedules();
    if (m.type === "system" && m.subtype === "init") await this.mcpInit(m, q);
    // A server connects or fails while the turn runs: its end is where the
    // status is asked again. Beside the pump: no event waits for the answer.
    if (turnEnded) void this.refreshMcpStatus();
    if (this.spec.specSession === true) this.observeReview(m);
    if (
      m.type === "system" &&
      (m.subtype === "init" || m.subtype === "compact_boundary")
    ) {
      // Beside the pump: no event waits for the answer.
      void this.refreshContextLimit(m.subtype === "init" ? "init" : "compact");
    }
    if (
      m.type === "system" &&
      m.subtype === "init" &&
      this.spec.agents !== undefined &&
      !this.agentsChecked &&
      !this.agentsChecking
    ) {
      // Once per query: init comes at the start of every turn, and a check
      // that did not complete is tried again at the next.
      this.agentsChecking = true;
      // Beside the pump: the turn's events go on while the query answers.
      void this.checkAgents(this.spec.agents);
    }
  }

  // refreshContextLimit asks Claude Code where the conversation compacts:
  // the auto-compact threshold while auto-compact is on, else the model's
  // window. Only answers order the asks: an answer is dropped when a later
  // ask already answered, or the query is gone; a failed ask overtakes
  // nothing. A model change makes every earlier ask stale, whatever its
  // answer: that limit is the old model's. A failed ask (a malformed answer
  // too) is logged once per query; after init or a compaction it keeps the
  // old limit, after a model change it clears it, as no limit is better
  // than the old model's. A limit that changes goes out at once with the
  // size reported last, beside the pump as checkAgents' notice, turn or
  // not.
  private async refreshContextLimit(reason: ContextAskReason): Promise<void> {
    const q = this.q;
    if (q === undefined) return;
    const ask = ++this.contextAsks;
    if (reason === "model") this.contextModelAsk = ask;
    let limit: number | undefined;
    try {
      const u = (await q.getContextUsage({ detail: "summary" })) as unknown;
      if (u === null || typeof u !== "object")
        throw new Error("no context usage in the answer");
      const a = u as Record<string, unknown>;
      const value =
        a.isAutoCompactEnabled === true &&
        typeof a.autoCompactThreshold === "number" &&
        a.autoCompactThreshold > 0
          ? a.autoCompactThreshold
          : a.maxTokens;
      if (typeof value !== "number" || !Number.isFinite(value) || value <= 0)
        throw new Error("no context limit in the answer");
      limit = value;
    } catch (err) {
      if (this.contextFailed !== q) {
        this.contextFailed = q;
        this.deps.log(`context usage failed: ${errorText(err)}`);
      }
      // Only the latest model change's ask clears, and only while no later
      // ask answered: that answer is the new model's already.
      if (
        reason !== "model" ||
        this.q !== q ||
        ask !== this.contextModelAsk ||
        ask < this.contextAnswered
      )
        return;
      limit = undefined;
    }
    if (
      this.q !== q ||
      ask < this.contextAnswered ||
      ask < this.contextModelAsk
    )
      return;
    this.contextAnswered = ask;
    if (limit === this.contextLimit) return;
    this.contextLimit = limit;
    const d = this.translator.contextLimitChanged();
    if (d === undefined) return;
    try {
      await this.emit(d);
    } catch (err) {
      this.deps.log(`context update failed: ${errorText(err)}`);
    }
  }

  // mcpInit reports the servers init lists (no errors, no tool counts there)
  // and, at the query's first init, asks Claude Code for the full status and
  // whether it took the start spec's servers at all.
  private async mcpInit(
    m: Extract<SDKMessage, { type: "system"; subtype: "init" }>,
    q: Query,
  ): Promise<void> {
    const s = this.mcp;
    if (this.spec.chat === true || s === undefined || s.q !== q) return;
    const reported = Array.isArray(m.mcp_servers)
      ? (m.mcp_servers as ReportedServer[])
      : [];
    await this.reportMcp(
      q,
      withLastDetails(mcpStates(reported, this.spec.mcpServers), s.last),
    );
    if (s.initSeen) return;
    s.initSeen = true;
    void this.refreshMcpStatus();
    void this.checkMcpApplied(q);
  }

  // refreshMcpStatus asks Claude Code for every server's status, tools and
  // error. A failed ask is logged and changes nothing; the next turn's end
  // asks again.
  private async refreshMcpStatus(): Promise<void> {
    const q = this.q;
    const s = this.mcp;
    if (this.spec.chat === true || q === undefined || s?.q !== q) return;
    const ask = ++s.asks;
    let got: unknown;
    try {
      got = await q.mcpServerStatus();
      if (!Array.isArray(got)) throw new Error("no server list in the answer");
    } catch (err) {
      this.deps.log(`mcp status failed: ${errorText(err)}`);
      return;
    }
    if (this.q !== q || ask < s.answered) return;
    s.answered = ask;
    await this.reportMcp(
      q,
      mcpStates(got as ReportedServer[], this.spec.mcpServers),
    );
  }

  // reportMcp sends the list when it differs from the last one this query
  // sent; none goes out for a query that is gone.
  private async reportMcp(q: Query, servers: McpServerState[]): Promise<void> {
    const s = this.mcp;
    if (this.q !== q || s?.q !== q || sameStates(servers, s.last)) return;
    s.last = servers;
    try {
      await this.emit({ kind: "mcp.status", data: { servers } });
    } catch (err) {
      this.deps.log(`mcp status not written: ${errorText(err)}`);
    }
  }

  // checkMcpApplied warns when Claude Code did not take the start spec's
  // servers at launch: the session then runs without them, flow included,
  // and nothing else says so. Absent counts as not taken (the SDK's rule for
  // CLIs that predate the field).
  private async checkMcpApplied(q: Query): Promise<void> {
    if (Object.keys(this.spec.mcpServers ?? {}).length === 0) return;
    try {
      const r = await q.initializationResult();
      if (r?.mcp_servers_applied !== true)
        this.deps.log(
          "warning: Claude Code did not take the start spec's MCP servers; the session runs without them",
        );
    } catch (err) {
      this.deps.log(`mcp servers check failed: ${errorText(err)}`);
    }
  }

  // checkAgents reports the subagents the start defined that did not start.
  // An invalid effort in a definition removes that subagent without an
  // error. init's agents list has names only, and a built-in of the same
  // name (Explore) stays listed when Flow's definition is lost, so a
  // definition counts as started only when an agent has its name and its
  // description (Flow's own text; a built-in's differs). A result for a
  // query that is gone by then is dropped.
  private async checkAgents(agents: Record<string, StartAgent>): Promise<void> {
    const q = this.q;
    if (q === undefined) {
      this.agentsChecking = false;
      this.deps.log("subagent check skipped: the query is gone");
      return;
    }
    let started;
    try {
      started = await q.supportedAgents();
    } catch (err) {
      if (this.q === q) this.agentsChecking = false;
      this.deps.log(`subagent check failed: ${errorText(err)}`);
      return;
    }
    if (this.q !== q) {
      this.deps.log("subagent check dropped: the query is gone");
      return;
    }
    const missing = Object.entries(agents)
      .filter(
        ([name, a]) =>
          !started.some(
            (s) => s.name === name && s.description === a.description,
          ),
      )
      .map(([name]) => name);
    this.agentsChecking = false;
    this.agentsChecked = true;
    this.lostAgents = new Set(missing);
    const key = missing.join(", ");
    if (missing.length === 0 || this.agentsReported.has(key)) return;
    this.agentsReported.add(key);
    try {
      await this.emit(notice("agents_missing", "error", { agents: key }));
    } catch (err) {
      this.deps.log(`subagent notice failed: ${errorText(err)}`);
    }
  }

  // trackTask follows the background tasks from Claude Code's task messages:
  // the live list (each background_tasks_changed lists every live task and
  // replaces the last list), and per task what its task_started said.
  private trackTask(m: SDKMessage): void {
    const raw = m as Record<string, unknown>;
    const id = typeof raw.task_id === "string" ? raw.task_id : undefined;
    switch (raw.subtype) {
      case "background_tasks_changed": {
        const tasks = Array.isArray(raw.tasks) ? (raw.tasks as unknown[]) : [];
        this.background = [];
        for (const t of tasks) {
          const e = (t ?? {}) as Record<string, unknown>;
          if (typeof e.task_id !== "string") continue;
          this.background.push({
            id: e.task_id,
            ...(typeof e.run_id === "string" && { runId: e.run_id }),
            ambient: e.ambient === true,
          });
        }
        for (const ended of [...this.endedTasks]) {
          if (!this.background.some((b) => b.id === ended)) {
            this.endedTasks.delete(ended);
          }
        }
        return;
      }
      case "task_started":
        if (id === undefined) return;
        this.taskStarts.set(id, {
          ...(typeof raw.tool_use_id === "string" && {
            toolUseId: raw.tool_use_id,
          }),
          // As the UI reads it: skip_transcript is ambient too.
          ambient: raw.ambient === true || raw.skip_transcript === true,
        });
        return;
      case "task_notification":
        if (id === undefined) return;
        this.taskStarts.delete(id);
        if (this.background.some((b) => b.id === id)) this.endedTasks.add(id);
        return;
    }
  }

  // lost ends a turn whose query is gone (Claude Code exited or the SDK
  // failed): the next message starts a new query that resumes the session.
  // The end of a turn the session announced is marked, as the result's is.
  private async lost(errorCode = "provider_exited"): Promise<void> {
    this.cancelRequests(CANCELLED);
    // A query still there may run the steered messages: it drops them first.
    for (const h of [...this.held.values()]) void this.takeBack(h);
    const turn = this.turn;
    if (turn === undefined) return;
    for (const d of this.translator.closeOpenTools()) await this.emit(d);
    if (this.turn !== turn) return;
    this.endTurn();
    const durationMs = this.now() - turn.startedAt;
    const data: TurnEnded = turn.interrupted
      ? { outcome: "interrupted", durationMs }
      : { outcome: "error", durationMs, errorCode };
    if (turn.provider === true) data.origin = "provider";
    await this.emit({ kind: "turn.ended", data });
  }

  private endTurn(): void {
    this.turn = undefined;
    if (this.interruptTimer !== undefined) clearTimeout(this.interruptTimer);
    this.interruptTimer = undefined;
    // Requests still open belong to the ended turn.
    this.cancelRequests(CANCELLED);
    this.startedTools.clear();
    // So do the shell commands still counted as running.
    this.admission?.turnEnded();
    // A mock-writer's window never outlasts its turn (an interrupt, a call
    // whose result hook never came).
    if (this.mockWriting.size > 0) void this.mockWriterClose();
    this.watchHeld();
    for (const w of this.idleWaiters.splice(0)) w();
  }

  private idle(): Promise<void> {
    if (this.turn === undefined) return Promise.resolve();
    return new Promise((resolve) => this.idleWaiters.push(resolve));
  }

  // interrupt: one stop, one thing, as the command says. A turn's stop
  // interrupts the running turn and leaves its background tasks (a dev
  // server outlives the turn that started it); with no turn it does nothing,
  // so a stop that came late ends no background work. A stop of the
  // background work ends the tasks only while no turn runs.
  private async interrupt(background: boolean): Promise<void> {
    const turn = this.turn;
    if (background) {
      if (turn === undefined) await this.stopBackground();
      return;
    }
    if (turn === undefined) {
      // Between two turns: a steered message starts none after the stop.
      await Promise.all([...this.held.values()].map((h) => this.takeBack(h)));
      return;
    }
    turn.interrupted = true;
    for (const h of [...this.held.values()]) {
      if (!h.pushed) this.giveBack(h);
    }
    // Requests waiting for the owner are answered as the interrupt they are.
    this.cancelRequests(INTERRUPTED, true);
    const q = this.q;
    if (q === undefined) return;
    if (this.interruptTimer === undefined) {
      this.interruptTimer = setTimeout(() => {
        if (this.turn !== turn) return;
        this.deps.log("turn did not end after interrupt; closing the query");
        q.close();
      }, this.deps.interruptGraceMs ?? 30_000);
    }
    const dropped = await this.stopQuery(q, turn);
    if (this.turn !== turn || (turn.unsent ?? 0) > 0) return;
    if (!dropped) {
      // Claude Code would not drop the turn's message: it runs (no frame
      // said so yet), and its result ends the turn. One that starts only
      // now missed the interrupt: its start frame stops it again.
      if (turn.own !== undefined && !turn.begun) {
        turn.restop = true;
        this.deps.log("stopped turn's message not dropped: awaiting result");
      }
      return;
    }
    // Dropped unread: there is no result to wait for. One whose files are
    // still read ends in deliver.
    await this.lost();
  }

  // stopTask stops the one background task the command names, whether a turn
  // runs or not; the turn and the other tasks go on. The task's own
  // task_notification reports the stop. A task Claude Code does not run (any
  // more) is the SDK's to refuse, and a refusal is logged as a failed
  // interrupt is.
  private async stopTask(taskId: string): Promise<void> {
    const q = this.q;
    if (q === undefined) {
      this.deps.log(`stopping task ${taskId} skipped: no query runs`);
      return;
    }
    try {
      await q.stopTask(taskId);
    } catch (err) {
      this.deps.log(`stopping task ${taskId} failed: ${errorText(err)}`);
    }
  }

  // stopBackground ends every background task Claude Code still runs that
  // is work: an ambient one (a watcher, housekeeping) is not, the UI shows no
  // stop for it, and it stays. It reports nothing itself: each task's own
  // task_notification tells it stopped. One failing stop does not keep the
  // next from going out.
  private async stopBackground(): Promise<void> {
    const q = this.q;
    if (q === undefined) return;
    const work = this.background.filter(
      (t) => !t.ambient && this.taskStarts.get(t.id)?.ambient !== true,
    );
    for (const { id } of work) {
      try {
        await q.stopTask(id);
      } catch (err) {
        this.deps.log(`stopping task ${id} failed: ${errorText(err)}`);
      }
    }
  }

  // settings takes a settings.set at once: the fields change now, so the next
  // query starts with them whatever the SDK calls do; the calls to the
  // running query go on the chain, in order.
  private settings(
    cmd: string,
    mode?: PermissionMode,
    model?: string,
    effort?: Effort,
  ): void {
    const q = this.q;
    const steps: (() => Promise<void>)[] = [];
    if (mode !== undefined) {
      const c = follow(this.modeChange, this.mode);
      this.modeChange = c;
      this.mode = mode;
      steps.push(() => this.modeStep(q, cmd, mode, c));
    }
    if (model !== undefined) {
      const c = follow(this.modelChange, this.model);
      this.modelChange = c;
      this.model = model;
      steps.push(() => this.modelStep(q, cmd, model, c));
    }
    if (effort !== undefined) {
      const c = follow(this.effortChange, this.effort);
      this.effortChange = c;
      this.effort = effort;
      steps.push(() => this.effortStep(q, cmd, effort, c));
    }
    this.onSettingsChain(q, steps);
  }

  // onSettingsChain puts steps for q on the settings chain, a new one when q
  // is not the chain's query.
  private onSettingsChain(
    q: Query | undefined,
    steps: (() => Promise<void>)[],
  ): void {
    if (this.settingsQuery !== q) {
      this.settingsQuery = q;
      this.settingsChain = Promise.resolve();
    }
    this.settingsChain = this.settingsChain.then(async () => {
      for (const step of steps) {
        try {
          await step();
        } catch (err) {
          this.deps.log(`settings change failed: ${errorText(err)}`);
        }
      }
    });
  }

  // planRefused: sdkMode is plan in a build from a spec, which never runs in
  // plan (StartSpec.fromSpec): never taken as the session's mode.
  private planRefused(sdkMode: unknown): boolean {
    return this.spec.fromSpec === true && sdkMode === "plan";
  }

  // sdkModeReported looks at a mode the SDK reports for q (init, status, a
  // setPermissionMode answer). One Flow has no mode for (default,
  // acceptEdits, bypassPermissions, dontAsk: fromSDKMode) would run the agent
  // unlike what Flow shows: Flow's mode is put back once (reassertMode), and
  // only when the SDK answers that with such a mode again is the owner told,
  // once (mode_unmapped). Never a loop of re-asserts. A mode Flow has ends
  // the drift: a later one is put back once again.
  private sdkModeReported(q: Query | undefined, sdkMode: unknown): void {
    if (typeof sdkMode !== "string" || q === undefined || this.q !== q) {
      return;
    }
    // The mode of a mock-writer's window, not a drift.
    if (sdkMode === "acceptEdits" && this.mockWriting.size > 0) return;
    // A build from a spec never runs in plan: plan is a drift there, put
    // back to auto like a mode Flow has none for.
    if (fromSDKMode(sdkMode) !== undefined && !this.planRefused(sdkMode)) {
      if (this.modeDrift?.q === q) this.modeDrift = undefined;
      return;
    }
    // A re-assert on its way decides by its answer; a reported drift stays
    // reported.
    if (this.modeDrift?.q === q) return;
    this.modeDrift = { q, state: "reasserting" };
    // On the settings chain: an owner's change made meanwhile reaches the SDK
    // after the re-assert, never before it.
    this.onSettingsChain(q, [() => this.reassertMode(q, sdkMode)]);
  }

  // reassertMode puts Flow's mode back on q after the SDK drifted to sdkMode.
  // An answer Flow has no mode for again (or a refusal) is told the owner, a
  // different mode Flow has is taken as the session's, as modeStep does.
  private async reassertMode(q: Query, sdkMode: string): Promise<void> {
    if (this.q !== q) return;
    const mode = this.mode;
    let answer: string | undefined;
    try {
      answer = (await q.setPermissionMode(toSDKMode(mode)))?.mode;
    } catch (err) {
      this.deps.log(`setPermissionMode failed: ${errorText(err)}`);
      answer = sdkMode;
    }
    if (this.q !== q) return;
    const now = fromSDKMode(answer);
    if (
      (now === undefined && answer !== undefined) ||
      this.planRefused(answer)
    ) {
      this.modeDrift = { q, state: "reported" };
      await this.emit(
        notice(
          this.planRefused(answer) ? "plan_refused" : "mode_unmapped",
          "warning",
          { mode: this.mode, sdkMode: answer },
        ),
      );
      return;
    }
    if (this.modeDrift?.q === q) this.modeDrift = undefined;
    if (now === undefined) return; // no mode in the answer: a later report decides
    // An owner's change since then stands: its own step follows on the chain.
    if (now !== mode && this.mode === mode && this.modeChange === undefined) {
      this.mode = now;
      await this.emit({ kind: "session.settings", data: { mode: now } });
    }
  }

  // mockWriterStart opens a window for a spec session's mock-writer run: the
  // SDK goes to acceptEdits while it runs, since Claude Code runs a subagent
  // of a session in plan in plan, whatever its definition says
  // (mockWriterHook). Flow's mode stays plan, the owner sees no change. The
  // launch waits for the mode, not for a failure.
  private mockWriterStart(id: string): Promise<void> {
    const q = this.q;
    if (q === undefined || this.mode !== "plan") {
      return Promise.resolve();
    }
    this.mockWriting.add(id);
    if (this.mockWriting.size > 1) return this.mockOpened;
    this.mockOpened = new Promise((resolve) => {
      this.onSettingsChain(q, [
        async () => {
          try {
            // Any run still open, not just the opener: one that joined
            // waits for this step.
            if (this.q !== q || this.mockWriting.size === 0) return;
            if (this.mode !== "plan") return;
            await q.setPermissionMode("acceptEdits");
          } catch (err) {
            this.deps.log(`setPermissionMode failed: ${errorText(err)}`);
          } finally {
            resolve();
          }
        },
      ]);
    });
    return this.mockOpened;
  }

  // mockWriterEnd closes a run's window with its result; the last one puts
  // Flow's mode back on the SDK.
  private mockWriterEnd(id: string): Promise<void> {
    if (!this.mockWriting.delete(id) || this.mockWriting.size > 0) {
      return Promise.resolve();
    }
    return this.mockWriterClose();
  }

  // mockWriterResults ends the windows of calls whose result came back
  // without a result hook: a launch refused after its PreToolUse opened one
  // (another hook, a deny rule, the owner) gets neither PostToolUse nor
  // PostToolUseFailure.
  private mockWriterResults(m: SDKMessage): void {
    if (m.type !== "user" || this.mockWriting.size === 0) return;
    const content = obj((m as Record<string, unknown>).message)?.content;
    if (!Array.isArray(content)) return;
    for (const c of content) {
      const b = obj(c);
      const id = str(b?.tool_use_id);
      if (b?.type === "tool_result" && id !== undefined) {
        void this.mockWriterEnd(id);
      }
    }
  }

  // mockWriterClose puts Flow's mode back on the SDK after a window and
  // resolves once it is.
  private mockWriterClose(): Promise<void> {
    this.mockWriting.clear();
    const q = this.running(this.q);
    if (q === undefined) return Promise.resolve();
    return new Promise((resolve) => {
      this.onSettingsChain(q, [
        async () => {
          try {
            if (this.q !== q || this.mockWriting.size > 0) return;
            const r = await q.setPermissionMode(toSDKMode(this.mode));
            this.sdkModeReported(q, r?.mode);
          } catch (err) {
            this.deps.log(`setPermissionMode failed: ${errorText(err)}`);
          } finally {
            resolve();
          }
        },
      ]);
    });
  }

  // running is the query a change was made for while it still runs.
  private running(q: Query | undefined): Query | undefined {
    return q !== undefined && this.q === q ? q : undefined;
  }

  // restores reports whether a refused change c, made for q, puts its before
  // value back. Not when a later change stands over it (that one falls back
  // to before instead), nor when q is gone: the query after it started with
  // the values as they are, and the refusal concerns only the old one.
  private restores<T>(q: Query | undefined, c: Change<T>): boolean {
    if (this.q !== q) return false;
    if (c.next === undefined) return true;
    c.next.before = c.before;
    return false;
  }

  private async modeStep(
    q: Query | undefined,
    cmd: string,
    mode: PermissionMode,
    c: Change<PermissionMode>,
  ): Promise<void> {
    try {
      const live = this.running(q);
      if (live === undefined) return; // the next query starts with this.mode
      // plan during a mock-writer's window: its close puts it on the SDK.
      if (mode === "plan" && this.mockWriting.size > 0) return;
      try {
        const r = await live.setPermissionMode(toSDKMode(mode));
        this.sdkModeReported(q, r?.mode);
        // A plan answer in a build from a spec is a drift (sdkModeReported
        // puts auto back), never the session's mode.
        const now = this.planRefused(r?.mode)
          ? undefined
          : fromSDKMode(r?.mode);
        if (now !== undefined && now !== mode && this.q === q) {
          if (c.next !== undefined) {
            c.next.before = now;
          } else {
            this.mode = now;
            await this.emit(
              { kind: "session.settings", data: { mode: now } },
              cmd,
            );
          }
        }
      } catch (err) {
        // The host logged the new mode already: put the one in force back
        // on record, unless a later change stands over it.
        this.deps.log(`setPermissionMode failed: ${errorText(err)}`);
        const restore = this.restores(q, c);
        if (restore) this.mode = c.before;
        await this.emit(notice("mode_change_failed", "error", { mode }), cmd);
        if (restore) {
          await this.emit(
            { kind: "session.settings", data: { mode: c.before } },
            cmd,
          );
        }
      }
    } finally {
      if (this.modeChange === c) this.modeChange = undefined;
    }
  }

  private async modelStep(
    q: Query | undefined,
    cmd: string,
    model: string,
    c: Change<string | undefined>,
  ): Promise<void> {
    try {
      const live = this.running(q);
      if (live === undefined) return;
      try {
        await live.setModel(model);
        // Another model compacts elsewhere.
        void this.refreshContextLimit("model");
      } catch (err) {
        // As for the mode: the host logged the new model already.
        this.deps.log(`setModel failed: ${errorText(err)}`);
        const restore = this.restores(q, c);
        if (restore) this.model = c.before;
        await this.emit(notice("model_change_failed", "error", { model }), cmd);
        if (restore && c.before !== undefined) {
          await this.emit(
            { kind: "session.settings", data: { model: c.before } },
            cmd,
          );
        }
      }
    } finally {
      if (this.modelChange === c) this.modelChange = undefined;
    }
  }

  private async effortStep(
    q: Query | undefined,
    cmd: string,
    effort: Effort,
    c: Change<Effort>,
  ): Promise<void> {
    try {
      const live = this.running(q);
      if (live === undefined) return;
      try {
        // No setter for effort: the flag settings layer takes it mid
        // session, null goes back to the model's own (sdk.d.ts,
        // applyFlagSettings). It holds from the next request.
        await live.applyFlagSettings({
          effortLevel: effort === "default" ? null : effort,
        });
      } catch (err) {
        // As for the model, but always put back: default is a value too.
        this.deps.log(`applyFlagSettings failed: ${errorText(err)}`);
        const restore = this.restores(q, c);
        if (restore) this.effort = c.before;
        await this.emit(
          notice("effort_change_failed", "error", { effort }),
          cmd,
        );
        if (restore) {
          await this.emit(
            { kind: "session.settings", data: { effort: c.before } },
            cmd,
          );
        }
      }
    } finally {
      if (this.effortChange === c) this.effortChange = undefined;
    }
  }

  // canUseTool is the SDK's permission callback. Requests are shown to the
  // owner one at a time (the host keeps one open request per session); later
  // ones wait their turn.
  private canUseTool(
    toolName: string,
    input: Record<string, unknown>,
    opts: Parameters<CanUseTool>[2],
  ): Promise<PermissionResult> {
    const { signal, ...rest } = opts;
    this.deps.record?.({
      callback: "canUseTool",
      toolName,
      input,
      options: rest,
    });
    return new Promise<PermissionResult>((resolve) => {
      const req: ToolRequest = {
        requestId: opts.requestId,
        toolName,
        input,
        toolUseID: opts.toolUseID,
        ...(opts.suggestions !== undefined && {
          suggestions: opts.suggestions,
        }),
        ...(opts.suppressAlwaysAllowRule !== undefined && {
          suppressAlwaysAllowRule: opts.suppressAlwaysAllowRule,
        }),
        ...(opts.blockedPath !== undefined && {
          blockedPath: opts.blockedPath,
        }),
      };
      let done = false;
      const p: Pending = {
        req,
        kind: requestKind(toolName),
        shown: false,
        main: opts.agentID === undefined,
        mockWrites: this.mockWrites,
        resolve: (r) => {
          if (done) return;
          done = true;
          this.deps.record?.({ reply: req.requestId, result: r });
          resolve(r);
        },
      };
      if (signal.aborted || this.stopping || this.turn?.interrupted) {
        p.resolve({ behavior: "deny", message: INTERRUPTED, interrupt: true });
        return;
      }
      // A secret request the owner could not answer never reaches them: the
      // agent hears at once how to call it, and the tool's row ends denied.
      if (badSecretRequest(toolName, input)) {
        this.turn?.denied.add(opts.toolUseID);
        p.resolve({ behavior: "deny", message: BAD_SECRET_REQUEST });
        return;
      }
      // A subagent of any type, Claude Code's own too, ends no session and
      // deploys nothing: both are the lead's call.
      const leadOnly = LEAD_ONLY.get(toolName);
      if (!p.main && leadOnly !== undefined) {
        this.turn?.denied.add(opts.toolUseID);
        p.resolve({ behavior: "deny", message: leadOnly });
        return;
      }
      // With a role, the plan the owner sees is the main thread's alone.
      if (!p.main && this.spec.rolePrompt && p.kind === "plan") {
        this.turn?.denied.add(opts.toolUseID);
        p.resolve({ behavior: "deny", message: PLAN_FROM_SUBAGENT });
        return;
      }
      // A role starts review sessions for every plan, watches and ends its
      // started sessions: no click for each.
      if (p.main && this.spec.rolePrompt && isLeadCall(toolName, input)) {
        p.resolve({ behavior: "allow", updatedInput: input });
        return;
      }
      if (this.toReviewSession(p)) {
        p.resolve({ behavior: "allow", updatedInput: input });
        return;
      }
      // A schedule's session runs unattended: a report that asked first
      // would wait for an owner who is not there. It changes nothing but
      // what Flow shows of the run.
      if (toolName === REPORT_RUN) {
        p.resolve({ behavior: "allow", updatedInput: input });
        return;
      }
      signal.addEventListener("abort", () => this.aborted(p), { once: true });
      this.queue.push(p);
      this.nextRequest();
    });
  }

  // toolStarted notes a tool row that is out; a request held for it follows.
  private toolStarted(toolId: string): void {
    this.startedTools.add(toolId);
    if (this.holding?.req.toolUseID === toolId) this.showRequest();
  }

  // observeReview follows a spec session's plan-reviewer creates to the
  // sessions the last successful one started: Flow keeps one round at a
  // time, so a later create that succeeds replaces them. A create Flow
  // refuses because the round is still open names its sessions: after a
  // restart the only way to learn them again, since no create succeeds
  // while it is open.
  private observeReview(m: SDKMessage): void {
    for (const id of reviewCreates(m)) this.reviewCalls.add(id);
    for (const id of this.reviewCalls) {
      const started = createResult(m, id);
      if (started === undefined) continue;
      this.reviewCalls.delete(id);
      if (started.length > 0) this.reviewSessions = new Set(started);
    }
  }

  // toReviewSession: a spec session's further check, sent by the main thread
  // to its own review session, which needs no click. Any other target can
  // reach the owner's other sessions, and is asked.
  private toReviewSession(p: Pending): boolean {
    return (
      p.main &&
      this.spec.specSession === true &&
      p.req.toolName === SEND_MESSAGE &&
      typeof p.req.input.session === "string" &&
      this.reviewSessions.has(p.req.input.session)
    );
  }

  private nextRequest(): void {
    if (this.active !== undefined) return;
    const p = this.queue.shift();
    if (p === undefined) return;
    this.active = p;
    // The SDK calls canUseTool as soon as the CLI asks, possibly before the
    // assistant message with the tool call has come through the message
    // stream: the request waits for its tool row, so the timeline reads in
    // order (briefly: a call that never shows up is asked anyway).
    if (this.startedTools.has(p.req.toolUseID)) {
      this.showRequest();
      return;
    }
    this.holding = p;
    this.holdTimer = setTimeout(() => this.showRequest(), ROW_WAIT_MS);
  }

  private unhold(): void {
    if (this.holdTimer !== undefined) clearTimeout(this.holdTimer);
    this.holdTimer = undefined;
    this.holding = undefined;
  }

  private showRequest(): void {
    this.unhold();
    const p = this.active;
    if (p === undefined || p.shown) return;
    // The create's result may have come through the message stream only
    // after this request was asked: by its tool row it has.
    if (this.toReviewSession(p)) {
      this.active = undefined;
      p.resolve({ behavior: "allow", updatedInput: p.req.input });
      this.nextRequest();
      return;
    }
    p.shown = true;
    void this.emit(
      requestDraft(p.req, {
        cwd: this.spec.cwd,
        mode: this.mode,
        ...(this.modeCap !== undefined && { modeCap: this.modeCap }),
      }),
    ).then((ok) => {
      if (ok || this.active !== p) return;
      // Too large to show even shortened: the owner can never answer it, so
      // the agent hears no instead of waiting forever.
      this.active = undefined;
      this.markAnswered(p.req.requestId);
      p.resolve({ behavior: "deny", message: TOO_LARGE });
      void this.emit(
        notice("request_too_large", "error", {
          requestId: p.req.requestId,
          tool: p.req.toolName,
        }),
      );
      this.nextRequest();
    });
  }

  private settle(
    cmd: string,
    kind: RequestKind,
    requestId: string,
    answer: (req: ToolRequest, p: Pending) => PermissionResult,
  ): void {
    const p = this.active;
    if (
      p === undefined ||
      !p.shown ||
      p.kind !== kind ||
      p.req.requestId !== requestId
    ) {
      const reason = this.answered.has(requestId) ? "answered" : "unknown";
      void this.emit(
        notice("sidecar_reply_not_pending", "warning", { requestId, reason }),
        cmd,
      );
      return;
    }
    this.active = undefined;
    this.markAnswered(requestId);
    p.resolve(answer(p.req, p));
    this.nextRequest();
  }

  // aborted: the SDK withdrew a request (its signal). A shown one is closed
  // as expired, which frees the host's single pending slot, so the next
  // request can follow at once; a late reply for it is acknowledged as
  // answered and not applied.
  private aborted(p: Pending): void {
    const i = this.queue.indexOf(p);
    if (i >= 0) this.queue.splice(i, 1);
    if (this.active === p) {
      this.active = undefined;
      this.unhold();
      this.markAnswered(p.req.requestId);
      if (p.shown) void this.emit(expiredDraft(p));
      this.nextRequest();
    }
    p.resolve({ behavior: "deny", message: CANCELLED, interrupt: true });
  }

  // markAnswered remembers a request no reply can reach any more, for the
  // notice of a late one; the oldest go past MAX_ANSWERED.
  private markAnswered(requestId: string): void {
    this.answered.delete(requestId);
    this.answered.add(requestId);
    if (this.answered.size > MAX_ANSWERED) {
      this.answered.delete(this.answered.values().next().value as string);
    }
  }

  // cancelRequests answers every waiting request as denied: on interrupt,
  // shutdown, or a turn that ended without them. The host expires the one
  // it shows on the interrupt or when the turn ends.
  private cancelRequests(message: string, interrupt = false): void {
    const all = [
      ...(this.active ? [this.active] : []),
      ...this.queue.splice(0),
    ];
    this.active = undefined;
    this.unhold();
    for (const p of all) {
      this.markAnswered(p.req.requestId);
      p.resolve({
        behavior: "deny",
        message,
        ...(interrupt && { interrupt: true }),
      });
    }
  }

  // shutdown ends the session now, interrupting the running turn (stdin
  // closed, SIGTERM, host.shutdown). Resolves when the query is closed and
  // every draft is out.
  shutdown(): Promise<void> {
    this.stopping = true;
    if (this.closing !== undefined) return this.closing;
    this.closing = (async () => {
      await this.stopTurn();
      // Before the query closes: a steered message must not start a turn in
      // it unseen. One that did start meanwhile is stopped like any turn.
      for (const h of [...this.held.values()]) void this.takeBack(h);
      await this.noHeld(HELD_CLOSE_MS);
      await this.stopTurn();
      this.cancelRequests(INTERRUPTED, true);
      this.input?.close();
      this.q?.close();
      await this.pump;
      if (this.interruptTimer !== undefined) clearTimeout(this.interruptTimer);
      this.progressCancel?.();
      this.progressCancel = undefined;
      this.expiryCancel?.();
      this.expiryCancel = undefined;
      this.heldCancel?.();
      this.heldCancel = undefined;
    })();
    return this.closing;
  }

  // stopTurn interrupts the running turn and waits for its end, at most the
  // interrupt's grace.
  private async stopTurn(): Promise<void> {
    if (this.turn === undefined) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const grace = new Promise<void>((r) => {
      timer = setTimeout(r, this.deps.interruptGraceMs ?? 30_000);
    });
    const ended = this.idle();
    void this.interrupt(false);
    await Promise.race([ended, grace]);
    clearTimeout(timer);
  }
}

// expiredDraft closes a withdrawn request in the contract's terms.
function expiredDraft(p: Pending): EventDraft {
  const requestId = p.req.requestId;
  switch (p.kind) {
    case "question": {
      const data: QuestionResolved = { requestId, outcome: "expired" };
      return { kind: "question.resolved", data };
    }
    case "plan": {
      const data: PlanResolved = { requestId, decision: "expired" };
      return { kind: "plan.resolved", data };
    }
    default: {
      const data: PermissionResolved = { requestId, decision: "expired" };
      return { kind: "permission.resolved", data };
    }
  }
}

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}
