import type { TFunction } from "i18next";

import type {
  Course,
  CourseState,
  CourseStep,
  CourseStepId,
  SessionSummary,
} from "../api/types.gen";
import { formatDateTime, formatTime } from "../i18n/format";
import type { BackgroundTask } from "../timeline/fold";

// short is a commit id as git shows it short.
export function short(sha: string | undefined): string {
  return (sha ?? "").slice(0, 7);
}

// LOOK: the states that want the owner's eye.
const LOOK: CourseState[] = ["stale", "missing", "refused", "overridden"];

// offState: the step does not apply (no gate) or does not happen in this
// cycle (none: a round without a plan).
export function offState(s: CourseState): boolean {
  return s === "off" || s === "none";
}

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

// stationed: the course's stations are the session's content. With spans the
// items sort into them by where each station began. A fresh course, no step
// begun yet, shows them from its first moment, the conversation in the first
// station. The gate's state is git's (a push by hand) and begins nothing: a
// fresh course stays stationed through it. A begun step without spans (a
// course known only from git) has nothing to sort the items by: the flat
// timeline. A host on an older release logs no spans: it flips once its plan
// begins (accepted).
export function stationed(c: Course | undefined): boolean {
  if (!c) return false;
  if (c.spans?.length) return true;
  return (
    c.steps.length > 0 &&
    c.steps.every(
      (s) => s.id === "gate" || s.state === "pending" || offState(s.state),
    )
  );
}

export type Phase = "plan" | "build" | "ship";

// PHASES are the course's three parts and the steps each holds, in order.
export const PHASES: readonly (readonly [Phase, readonly CourseStepId[]])[] = [
  ["plan", ["mock", "mock_review", "plan", "plan_check"]],
  ["build", ["units", "code_review", "fixes", "gate"]],
  ["ship", ["merge", "release", "deploy"]],
];

export function phaseOf(id: CourseStepId): Phase {
  return PHASES.find(([, ids]) => ids.includes(id))?.[0] ?? "build";
}

// reach is how far the course got: the index of the furthest step no longer
// to come. The gate's state is git's, and an earlier push leaves it done or
// stale while steps before it are still to come: it counts only once they
// are not.
export function reach(c: Course): number {
  let last = 0;
  c.steps.forEach((s, i) => {
    if (s.state === "pending" || offState(s.state)) return;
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
    (s) =>
      (s.id === "merge" || s.id === "release" || s.id === "deploy") &&
      s.state === "done",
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

// Actor is one that works for the course right now.
export interface Actor {
  key: string;
  // Who: a subagent's type, "session", "git push".
  role: string;
  what: string;
  startedAt?: string;
}

// actorsOf lists who works: the push the gate runs in, the subagents, the
// started sessions that run.
export function actorsOf(
  now: Now,
  tasks: readonly BackgroundTask[],
  children: readonly { id: string; title: string; startedAt?: string }[],
  names: { push: string; session: string; pushWhat: string },
): Actor[] {
  const out: Actor[] = [];
  if (now.why === "gate")
    out.push({
      key: "push",
      role: names.push,
      what: names.pushWhat,
      startedAt: now.since,
    });
  for (const t of tasks)
    if (t.kind === "agent")
      out.push({
        key: t.taskId,
        role: t.agentType ?? t.kind,
        what: t.label,
        startedAt: t.startedAt,
      });
  for (const c of children)
    out.push({
      key: c.id,
      role: names.session,
      what: c.title,
      startedAt: c.startedAt,
    });
  return out;
}

type T = TFunction<"course">;

// timeOf is an ISO time as its time of day, with the date when it is not
// today: a stamp from yesterday must not read as today's.
export function timeOf(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  return d.toDateString() === new Date().toDateString()
    ? formatTime(d)
    : formatDateTime(d);
}

const at = (s: CourseStep) => timeOf(s.at);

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
    case "deploy:done":
      return t("sm.deployDone", { at: at(s) });
  }
  return t(`state.${s.state}`);
}
