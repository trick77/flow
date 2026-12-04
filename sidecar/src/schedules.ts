// Schedules keeps what a Claude session has scheduled to run later: session
// crons, /loop and the agent's wake-ups (docs/events.md, schedule.updated).
// The Stop hook's session_crons is the one full list and replaces it; the
// tool results between two Stop hooks add what it lacks (the readable
// schedule, the next run) and change it at once, so the owner sees a new
// schedule without waiting for the turn's end.

import type { SDKMessage } from "@anthropic-ai/claude-agent-sdk";

import type { ScheduleItem } from "./contract/events.gen.js";

// The tools whose results change the list.
const TOOLS = new Set(["CronCreate", "CronDelete", "ScheduleWakeup"]);

// Hint is a wake-up a ScheduleWakeup result announced before a Stop hook
// listed its cron: the next Stop hook gives its next run to the one-shot it
// matches.
interface Hint {
  prompt: string;
  schedule: string;
  nextAt: string;
}

interface Call {
  name: string;
  input: Record<string, unknown>;
}

function isObject(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

// rfc3339 turns an epoch ms (fractions included, as nextFireAt has them)
// into the contract's date-time.
function rfc3339(ms: unknown): string | undefined {
  if (typeof ms !== "number" || !Number.isFinite(ms)) return undefined;
  const d = new Date(ms);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

// wakeupCron is the cron Claude Code lists a wake-up under: minute and hour
// of its fire time in the process's time zone, every other field a star.
function wakeupCron(ms: number): string {
  const d = new Date(ms);
  return `${d.getMinutes()} ${d.getHours()} * * *`;
}

export class Schedules {
  private readonly now: () => number;
  private items: ScheduleItem[] = [];
  // sent: the last snapshot written, as JSON.
  private sent = "[]";
  // What the Stop hook does not carry, by item id.
  private readonly human = new Map<string, string>();
  private readonly nextAt = new Map<string, string>();
  // wakeups: the items known to be ScheduleWakeup's, which a stop of the
  // loop ends.
  private readonly wakeups = new Set<string>();
  private hints: Hint[] = [];
  // calls: the open calls of the three tools, by tool use id; the result
  // alone does not name the prompt or the cron.
  private readonly calls = new Map<string, Call>();

  constructor(now: () => number) {
    this.now = now;
  }

  // observe follows one SDK message: the calls of the three tools and their
  // results. True when a result changed the list.
  observe(m: SDKMessage): boolean {
    if (m.type !== "assistant" && m.type !== "user") return false;
    const msg: unknown = (m as { message?: unknown }).message;
    const content = isObject(msg) ? msg.content : undefined;
    if (!Array.isArray(content)) return false;
    if (m.type === "assistant") {
      for (const b of content as unknown[]) {
        if (!isObject(b) || b.type !== "tool_use") continue;
        if (typeof b.id !== "string" || typeof b.name !== "string") continue;
        if (!TOOLS.has(b.name)) continue;
        this.calls.set(b.id, {
          name: b.name,
          input: isObject(b.input) ? b.input : {},
        });
      }
      return false;
    }
    const results = (content as unknown[]).filter(
      (b): b is Record<string, unknown> =>
        isObject(b) &&
        b.type === "tool_result" &&
        typeof b.tool_use_id === "string",
    );
    // tool_use_result belongs to the message's one result; with several it
    // names none of them.
    if (results.length !== 1) {
      for (const r of results) this.calls.delete(r.tool_use_id as string);
      return false;
    }
    const r = results[0];
    const id = r.tool_use_id as string;
    const call = this.calls.get(id);
    if (call === undefined) return false;
    this.calls.delete(id);
    const out = (m as { tool_use_result?: unknown }).tool_use_result;
    if (r.is_error === true || !isObject(out)) return false;
    const before = JSON.stringify(this.snapshot());
    switch (call.name) {
      case "CronCreate":
        this.created(call.input, out);
        break;
      case "CronDelete":
        this.deleted(out);
        break;
      case "ScheduleWakeup":
        this.wakeup(call.input, out);
        break;
    }
    return JSON.stringify(this.snapshot()) !== before;
  }

  // crons replaces the list with the Stop hook's session_crons; an entry
  // that is not a cron summary is left out.
  crons(list: unknown[]): void {
    const items: ScheduleItem[] = [];
    for (const c of list) {
      if (!isObject(c)) continue;
      const { id, schedule, prompt, recurring } = c;
      if (typeof id !== "string" || typeof schedule !== "string") continue;
      if (typeof prompt !== "string" || typeof recurring !== "boolean") {
        continue;
      }
      items.push({ id, schedule, prompt, recurring });
    }
    this.items = items;
    for (const h of this.hints) {
      const open = items.filter((i) => !i.recurring && !this.nextAt.has(i.id));
      const it =
        open.find((i) => i.prompt === h.prompt && i.schedule === h.schedule) ??
        open.find((i) => i.prompt === h.prompt) ??
        open.at(-1);
      if (it === undefined) continue;
      this.nextAt.set(it.id, h.nextAt);
      this.wakeups.add(it.id);
    }
    this.hints = [];
    const ids = new Set(items.map((i) => i.id));
    for (const m of [this.human, this.nextAt]) {
      for (const id of [...m.keys()]) if (!ids.has(id)) m.delete(id);
    }
    for (const id of [...this.wakeups]) {
      if (!ids.has(id)) this.wakeups.delete(id);
    }
  }

  // take returns the list when it differs from the last one written, and
  // counts it written.
  take(): ScheduleItem[] | undefined {
    const items = this.snapshot();
    const s = JSON.stringify(items);
    if (s === this.sent) return undefined;
    this.sent = s;
    return items;
  }

  // clear forgets everything: the schedules died with the process.
  clear(): void {
    this.items = [];
    this.human.clear();
    this.nextAt.clear();
    this.wakeups.clear();
    this.hints = [];
    this.calls.clear();
  }

  // snapshot is the list with what the tool results added. The next run of
  // a recurring cron is dropped once it passed: the cron has run since.
  private snapshot(): ScheduleItem[] {
    const now = this.now();
    return this.items.map((i) => {
      const item: ScheduleItem = { ...i };
      const human = this.human.get(i.id);
      if (human !== undefined) item.humanSchedule = human;
      const next = this.nextAt.get(i.id);
      if (next !== undefined && !(i.recurring && Date.parse(next) <= now)) {
        item.nextAt = next;
      }
      return item;
    });
  }

  // created adds a CronCreate's cron: the result has the id, the input the
  // cron and the prompt.
  private created(
    input: Record<string, unknown>,
    out: Record<string, unknown>,
  ): void {
    const { id } = out;
    if (typeof id !== "string") return;
    if (typeof out.humanSchedule === "string") {
      this.human.set(id, out.humanSchedule);
    }
    const next = rfc3339(out.nextFireAt);
    if (next !== undefined) this.nextAt.set(id, next);
    const { cron, prompt } = input;
    if (typeof cron !== "string" || typeof prompt !== "string") return;
    const recurring =
      typeof out.recurring === "boolean"
        ? out.recurring
        : input.recurring !== false;
    const item: ScheduleItem = { id, schedule: cron, prompt, recurring };
    const at = this.items.findIndex((i) => i.id === id);
    if (at >= 0) this.items[at] = item;
    else this.items.push(item);
  }

  private deleted(out: Record<string, unknown>): void {
    const { id } = out;
    if (typeof id !== "string") return;
    this.items = this.items.filter((i) => i.id !== id);
    this.human.delete(id);
    this.nextAt.delete(id);
    this.wakeups.delete(id);
  }

  // wakeup applies a ScheduleWakeup result. A wake-up set: the one-shot it
  // matches gets its next run, by prompt and cron, else by prompt; without
  // one yet, the next Stop hook lists it. A stop of the loop ends the
  // wake-ups it cancelled (cancelledWakeups, all of them when absent); a
  // recurring /loop cron is not one of them.
  private wakeup(
    input: Record<string, unknown>,
    out: Record<string, unknown>,
  ): void {
    if (out.stopped === true) {
      this.hints = [];
      const known = this.items.filter((i) => this.wakeups.has(i.id));
      const n =
        typeof out.cancelledWakeups === "number"
          ? out.cancelledWakeups
          : known.length;
      for (const i of known.slice(Math.max(known.length - n, 0))) {
        this.deleted({ id: i.id });
      }
      return;
    }
    const nextAt = rfc3339(out.scheduledFor);
    if (nextAt === undefined || typeof out.scheduledFor !== "number") return;
    const prompt = typeof input.prompt === "string" ? input.prompt : "";
    const schedule = wakeupCron(out.scheduledFor);
    const oneShots = this.items.filter((i) => !i.recurring);
    const it =
      oneShots.find((i) => i.prompt === prompt && i.schedule === schedule) ??
      oneShots.find((i) => i.prompt === prompt && !this.nextAt.has(i.id));
    if (it !== undefined) {
      this.nextAt.set(it.id, nextAt);
      this.wakeups.add(it.id);
      return;
    }
    this.hints.push({ prompt, schedule, nextAt });
  }
}
