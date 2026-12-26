import type {
  Course,
  CourseSpan,
  CourseStep,
  CourseStepId,
  SessionSummary,
  SessionUsage,
} from "../api/types.gen";
import { checkPass, planVersion, shownSteps } from "../course/model";
import { specFrozen } from "../shell/specs";
import {
  answersOf,
  decisionLine,
  mockDecision,
  passesOf,
  passRows,
  reviewerRun,
  spansOf,
  stepTime,
  sumCosts,
  sumSpent,
  verdictsIn,
  type Money,
  type PassLine,
  type RunModel,
  type Spent,
  type StepLine,
} from "./model";

export interface PlanningFrom {
  session: SessionSummary;
  steps: CourseStep[];
  spans: CourseSpan[];
}

const PLAN_STEPS: readonly CourseStepId[] = [
  "mock",
  "mock_review",
  "plan",
  "plan_check",
];

// planningOf is the spec session a build's spec step names, with its plan
// steps as its marker list shows them: the approved revision when one was
// sent, so the step, not the build's specId. Undefined while that session is
// not listed or has no course.
export function planningOf(
  lead: SessionSummary,
  sessions: readonly SessionSummary[],
): PlanningFrom | undefined {
  const c = lead.course;
  if (!c || c.ship) return undefined;
  const id = c.steps.find((s) => s.id === "spec")?.spec?.sessionId;
  const spec = id !== lead.id ? sessions.find((s) => s.id === id) : undefined;
  if (!spec?.course) return undefined;
  return {
    session: spec,
    steps: shownSteps(spec.course).filter((s) => PLAN_STEPS.includes(s.id)),
    spans: (spec.course.spans ?? []).filter((sp) =>
      PLAN_STEPS.includes(sp.step),
    ),
  };
}

// ORDER is how planning happens: a check runs before the plan it belongs to
// is proposed. Steps with a start go by it; one without stands before the
// next that has one.
const ORDER: readonly CourseStepId[] = [
  "mock",
  "mock_review",
  "plan_check",
  "plan",
];

const baseName = (path: string) => path.slice(path.lastIndexOf("/") + 1);

// resting is a step of a spec that is frozen: one it last stood at runs no
// more, it reads as one that never came.
const resting = (s: CourseStep): CourseStep =>
  s.state === "running" ? { ...s, state: "pending" } : s;

// filesIn are the pages of a mock round, by name; without a round, the newest
// round's.
function filesIn(c: Course, round?: number): string[] {
  const mocks = c.mocks ?? [];
  const n = round ?? Math.max(0, ...mocks.map((m) => m.round));
  return mocks.filter((m) => m.round === n).map((m) => baseName(m.file));
}

// planningPasses are a step's run-throughs where they tell more than the
// step does: a mock's rounds with their pages, a check's passes. Which
// version a pass read is known for the last one only: a plan can be proposed
// before any check began. A mock's rounds count on over the spec's plans,
// its spans are the last plan's.
function planningPasses(
  c: Course,
  s: CourseStep,
  spans: ReturnType<typeof spansOf>,
  now: number | undefined,
): PassLine[] {
  if (s.id !== "mock" && s.id !== "plan_check") return [];
  const rows = passRows(c, s, spans, now);
  const before = Math.max(0, s.round - rows.length);
  return rows.map((p, i) => {
    if (s.id === "mock")
      return { ...p, n: before + p.n, files: filesIn(c, before + p.n) };
    const { read, ...rest } = p;
    return i === rows.length - 1 && s.read !== undefined
      ? { ...rest, read }
      : rest;
  });
}

// spentBy is what these sessions cost: sumSpent, and "≥$0.00" where no cost
// was reported at all but a turn went unpriced, so the amount stands as a
// bound where nothing else is known.
function spentBy(all: readonly Spent[]): Money | undefined {
  const sum = sumSpent(all);
  if (sum !== undefined) return sum;
  return all.some((s) => s.totals.unreportedTurns > 0)
    ? { usd: 0, atLeast: true }
    : undefined;
}

// approved puts the owner's approval of the plan in place of the build's spec
// step, whose start is the build's. rest is the planning's cost where no plan
// line holds it: on a Plan row of its own before the approval. A build without
// a spec step has it on its own plan step, summed; without either line (no
// course yet) the Plan row stands first, so the rows add up to the total.
function approved(
  run: RunModel,
  rest?: Money,
  plan: { version?: number; at?: string } = {},
): RunModel {
  const spec = run.steps.find((l) => l.step.id === "spec");
  const costLine: StepLine = {
    step: { id: "plan", state: "done", round: 1 },
    key: "spec:plan",
    costOnly: true,
    passes: [],
    runs: [],
    cost: rest,
  };
  if (!spec) {
    if (rest === undefined) return run;
    const own = run.steps.find((l) => l.step.id === "plan" && !l.decision);
    if (!own) return { ...run, steps: [costLine, ...run.steps] };
    const cost = own.cost ? sumCosts([own.cost, rest]) : rest;
    return {
      ...run,
      // With a cost the row names its model again, the orchestrator's too.
      steps: run.steps.map((l) =>
        l === own
          ? { ...l, cost, ...(l.step.model && { model: l.step.model }) }
          : l,
      ),
    };
  }
  const version = plan.version ?? spec.version;
  const specId = spec.step.spec?.sessionId;
  const word = decisionLine(
    "spec",
    {
      kind: "plan",
      given: true,
      waits: [],
      ...(version !== undefined && { version }),
      ...(spec.step.at !== undefined && { buildAt: spec.step.at }),
      ...(specId !== undefined && { specId }),
    },
    plan.at,
  );
  return {
    ...run,
    steps: run.steps.flatMap((l) =>
      l !== spec ? [l] : rest === undefined ? [word] : [costLine, word],
    ),
  };
}

// withPlanning puts the steps of the spec a build was started from before the
// build's own, the approval between them in place of the spec step: that says
// neither who checked the plan nor whether the approved version was checked.
// Not listed, the approval stands alone. The planning cost stands at these
// steps, part of the run's total: one conversation writes mock and plan, its
// cost is not split over steps.
export function withPlanning(
  run: RunModel,
  planning: PlanningFrom | undefined,
  sessions: readonly SessionSummary[],
  usage: SessionUsage | undefined,
  nowMs: number,
): RunModel {
  const linked = usage?.linked ?? [];
  if (!planning?.session.course) return approved(run, spentBy(linked));

  const spec = planning.session;
  const c = planning.session.course;
  const frozen = specFrozen(spec);
  const now = frozen ? undefined : nowMs;
  const version = planVersion(c);
  const done = planning.steps.find(
    (s) => s.id === "plan" && s.state === "done",
  );
  const check = planning.steps.find((s) => s.id === "plan_check");
  // Approved though no check began: its reviewers could not be started.
  const unchecked = done !== undefined && check?.state === "pending";
  const stale = check?.state === "stale";

  const given = ORDER.flatMap((id) =>
    planning.steps.filter((s) => s.id === id),
  );
  const startOfStep = (s: CourseStep) => spansOf(c, s)[0]?.at ?? s.at;
  const lines = given.map((from): StepLine => {
    const s = frozen ? resting(from) : from;
    // It waits on the owner in the spec session, not here.
    if (s.id === "mock_review") return mockDecision(`spec:${s.id}`, s, []);
    const spans = spansOf(c, s);
    const at = startOfStep(s);
    const line: StepLine = {
      step: s,
      key: `spec:${s.id}`,
      planning: true,
      course: c,
      ...(at !== undefined && { at }),
      ...stepTime(c, s, spans, now),
      ...(s.model !== undefined && { model: s.model }),
      times: passesOf(s, spans),
      passes: planningPasses(c, s, spans, now),
      runs: [],
    };
    if (s.id === "mock" && s.state === "done") line.files = filesIn(c);
    if (s.id === "plan" && version) line.version = version;
    if (s.id === "plan_check") {
      if (unchecked) line.unchecked = version ?? 1;
      // A reviewer from before this cycle's checks checked another plan,
      // unless it answered in this one: it can stay open over the approval.
      const from = Date.parse(spans[0]?.at ?? "");
      line.runs = sessions
        .filter(
          (x) =>
            x.parentId === spec.id &&
            x.reviewRole === "plan-reviewer" &&
            (!(Date.parse(x.createdAt) < from) ||
              answersOf(c, x.id).length > 0),
        )
        .map((x) =>
          reviewerRun(
            x,
            linked.find((u) => u.sessionId === x.id),
            answersOf(c, x.id),
          ),
        )
        .sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
      if (s.state === "done" || stale)
        line.verdicts = verdictsIn(c, checkPass(c));
      if (stale) {
        const last = checkPass(c);
        line.objections = (c.objections ?? []).filter(
          (o) => (o.pass ?? last) === last,
        ).length;
      }
      // What the listed reviewers cost, their sessions' whole totals: a bound
      // where a turn's cost went unreported.
      const spent = spentBy(
        line.runs.flatMap((r) => {
          const u = linked.find((x) => x.sessionId === r.id);
          return u ? [u] : [];
        }),
      );
      if (spent) line.cost = spent;
    }
    return line;
  });

  // By the steps' starts: a decision's own time is its end.
  const startOf = (i: number): number => {
    for (const s of given.slice(i)) {
      const t = Date.parse(startOfStep(s) ?? "");
      if (!Number.isNaN(t)) return t;
    }
    return Infinity;
  };
  const sorted = lines
    .map((line, i) => ({ line, t: startOf(i), i }))
    .sort((a, b) => (a.t === b.t ? a.i - b.i : a.t - b.t))
    .map((x) => x.line);

  // The rest of the linked cost stands at the plan: all but the reviewers the
  // check lists, priced or not. Reviewers without a line, earlier versions and
  // revisions stay in.
  const atCheck = new Set(
    sorted.find((l) => l.key === "spec:plan_check")?.runs.map((r) => r.id) ??
      [],
  );
  const rest = spentBy(linked.filter((u) => !atCheck.has(u.sessionId)));
  const plan = sorted.find((l) => l.key === "spec:plan");
  const own = approved(run, plan ? undefined : rest, {
    version: version || undefined,
    at: done?.at,
  });
  const steps = [...sorted, ...own.steps];
  if (!plan || rest === undefined) return { ...own, steps };
  const mock = sorted.find((l) => l.key === "spec:mock");
  return {
    ...own,
    steps: steps.map((l) => {
      if (l === plan) return { ...l, cost: rest };
      // A mock that ran: its cost is in the plan's amount.
      if (l === mock && l.step.state !== "pending")
        return { ...l, costInPlan: true };
      return l;
    }),
  };
}
