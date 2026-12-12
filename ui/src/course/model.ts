import type { TFunction } from "i18next";

import type {
  Course,
  CourseState,
  CourseStep,
  CourseStepId,
  SessionSummary,
} from "../api/types.gen";
import { formatDateTime, formatTime } from "../i18n/format";

// short is a commit id as git shows it short.
export function short(sha: string | undefined): string {
  return (sha ?? "").slice(0, 7);
}

// LOOK: the states that want the owner's eye.
const LOOK: CourseState[] = ["stale", "missing", "refused", "overridden"];

export function needsLook(s: CourseStep): boolean {
  return LOOK.includes(s.state);
}

// problem is the step the sidebar names: the first that wants a look, the
// merge only when nothing before it does.
export function problem(c: Course): CourseStep | undefined {
  return (
    c.steps.find((s) => needsLook(s) && s.id !== "merge") ??
    c.steps.find(needsLook)
  );
}

export function doneCount(c: Course): number {
  return c.steps.filter((s) => s.state === "done").length;
}

// refused: the agent's merge waits for a stamp or the owner's pass.
export function refused(c: Course): boolean {
  return c.steps.some((s) => s.id === "merge" && s.state === "refused");
}

export function stepOf(c: Course, id: CourseStepId): CourseStep | undefined {
  return c.steps.find((s) => s.id === id);
}

// WAYS: every way back the course is drawn with before it took any. The
// server counts the ones taken (docs/events.md "Course") and may name others
// (a new plan from any later step): those appear once taken.
const WAYS: readonly (readonly [CourseStepId, CourseStepId])[] = [
  ["mock_review", "mock"],
  ["plan_check", "plan"],
  ["units", "plan"],
  ["fixes", "code_review"],
  ["gate", "fixes"],
  ["merge", "code_review"],
  ["merge", "gate"],
  ["release", "plan"],
];

// A way back as drawn: possible, taken (count times), or open: a refused
// merge still points down it.
export interface Way {
  from: CourseStepId;
  to: CourseStepId;
  count: number;
  state: "possible" | "taken" | "open";
}

// WayKind is why a way is taken, by its ends.
export type WayKind =
  | "objections"
  | "mock"
  | "rereview"
  | "pushFailed"
  | "noReview"
  | "noGate"
  | "newPlan";

export function wayKind(w: Pick<Way, "from" | "to">): WayKind {
  if (w.from === "mock_review") return "mock";
  if (w.to === "plan")
    return w.from === "plan_check" ? "objections" : "newPlan";
  if (w.from === "merge") return w.to === "gate" ? "noGate" : "noReview";
  return w.from === "gate" ? "pushFailed" : "rereview";
}

// ways is the course's ways back between the steps it shows: the known ones,
// with the server's counts, and any other the server saw taken. A step that
// does not apply (no gate) has none.
export function ways(c: Course): Way[] {
  const at = new Map(c.steps.map((s, i) => [s.id, i]));
  const off = (id: CourseStepId) => stepOf(c, id)?.state === "off";
  const out = new Map<string, Way>();
  for (const [from, to] of WAYS)
    if (at.has(from) && at.has(to) && !off(from) && !off(to))
      out.set(`${from}>${to}`, { from, to, count: 0, state: "possible" });
  for (const b of c.backs ?? []) {
    const from = at.get(b.from);
    const to = at.get(b.to);
    if (from === undefined || to === undefined || to >= from) continue;
    out.set(`${b.from}>${b.to}`, {
      from: b.from,
      to: b.to,
      count: b.count,
      state: b.open ? "open" : "taken",
    });
  }
  return [...out.values()];
}

// reach is how far the course got: the index of the furthest step no longer
// to come. The gate's state is git's, and an earlier push leaves it done or
// stale while steps before it are still to come: it counts only once they
// are not.
export function reach(c: Course): number {
  let last = 0;
  c.steps.forEach((s, i) => {
    if (s.state === "pending" || s.state === "off") return;
    const open = c.steps.slice(last + 1, i).some((p) => p.state === "pending");
    if (s.id !== "gate" || !open) last = i;
  });
  return last;
}

// current is the step the course stands at: the furthest one running, else
// the refused merge, else the first that wants a look (none once merged: a
// stamp gone stale behind a merge waits for nobody), else the first still to
// come after the last one reached. None once all are through.
export function current(c: Course): CourseStep | undefined {
  const last = reach(c);
  const merged = c.steps.some(
    (s) => (s.id === "merge" || s.id === "release") && s.state === "done",
  );
  // The gate's look is an earlier push's while a step before it is still to
  // come (reach): that step is next, not the gate.
  const early = (s: CourseStep, i: number) =>
    s.id === "gate" && c.steps.slice(0, i).some((p) => p.state === "pending");
  return (
    [...c.steps].reverse().find((s) => s.state === "running") ??
    c.steps.find((s) => s.state === "refused") ??
    (merged
      ? undefined
      : c.steps.find((s, i) => needsLook(s) && !early(s, i))) ??
    c.steps.find((s, i) => s.state === "pending" && i >= last)
  );
}

// Mode is on whom the course waits: the owner, a machine (the gate inside a
// push), or nobody while agents work.
export type Mode = "you" | "machine" | "work";

// NowWhy is what makes it so.
export type NowWhy =
  | "approval"
  | "plan"
  | "question"
  | "child"
  | "refused"
  | "stopped"
  | "gate"
  | "working"
  | "children";

// Now is where the course stands: the step, on whom it waits, why, and since
// when (an ISO time; for a wait on the owner the session's last activity,
// which is the nearest Flow has).
export interface Now {
  mode: Mode;
  why: NowWhy;
  step?: CourseStep;
  since?: string;
}

const needs = (status: SessionSummary["status"]) =>
  status === "approval" || status === "plan" || status === "question";
const works = (status: SessionSummary["status"]) =>
  status === "working" || status === "queued";

// now reads where an orchestrator session's course stands from what Flow
// already holds: the session's status, its course, the sessions it started.
// Undefined without a course, and once nothing is left to wait for.
export function now(
  session: Pick<
    SessionSummary,
    "status" | "turnStartedAt" | "lastActivityAt" | "course"
  >,
  started: readonly Pick<SessionSummary, "status" | "turnStartedAt">[],
): Now | undefined {
  const c = session.course;
  if (!c) return undefined;
  const step = current(c);
  const idle = session.lastActivityAt;
  if (needs(session.status))
    return {
      mode: "you",
      why: session.status as NowWhy,
      step,
      since: idle,
    };
  if (started.some((s) => needs(s.status)))
    return { mode: "you", why: "child", step, since: idle };
  if (works(session.status)) {
    const gate = stepOf(c, "gate");
    return gate?.state === "running"
      ? { mode: "machine", why: "gate", step: gate, since: gate.at }
      : { mode: "work", why: "working", step, since: session.turnStartedAt };
  }
  if (refused(c))
    return {
      mode: "you",
      why: "refused",
      step,
      since: stepOf(c, "merge")?.at,
    };
  // The mock is built and waits for the owner's look, whatever else runs.
  if (step?.id === "mock_review" && step.state === "running")
    return { mode: "you", why: "stopped", step, since: idle };
  const busy = started.filter((s) => works(s.status));
  if (busy.length > 0)
    return {
      mode: "work",
      why: "children",
      step,
      since: busy
        .map((s) => s.turnStartedAt)
        .filter((at): at is string => at !== undefined)
        .sort()[0],
    };
  return step && { mode: "you", why: "stopped", step, since: idle };
}

type T = TFunction<"course">;

// at is the step's time of day, with the date when it is not today: a stamp
// from yesterday must not read as today's.
const at = (s: CourseStep) => {
  if (!s.at) return "";
  const d = new Date(s.at);
  return d.toDateString() === new Date().toDateString()
    ? formatTime(d)
    : formatDateTime(d);
};

// summary is the step's short line under its label.
export function summary(t: T, s: CourseStep): string {
  const count = s.count ?? 0;
  switch (`${s.id}:${s.state}`) {
    case "plan:done":
      return t("sm.planDone", { at: at(s) });
    case "plan:running":
      return t("sm.planRunning");
    case "mock:running":
      return t("sm.mockRunning");
    case "mock:done":
      return t("sm.mockDone", { at: at(s) });
    case "mock_review:running":
      return t("sm.mockReviewRunning");
    case "mock_review:done":
      return t("sm.mockReviewDone");
    case "plan_check:done":
      return t("sm.checkDone", { at: at(s) });
    case "units:running":
      return t("sm.unitsRunning", { count });
    case "units:done":
      return t("sm.unitsDone", { count });
    case "code_review:done":
      return s.cut
        ? t("sm.reviewDoneNoCount", { at: at(s) })
        : t("sm.reviewDone", { count, at: at(s) });
    case "code_review:missing":
      return t("sm.reviewMissing");
    case "code_review:overridden":
      return t("sm.reviewOverridden");
    case "fixes:running":
    case "fixes:done":
      return t("sm.fixes", { count });
    case "gate:done":
      return s.at ? t("sm.gateDone", { at: at(s) }) : t("sm.gateDoneNoTime");
    case "gate:running":
      return t("sm.gateRunning", { at: at(s) });
    case "gate:stale":
      return t("sm.gateStale");
    case "gate:pending":
      return t("sm.gatePending");
    case "gate:off":
      return t("sm.gateOff");
    case "merge:done":
      return s.pr
        ? t("sm.mergeDone", { pr: s.pr })
        : t("sm.mergeDoneNoPr", { at: at(s) });
    case "merge:refused":
      return t("sm.mergeRefused");
    case "merge:overridden":
      return t("sm.mergeOverridden");
    case "release:done":
      return t("sm.releaseDone", { at: at(s) });
  }
  return t(`state.${s.state}`);
}

// why is the popover's explanation, where a step needs one.
export function why(t: T, s: CourseStep): string | undefined {
  if (s.id === "fixes") return t("why.fixes");
  if (s.id === "gate" && s.state === "stale") return t("why.gateStale");
  if (s.id === "gate" && s.state === "off") return t("why.gateOff");
  return undefined;
}
