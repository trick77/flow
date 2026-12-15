import type { Course, SessionSummary, WorkRepo } from "../api/types.gen";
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
  | {
      kind: "live";
      turnStartedAt?: string;
      doing?: string;
      queued: number;
      bg: number;
    }
  | { kind: "work"; work: Work; repo: string; more: number }
  | { kind: "noRepo" }
  | { kind: "none" };

// Work is where a session's work stands in one repository, the most telling
// fact first (workOf).
export type Work =
  | { state: "gateFailed"; step?: string }
  | { state: "merged"; pull?: number }
  | { state: "pullUnpushed"; pull: number }
  | { state: "pullOpen"; pull: number }
  | { state: "unpushed"; ahead: number }
  | { state: "pushed"; ahead: number }
  | { state: "clean" };

const ranks: Work["state"][] = [
  "gateFailed",
  "merged",
  "pullUnpushed",
  "pullOpen",
  "unpushed",
  "pushed",
  "clean",
];

// workOf is one repository's state: a red gate on HEAD, the merge, an open
// pull request (with commits beyond what is pushed), commits not pushed,
// pushed without a pull request, nothing ahead of the base.
export function workOf(r: WorkRepo): Work {
  if (r.gateFailed)
    return { state: "gateFailed", step: r.gateStep || undefined };
  if (r.merged) return { state: "merged", pull: r.pull || undefined };
  if (r.pull && r.ahead > 0 && !r.pushed)
    return { state: "pullUnpushed", pull: r.pull };
  if (r.pull) return { state: "pullOpen", pull: r.pull };
  if (r.ahead > 0)
    return { state: r.pushed ? "pushed" : "unpushed", ahead: r.ahead };
  return { state: "clean" };
}

const waits = (s: string): s is Waiting =>
  s === "approval" || s === "question" || s === "plan";

// lineTwo picks the lead of a row's second line: what the session waits
// for, an approved spec's plan facts or a build's course, the running child
// while folded (open: unfolded), its running turn (in the helper model's few
// words once there are some), where its work stands (the
// repository that tells most, how many others have work); a session without a
// repository says so, one whose work was not read yet leads with nothing. Never
// the recap (the hover card shows it) nor the branch: both mostly repeat the
// title. A wait the server knows no text for (from before it stored one)
// still leads, in a word per status. A spec never shows its course: segments
// are a build's. A spec a sent revision replaced says so (row.superseded), as
// its header does.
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
    // What the running turn does, in the helper model's few words.
    const doing = turnStartedAt ? s.doing || undefined : undefined;
    if (turnStartedAt || queued > 0 || bg > 0) {
      return { kind: "live", turnStartedAt, doing, queued, bg };
    }
  }
  if (s.repos.length === 0) return { kind: "noRepo" };
  const repos = s.work?.repos ?? [];
  if (repos.length === 0) return { kind: "none" };
  const works = repos.map((r) => ({ repo: r.repo, work: workOf(r) }));
  const rank = (w: Work) => ranks.indexOf(w.state);
  const top = works.reduce((a, b) => (rank(b.work) < rank(a.work) ? b : a));
  const more = works.filter(
    (w) => w !== top && w.work.state !== "clean",
  ).length;
  return { kind: "work", work: top.work, repo: top.repo, more };
}
