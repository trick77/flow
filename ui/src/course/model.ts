import type { TFunction } from "i18next";

import type {
  Course,
  CourseSpan,
  CourseState,
  CourseStep,
  CourseStepId,
  CourseUnit,
  SessionSummary,
} from "../api/types.gen";
import { formatDateTime, formatNumber, formatTime } from "../i18n/format";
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

// took is the time spans took, in ms: the ended ones, and an open one up to
// until when given; undefined while none counts.
export function took(
  spans: readonly CourseSpan[],
  until?: number,
): number | undefined {
  let sum: number | undefined;
  for (const sp of spans) {
    const end = sp.end !== undefined ? Date.parse(sp.end) : until;
    if (end === undefined) continue;
    const ms = end - Date.parse(sp.at);
    if (!Number.isNaN(ms)) sum = (sum ?? 0) + Math.max(0, ms);
  }
  return sum;
}

// unitsOf is the course's runs counted for a station (units or fixes), in
// the order they started.
export function unitsOf(
  c: Course | undefined,
  step: "units" | "fixes",
): CourseUnit[] {
  return (c?.units ?? []).filter((u) => u.step === step);
}

// ran: the step began in this cycle (a state past pending, or a span).
function ran(c: Pick<Course, "steps" | "spans">, id: CourseStepId): boolean {
  const s = c.steps.find((p) => p.id === id);
  return (
    (s !== undefined && s.state !== "pending" && !offState(s.state)) ||
    (c.spans ?? []).some((sp) => sp.step === id)
  );
}

// shownSteps are the steps the station list shows: the mock and its review
// only when a mock ran in this cycle (a round count kept from an earlier
// cycle shows nothing), the fixes only once a fix run began. The gate's
// state is git's: while a step before it is still to come or runs, a pass
// it shows is an earlier push's, and the gate is still to come.
export function shownSteps(
  c: Pick<Course, "steps" | "spans" | "mocks" | "units">,
): CourseStep[] {
  const mocked =
    ran(c, "mock") || ran(c, "mock_review") || (c.mocks?.length ?? 0) > 0;
  const fixed =
    ran(c, "fixes") || (c.units ?? []).some((u) => u.step === "fixes");
  const shown = c.steps.filter((s) =>
    s.id === "mock" || s.id === "mock_review"
      ? mocked
      : s.id === "fixes"
        ? fixed
        : true,
  );
  return shown.map((s, i) =>
    s.id === "gate" &&
    (s.state === "done" || s.state === "stale") &&
    shown
      .slice(0, i)
      .some((p) => p.state === "pending" || p.state === "running")
      ? { id: s.id, round: s.round, state: "pending" }
      : s,
  );
}

// The newest mock round's files.
function newestMocks(c: Course): string[] {
  const mocks = c.mocks ?? [];
  const round = Math.max(0, ...mocks.map((m) => m.round));
  return mocks.filter((m) => m.round === round).map((m) => m.file);
}

// FactOf is what the fact may read besides the step: the course's results
// (absent on an older host, then the step's own fact), and whether the
// course waits on the owner at this station.
export interface FactOf {
  course?: Course;
  wait?: boolean;
}

// richer is the fact the course's results give, the wait's included;
// undefined when they give none.
function richer(t: T, s: CourseStep, o: FactOf): string | undefined {
  const c = o.course;
  const sep = t("sm.sep");
  if (o.wait) {
    if (s.id === "mock_review") return t("sm.mockReviewWait");
    if (s.id === "plan") return t("sm.planWait");
    if (s.id === "merge" && s.state !== "done")
      return c?.pull
        ? t("sm.mergeWait", { pr: c.pull.number })
        : t("sm.mergeWaitNoPr");
  }
  if (!c) return undefined;
  switch (`${s.id}:${s.state}`) {
    case "mock:done": {
      const files = newestMocks(c);
      return files.length > 0 ? files.join(", ") : undefined;
    }
    case "plan_check:done": {
      const n = c.objections?.length ?? 0;
      return n > 0 ? t("sm.objections", { count: n }) : t("sm.noObjections");
    }
    case "units:running": {
      const units = unitsOf(c, "units");
      if (units.length === 0) return undefined;
      const done = units.filter((u) => u.state === "done").length;
      const running = units.filter((u) => u.state === "running").length;
      const failed = units.filter((u) => u.state === "failed").length;
      const parts: string[] = [];
      if (done > 0) parts.push(t("sm.unitsOf", { done, total: units.length }));
      if (running > 0) parts.push(t("sm.unitsRunningN", { count: running }));
      if (failed > 0) parts.push(t("sm.unitsFailedN", { count: failed }));
      return parts.join(sep);
    }
    case "units:done": {
      const units = unitsOf(c, "units");
      if (units.length === 0) return undefined;
      const seen = units.filter((u) => !u.session);
      const files = seen.reduce((n, u) => n + (u.files ?? 0), 0);
      const added = seen.reduce((n, u) => n + (u.added ?? 0), 0);
      const removed = seen.reduce((n, u) => n + (u.removed ?? 0), 0);
      const parts: string[] = [
        t("sm.unitsDoneN", {
          count: units.filter((u) => u.state === "done").length,
        }),
      ];
      if (seen.length > 0) {
        parts.push(t("sm.files", { count: files }));
        parts.push(
          removed > 0
            ? t("sm.linesBoth", {
                added: formatNumber(added),
                removed: formatNumber(removed),
              })
            : t("sm.lines", { added: formatNumber(added) }),
        );
      }
      return parts.join(sep);
    }
    case "code_review:running":
    case "code_review:done": {
      const passes = c.passes ?? [];
      const level = s.level ?? passes[passes.length - 1]?.level;
      const parts = level ? [level] : [];
      if (s.state === "running") {
        if (passes.length === 0 && !level) return undefined;
        parts.push(t("sm.passRunning", { n: Math.max(1, passes.length) }));
        return parts.join(sep);
      }
      if (passes.length === 0) return undefined;
      const count = passes.reduce((n, p) => n + (p.count ?? 0), 0);
      parts.push(
        count > 0
          ? t("sm.findings", { count })
          : passes.some((p) => p.cut)
            ? t("sm.findingsCut")
            : t("sm.noFindings"),
      );
      return parts.join(sep);
    }
    case "fixes:running":
    case "fixes:done": {
      const runs = unitsOf(c, "fixes");
      if (runs.length === 0) return undefined;
      const after = runs.reduce((n, u) => n + (u.after ?? 0), 0);
      const parts: string[] = [t("sm.runs", { count: runs.length })];
      if (after > 0) parts.push(t("sm.afterFindings", { count: after }));
      return parts.join(sep);
    }
    case "gate:done":
      return s.commit ? t("sm.gateOn", { commit: short(s.commit) }) : undefined;
    case "merge:done": {
      const p = c.pull;
      if (!p) return undefined;
      const parts: string[] = [
        p.method
          ? t("sm.mergedBy", { pr: p.number, method: p.method })
          : t("sm.merged", { pr: p.number }),
      ];
      if (p.commits) parts.push(t("sm.commits", { count: p.commits }));
      return parts.join(sep);
    }
    case "release:pending":
      return current(c)?.id === "merge" ? t("sm.afterMerge") : undefined;
    case "release:done":
      return c.release?.version
        ? t("sm.released", { version: c.release.version })
        : t("sm.releaseOk");
  }
  return undefined;
}

// summary is the step's short line under its label: what its results say
// when the course carries them, else what the stamp says.
export function summary(t: T, s: CourseStep, o: FactOf = {}): string {
  const rich = richer(t, s, o);
  if (rich !== undefined) return rich;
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
