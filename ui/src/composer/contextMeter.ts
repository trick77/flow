import type { ContextUsage } from "../contract/events.gen";

// The limit is where the session compacts: yellow leaves room to wrap up,
// red means the next answers will compact.
export const CONTEXT_WARN = 0.75;
export const CONTEXT_FULL = 0.9;

export interface ContextMeter {
  tokens: number;
  limit: number;
  // tokens of limit in percent, clamped to 100, one decimal.
  percent: number;
  // The share as a whole percent, rounded down: 100 only once the window is
  // full, and 75 / 90 never show before the tone turns. At least 1, so a
  // window with tokens in it never reads as empty.
  whole: number;
  tone: "calm" | "warn" | "full";
}

// contextMeter is the fill the composer's ring shows for the session's
// context window; undefined without a limit or without tokens.
export function contextMeter(
  c: ContextUsage | undefined,
): ContextMeter | undefined {
  if (c === undefined || c.limit === undefined) return undefined;
  if (!(c.limit > 0) || !(c.tokens > 0)) return undefined;
  const ratio = c.tokens / c.limit;
  const percent = Math.round(Math.min(ratio, 1) * 1000) / 10;
  // Multiplied first: 0.29 * 100 is 28.999… in floating point.
  const whole = Math.max(
    1,
    Math.floor((Math.min(c.tokens, c.limit) * 100) / c.limit),
  );
  const tone =
    ratio >= CONTEXT_FULL ? "full" : ratio >= CONTEXT_WARN ? "warn" : "calm";
  return { tokens: c.tokens, limit: c.limit, percent, whole, tone };
}
