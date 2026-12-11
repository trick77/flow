import type { TFunction } from "i18next";

import type {
  Course,
  CourseState,
  CourseStep,
  CourseStepId,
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
  ["mock", "plan"],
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
  if (w.to === "plan")
    return w.from === "plan_check"
      ? "objections"
      : w.from === "mock"
        ? "mock"
        : "newPlan";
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

// current is the step the course stands at: the furthest one running, else
// the refused merge, else the first that wants a look, else the first still
// to come after the last one reached. None once all are through.
export function current(c: Course): CourseStep | undefined {
  const back = [...c.steps].reverse();
  const last = c.steps.indexOf(
    back.find((s) => s.state !== "pending" && s.state !== "off") ?? c.steps[0],
  );
  return (
    back.find((s) => s.state === "running") ??
    c.steps.find((s) => s.state === "refused") ??
    c.steps.find(needsLook) ??
    c.steps.find((s, i) => s.state === "pending" && i >= last)
  );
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
      return t("sm.mockDone");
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
