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
  tone: "calm" | "warn" | "full";
}

// contextMeter is the fill the composer shows for the session's context
// window; undefined without a limit or without tokens.
export function contextMeter(
  c: ContextUsage | undefined,
): ContextMeter | undefined {
  if (c === undefined || c.limit === undefined) return undefined;
  if (!(c.limit > 0) || !(c.tokens > 0)) return undefined;
  const ratio = c.tokens / c.limit;
  const percent = Math.round(Math.min(ratio, 1) * 1000) / 10;
  const tone =
    ratio >= CONTEXT_FULL ? "full" : ratio >= CONTEXT_WARN ? "warn" : "calm";
  return { tokens: c.tokens, limit: c.limit, percent, tone };
}
