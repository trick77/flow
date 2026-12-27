import type {
  Course,
  CourseDeploy,
  CourseGoThrough,
  CourseStep,
  CourseStepId,
  CourseWork,
  SessionSummary,
} from "../api/types.gen";
import {
  chainOf,
  firstRepo,
  mergeWait,
  ownersStep,
  pullOf,
  releaseOf,
  riskOf,
  stationOf,
  unitCount,
  waitsAtStep,
  type Now,
  type Station,
} from "../course/model";
import { isSpec } from "../shell/specs";
import { busyChild, endedSpec, steeredNow, waitOn, type Row } from "./group";
import { shownStatus } from "./status";

type Waiting = "approval" | "question" | "plan";

// StationLine is the step a steered course stands at: its station,
// the step, and how it stands there: the units done so far, the wait on the
// owner, or the stamp of a step that wants a look.
export interface StationLine {
  station: Station;
  step: CourseStepId;
  say: "step" | "waits" | "refused" | "failed" | "missing" | "stale";
  units?: { done: number; total: number };
  // How far the owner's word goes while it stands and the session works.
  through?: CourseGoThrough;
}

// LineTwo is what leads a main row's second line: the most useful fact the
// session has, by a fixed order (lineTwo). busy: a running child; ended: an
// open revision that ended unseen; course: its steered course waits on the
// owner; station: it stands at a step.
export type LineTwo =
  | { kind: "waiting"; status: Waiting; text?: string }
  | { kind: "waiting"; status: "course"; line: StationLine }
  | { kind: "waiting"; status: "reply" }
  // The merge of pull, the steps the owner's word can take on after it, and
  // the level of its risk where that wants a look.
  | {
      kind: "waiting";
      status: "pull";
      pull: number;
      then: CourseGoThrough[];
      risk?: "look" | "serious";
    }
  | { kind: "station"; line: StationLine }
  | { kind: "busy"; child: SessionSummary; more: number }
  | { kind: "ended"; child: SessionSummary }
  | { kind: "spec"; spec: SessionSummary; superseded: boolean }
  | {
      kind: "live";
      turnStartedAt?: string;
      doing?: string;
      queued: number;
      bg: number;
    }
  | { kind: "work"; work: Work; where?: string; more: number }
  | { kind: "noRepo" }
  | { kind: "none" };

// Work is where a session's work stands, the most telling fact first: the
// deploy's failure, a red gate on HEAD, the deploy, the release, the merge,
// then one repository's state (workOf).
export type Work =
  | { state: "deployFailed"; version?: string }
  | { state: "gateFailed"; step?: string }
  | { state: "deploying"; version?: string }
  | { state: "deployed"; version?: string }
  | { state: "released"; version?: string }
  | { state: "merged"; pull?: number }
  | { state: "pullUnpushed"; pull: number }
  | { state: "pullOpen"; pull: number }
  | { state: "unpushed"; ahead: number }
  | { state: "pushed"; ahead: number }
  | { state: "clean" };

const ranks: Work["state"][] = [
  "deployFailed",
  "gateFailed",
  "deploying",
  "deployed",
  "released",
  "merged",
  "pullUnpushed",
  "pullOpen",
  "unpushed",
  "pushed",
  "clean",
];

// workOf is one repository's state in a course, a build's or a ship
// session's: a red gate on HEAD, its release, its merge, an open pull request
// (with commits beyond what is pushed), commits not pushed, pushed without a
// pull request, nothing ahead of the base. With one repository in the cycle the course's steps carry
// none: they are the first work entry's (the course's repository), another
// repository's worktree has only git's word.
export function workOf(c: Course, w: CourseWork): Work {
  if (w.gateFailed)
    return { state: "gateFailed", step: w.gateStep || undefined };
  const single = firstRepo(c) === undefined;
  if (single && c.work?.[0] && c.work[0].repo !== w.repo) return gitOf(w);
  const one = single ? undefined : w.repo;
  const step = (id: CourseStepId) =>
    c.steps.find(
      (s) => s.id === id && (s.repo === undefined || s.repo === one),
    );
  if (step("release")?.state === "done")
    return {
      state: "released",
      version: releaseOf(c, one)?.version || undefined,
    };
  const pull = pullOf(c, one);
  const merge = step("merge");
  if (merge?.state === "done")
    return { state: "merged", pull: merge.pr || pull?.number || undefined };
  if (pull && !pull.mergedAt) {
    if (w.ahead > 0 && !w.pushed)
      return { state: "pullUnpushed", pull: pull.number };
    return { state: "pullOpen", pull: pull.number };
  }
  return gitOf(w);
}

// gitOf is what git alone says of a worktree: commits not pushed, pushed
// without a pull request, nothing ahead of the base.
function gitOf(w: CourseWork): Work {
  if (w.ahead > 0)
    return { state: w.pushed ? "pushed" : "unpushed", ahead: w.ahead };
  return { state: "clean" };
}

// deployOf is the course's last deploy as a work state: the session's, so
// beside any repository's.
function deployOf(d: CourseDeploy): Work {
  const version = d.version || undefined;
  switch (d.state) {
    case "failed":
      return { state: "deployFailed", version };
    case "running":
      return { state: "deploying", version };
    case "done":
      return { state: "deployed", version };
  }
}

const waits = (s: string): s is Waiting =>
  s === "approval" || s === "question" || s === "plan";

const LOOKS = ["refused", "failed", "missing", "stale"] as const;

// stationLine words now()'s step: a step that wants a
// look by its stamp (a refused merge waits on the owner too, the line says
// refused), else the wait on the owner, else the step with its units, or
// with how far the owner's word goes while the session works (go). At rest it
// names the step alone: nothing waits there.
function stationLine(c: Course, n: Now & { step: CourseStep }): StationLine {
  const st = n.step;
  const at = { station: stationOf(st.id), step: st.id };
  const look = LOOKS.find((l) => l === st.state);
  if (look) return { ...at, say: look };
  if (waitsAtStep(n)) return { ...at, say: "waits" };
  if (st.id === "units" || st.id === "fixes") {
    const units = unitCount(c, st.id);
    if (units) return { ...at, say: "step", units };
  }
  return c.go && n.mode !== "rest" && n.mode !== "you"
    ? { ...at, say: "step", through: c.go.through }
    : { ...at, say: "step" };
}

// lineTwo picks the lead of a row's second line: what the session waits
// for, an approved spec's plan facts, where its steered course stands
// (steeredNow), the running child while folded (open:
// unfolded), its running turn (in the helper model's few words once there
// are some), an open revision that ended unseen while folded, where its
// work stands as its course says (the deploy, else the
// repository that tells most, how many others have work); a session without
// a repository says so, one whose course has not read git yet leads with
// nothing. Never the recap (the hover card shows it) nor the branch: both
// mostly repeat the title. A wait the server knows no text for (from before
// it stored one) still leads, in a word per status. What waits says what the
// owner has to do: answer the reply, merge the pull request and what their
// word can take on after it. A spec never shows its course's work. A spec a sent revision replaced says so (row.superseded),
// as its header does.
export function lineTwo(row: Row, open: boolean): LineTwo {
  const s = row.session;
  const n = steeredNow(row);
  const atStep = n?.step && { ...n, step: n.step };
  if (waits(s.status)) {
    return {
      kind: "waiting",
      status: s.status,
      text: s.waitingFor || undefined,
    };
  }
  if (isSpec(s) && s.specApprovedAt) {
    return { kind: "spec", spec: s, superseded: row.superseded === true };
  }
  const on = waitOn(row);
  if (on === "reply") return { kind: "waiting", status: "reply" };
  if (on === "pull" && s.course && atStep?.pull) {
    const { step, pull } = atStep;
    const ready =
      ownersStep(s.course, step) === "merge" &&
      pullOf(s.course, step.repo)?.number === pull;
    const then = ready ? chainOf(s.course, "merge", step.repo).slice(1) : [];
    // The risk the merge line shows, where the row names that repository's
    // pull request: GitHub may list another's first, and that one is not at
    // risk for it.
    const merge = mergeWait(s.course);
    const own = merge && (merge.repo ?? s.course.work?.[0]?.repo);
    const level =
      own !== undefined && s.openPulls?.[0]?.repo === own
        ? riskOf(s.course, own)?.level
        : undefined;
    const risk = level === "none" ? undefined : level;
    return {
      kind: "waiting",
      status: "pull",
      pull,
      then,
      ...(risk && { risk }),
    };
  }
  // The steered course speaks for the session while it stands at a step.
  // Once all is through its work lines follow.
  if (s.course && atStep) {
    const line = stationLine(s.course, atStep);
    return waitsAtStep(atStep)
      ? { kind: "waiting", status: "course", line }
      : { kind: "station", line };
  }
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
  const ended = open ? undefined : endedSpec(row);
  if (ended) return { kind: "ended", child: ended };
  if (s.repos.length === 0) return { kind: "noRepo" };
  const c = isSpec(s) ? undefined : s.course;
  // Not steered: the open pull request is what waits.
  const pull = on === "pull" ? s.openPulls?.[0]?.number : undefined;
  const merge: LineTwo | undefined =
    pull === undefined
      ? undefined
      : { kind: "waiting", status: "pull", pull: pull, then: [] };
  if (!c?.work) return merge ?? { kind: "none" };
  const works: { where?: string; work: Work }[] = c.work.map((w) => ({
    where: w.repo,
    work: workOf(c, w),
  }));
  const rank = (w: Work) => ranks.indexOf(w.state);
  const all = c.deploy
    ? [{ where: c.deploy.target, work: deployOf(c.deploy) }, ...works]
    : works;
  if (all.length === 0) return merge ?? { kind: "none" };
  const top = all.reduce((a, b) => (rank(b.work) < rank(a.work) ? b : a));
  // A red gate, a failed deploy or commits not pushed come before the merge.
  const first = ["deployFailed", "gateFailed", "pullUnpushed"];
  if (merge && !first.includes(top.work.state)) return merge;
  // The deploy speaks for the session: no repository beside it.
  const more = works.includes(top)
    ? works.filter((w) => w !== top && w.work.state !== "clean").length
    : 0;
  return { kind: "work", work: top.work, where: top.where, more };
}
