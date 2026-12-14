import type { Course, SessionSummary } from "../api/types.gen";
import { isSpec } from "../shell/specs";
import { busyChild, type Row } from "./group";
import { shownStatus } from "./status";

type Waiting = "approval" | "question" | "plan";

// LineTwo is what leads a main row's second line: the most useful fact the
// session has, by a fixed order (lineTwo).
export type LineTwo =
  | { kind: "waiting"; status: Waiting; text?: string }
  | { kind: "course"; course: Course }
  | { kind: "busy"; child: SessionSummary; more: number }
  | { kind: "spec"; spec: SessionSummary; superseded: boolean }
  | { kind: "live"; turnStartedAt?: string; queued: number; bg: number }
  | { kind: "recap"; text: string }
  | { kind: "branch"; branch: string; more: number }
  | { kind: "noRepo" };

const waits = (s: string): s is Waiting =>
  s === "approval" || s === "question" || s === "plan";

// firstSentence is a recap's first sentence, its first line at most. A
// sentence ends where the next one starts with a capital, so "e.g. for"
// runs on.
export function firstSentence(text: string): string {
  const line = text.trim().split("\n")[0].trim();
  return line.match(/^.*?[.!?](?=\s+[A-Z])/)?.[0] ?? line;
}

// lineTwo picks the lead of a row's second line, never none: what the
// session waits for, an approved spec's plan facts or a build's course, the
// running child while folded (open: unfolded), its running turn, the first
// sentence of its recap, its branch; a session without any of these works
// in no repository. A wait the server knows no text for (from before it
// stored one) still leads, in a word per status. A spec never shows its
// course: segments are a build's. A spec a sent revision replaced says so
// (row.superseded), as its header does.
export function lineTwo(row: Row, open: boolean): LineTwo {
  const s = row.session;
  if (waits(s.status)) {
    return {
      kind: "waiting",
      status: s.status,
      text: s.waitingFor || undefined,
    };
  }
  if (isSpec(s)) {
    if (s.specApprovedAt) {
      return { kind: "spec", spec: s, superseded: row.superseded === true };
    }
  } else if (s.course) return { kind: "course", course: s.course };
  const busy = open ? undefined : busyChild(row);
  if (busy) return { kind: "busy", ...busy };
  const live = shownStatus(s);
  if (live === "working" || live === "queued") {
    // Queued: a shell call of the running turn waits for capacity. Idle or
    // done with background tasks runs no turn: a turn start would be stale.
    const turnStartedAt =
      s.status === "working" || s.status === "queued"
        ? s.turnStartedAt || undefined
        : undefined;
    const queued = s.queued ?? 0;
    const bg = s.backgroundTasks;
    if (turnStartedAt || queued > 0 || bg > 0) {
      return { kind: "live", turnStartedAt, queued, bg };
    }
  }
  const recap = s.recap ? firstSentence(s.recap) : "";
  if (recap) return { kind: "recap", text: recap };
  if (s.branch) {
    return {
      kind: "branch",
      branch: s.branch,
      more: Math.max(s.repos.length - 1, 0),
    };
  }
  return { kind: "noRepo" };
}
