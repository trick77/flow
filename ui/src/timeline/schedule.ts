import { formatDateTime, formatTime } from "../i18n/format";
import type { ToolRow } from "./fold";

// Claude's schedule tools, by tool name: a wake-up the agent sets for itself
// (ScheduleWakeup), a scheduled prompt (CronCreate, /loop), its cancel and
// the list. Each gets its own row instead of the generic one.
const SCHEDULE_TOOLS = {
  ScheduleWakeup: "wakeup",
  CronCreate: "cronCreate",
  CronDelete: "cronDelete",
  CronList: "cronList",
} as const;

export type ScheduleTool = (typeof SCHEDULE_TOOLS)[keyof typeof SCHEDULE_TOOLS];

export function scheduleTool(name: string): ScheduleTool | undefined {
  return Object.prototype.hasOwnProperty.call(SCHEDULE_TOOLS, name)
    ? SCHEDULE_TOOLS[name as keyof typeof SCHEDULE_TOOLS]
    : undefined;
}

// One scheduled prompt as CronList's result lists it.
export interface ScheduleJob {
  id?: string;
  schedule?: string;
  prompt?: string;
  recurring?: boolean;
}

// What a schedule tool's call and result say, as far as they say it: the
// input as the agent sent it, the result as the SDK returned it (rawResult).
export interface ScheduleFacts {
  // ScheduleWakeup: the delay asked for and when it fires (epoch ms).
  delayMs?: number;
  at?: number;
  reason?: string;
  prompt?: string;
  // CronCreate: the cron expression, its readable form, whether it repeats,
  // its id and next run (epoch ms).
  cron?: string;
  humanSchedule?: string;
  recurring?: boolean;
  id?: string;
  next?: number;
  // CronList: the jobs listed.
  jobs?: ScheduleJob[];
}

const obj = (v: unknown): Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v)
    ? (v as Record<string, unknown>)
    : {};

const text = (v: unknown): string | undefined =>
  typeof v === "string" && v !== "" ? v : undefined;

const num = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isFinite(v) ? v : undefined;

const bool = (v: unknown): boolean | undefined =>
  typeof v === "boolean" ? v : undefined;

// epoch reads a time given as epoch ms or as an ISO string.
function epoch(v: unknown): number | undefined {
  const n = num(v);
  if (n !== undefined) return n;
  const s = text(v);
  if (s === undefined) return undefined;
  const ms = Date.parse(s);
  return Number.isNaN(ms) ? undefined : ms;
}

function job(v: unknown): ScheduleJob {
  const j = obj(v);
  return {
    id: text(j.id),
    schedule: text(j.humanSchedule) ?? text(j.cron),
    prompt: text(j.prompt),
    recurring: bool(j.recurring),
  };
}

// scheduleFacts reads a schedule tool's row; a field the call or result does
// not carry (a truncated input, a call still running) stays absent.
export function scheduleFacts(row: ToolRow, tool: ScheduleTool): ScheduleFacts {
  const input = obj(row.input);
  const result = obj(row.finished?.rawResult);
  const out: ScheduleFacts = {};
  switch (tool) {
    case "wakeup": {
      const delay = num(input.delaySeconds);
      if (delay !== undefined) out.delayMs = delay * 1000;
      out.at = epoch(result.scheduledFor);
      out.reason = text(input.reason);
      out.prompt = text(input.prompt);
      break;
    }
    case "cronCreate":
      out.cron = text(input.cron);
      out.humanSchedule = text(result.humanSchedule);
      out.recurring = bool(result.recurring) ?? bool(input.recurring);
      out.id = text(result.id);
      out.next = epoch(result.nextFireAt);
      out.prompt = text(input.prompt);
      break;
    case "cronDelete":
      out.id = text(input.id) ?? text(result.id);
      break;
    case "cronList":
      if (Array.isArray(result.jobs)) out.jobs = result.jobs.map(job);
      break;
  }
  for (const k of Object.keys(out) as (keyof ScheduleFacts)[]) {
    if (out[k] === undefined) delete out[k];
  }
  return out;
}

// formatWhen is a time to come or just past: the time of day when it is
// today, else date and time.
export function formatWhen(ms: number, now: number = Date.now()): string {
  const d = new Date(ms);
  const today = new Date(now);
  const sameDay =
    d.getFullYear() === today.getFullYear() &&
    d.getMonth() === today.getMonth() &&
    d.getDate() === today.getDate();
  return sameDay ? formatTime(d) : formatDateTime(d);
}
