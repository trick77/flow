import { formatClock } from "../i18n/format";

// LONG_TOOL_MS: from this age on, a running foreground tool is asked about
// before Interrupt & send kills it (a gate, a build).
const LONG_TOOL_MS = 60_000;

// longToolAge: how long the tool started at since has run, to show in the
// question; null while it is too young to ask, or without a tool.
export function longToolAge(since?: string): string | null {
  const ran = since ? Date.now() - Date.parse(since) : NaN;
  return ran >= LONG_TOOL_MS ? formatClock(ran) : null;
}
