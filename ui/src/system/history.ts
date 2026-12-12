// Pure helpers of the system page's charts: gap-free runs of points, a
// window's extremes, the y scale, and flow's uptime.

export interface Point {
  t: number;
  v: number;
}

// segments splits points (oldest first) into runs without a gap: a gap is
// more than 1.5 steps between two consecutive points.
export function segments(points: readonly Point[], step: number): Point[][] {
  const runs: Point[][] = [];
  let run: Point[] = [];
  for (const p of points) {
    const last = run[run.length - 1];
    if (last && p.t - last.t > step * 1.5) {
      runs.push(run);
      run = [];
    }
    run.push(p);
  }
  if (run.length > 0) runs.push(run);
  return runs;
}

// extremes is the lowest of the means and the highest of the peaks over a
// window; null without a point.
export function extremes<T>(
  points: readonly T[],
  mean: (p: T) => number,
  peak: (p: T) => number,
): { min: number; max: number } | null {
  if (points.length === 0) return null;
  let min = Infinity;
  let max = -Infinity;
  for (const p of points) {
    min = Math.min(min, mean(p));
    max = Math.max(max, peak(p), mean(p));
  }
  return { min, max };
}

// scale is the chart's y range. A fixed top (yMax) or an axis start at zero;
// the axis rounds its top up to a tick. Otherwise the values fill the plot
// with a tenth of their spread above and below, never below zero; a flat
// line sits in the middle.
export function scale(
  values: readonly number[],
  opts: { yMax?: number; axis?: boolean } = {},
): { lo: number; hi: number } {
  const finite = values.filter((v) => Number.isFinite(v));
  const top = Math.max(0, ...finite);
  if (opts.yMax !== undefined && opts.yMax > 0) {
    return { lo: 0, hi: Math.max(opts.yMax, top) };
  }
  if (opts.axis) {
    const ticks = niceTicks(top);
    return { lo: 0, hi: ticks[ticks.length - 1] };
  }
  if (finite.length === 0) return { lo: 0, hi: 1 };
  const min = Math.min(...finite);
  const max = Math.max(...finite);
  if (max === min) {
    const pad = Math.abs(max) > 0 ? Math.abs(max) * 0.5 : 1;
    return { lo: Math.max(0, min - pad), hi: max + pad };
  }
  const pad = (max - min) * 0.1;
  return { lo: Math.max(0, min - pad), hi: max + pad };
}

// niceTicks is 0 up to a round top at or above max, in 2 to 5 steps of 1, 2,
// 2.5 or 5 times a power of ten.
export function niceTicks(max: number): number[] {
  if (!(max > 0)) return [0, 1];
  const raw = max / 4;
  const pow = 10 ** Math.floor(Math.log10(raw));
  const step =
    [1, 2, 2.5, 5, 10].map((m) => m * pow).find((s) => s >= raw) ?? 10 * pow;
  const n = Math.ceil(max / step - 1e-9);
  return Array.from({ length: n + 1 }, (_, i) => i * step);
}

// nearest is the index of the time closest to t in sorted times; -1 when
// there is none.
export function nearest(times: readonly number[], t: number): number {
  if (times.length === 0) return -1;
  let lo = 0;
  let hi = times.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (times[mid] < t) lo = mid + 1;
    else hi = mid;
  }
  if (lo > 0 && t - times[lo - 1] <= times[lo] - t) return lo - 1;
  return lo;
}

// uptime is how long the flow process has run and since when; null for a start
// time that does not parse.
export function uptime(
  startedAt: string,
  now: number,
): { ms: number; since: Date } | null {
  const since = new Date(startedAt);
  if (Number.isNaN(since.getTime())) return null;
  return { ms: Math.max(0, now - since.getTime()), since };
}
