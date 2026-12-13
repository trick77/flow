// The usage page's figures: windows, buckets, ticks and rankings over a
// UsageReport. Pure, so the page, the chart and the tests share one reading.
import type {
  TokenUsage,
  UsageDay,
  UsageDayModel,
  UsageModel,
  UsageReport,
} from "../api/types.gen";

// Measure is what the page ranks and draws by.
export type Measure = "cost" | "tokens";

// Breakdown is the table under the hero.
export type Breakdown = "model" | "day";

// total is all four token lanes added up.
export function total(u: TokenUsage): number {
  return (
    u.inputTokens + u.outputTokens + u.cacheReadTokens + u.cacheWriteTokens
  );
}

// cacheShare is the cached part of the prompt lanes; 0 without a prompt.
export function cacheShare(u: TokenUsage): number {
  const prompt = u.inputTokens + u.cacheReadTokens + u.cacheWriteTokens;
  return prompt === 0 ? 0 : u.cacheReadTokens / prompt;
}

// modelKey names a model across the report: provider and model id.
export function modelKey(m: Pick<UsageModel, "provider" | "model">): string {
  return `${m.provider}/${m.model}`;
}

const dayFormat = new Intl.DateTimeFormat("en-CA", {
  timeZone: "UTC",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
});

// dayKey is a UTC date as YYYY-MM-DD.
function dayKey(date: Date): string {
  return dayFormat.format(date);
}

// lastDay is the window's last local day: report.to is the midnight after it;
// one millisecond before it is still that day, also on a 23-hour DST day.
function lastDay(report: UsageReport): string {
  let format: Intl.DateTimeFormat;
  try {
    format = new Intl.DateTimeFormat("en-CA", {
      timeZone: report.timeZone,
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    });
  } catch {
    // A zone this browser cannot resolve reads as UTC, never as a crash.
    format = new Intl.DateTimeFormat("en-CA", {
      timeZone: "UTC",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    });
  }
  const midnight = new Date(report.to);
  return format.format(new Date(midnight.getTime() - 1));
}

// days lists every calendar day of the window, oldest first, as YYYY-MM-DD.
// The strings step on UTC dates, so a DST day neither repeats nor drops.
export function days(report: UsageReport): string[] {
  const last = lastDay(report);
  const [y, m, d] = last.split("-").map(Number);
  const out: string[] = [];
  for (let back = report.days - 1; back >= 0; back -= 1) {
    out.push(dayKey(new Date(Date.UTC(y, m - 1, d - back, 12))));
  }
  return out;
}

// Bucket is one column of the chart: a day, or a week at 90 days.
export interface Bucket {
  key: string;
  first: string;
  last: string;
  values: Map<string, number>;
  total: number;
}

// buckets groups the report's days for the measure: one per day for 7 and 30
// days, thirteen steps of seven for 90, the oldest holding the six left.
export function buckets(report: UsageReport, measure: Measure): Bucket[] {
  const byDay = new Map<string, UsageDay>();
  for (const day of report.daily) byDay.set(day.day, day);
  return bucketed(report, (day) =>
    (byDay.get(day)?.models ?? []).map((m) => [
      modelKey(m),
      measure === "cost" ? (m.costUsd ?? 0) : total(m.usage),
    ]),
  );
}

// TIME_SERIES are the Time chart's series keys, bottom first.
export const TIME_SERIES = ["agent", "waiting"] as const;

// timeBuckets groups the report's agent time and time waiting for the owner
// as buckets does the tokens: by day, by week at 90 days.
export function timeBuckets(report: UsageReport): Bucket[] {
  const byDay = new Map(report.time.daily.map((d) => [d.day, d]));
  return bucketed(report, (day) => {
    const d = byDay.get(day);
    return d
      ? [
          ["agent", d.agentMs],
          ["waiting", d.waitingMs],
        ]
      : [];
  });
}

// bucketed adds each bucket's days up, valuesOf giving a day's series values.
function bucketed(
  report: UsageReport,
  valuesOf: (day: string) => [string, number][],
): Bucket[] {
  const all = days(report);
  const ranges: [number, number][] = [];
  if (report.days === 90) {
    for (let week = 12; week >= 0; week -= 1) {
      const end = all.length - 1 - week * 7;
      ranges.push([Math.max(0, end - 6), end]);
    }
  } else {
    for (let i = 0; i < all.length; i += 1) ranges.push([i, i]);
  }
  return ranges.map(([first, last]) => {
    const values = new Map<string, number>();
    let sum = 0;
    for (let i = first; i <= last; i += 1) {
      for (const [key, value] of valuesOf(all[i])) {
        if (value === 0) continue;
        values.set(key, (values.get(key) ?? 0) + value);
        sum += value;
      }
    }
    return {
      key: first === last ? all[first] : `${all[first]}/${all[last]}`,
      first: all[first],
      last: all[last],
      values,
      total: sum,
    };
  });
}

// ticks is five nice-number lines from 0 up, four steps above it. Cost steps
// never go below a cent, token steps never below one.
export function ticks(max: number, measure: Measure): number[] {
  const min = measure === "cost" ? 0.01 : 1;
  if (!(max > 0)) return [0, min, min * 2, min * 3, min * 4];
  const raw = max / 4;
  const magnitude = 10 ** Math.floor(Math.log10(raw));
  let step: number;
  if (magnitude <= min) {
    // At the smallest step only whole multiples of it: no fraction of a cent,
    // no fraction of a token, and no two ticks rounding to one label.
    const multiple = [1, 2, 5, 10].find((m) => m * min >= raw) ?? 10;
    step = multiple * min;
  } else {
    const norm = raw / magnitude;
    const steps = [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10];
    const nice = steps.find((step) => norm <= step) ?? 10;
    step = Math.max(min, nice * magnitude);
  }
  return [0, step, step * 2, step * 3, step * 4];
}

// TIME_STEPS are the time axis' steps in minutes: whole minutes, quarter
// hours, whole hours, whole days.
const TIME_STEPS = [
  1, 2, 5, 10, 15, 30, 60, 120, 180, 240, 360, 480, 720, 1440, 2880, 7200,
  14400,
];

// timeTicks is five lines from 0 up, four steps above it, a step from
// TIME_STEPS; values in ms.
export function timeTicks(maxMs: number): number[] {
  const raw = (maxMs > 0 ? maxMs : 0) / 4 / 60_000;
  const minutes =
    TIME_STEPS.find((step) => step >= raw) ?? Math.ceil(raw / 14400) * 14400;
  const step = minutes * 60_000;
  return [0, step, step * 2, step * 3, step * 4];
}

// share is part of whole; 0 without a whole.
export function share(part: number, whole: number): number {
  return whole === 0 ? 0 : part / whole;
}

// rankModels sorts by the measure, highest first, an absent cost last, ties
// by model key so the order does not move between renders.
export function rankModels(
  models: readonly UsageModel[],
  measure: Measure,
): UsageModel[] {
  return [...models].sort((a, b) => {
    if (measure === "cost") {
      if (a.costUsd === undefined || b.costUsd === undefined) {
        if (a.costUsd !== b.costUsd) return a.costUsd === undefined ? 1 : -1;
      } else if (a.costUsd !== b.costUsd) {
        return b.costUsd - a.costUsd;
      }
    } else {
      const diff = total(b.usage) - total(a.usage);
      if (diff !== 0) return diff;
    }
    return modelKey(a).localeCompare(modelKey(b));
  });
}

// DayRow is one row of the Day table: the day, its models, its total cost
// (absent when none was reported) and its tokens.
export interface DayRow {
  day: string;
  models: Map<string, UsageDayModel>;
  cost?: number;
  tokens: number;
}

// dayRows lists the newest days first, at most 30, with the days the ledger
// has no row for as empty ones.
export function dayRows(report: UsageReport): DayRow[] {
  const byDay = new Map<string, UsageDay>();
  for (const day of report.daily) byDay.set(day.day, day);
  return [...days(report)]
    .reverse()
    .slice(0, 30)
    .map((day) => {
      const row = byDay.get(day);
      const models = new Map<string, UsageDayModel>();
      let cost: number | undefined;
      let tokens = 0;
      for (const m of row?.models ?? []) {
        models.set(modelKey(m), m);
        tokens += total(m.usage);
        if (m.costUsd !== undefined) cost = (cost ?? 0) + m.costUsd;
      }
      return { day, models, cost, tokens };
    });
}
