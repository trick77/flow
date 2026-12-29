// Translator turns Claude Agent SDK messages into Flow event drafts
// (docs/events.md, "Claude Agent SDK → Flow"). It holds only what the mapping
// needs across messages: the open stream message, block counts per message,
// open tool calls, the todo list and the cost totals the SDK reports
// cumulatively. Every id it writes is a provider id (msg_…, toolu_…) or
// derived from one, never a counter of this process.

import type {
  ModelUsage as SDKModelUsage,
  SDKAssistantMessage,
  SDKMessage,
  SDKPartialAssistantMessage,
  SDKResultMessage,
  SDKUserMessage,
} from "@anthropic-ai/claude-agent-sdk";

import type {
  ClaudeAuth,
  ContextUsage,
  EventDraft,
  EventKind,
  EventPayloads,
  ModelUsage,
  Notice,
  PassthroughDisplay,
  PermissionMode,
  ToolFinished,
  ToolStarted,
  ToolStatus,
  TurnEnded,
  TurnWork,
  Usage,
} from "./contract/events.gen.js";
import { EPHEMERAL_EVENT_KINDS } from "./contract/events.gen.js";
import {
  byteLength,
  CAP,
  capJSON,
  cutHeadTail,
  cutThinking,
} from "./limits.js";
import { fromSDKMode } from "./modes.js";
import {
  hasStructuredResult,
  inputFacts,
  pullRequestRef,
  resultFacts,
  subagentFields,
  TodoList,
  toolFields,
  toolKind,
} from "./tools.js";
import { numOf, obj } from "./util.js";

// PASSTHROUGH is the contract's generic event for anything not mapped.
const PASSTHROUGH = "provider.passthrough" satisfies EventKind;

// Turn is what the session knows about the turn it runs.
export interface Turn {
  // uuids went out on the SDKUserMessages the turn answers: the one that
  // began it and the steered ones read in it. The result echoes them.
  uuids: Set<string>;
  interrupted: boolean;
  // Tool calls the owner denied through the permission callback.
  denied: Set<string>;
  // The last assistant error code seen in the turn.
  lastError?: string;
  // provider: Claude Code began this turn itself: no user message went out,
  // so no uuid is echoed.
  provider?: boolean;
  // unsent counts the turn's messages that wait for their attachments' files
  // and have not gone out yet. No result answers them: one that comes now is
  // another turn's (the provider turn it merged into), and ending on it
  // would leave the message with no turn.
  unsent?: number;
  // unread is the turn's own message while one steered into an earlier turn,
  // or a turn Claude Code began itself, is still ahead of it: a result that
  // names only that one does not end the turn.
  unread?: string;
  // unstarted: Claude Code said it queued the turn's own message and has not
  // started it yet. An unstamped result now answers a run of its own.
  unstarted?: boolean;
}

export interface TranslatorConfig {
  cwd: string;
  claudeAuth?: ClaudeAuth;
  // modeCap is the session's cap now (settings.set can change it).
  modeCap?: () => PermissionMode | undefined;
  // mode is the session's Flow mode now.
  mode: () => PermissionMode;
  // resumed: the session ran before this process, so the todo list of the
  // Task tools is not known until Claude Code lists it.
  resumed?: boolean;
  // priorCostUsd is the SDK's cumulative cost before this process: 0 on a
  // first start; on a resume the host's sum of earlier turns, or undefined
  // when unknown (the first turn after it then reports no cost).
  priorCostUsd?: number;
  // priorModelUsage is likewise the SDK's cumulative usage per model before
  // this process, read on a resume only; undefined when unknown (the first
  // turn after it then lists no models).
  priorModelUsage?: readonly ModelUsage[];
  // contextLimit is the size at which the conversation compacts now, or the
  // model's window; undefined while unknown.
  contextLimit?: () => number | undefined;
  // bashCwd takes the directory a Bash call started in, as its PreToolUse
  // hook saw it (cwds.ts); undefined when no hook saw it.
  bashCwd?: (toolId: string) => string | undefined;
  now?: () => number;
}

export interface Translation {
  drafts: EventDraft[];
  // endsTurn: a result that closes the given turn.
  endsTurn: boolean;
}

interface OpenTool {
  name: string;
  input: Record<string, unknown>;
  startedAt: number;
  parentTool?: string;
  // model is the one of the message that carried the call.
  model?: string;
}

type Block = { type: string } & Record<string, unknown>;

function draft<K extends EventKind>(
  kind: K,
  data: EventPayloads[K],
  parentTool?: string | null,
): EventDraft {
  const d: EventDraft = { kind, data };
  if (parentTool) d.parentTool = parentTool;
  return d;
}

// messageName is the provider's name for a message: type, or type/subtype.
export function messageName(m: { type: string; subtype?: unknown }): string {
  return typeof m.subtype === "string" ? `${m.type}/${m.subtype}` : m.type;
}

// Claude Code's interrupt marker: the user message it records when a turn is
// stopped. The turn's outcome says so already.
const INTERRUPT_MARKERS = new Set([
  "[Request interrupted by user]",
  "[Request interrupted by user for tool use]",
]);

// interruptMarker: the user message holds the marker and nothing else.
function interruptMarker(raw: unknown): boolean {
  if (raw === null || typeof raw !== "object") return false;
  const content = (raw as { message?: { content?: unknown } }).message?.content;
  const blocks: unknown[] =
    typeof content === "string"
      ? [{ type: "text", text: content }]
      : Array.isArray(content)
        ? content
        : [];
  return (
    blocks.length > 0 &&
    blocks.every((b) => {
      if (b === null || typeof b !== "object") return false;
      const { type, text } = b as { type?: unknown; text?: unknown };
      return (
        type === "text" &&
        typeof text === "string" &&
        INTERRUPT_MARKERS.has(text.trim())
      );
    })
  );
}

// passthroughDisplay says how a passed-through message shows: no row for the
// CLI's bookkeeping (a queued command's lifecycle, the interrupt marker, a
// rate limit check whatever its status: one comes per API response, and a
// refusal or a warning is a notice; a permission check's progress; a denied
// call, whose own row says why; changed tasks, pushes and pull requests, which
// Flow follows itself), the thinking indicator for the live
// thinking estimate, the generic row for every other message.
function passthroughDisplay(name: string, raw: unknown): PassthroughDisplay {
  switch (name) {
    case "command_lifecycle":
    case "rate_limit_event":
    case "system/permission_check_status":
    case "system/background_tasks_changed":
    case "system/vcs_state_changed":
    case "system/code_change_published":
    case "system/permission_denied":
      return "hidden";
    case "user":
      return interruptMarker(raw) ? "hidden" : "row";
    case THINKING_TOKENS:
      return "thinking";
  }
  return "row";
}

// THINKING_TOKENS is Claude Code's live thinking estimate.
const THINKING_TOKENS = "system/thinking_tokens";

// endsThinking: the draft goes into the log and shows something else than
// thinking, so an estimate after it begins a new phase. Live frames, the
// CLI's bookkeeping and the turn's measured work come in between the
// estimates of one phase.
function endsThinking(d: EventDraft): boolean {
  if ((EPHEMERAL_EVENT_KINDS as readonly string[]).includes(d.kind)) {
    return false;
  }
  if (d.kind === "turn.work") return false;
  if (d.kind !== PASSTHROUGH) return true;
  const display = (d.data as EventPayloads[typeof PASSTHROUGH]).display;
  return display !== "hidden" && display !== "thinking";
}

// passthrough always sets display (passthroughDisplay's, or the one given):
// to the UI an absent one means a log from before the field.
export function passthrough(
  name: string,
  raw: unknown,
  parentTool?: string | null,
  display?: PassthroughDisplay,
): EventDraft {
  const c = capJSON(raw);
  const data: EventPayloads[typeof PASSTHROUGH] = {
    provider: "claude",
    name,
    raw: c.value,
    display: display ?? passthroughDisplay(name, c.value),
  };
  if (c.truncated) data.rawTruncated = true;
  return draft(PASSTHROUGH, data, parentTool);
}

// IMAGE_DATA_OMITTED and DOCUMENT_DATA_OMITTED stand in for an image's or a
// document's bytes in a passed-through message.
export const IMAGE_DATA_OMITTED = "[image data omitted]";
export const DOCUMENT_DATA_OMITTED = "[document data omitted]";

// withoutFileData copies a message with every image and document block's
// data replaced by a placeholder and its byte length, wherever it sits
// (tool_result content included): file bytes never go into the event log.
export function withoutFileData<T>(m: T): T {
  return stripFileData(m) as T;
}

function stripFileData(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(stripFileData);
  if (v === null || typeof v !== "object") return v;
  const o = v as Record<string, unknown>;
  const src = o.source as Record<string, unknown> | null | undefined;
  if (
    (o.type === "image" || (o.type === "document" && src?.type === "base64")) &&
    src !== null &&
    typeof src === "object" &&
    typeof src.data === "string"
  ) {
    return {
      ...o,
      source: {
        ...src,
        data: o.type === "image" ? IMAGE_DATA_OMITTED : DOCUMENT_DATA_OMITTED,
        bytes: base64Bytes(src.data),
      },
    };
  }
  const out: Record<string, unknown> = {};
  for (const [k, x] of Object.entries(o)) out[k] = stripFileData(x);
  return out;
}

// base64Bytes is the length of the bytes a base64 string decodes to.
function base64Bytes(s: string): number {
  const c = s.replace(/\s/g, "");
  const pad = c.endsWith("==") ? 2 : c.endsWith("=") ? 1 : 0;
  return Math.max(0, Math.floor((c.length * 3) / 4) - pad);
}

export function notice(
  code: string,
  level: Notice["level"],
  params?: Record<string, string | number | boolean | null | undefined>,
): EventDraft {
  const data: Notice = { code, level };
  if (params !== undefined) {
    const p: Record<string, string> = {};
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null) p[k] = String(v);
    }
    if (Object.keys(p).length > 0) data.params = p;
  }
  return draft("notice", data);
}

// Stream events whose content the durable assistant message repeats: the
// deltas of blocks other than text, block and message framing.
const FRAMING_STREAM_EVENTS = new Set([
  "message_start",
  "content_block_start",
  "content_block_delta",
  "content_block_stop",
  "message_delta",
  "message_stop",
  "ping",
]);

// Assistant message errors (SDKAssistantMessageError) as notice codes.
function assistantErrorNotice(error: string): EventDraft {
  switch (error) {
    case "rate_limit":
      return notice("rate_limited", "warning", { error });
    case "authentication_failed":
    case "oauth_org_not_allowed":
    case "cloud_credential_error":
      return notice("auth_required", "error", { error });
    default:
      return notice("provider_error", "error", { error });
  }
}

const RESULT_ERRORS: Record<string, string> = {
  error_max_turns: "max_turns",
  error_max_budget_usd: "budget",
  error_max_structured_output_retries: "structured_output_retries",
};

function round(n: number): number {
  return Math.round(n * 1e9) / 1e9;
}

// COST_TOLERANCE is how far a cumulative total may lie below the last one and
// still count as no spend rather than a reset (USD; totals are rounded to
// 1e-9, so a millionth of a dollar is well above their noise).
const COST_TOLERANCE = 1e-6;

// MAX_BLOCK_COUNTS bounds the assistant messages whose blocks are counted.
export const MAX_BLOCK_COUNTS = 256;

// TASK_PROGRESS_INTERVAL_MS is the least time between two task_progress
// pass-throughs of one task.
export const TASK_PROGRESS_INTERVAL_MS = 2000;

// PROGRESS_TEXT_MAX bounds the free text a task_progress pass-through keeps
// (summary, last_tool_name), in code points: the host's adapterkit.MaxTaskText.
const PROGRESS_TEXT_MAX = 500;

// PROGRESS_FIELDS are the task_progress fields a pass-through keeps. The
// rest is left out: workflow_progress is cumulative (every agent of the
// workflow, about 450 bytes each with its prompt and result previews), so a
// workflow of a few dozen agents passes the pass-through's size cap and the
// UI could not read the message any more; the UI shows none of it.
const PROGRESS_FIELDS = [
  "type",
  "subtype",
  "task_id",
  "run_id",
  "tool_use_id",
  "uuid",
  "session_id",
] as const;

// clip is s cut to its first max code points and size bytes of JSON, as the
// host's task table clips.
function clip(s: string, max: number, size = Infinity): string {
  let n = 0;
  let bytes = 0;
  let end = 0;
  for (const ch of s) {
    bytes += jsonSize(ch);
    if (n === max || bytes > size) break;
    n++;
    end += ch.length;
  }
  return s.slice(0, end);
}

// jsonSize is what a code point takes in a JSON string, the larger of Go's
// and JSON.stringify's encoding where they differ: Go escapes <, >, & and
// U+2028/9. U+FFFD, as which Go reads a lone surrogate, counts as the escape
// JSON.stringify writes for one.
function jsonSize(ch: string): number {
  const c = ch.codePointAt(0) ?? 0;
  if ('"\\\b\t\n\f\r'.includes(ch)) return 2;
  if (c < 0x20 || "<>&".includes(ch)) return 6;
  if (c === 0x2028 || c === 0x2029 || c === 0xfffd) return 6;
  if (c >= 0xd800 && c <= 0xdfff) return 6;
  if (c < 0x80) return 1;
  if (c < 0x800) return 2;
  return c < 0x10000 ? 3 : 4;
}

// taskUsage is the numbers of a task message's usage its readers take.
function taskUsage(v: unknown): Record<string, number> | undefined {
  const src = obj(v);
  if (src === undefined) return undefined;
  const out: Record<string, number> = {};
  for (const k of ["total_tokens", "tool_uses", "duration_ms"] as const) {
    const n = numOf(src[k]);
    if (n !== undefined) out[k] = n;
  }
  return out;
}

// compactProgress is what a task_progress pass-through carries: at most 6.7 KB
// as JSON, its two texts 3000 bytes each.
export function compactProgress(
  m: Extract<SDKMessage, { subtype: "task_progress" }>,
): Record<string, unknown> {
  const src = m as unknown as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const k of PROGRESS_FIELDS) {
    if (src[k] !== undefined) out[k] = src[k];
  }
  const usage = taskUsage(src.usage);
  if (usage !== undefined) out.usage = usage;
  for (const k of ["summary", "last_tool_name"] as const) {
    const v = src[k];
    if (typeof v === "string") out[k] = clip(v, PROGRESS_TEXT_MAX);
  }
  return out;
}

// NOTIFICATION_FIELDS are the task_notification fields a pass-through keeps:
// what the UI's fold and the task rules read (docs/events.md). The rest is
// left out for the reason PROGRESS_FIELDS gives: a workflow's end carries
// its whole workflow_progress, every agent of it, and its pass-through
// would pass the size cap, so the UI could not read the task's end and its
// row would never end.
const NOTIFICATION_FIELDS = [
  "type",
  "subtype",
  "task_id",
  "run_id",
  "tool_use_id",
  "status",
  "skip_transcript",
  "ambient",
  "synthetic",
  "uuid",
  "session_id",
] as const;

// NOTIFICATION_SUMMARY_MAX and NOTIFICATION_REASON_MAX bound a
// task_notification pass-through's free text, in code points: a
// subagent's summary can be its whole report, and an end past the size cap
// is cut and unreadable, so its row would never end. The task table clips
// a summary to the same 4000 (adapterkit MaxTaskSummary), a task_updated's
// error too, which becomes the summary.
const NOTIFICATION_SUMMARY_MAX = 4000;
const NOTIFICATION_REASON_MAX = 500;

// SUMMARY_SIZE_MAX bounds a summary's bytes as JSON, the host's
// adapterkit.MaxTaskSummarySize. The other fields leave it that room below
// the size cap (CAP), so only ids beyond any real length shorten a summary
// further (clipSummary).
const SUMMARY_SIZE_MAX = 12_000;

// REASON_SIZE_MAX bounds a reason's bytes as JSON: 500 characters of any
// width, fewer only when they need escapes.
const REASON_SIZE_MAX = 2000;

// OUTPUT_FILE_MAX bounds an output_file's bytes as JSON. A longer path is
// left out: cut, it would name another file.
const OUTPUT_FILE_MAX = 1024;

// clipSummary clips a summary as the host's task table does, and to what rest,
// the message with an empty string in the summary's place, leaves of the size
// cap.
function clipSummary(s: string, rest: unknown): string {
  const room = CAP - byteLength(JSON.stringify(rest));
  return clip(s, NOTIFICATION_SUMMARY_MAX, Math.min(SUMMARY_SIZE_MAX, room));
}

// compactNotification is what a task_notification pass-through carries: at
// most 15700 bytes as JSON with ids of a usual length (summary 12000, reason
// 2000, output_file 1024), and never over the size cap.
export function compactNotification(
  m: Extract<SDKMessage, { subtype: "task_notification" }>,
): Record<string, unknown> {
  const src = m as unknown as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const k of NOTIFICATION_FIELDS) {
    if (src[k] !== undefined) out[k] = src[k];
  }
  const usage = taskUsage(src.usage);
  if (usage !== undefined) out.usage = usage;
  const duration = numOf(src.duration_ms);
  if (duration !== undefined) out.duration_ms = duration;
  const file = src.output_file;
  if (
    typeof file === "string" &&
    byteLength(JSON.stringify(file)) <= OUTPUT_FILE_MAX
  ) {
    out.output_file = file;
  }
  if (typeof src.reason === "string") {
    out.reason = clip(src.reason, NOTIFICATION_REASON_MAX, REASON_SIZE_MAX);
  }
  if (typeof src.summary === "string") {
    out.summary = clipSummary(src.summary, { ...out, summary: "" });
  }
  return out;
}

// STARTED_FIELDS are the task_started fields a pass-through keeps. The rest
// is left out: a workflow's prompt is its whole script, and a pass-through
// past the size cap is cut and unreadable for every reader.
const STARTED_FIELDS = [
  "type",
  "subtype",
  "task_id",
  "run_id",
  "tool_use_id",
  "task_type",
  "is_backgrounded",
  "ambient",
  "skip_transcript",
  "owned_by_subagent",
  "uuid",
  "session_id",
] as const;

// compactStarted is what a task_started pass-through carries: at most 6.7 KB as
// JSON, its two texts 3000 bytes each.
export function compactStarted(
  m: Extract<SDKMessage, { subtype: "task_started" }>,
): Record<string, unknown> {
  const src = m as unknown as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const k of STARTED_FIELDS) {
    if (src[k] !== undefined) out[k] = src[k];
  }
  for (const k of ["description", "workflow_name"] as const) {
    const v = src[k];
    if (typeof v === "string") out[k] = clip(v, PROGRESS_TEXT_MAX);
  }
  return out;
}

// UPDATED_FIELDS and UPDATED_PATCH_FIELDS are the task_updated fields a
// pass-through keeps, for the reason STARTED_FIELDS gives.
const UPDATED_FIELDS = [
  "type",
  "subtype",
  "task_id",
  "run_id",
  "uuid",
  "session_id",
] as const;
const UPDATED_PATCH_FIELDS = ["status", "is_backgrounded", "end_time"] as const;

// compactUpdated is what a task_updated pass-through carries: at most 15.5 KB
// as JSON with ids of a usual length (error 12000 bytes, description 3000), and
// never over the size cap.
export function compactUpdated(
  m: Extract<SDKMessage, { subtype: "task_updated" }>,
): Record<string, unknown> {
  const src = m as unknown as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const k of UPDATED_FIELDS) {
    if (src[k] !== undefined) out[k] = src[k];
  }
  const p = src.patch;
  if (typeof p === "object" && p !== null) {
    const ps = p as Record<string, unknown>;
    const patch: Record<string, unknown> = {};
    for (const k of UPDATED_PATCH_FIELDS) {
      if (ps[k] !== undefined) patch[k] = ps[k];
    }
    if (typeof ps.description === "string")
      patch.description = clip(ps.description, PROGRESS_TEXT_MAX);
    if (typeof ps.error === "string") {
      patch.error = clipSummary(ps.error, {
        ...out,
        patch: { ...patch, error: "" },
      });
    }
    out.patch = patch;
  }
  return out;
}

// answeredMessages are the uuids of the user messages a result, or any other
// frame Claude Code stamps, answers.
export function answeredMessages(m: SDKMessage): string[] {
  const echo = m as {
    user_message_uuid?: string;
    user_message_uuids?: string[];
  };
  return (
    echo.user_message_uuids ??
    (echo.user_message_uuid ? [echo.user_message_uuid] : [])
  );
}

export class Translator {
  private readonly cfg: TranslatorConfig;
  private readonly now: () => number;
  // The open stream message per stream: the main thread ("") and each
  // subagent (its parent tool id) stream separately.
  private readonly streamMessages = new Map<string, string>();
  private readonly blockCounts = new Map<string, number>();
  private readonly openTools = new Map<string, OpenTool>();
  // liveTasks: the launching call per task that has not ended.
  private readonly liveTasks = new Map<string, string>();
  private readonly todos: TodoList;
  private costTotal: number | undefined;
  // modelTotals is the cumulative modelUsage as of the last result that set
  // it, before one what the session starts from; undefined while unknown.
  private modelTotals: Record<string, ModelTotals> | undefined;
  // unchecked: modelTotals is the host's word (priorModelUsage), which no
  // result has confirmed yet (continues).
  private unchecked = false;
  // uncosted: modelTotals is the empty baseline of a resume with no earlier
  // cost, which no result has confirmed or billed past yet.
  private uncosted = false;
  // echoes: Claude Code stamps frames with the uuid of the user message
  // they answer (user_message_uuid); once seen, a result without the stamp
  // belongs to a turn it started itself.
  private echoes = false;
  // initSeen: a system/init came since the last result. Claude Code sends
  // one right before the request status of every turn it begins by itself;
  // a status without it opens no turn (selfStarted).
  private initSeen = false;
  // taskProgress per task id: when its last task_progress pass-through went
  // out and the newest one held back since (progress).
  private readonly taskProgress = new Map<
    string,
    { sentAt: number; held?: EventDraft }
  >();
  // thinking: the thinking phase that has its estimate in the log, by its
  // turn. Claude Code sends several estimates a second and the timeline reads
  // only that one came: the rest of a phase is dropped (measured: 78 % of a
  // long session's log).
  private thinking: { turn?: Turn } | undefined;
  // context is the last context.updated of the main conversation, its size
  // with the limit it went out with. A new query resumes the same
  // conversation, so endQuery keeps it.
  private context: ContextUsage | undefined;
  // work is what turn.work and turn.ended.work are built from.
  private readonly work = new WorkLog();

  constructor(cfg: TranslatorConfig) {
    this.cfg = cfg;
    this.now = cfg.now ?? Date.now;
    this.todos = new TodoList(cfg.resumed !== true);
    this.costTotal = cfg.priorCostUsd;
    // A session that was not resumed has done nothing yet, so its baseline is
    // empty. A resumed one runs in a fresh SDK process whose modelUsage still
    // holds the earlier turns: its baseline is what they used. When that is
    // unknown it has none until a result sets one. Except when no earlier turn
    // reported a cost (priorCostUsd 0): costDelta then bills the first
    // result's whole total to its turn, so its models count from an empty
    // baseline too, else the cost stands with no model to carry it (a turn the
    // host ended, such as an expired question, reports nothing). That reads 0
    // as "no cost reported": Claude Code prices every model it bills, so
    // earlier turns that all reported exactly 0 are not expected.
    if (cfg.resumed !== true) this.modelTotals = {};
    else if (cfg.priorModelUsage !== undefined) {
      this.modelTotals = priorTotals(cfg.priorModelUsage);
      this.unchecked = true;
    } else if (cfg.priorCostUsd === 0) {
      this.modelTotals = {};
      this.uncosted = true;
    }
  }

  // progress is a task_progress's pass-through, at most one per task per
  // TASK_PROGRESS_INTERVAL_MS: a workflow reports every step of every agent,
  // and each pass-through is a line in the log. One within the interval is
  // held, replacing the one held before; the next one that passes makes it
  // stale, else it goes out once the interval is over (flushProgress) or
  // before the task's notification.
  private progress(
    m: Extract<SDKMessage, { subtype: "task_progress" }>,
  ): EventDraft | undefined {
    const d = passthrough(messageName(m), compactProgress(m), m.tool_use_id);
    const now = this.now();
    const last = this.taskProgress.get(m.task_id);
    if (last !== undefined && now - last.sentAt < TASK_PROGRESS_INTERVAL_MS) {
      last.held = d;
      return undefined;
    }
    this.taskProgress.set(m.task_id, { sentAt: now });
    return d;
  }

  // progressDue is when the earliest held task_progress may go out, or
  // undefined when none is held.
  progressDue(): number | undefined {
    let due: number | undefined;
    for (const p of this.taskProgress.values()) {
      if (p.held === undefined) continue;
      const at = p.sentAt + TASK_PROGRESS_INTERVAL_MS;
      if (due === undefined || at < due) due = at;
    }
    return due;
  }

  // flushProgress returns the held task_progress pass-throughs whose
  // interval is over, counting each sent now.
  flushProgress(): EventDraft[] {
    const now = this.now();
    const out: EventDraft[] = [];
    for (const p of this.taskProgress.values()) {
      if (p.held === undefined) continue;
      if (now - p.sentAt < TASK_PROGRESS_INTERVAL_MS) continue;
      out.push(p.held);
      p.sentAt = now;
      p.held = undefined;
    }
    return out;
  }

  // contextUsage is tokens with the limit the session knows now.
  private contextUsage(tokens: number): ContextUsage {
    const u: ContextUsage = { tokens };
    const limit = this.cfg.contextLimit?.();
    if (limit !== undefined && Number.isFinite(limit) && limit > 0) {
      const l = Math.round(limit);
      if (l > 0) u.limit = l;
    }
    return u;
  }

  // report records u as the last reported value and is its context.updated.
  private report(u: ContextUsage): EventDraft {
    this.context = u;
    return draft("context.updated", { ...u });
  }

  // contextChanged is the context.updated for a context of tokens, or
  // undefined when neither the size nor the limit differs from the last
  // report, or there is no size.
  private contextChanged(tokens: number): EventDraft | undefined {
    const t = Math.round(tokens);
    if (!(t > 0)) return undefined;
    const u = this.contextUsage(t);
    const last = this.context;
    if (
      last !== undefined &&
      last.tokens === u.tokens &&
      last.limit === u.limit
    )
      return undefined;
    return this.report(u);
  }

  // contextLimitChanged is the context.updated for a limit that changed
  // since the last report (it came after the answer, or the model changed),
  // with the size reported last; undefined while no size is known or the
  // limit is the same.
  contextLimitChanged(): EventDraft | undefined {
    const last = this.context;
    if (last === undefined) return undefined;
    const u = this.contextUsage(last.tokens);
    if (u.limit === last.limit) return undefined;
    return this.report(u);
  }

  // endQuery forgets the tasks' progress: the tasks went with the query, and
  // their ends (real or synthetic) say the rest. So did its messages: their
  // block counts go too. Its model calls stay for the next turn that ends with
  // a result, as their cost does; its unseen tasks ran up to now. No result
  // comes for a call still open: the drafts returned end each as interrupted.
  endQuery(): EventDraft[] {
    this.taskProgress.clear();
    this.blockCounts.clear();
    this.liveTasks.clear();
    this.work.endTasks(this.now());
    return this.interruptTools(true);
  }

  // topTool is the top-level tool call that parent runs under, parent itself
  // when it is one; undefined for the main thread.
  private topTool(parent: string | null | undefined): string | undefined {
    let top = parent || undefined;
    while (top !== undefined) {
      const up = this.openTools.get(top)?.parentTool;
      if (up === undefined) break;
      top = up;
    }
    return top;
  }

  // countCall takes one frame of a model call into the turn's work.
  private countCall(
    id: unknown,
    model: unknown,
    usage: unknown,
    parent: string | null,
  ): void {
    if (typeof id !== "string") return;
    if (this.work.update(id, usage)) return;
    const name = realModel(model);
    if (name === undefined) return;
    this.work.start(id, name, this.topTool(parent), this.now(), usage);
  }

  // workAdded is the turn.work with what was measured since the last one, or
  // undefined with nothing new. Only for an open turn: the caller knows it.
  workAdded(): EventDraft | undefined {
    const work = this.work.added();
    return work.length > 0 ? draft("turn.work", { work }) : undefined;
  }

  // unseenStarted remembers a forked skill's task: its model calls never
  // arrive, only the task's start and end.
  private unseenStarted(
    m: Extract<SDKMessage, { subtype: "task_started" }>,
  ): void {
    if (m.task_type !== "local_agent" || m.skip_transcript !== true) return;
    const tool =
      m.tool_use_id === undefined
        ? undefined
        : this.openTools.get(m.tool_use_id);
    this.work.startTask(
      m.task_id,
      tool?.model,
      this.topTool(tool?.parentTool),
      this.now(),
    );
  }

  // selfStarted: m opens a turn Claude Code began by itself (a background
  // task ended, a wake-up). Its request status names the user messages it
  // answers; one that names none answers nobody. A CLI that never stamped a
  // frame gives no way to tell, so it never counts. A status alone is not
  // enough either: such a turn always begins with a system/init right before
  // its status, and a stray status without one would open a turn nothing
  // ends. Reads no state it changes: the session asks before it translates
  // m (the init mark was set translating the init before it).
  selfStarted(m: SDKMessage): boolean {
    if (m.type !== "system" || m.subtype !== "status") return false;
    if (m.status !== "requesting" || !this.echoes || !this.initSeen) {
      return false;
    }
    const echo = m as {
      user_message_uuid?: unknown;
      user_message_uuids?: unknown;
    };
    if (typeof echo.user_message_uuid === "string") return false;
    return !(
      Array.isArray(echo.user_message_uuids) &&
      echo.user_message_uuids.length > 0
    );
  }

  translate(m: SDKMessage, turn?: Turn): Translation {
    const estimate = messageName(m) === THINKING_TOKENS;
    if (
      estimate &&
      this.thinking !== undefined &&
      this.thinking.turn === turn
    ) {
      return { drafts: [], endsTurn: false };
    }
    const t = this.map(m, turn);
    if (estimate) this.thinking = { turn };
    else t.drafts.forEach((d) => this.emitted(d));
    return t;
  }

  // emitted hears every draft the session writes, also those translate never
  // returned (a permission, question or plan request, the row of a message
  // the mapping failed on): one that shows something else than thinking ends
  // the phase, so the next estimate is logged and brings the indicator back.
  emitted(d: EventDraft): void {
    if (endsThinking(d)) this.thinking = undefined;
  }

  private map(m: SDKMessage, turn?: Turn): Translation {
    const echo = m as {
      user_message_uuid?: unknown;
      user_message_uuids?: unknown;
    };
    if (
      typeof echo.user_message_uuid === "string" ||
      Array.isArray(echo.user_message_uuids)
    ) {
      this.echoes = true;
    }
    if (m.type === "system" && m.subtype === "init") this.initSeen = true;
    if (m.type === "result") this.initSeen = false;
    switch (m.type) {
      case "assistant":
        return { drafts: this.assistant(m, turn), endsTurn: false };
      case "user":
        return { drafts: this.user(m, turn), endsTurn: false };
      case "stream_event":
        return { drafts: this.stream(m), endsTurn: false };
      case "result":
        return this.result(m, turn);
      case "tool_progress":
        return {
          drafts: [
            draft(
              "tool.progress",
              {
                toolId: m.tool_use_id,
                elapsedMs: Math.round(m.elapsed_time_seconds * 1000),
              },
              m.parent_tool_use_id,
            ),
          ],
          endsTurn: false,
        };
      case "rate_limit_event": {
        const i = m.rate_limit_info;
        const windows = (
          i as {
            unifiedWindows?: Record<
              string,
              { resetsAt?: number; utilization?: number } | undefined
            >;
          }
        ).unifiedWindows;
        const own = windows?.[i.rateLimitType ?? ""];
        const params = {
          rateLimitType: i.rateLimitType,
          resetsAt: i.resetsAt ?? own?.resetsAt,
          utilization: i.utilization ?? own?.utilization,
          surpassedThreshold: i.surpassedThreshold,
        };
        // The notice names one window; the ledger reads the others from the
        // message (hidden), or they would stand still while one warns.
        const all =
          windows && Object.keys(windows).length > 0
            ? [passthrough(messageName(m), m)]
            : [];
        if (i.status === "rejected") {
          return {
            drafts: [notice("rate_limited", "error", params), ...all],
            endsTurn: false,
          };
        }
        if (i.status === "allowed_warning") {
          return {
            drafts: [notice("rate_limit_warning", "warning", params), ...all],
            endsTurn: false,
          };
        }
        break;
      }
      case "auth_status":
        if (m.error !== undefined) {
          return {
            drafts: [notice("auth_required", "error", { error: m.error })],
            endsTurn: false,
          };
        }
        break;
      case "system":
        switch (m.subtype) {
          case "init":
            return {
              drafts: [
                draft("session.started", {
                  provider: "claude",
                  ...(this.cfg.claudeAuth !== undefined && {
                    claudeAuth: this.cfg.claudeAuth,
                  }),
                  model: m.model,
                  mode: fromSDKMode(m.permissionMode) ?? this.cfg.mode(),
                  ...(this.cfg.modeCap?.() !== undefined && {
                    modeCap: this.cfg.modeCap(),
                  }),
                  providerSessionId: m.session_id,
                  cwd: m.cwd,
                  ...((m.tools?.length ?? 0) > 0 && { tools: m.tools }),
                  ...((m.mcp_servers?.length ?? 0) > 0 && {
                    mcpServers: m.mcp_servers.map((s) => s.name),
                  }),
                }),
              ],
              endsTurn: false,
            };
          case "compact_boundary": {
            const c = m.compact_metadata;
            const drafts = [
              notice("context_compacted", "info", {
                trigger: c.trigger,
                preTokens: c.pre_tokens,
                postTokens: c.post_tokens,
              }),
            ];
            // The compaction set the context's size: reported even when it
            // happens to match the last value.
            const post = Math.round(numOf(c.post_tokens) ?? 0);
            if (post > 0) drafts.push(this.report(this.contextUsage(post)));
            return { drafts, endsTurn: false };
          }
          case "api_retry":
            return {
              drafts: [
                notice("api_retry", "warning", {
                  attempt: m.attempt,
                  maxRetries: m.max_retries,
                  retryDelayMs: m.retry_delay_ms,
                  errorStatus: m.error_status,
                  error: m.error,
                }),
              ],
              endsTurn: false,
            };
          case "status": {
            const drafts: EventDraft[] = [];
            const mode = fromSDKMode(m.permissionMode);
            if (mode !== undefined && mode !== this.cfg.mode()) {
              drafts.push(draft("session.settings", { mode }));
            }
            if (m.compact_result === "failed") {
              drafts.push(
                notice("context_compaction_failed", "warning", {
                  error: m.compact_error,
                }),
              );
            }
            // A bare status (compacting, requesting, null) is the CLI's own
            // activity indicator: Flow shows the turn as working already.
            return { drafts, endsTurn: false };
          }
          case "task_progress": {
            // The call's row ticks with tool.progress; the task's row reads
            // its counts (usage) from the pass-through.
            const drafts: EventDraft[] = [];
            if (m.tool_use_id !== undefined) {
              drafts.push(
                draft("tool.progress", {
                  toolId: m.tool_use_id,
                  elapsedMs: m.usage.duration_ms,
                }),
              );
            }
            const p = this.progress(m);
            if (p !== undefined) drafts.push(p);
            return { drafts, endsTurn: false };
          }
          case "task_started":
          case "task_notification": {
            // Subagent and background task bookends, under the call that
            // started the task: the UI's fold shows them on that call's row
            // (docs/events.md, pass-through exceptions). A progress held
            // back goes out before the task's end, so the last one is never
            // lost.
            if (m.subtype === "task_started") {
              this.unseenStarted(m);
              if (m.tool_use_id !== undefined)
                this.liveTasks.set(m.task_id, m.tool_use_id);
              return {
                drafts: [
                  passthrough(messageName(m), compactStarted(m), m.tool_use_id),
                ],
                endsTurn: false,
              };
            }
            const drafts = this.endTask(m.task_id);
            const held = this.taskProgress.get(m.task_id)?.held;
            if (held !== undefined) drafts.push(held);
            this.taskProgress.delete(m.task_id);
            drafts.push(
              passthrough(
                messageName(m),
                compactNotification(m),
                m.tool_use_id,
              ),
            );
            return { drafts, endsTurn: false };
          }
          case "task_updated": {
            const drafts = TASK_END_STATES.has(String(m.patch?.status))
              ? this.endTask(m.task_id)
              : [];
            drafts.push(passthrough(messageName(m), compactUpdated(m)));
            return { drafts, endsTurn: false };
          }
        }
        break;
    }
    return { drafts: [passthrough(messageName(m), m)], endsTurn: false };
  }

  private stream(m: SDKPartialAssistantMessage): EventDraft[] {
    const e = m.event as { type: string } & Record<string, unknown>;
    const stream = m.parent_tool_use_id ?? "";
    if (e.type === "message_start") {
      const msg = obj(e.message);
      if (typeof msg?.id === "string") this.streamMessages.set(stream, msg.id);
      this.countCall(msg?.id, msg?.model, msg?.usage, m.parent_tool_use_id);
      if (stream === "" && typeof msg?.id === "string")
        this.work.streaming(msg.id);
      return [];
    }
    if (e.type === "message_delta") {
      const id = this.streamMessages.get(stream);
      if (id !== undefined) this.work.update(id, e.usage);
      return [];
    }
    if (e.type === "content_block_delta") {
      const delta = e.delta as { type?: unknown; text?: unknown } | undefined;
      if (delta?.type === "text_delta" && typeof delta.text === "string") {
        const block = `${this.streamMessages.get(stream) ?? m.uuid}:${String(e.index)}`;
        return [
          draft(
            "assistant.text_delta",
            { blockId: block, text: delta.text },
            m.parent_tool_use_id,
          ),
        ];
      }
      return [];
    }
    if (e.type === "message_stop") {
      this.streamMessages.delete(stream);
      if (stream === "") this.work.streaming(undefined);
    }
    if (FRAMING_STREAM_EVENTS.has(e.type)) return [];
    return [passthrough(`stream_event/${e.type}`, m, m.parent_tool_use_id)];
  }

  private assistant(m: SDKAssistantMessage, turn?: Turn): EventDraft[] {
    const out: EventDraft[] = [];
    const parent = m.parent_tool_use_id;
    const msg = m.message;
    const content = (Array.isArray(msg.content)
      ? msg.content
      : []) as unknown as Block[];
    this.countCall(msg.id, msg.model, msg.usage, parent);
    // While a response streams the CLI sends one assistant message per
    // finished block, all with the same message id: the block index is the
    // number of blocks of that message seen before, as in the stream events.
    const base = this.blockCounts.get(msg.id) ?? 0;
    // Newest last: only the few messages streaming now (the main thread's,
    // each subagent's) come again, so the oldest go past MAX_BLOCK_COUNTS.
    this.blockCounts.delete(msg.id);
    this.blockCounts.set(msg.id, base + content.length);
    if (this.blockCounts.size > MAX_BLOCK_COUNTS) {
      this.blockCounts.delete(this.blockCounts.keys().next().value as string);
    }
    content.forEach((b, i) => {
      const blockId = `${msg.id}:${base + i}`;
      switch (b.type) {
        case "text":
          out.push(
            draft(
              "assistant.text",
              { blockId, text: String(b.text ?? "") },
              parent,
            ),
          );
          return;
        case "thinking": {
          // A subagent's thinking is not logged: it is the bulk of a log, and
          // the subagent's calls and text already tell what it did.
          if (parent) return;
          const { text, truncated } = cutThinking(String(b.thinking ?? ""));
          out.push(
            draft("assistant.thinking", {
              blockId,
              text,
              ...(truncated && { truncated }),
            }),
          );
          return;
        }
        case "tool_use":
        case "server_tool_use":
        case "mcp_tool_use":
          out.push(...this.toolStarted(b, parent, realModel(msg.model)));
          return;
      }
      if (
        b.type.endsWith("_tool_result") &&
        typeof b.tool_use_id === "string"
      ) {
        // A server tool's result inside the assistant message: its blocks
        // (search results, fetched pages) are structured, kept as rawResult.
        const failed =
          typeof (b.content as { type?: unknown } | null)?.type === "string" &&
          String((b.content as { type: string }).type).endsWith("_error");
        const fin = this.toolFinished(
          b.tool_use_id,
          b.content,
          undefined,
          failed,
          parent,
          turn,
        );
        const data = fin[0].data as ToolFinished;
        if (b.content !== undefined && data.rawResult === undefined) {
          const c = capJSON(b.content);
          data.rawResult = c.value;
          if (c.truncated) data.rawResultTruncated = true;
        }
        out.push(...fin);
        return;
      }
      out.push(passthrough(`assistant/${b.type}`, b, parent));
    });
    if (m.error !== undefined) {
      if (turn !== undefined) turn.lastError = m.error;
      out.push(assistantErrorNotice(m.error));
    }
    // The main conversation's size is what this answer read: its input,
    // cached or not; the output joins it with the next request. A subagent
    // has a context of its own and never reports. While a response streams
    // every message of it carries the same usage, so only a change goes out.
    const u = obj(msg.usage);
    if (parent === null && u !== undefined) {
      const ctx = this.contextChanged(
        (numOf(u.input_tokens) ?? 0) +
          (numOf(u.cache_creation_input_tokens) ?? 0) +
          (numOf(u.cache_read_input_tokens) ?? 0),
      );
      if (ctx !== undefined) out.push(ctx);
    }
    return out;
  }

  private toolStarted(
    b: Block,
    parent: string | null,
    model: string | undefined,
  ): EventDraft[] {
    const id = String(b.id);
    const name = String(b.name);
    const input =
      b.input !== null && typeof b.input === "object"
        ? (b.input as Record<string, unknown>)
        : {};
    const kind = toolKind(name);
    const data: ToolStarted = {
      toolId: id,
      name,
      kind,
      ...toolFields(name, input, this.cfg.cwd),
      // The type a subagent call asked for: read off the input as it arrived, before it is capped.
      ...subagentFields(name, input),
      // The whole input: fitDraft shortens it only when the line would
      // exceed the host's limit (inputTruncated).
      input: b.input ?? {},
    };
    this.openTools.set(id, {
      name,
      input,
      startedAt: this.now(),
      ...(parent ? { parentTool: parent } : {}),
      ...(model !== undefined && { model }),
    });
    const out = [draft("tool.started", data, parent)];
    if (name === "TodoWrite" && this.todos.fromTodoWrite(input)) {
      out.push(draft("todo.updated", { items: this.todos.snapshot() }, parent));
    } else {
      this.todos.started(id, name, input);
    }
    return out;
  }

  private user(m: SDKUserMessage, turn?: Turn): EventDraft[] {
    const content = m.message.content;
    const blocks = (Array.isArray(content)
      ? content
      : []) as unknown as Block[];
    const results = blocks.filter((b) => b.type === "tool_result");
    if (results.length === 0) {
      // The owner's own prompt echoed back is already logged as message.user.
      if (
        "isReplay" in m &&
        m.isReplay === true &&
        m.uuid !== undefined &&
        turn?.uuids.has(m.uuid)
      )
        return [];
      return [passthrough("user", withoutFileData(m), m.parent_tool_use_id)];
    }
    const out: EventDraft[] = [];
    // tool_use_result is the structured output of the message's tool call;
    // it is only unambiguous for a message with one result.
    const structured = results.length === 1 ? m.tool_use_result : undefined;
    for (const b of results) {
      out.push(
        ...this.toolFinished(
          String(b.tool_use_id),
          b.content,
          structured,
          b.is_error === true,
          m.parent_tool_use_id,
          turn,
        ),
      );
    }
    const rest = blocks.filter((b) => b.type !== "tool_result");
    if (rest.length > 0) {
      out.push(
        passthrough(
          "user",
          withoutFileData({ ...m, message: { ...m.message, content: rest } }),
          m.parent_tool_use_id,
        ),
      );
    }
    return out;
  }

  private toolFinished(
    id: string,
    content: unknown,
    structured: unknown,
    isError: boolean,
    parent: string | null,
    turn?: Turn,
  ): EventDraft[] {
    const open = this.openTools.get(id);
    this.openTools.delete(id);
    let status: ToolStatus = "ok";
    if (turn?.denied.has(id)) status = "denied";
    else if (isError) status = turn?.interrupted ? "interrupted" : "error";
    else if (
      (structured as { interrupted?: unknown } | undefined)?.interrupted ===
      true
    ) {
      status = "interrupted";
    }
    const data: ToolFinished = { toolId: id, status };
    const text = outputText(content);
    if (text !== "") {
      const o = cutHeadTail(text);
      data.output = o.text;
      if (o.truncated) data.outputTruncated = true;
    }
    if (open !== undefined && hasStructuredResult(toolKind(open.name))) {
      // A subagent's calls come without tool_use_result: an edit's lines
      // are read off its input then.
      const facts =
        resultFacts(open.name, structured) ??
        (status === "ok" ? inputFacts(open.name, open.input) : undefined);
      if (facts !== undefined) data.result = facts;
    } else if (structured !== null && typeof structured === "object") {
      const c = capJSON(structured);
      data.rawResult = c.value;
      if (c.truncated) data.rawResultTruncated = true;
    }
    if (
      open !== undefined &&
      status === "error" &&
      toolKind(open.name) === "bash"
    ) {
      // Claude Code reports a command's non-zero exit only as is_error plus
      // this first line; a timeout or a command that never ran has no such
      // line and stays a plain error.
      const m = /^Exit code (\d+)(?:\n|$)/.exec(text);
      if (m !== null) data.result = { exitCode: Number(m[1]) };
    }
    if (
      open !== undefined &&
      status === "ok" &&
      toolKind(open.name) === "bash"
    ) {
      // A shell that ran gh pr create names the pull request it opened in
      // its output: the one fact its row can show. The rule reads the output
      // before it is cut, since the URL can sit past the bound.
      const command = toolFields(open.name, open.input, this.cfg.cwd).command;
      const pr =
        command === undefined ? undefined : pullRequestRef(command, text);
      if (pr !== undefined) data.result = { ...data.result, pullRequest: pr };
    }
    if (open !== undefined)
      data.durationMs = Math.max(0, Math.round(this.now() - open.startedAt));
    const cwd = this.cfg.bashCwd?.(id);
    if (
      cwd !== undefined &&
      open !== undefined &&
      toolKind(open.name) === "bash"
    )
      data.cwd = cwd;
    const under = parent ?? open?.parentTool;
    const out = [draft("tool.finished", data, under)];
    if (turn !== undefined && under === undefined) {
      const work = this.workAdded();
      if (work !== undefined) out.push(work);
    }
    if (
      open !== undefined &&
      this.todos.finished(
        id,
        open.name,
        open.input,
        structured,
        status === "ok",
      )
    ) {
      out.push(
        draft(
          "todo.updated",
          { items: this.todos.snapshot() },
          parent ?? open.parentTool,
        ),
      );
    }
    return out;
  }

  // closeOpenTools ends every tool call still open as interrupted: the turn
  // ends without their results, and without one of its own, so the work
  // measured so far goes out here.
  closeOpenTools(): EventDraft[] {
    const top = [...this.openTools.values()].some(
      (t) => t.parentTool === undefined,
    );
    const out = this.interruptTools(true);
    const work = top ? this.workAdded() : undefined;
    if (work !== undefined) out.push(work);
    return out;
  }

  // endTask forgets a task that ended and ends the calls it left open.
  private endTask(taskId: string): EventDraft[] {
    this.work.endTask(taskId, this.now());
    const launch = this.liveTasks.get(taskId);
    if (launch === undefined) return [];
    this.liveTasks.delete(taskId);
    return this.interrupt(
      [...this.openTools].filter(
        ([, t]) => this.runsUnder(t, new Set([launch])) && !this.outlives(t),
      ),
    );
  }

  // interruptTools ends the open calls as interrupted: all of them, or at a
  // result only those that end with the turn.
  private interruptTools(all: boolean): EventDraft[] {
    return this.interrupt(
      [...this.openTools].filter(([, t]) => all || !this.outlives(t)),
    );
  }

  // outlives: t belongs to a live background task, so it runs on after the
  // turn and its result still comes.
  private outlives(t: OpenTool): boolean {
    return this.runsUnder(t, new Set(this.liveTasks.values()));
  }

  // runsUnder: t runs under one of the launching calls, at any depth, and
  // that call has its result already: the task went to the background. A
  // foreground subagent's launching call is open as long as it runs.
  private runsUnder(t: OpenTool, launches: Set<string>): boolean {
    let up = t.parentTool;
    while (up !== undefined) {
      const open = this.openTools.get(up);
      if (open === undefined) return launches.has(up);
      up = open.parentTool;
    }
    return false;
  }

  private interrupt(calls: [string, OpenTool][]): EventDraft[] {
    const out: EventDraft[] = [];
    for (const [id, t] of calls) {
      this.openTools.delete(id);
      this.cfg.bashCwd?.(id);
      this.todos.forget(id);
      out.push(
        draft(
          "tool.finished",
          {
            toolId: id,
            status: "interrupted",
            durationMs: Math.max(0, Math.round(this.now() - t.startedAt)),
          },
          t.parentTool,
        ),
      );
    }
    return out;
  }

  // belongs: the result answers the turn's message. The SDK stamps a
  // result with the uuids of the user messages it consumed; it leaves the
  // stamp out on a turn without a client uuid (one Claude Code started
  // itself), on a crashed worker's zeroed result, and in older CLIs. So an
  // unstamped result is the running turn's only when it is zeroed or this
  // CLI has never stamped a frame. Never one of a task notification's run
  // (origin), zeroed or not: a resumed process answers the notice that
  // closed a background task of the last one before the owner's message
  // starts, maybe before any lifecycle frame and with nothing stamped yet.
  // Without an origin, the lifecycle tells: not before the turn's queued
  // message started. A turn Claude Code began itself has no uuid to echo:
  // the unstamped result is its own, a stamped one is not.
  private belongs(m: SDKResultMessage, turn: Turn): boolean {
    if ((turn.unsent ?? 0) > 0) return false;
    const uuids = answeredMessages(m);
    if (turn.provider === true) return uuids.length === 0;
    if (uuids.length > 0) {
      if (
        turn.unread !== undefined &&
        !turn.interrupted &&
        !uuids.includes(turn.unread)
      )
        return false;
      return uuids.some((u) => turn.uuids.has(u));
    }
    if (m.origin?.kind === "task-notification") return false;
    if (zeroed(m)) return true;
    return turn.unstarted !== true && !this.echoes;
  }

  private result(m: SDKResultMessage, turn?: Turn): Translation {
    if (turn === undefined || !this.belongs(m, turn)) {
      // No turn to end: a CLI that does not stamp its frames started one the
      // session could not announce, or the session took none while it shuts
      // down; or the result answers another turn. It is shown as is. The
      // totals stay where they are: its spend is counted in the next turn
      // that ends, the only place the contract has for it.
      return { drafts: [passthrough("result", m)], endsTurn: false };
    }
    // A zeroed result (crash, startup failure) says nothing about the spend:
    // the totals stay, and the turn reports no cost.
    const zero = zeroed(m);
    const spend = zero ? undefined : this.costDelta(m.total_cost_usd);
    const cost = spend?.costUsd;
    // snap is this result's cumulative modelUsage; an empty object is none: an
    // interrupted result can carry one, and adopting it would read as "the
    // session did nothing so far" for every turn after it.
    const snap =
      zero ||
      m.modelUsage === null ||
      typeof m.modelUsage !== "object" ||
      Object.keys(m.modelUsage).length === 0
        ? undefined
        : m.modelUsage;
    // Only the cost total's restart (see costDelta) is one. The SDK may
    // recount a single counter of a model; treating that as a restart
    // reported the session's lifetime usage a second time.
    const reset = spend?.reset === true;
    // The empty baseline of a resume with no earlier cost holds only while
    // the cost total has billed nothing past it: a result that bills a cost
    // without a modelUsage leaves no baseline, so the next one is not listed
    // with that spend in it a second time.
    if (this.uncosted && (reset || snap !== undefined)) this.uncosted = false;
    else if (this.uncosted && cost !== undefined && cost > 0) {
      this.uncosted = false;
      this.modelTotals = undefined;
    }
    // The baseline before this result: the turn's model reads it, and only
    // then is it extended.
    let prev = this.modelTotals;
    if (this.unchecked && (reset || snap !== undefined)) {
      this.unchecked = false;
      if (snap !== undefined && !reset && !continues(prev ?? {}, snap))
        prev = undefined;
    }
    let model: string | undefined;
    let models: ModelUsage[] = [];
    if (snap === undefined) {
      // No models this turn, and the baseline stays exactly as it is. After a
      // restart of the cost total its entries belong to totals that no longer
      // exist, so they go.
      if (reset) this.modelTotals = {};
    } else if (reset) {
      // The cost total restarted (/clear): every model counts from zero, and
      // this result's totals are the new baseline. That holds with no
      // baseline too: the totals fell below the earlier cost, so they are
      // this turn's own work, not the session's earlier work.
      models = modelUsageDelta(prev ?? {}, snap, true);
      model = entryModel(models);
      this.modelTotals = snap;
    } else if (prev === undefined) {
      // No baseline yet (a resumed session whose earlier usage is unknown, or
      // not what this process counts on from): this result's totals hold the
      // session's earlier work, so they only become the baseline.
      model = turnModel(snap);
      this.modelTotals = snap;
    } else {
      // Differences to the baseline. The baseline is merged, not replaced: a
      // model this result does not list keeps its entry for the next turn.
      models = modelUsageDelta(prev, snap, false);
      model = entryModel(models);
      this.modelTotals = { ...prev, ...snap };
    }
    const t: TurnEnded = { outcome: "completed", durationMs: m.duration_ms };
    if (m.subtype === "success") {
      if (m.is_error) {
        t.outcome = "error";
        t.errorCode = turn.lastError ?? "provider_error";
      }
    } else if (m.subtype === "error_during_execution") {
      if (turn.interrupted) t.outcome = "interrupted";
      else {
        t.outcome = "error";
        t.errorCode = turn.lastError ?? "execution";
      }
    } else {
      t.outcome = "error";
      t.errorCode = RESULT_ERRORS[m.subtype] ?? String(m.subtype);
    }
    const usage = mapUsage(m.usage);
    if (usage !== undefined) t.usage = usage;
    if (cost !== undefined) t.costUsd = cost;
    if (models.length > 0) t.models = models;
    if (snap !== undefined && this.modelTotals !== undefined)
      t.modelTotals = reportTotals(this.modelTotals);
    // A zeroed result reports no cost: its calls wait for the turn that does.
    const work = zero ? [] : this.work.take(this.now());
    if (work.length > 0) t.work = work;
    if (this.context !== undefined) t.context = { ...this.context };
    if (model !== undefined) {
      t.provider = "claude";
      t.model = model;
    }
    // The end of a turn the session announced is marked: the host may have
    // dropped the announcement for a turn of the owner's, and this end must
    // not close that one. A turn a message joined is the owner's: unmarked.
    if (turn.provider === true) t.origin = "provider";
    return {
      // No turn.work with it: turn.ended carries the whole turn's.
      drafts: [...this.interruptTools(false), draft("turn.ended", t)],
      endsTurn: true,
    };
  }

  // costDelta is this result's share of the SDK's cumulative total_cost_usd.
  // Only a clear drop below the last total is a reset (/clear) and counts from
  // zero: a total a hair below it (the host's rounded sum after a resume, or
  // float noise) is no spend, never the whole session billed again. A reset
  // restarted the totals the modelUsage lives in, so it is reported as well.
  private costDelta(total: unknown): { costUsd?: number; reset: boolean } {
    if (typeof total !== "number") return { reset: false };
    const prev = this.costTotal;
    this.costTotal = total;
    if (prev === undefined) return { reset: false };
    if (total < prev - COST_TOLERANCE)
      return { costUsd: round(total), reset: true };
    return { costUsd: round(Math.max(0, total - prev)), reset: false };
  }
}

// MAX_WORK bounds the entries of a work list, MAX_CALLS the model calls
// held one by one until a turn ends, MAX_UNSEEN the unseen tasks held.
export const MAX_WORK = 500;
export const MAX_CALLS = 2000;
const MAX_UNSEEN = 100;

// TASK_END_STATES are the task_updated states a task does not leave.
const TASK_END_STATES = new Set(["completed", "failed", "killed"]);

// realModel is a message's model id, or undefined when it names none: Claude
// Code marks the messages it writes itself, without a model call.
function realModel(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" && v !== "<synthetic>"
    ? v
    : undefined;
}

type Lanes = Required<
  Pick<
    TurnWork,
    | "inputTokens"
    | "outputTokens"
    | "cacheReadTokens"
    | "cacheWriteTokens"
    | "cacheWrite1hTokens"
  >
>;

const LANES = [
  "inputTokens",
  "outputTokens",
  "cacheReadTokens",
  "cacheWriteTokens",
  "cacheWrite1hTokens",
] as const satisfies readonly (keyof Lanes)[];

function lanesOf(usage: unknown): Lanes {
  const u = obj(usage);
  return {
    inputTokens: num(u?.input_tokens),
    outputTokens: num(u?.output_tokens),
    cacheReadTokens: num(u?.cache_read_input_tokens),
    cacheWriteTokens: num(u?.cache_creation_input_tokens),
    cacheWrite1hTokens: num(obj(u?.cache_creation)?.ephemeral_1h_input_tokens),
  };
}

// WorkEntry is a model call, or several added up. top is the top-level tool
// call it ran under, undefined for the main thread; unseenMs marks a task
// whose calls the stream does not carry. calls is how many calls are in it.
interface WorkEntry {
  at: number;
  model: string;
  top?: string;
  lanes: Lanes;
  calls: number;
  unseenMs?: number;
}

function addTo(into: WorkEntry, e: WorkEntry): void {
  into.at = Math.min(into.at, e.at);
  into.calls += e.calls;
  for (const k of LANES) into.lanes[k] += e.lanes[k];
}

// addUp adds e to its (top, model) entry in sums.
function addUp(sums: Map<string, WorkEntry>, e: WorkEntry): void {
  const key = JSON.stringify([e.top ?? null, e.model]);
  const sum = sums.get(key);
  if (sum === undefined) sums.set(key, { ...e, lanes: { ...e.lanes } });
  else addTo(sum, e);
}

// mergePairs is one pass over the time-ordered list, oldest first: it merges
// main thread entries of one model in pairs, each entry at most once, until
// the list has max entries. A pair holds at most size calls. adjacent: only
// entries with no other model's main thread entry between them.
function mergePairs(
  list: readonly WorkEntry[],
  max: number,
  size: number,
  adjacent: boolean,
): WorkEntry[] {
  let over = list.length - max;
  const out: WorkEntry[] = [];
  // The entry of each model still without a partner.
  const open = new Map<string, WorkEntry>();
  for (const e of list) {
    if (over <= 0 || e.top !== undefined || e.unseenMs !== undefined) {
      out.push(e);
      continue;
    }
    const mate = open.get(e.model);
    if (adjacent) open.clear();
    if (mate !== undefined && mate.calls + e.calls <= size) {
      addTo(mate, e);
      open.delete(e.model);
      over--;
      continue;
    }
    open.set(e.model, e);
    out.push(e);
  }
  return out;
}

// shorten merges main thread entries until the list has max entries or
// nothing is left to merge. The size of a pair doubles from pass to pass, so
// the entries stay about equally large: one that swallowed hundreds of calls
// would put all their cost at its first call's time. Entries of one model with
// another's between them lie further apart in time and merge two doublings
// later than neighbours.
function shorten(list: WorkEntry[], max: number): WorkEntry[] {
  const total = list.reduce((n, e) => n + e.calls, 0);
  let out = list;
  for (let size = 2; out.length > max; size *= 2) {
    const before = out.length;
    out = mergePairs(out, max, size, true);
    out = mergePairs(out, max, size / 4, false);
    if (size / 4 >= total && out.length === before) break;
  }
  return out;
}

function noLanes(e: WorkEntry): boolean {
  return LANES.every((k) => e.lanes[k] === 0);
}

function toTurnWork({ at, model, top, lanes, unseenMs }: WorkEntry): TurnWork {
  const { cacheWrite1hTokens, ...rest } = lanes;
  return {
    at: new Date(at).toISOString(),
    model,
    ...(top !== undefined && { parentTool: top }),
    ...rest,
    ...(cacheWrite1hTokens > 0 && { cacheWrite1hTokens }),
    ...(unseenMs !== undefined && { unseenMs }),
  };
}

// WorkLog measures the model calls since the last turn end for turn.work and
// turn.ended.work (docs/events.md, "Model per turn").
class WorkLog {
  // calls by message id, oldest first.
  private readonly calls = new Map<string, WorkEntry>();
  // The calls past MAX_CALLS: the main thread's by time, merged to at most
  // MAX_WORK entries, and the subagents' added up per top and model.
  private foldedMain: WorkEntry[] = [];
  private readonly foldedSubs = new Map<string, WorkEntry>();
  // taken are the message ids of the last turn's work: a late frame of one
  // must not count the call again.
  private taken = new Set<string>();
  // Unseen tasks by task id while they run, and the ended ones.
  private readonly running = new Map<string, WorkEntry>();
  private ended: WorkEntry[] = [];
  // open is the main thread's call still streaming: its last frame carries
  // the final usage.
  private open: string | undefined;
  // What added has returned: main thread calls by message id, and the lanes
  // per top and model (addUp's key). addedLater are copies of the main
  // thread's calls folded before added saw them.
  private readonly addedCalls = new Set<string>();
  private readonly addedSubs = new Map<string, Lanes>();
  private addedLater: WorkEntry[] = [];

  // streaming notes the main thread's call that streams now, undefined once
  // its stream stopped.
  streaming(id: string | undefined): void {
    this.open = id;
  }

  // update raises a known call's lanes to what a further frame shows. The
  // highest value counts: whether an early frame carries the final numbers is
  // not measured. False: the call is not known.
  update(id: string, usage: unknown): boolean {
    if (this.taken.has(id)) return true;
    const call = this.calls.get(id);
    if (call === undefined) return false;
    const seen = lanesOf(usage);
    for (const k of LANES) call.lanes[k] = Math.max(call.lanes[k], seen[k]);
    return true;
  }

  start(
    id: string,
    model: string,
    top: string | undefined,
    at: number,
    usage: unknown,
  ): void {
    // A stream that broke off never stops: the thread's next call ends it.
    if (top === undefined && id !== this.open) this.open = undefined;
    this.calls.set(id, { at, model, top, lanes: lanesOf(usage), calls: 1 });
    if (this.calls.size <= MAX_CALLS) return;
    const [oldest, e] = this.calls.entries().next().value as [
      string,
      WorkEntry,
    ];
    this.calls.delete(oldest);
    if (e.top !== undefined) {
      addUp(this.foldedSubs, e);
      return;
    }
    if (!this.addedCalls.delete(oldest) && !noLanes(e)) {
      this.addedLater.push({ ...e, lanes: { ...e.lanes } });
      this.addedLater = shorten(this.addedLater, MAX_WORK);
    }
    this.foldedMain.push(e);
    this.foldedMain = shorten(this.foldedMain, MAX_WORK);
  }

  // startTask begins an unseen task. With no model known for its caller, the
  // last call under the same top stands in; without one it is left out.
  startTask(
    id: string,
    model: string | undefined,
    top: string | undefined,
    at: number,
  ): void {
    if (this.running.has(id)) return;
    let name = model;
    if (name === undefined) {
      for (const c of this.calls.values()) if (c.top === top) name = c.model;
    }
    if (name === undefined) return;
    this.running.set(id, {
      at,
      model: name,
      top,
      lanes: lanesOf(undefined),
      calls: 0,
    });
    if (this.running.size > MAX_UNSEEN) {
      this.endTask(this.running.keys().next().value as string, at);
    }
  }

  endTask(id: string, now: number): void {
    const task = this.running.get(id);
    if (task === undefined) return;
    this.running.delete(id);
    this.ended.push({
      ...task,
      unseenMs: Math.max(1, Math.round(now - task.at)),
    });
    // They carry no tokens: the oldest one's share goes to the others.
    if (this.ended.length > MAX_UNSEEN) this.ended.shift();
  }

  endTasks(now: number): void {
    for (const id of [...this.running.keys()]) this.endTask(id, now);
  }

  // subSums is the subagents' work since the last take, per top and model.
  private subSums(): Map<string, WorkEntry> {
    const sums = new Map<string, WorkEntry>();
    for (const e of [...this.foldedSubs.values(), ...this.calls.values()]) {
      if (e.top !== undefined && !noLanes(e)) addUp(sums, e);
    }
    return sums;
  }

  // added is the work since the last added: the main thread's calls that no
  // longer stream, each once, and what the subagents' sums grew by. take
  // still returns all of it. Unseen tasks have no tokens and wait for take.
  added(): TurnWork[] {
    const all = this.addedLater;
    this.addedLater = [];
    for (const [id, e] of this.calls) {
      if (e.top !== undefined || id === this.open) continue;
      if (this.addedCalls.has(id) || noLanes(e)) continue;
      this.addedCalls.add(id);
      // A copy: shorten adds entries up in place.
      all.push({ ...e, lanes: { ...e.lanes } });
    }
    for (const [key, sum] of this.subSums()) {
      const before = this.addedSubs.get(key);
      this.addedSubs.set(key, sum.lanes);
      const lanes = { ...sum.lanes };
      if (before !== undefined) for (const k of LANES) lanes[k] -= before[k];
      const grown = { ...sum, lanes };
      if (!noLanes(grown)) all.push(grown);
    }
    all.sort((a, b) => a.at - b.at);
    return shorten(all, MAX_WORK).map(toTurnWork);
  }

  // take is the work since the last take, which it forgets.
  take(now: number): TurnWork[] {
    this.endTasks(now);
    const all = [...this.foldedMain, ...this.calls.values()].filter(
      (e) => e.top === undefined && !noLanes(e),
    );
    all.push(...this.subSums().values(), ...this.ended);
    all.sort((a, b) => a.at - b.at);
    const list = shorten(all, MAX_WORK);
    this.taken = new Set(this.calls.keys());
    this.calls.clear();
    this.foldedMain = [];
    this.foldedSubs.clear();
    this.ended = [];
    this.addedCalls.clear();
    this.addedSubs.clear();
    this.addedLater = [];
    return list.map(toTurnWork);
  }
}

// num is an SDK number field: missing or not finite reads as 0, so a field the
// SDK leaves out is no NaN, null or absent value downstream.
function num(v: unknown): number {
  return numOf(v) ?? 0;
}

// ModelTotals is the part of a cumulative modelUsage entry the turn's numbers
// rest on.
type ModelTotals = Pick<
  SDKModelUsage,
  | "inputTokens"
  | "outputTokens"
  | "cacheReadInputTokens"
  | "cacheCreationInputTokens"
> & { costUSD: number | undefined };

// continues: the snapshot counts on from the baseline. Cumulative totals only
// grow, so a process that counts from zero or from another point shows as a
// missing model or a lower counter. That covers a /clear earlier in the
// session too, whose effect on a resumed process's totals is not measured.
function continues(
  baseline: Record<string, ModelTotals>,
  snap: Record<string, SDKModelUsage>,
): boolean {
  return Object.entries(baseline).every(([model, b]) => {
    const u = snap[model];
    if (u === undefined) return false;
    const now = counters(u);
    const before = counters(b);
    return (
      now.inputTokens >= before.inputTokens &&
      now.outputTokens >= before.outputTokens &&
      now.cacheRead >= before.cacheRead &&
      now.cacheWrite >= before.cacheWrite &&
      now.cost >= before.cost - COST_TOLERANCE
    );
  });
}

// reportTotals is the cumulative usage as turn.ended.modelTotals carries it,
// priorTotals the way back.
function reportTotals(totals: Record<string, ModelTotals>): ModelUsage[] {
  return Object.entries(totals).map(([model, u]) => {
    const c = counters(u);
    const e: ModelUsage = {
      model,
      inputTokens: c.inputTokens,
      outputTokens: c.outputTokens,
      cacheReadTokens: c.cacheRead,
      cacheWriteTokens: c.cacheWrite,
    };
    if (numOf(u.costUSD) !== undefined) e.costUsd = round(c.cost);
    return e;
  });
}

function priorTotals(
  models: readonly ModelUsage[],
): Record<string, ModelTotals> {
  return Object.fromEntries(
    models.map((m) => [
      m.model,
      {
        inputTokens: m.inputTokens,
        outputTokens: m.outputTokens,
        cacheReadInputTokens: m.cacheReadTokens ?? 0,
        cacheCreationInputTokens: m.cacheWriteTokens ?? 0,
        costUSD: m.costUsd,
      },
    ]),
  );
}

// counters reads an entry's numbers.
function counters(u: ModelTotals) {
  return {
    inputTokens: num(u.inputTokens),
    outputTokens: num(u.outputTokens),
    cacheRead: num(u.cacheReadInputTokens),
    cacheWrite: num(u.cacheCreationInputTokens),
    cost: num(u.costUSD),
  };
}

// turnModel is the model with the largest cumulative cost in the totals, and
// the most output tokens on a tie; the baseline a result adopts stands for the
// session, so its totals name that turn's model.
function turnModel(usage: Record<string, SDKModelUsage>): string | undefined {
  let best: string | undefined;
  let bestCost = -1;
  let bestOut = -1;
  for (const [name, u] of Object.entries(usage)) {
    const cost = num(u.costUSD);
    const out = num(u.outputTokens);
    if (cost > bestCost || (cost === bestCost && out > bestOut)) {
      best = name;
      bestCost = cost;
      bestOut = out;
    }
  }
  return bestCost > 0 || bestOut > 0 ? best : undefined;
}

// entryModel is the turn's model among its per-model entries: the largest
// cost, and the most output tokens on a tie.
function entryModel(models: ModelUsage[]): string | undefined {
  let best: ModelUsage | undefined;
  for (const e of models) {
    const cost = e.costUsd ?? 0;
    if (
      best === undefined ||
      cost > (best.costUsd ?? 0) ||
      (cost === (best.costUsd ?? 0) && e.outputTokens > best.outputTokens)
    )
      best = e;
  }
  return best?.model;
}

// modelUsageDelta is what each model did in this result: the difference
// between the cumulative modelUsage and the baseline before it. When the cost
// total restarted (see costDelta), every model counts from zero and its
// current values are the turn's. A counter below the baseline without such a
// restart is 0 for the turn, never negative and never its full value: the SDK
// may recount one counter of a model. A model with no growth in any field did
// nothing in the turn and gets no entry. The entries need not add up to usage:
// the SDK reports that per turn on its own.
function modelUsageDelta(
  prev: Record<string, ModelTotals>,
  usage: Record<string, SDKModelUsage>,
  reset: boolean,
): ModelUsage[] {
  const out: ModelUsage[] = [];
  for (const [model, u] of Object.entries(usage)) {
    const p = prev[model];
    const now = counters(u);
    const before = p === undefined ? undefined : counters(p);
    // The turn's value of one field: the current value when the cost total
    // restarted or the baseline had no entry for it, else the difference.
    const turn = (value: number, previous: number | undefined): number =>
      reset || previous === undefined ? value : Math.max(0, value - previous);
    const inputTokens = turn(now.inputTokens, before?.inputTokens);
    const outputTokens = turn(now.outputTokens, before?.outputTokens);
    const readTokens = turn(now.cacheRead, before?.cacheRead);
    const writeTokens = turn(now.cacheWrite, before?.cacheWrite);
    const costUsd = round(turn(now.cost, before?.cost));
    if (
      inputTokens === 0 &&
      outputTokens === 0 &&
      readTokens === 0 &&
      writeTokens === 0 &&
      costUsd === 0
    )
      continue;
    const e: ModelUsage = { model, inputTokens, outputTokens };
    if (readTokens > 0) e.cacheReadTokens = readTokens;
    if (writeTokens > 0) e.cacheWriteTokens = writeTokens;
    // A numeric costUSD is reported even when it did not grow (costUsd 0);
    // absent means the provider reported no cost, which is not 0.
    if (numOf(u.costUSD) !== undefined) e.costUsd = costUsd;
    out.push(e);
  }
  return out;
}

// zeroed: an error result that carries no totals (the SDK types: "crash /
// startup-error results may carry zeroed values").
function zeroed(m: SDKResultMessage): boolean {
  if (m.subtype === "success" && !m.is_error) return false;
  if ("startup_failure_reason" in m && m.startup_failure_reason !== undefined)
    return true;
  const models = Object.values(m.modelUsage ?? {});
  return m.total_cost_usd === 0 && models.every((u) => (u.costUSD ?? 0) === 0);
}

function mapUsage(u: unknown): Usage | undefined {
  if (u === null || typeof u !== "object") return undefined;
  const o = u as Record<string, unknown>;
  const usage: Usage = {
    inputTokens: numOf(o.input_tokens) ?? 0,
    outputTokens: numOf(o.output_tokens) ?? 0,
  };
  const read = numOf(o.cache_read_input_tokens);
  if (read !== undefined) usage.cacheReadTokens = read;
  const write = numOf(o.cache_creation_input_tokens);
  if (write !== undefined) usage.cacheWriteTokens = write;
  return usage;
}

// outputText is a tool_result's content as text: a string, or its text
// blocks; other blocks (images, documents) by their type.
function outputText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content))
    return content === undefined ? "" : JSON.stringify(content);
  return content
    .map((c: unknown) => {
      const b = c as { type?: unknown; text?: unknown };
      if (b?.type === "text" && typeof b.text === "string") return b.text;
      return `[${String(b?.type ?? "content")}]`;
    })
    .join("\n");
}
