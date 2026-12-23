import type {
  Course,
  CourseEarlier,
  CourseGoThrough,
  CourseOwnerDecision,
  CoursePass,
  CourseSpan,
  CourseStep,
  CourseStepId,
  CourseUnit,
  Provider,
  SessionSummary,
  SessionUsage,
  UsageOwnCall,
  UsageStarted,
  UsageSubagent,
  UsageTurn,
} from "../api/types.gen";
import { costOf, modelRows, money, others } from "../composer/usage";
import {
  checkPass,
  offState,
  ownersStep,
  planVersion,
  releaseOf,
  shownSteps,
  stepKey,
  took,
  unitCount,
  unitsOf,
  type Now,
} from "../course/model";
import { startedLines } from "../sidebar/group";
import type { Folded, TimelineItem, ToolRow } from "../timeline/fold";

// Money is an amount in US dollars as the factory view shows it. atLeast: an
// unpriced turn is in it (a lower bound, marked ≥). That a subagent's share
// of a turn is an estimate is not marked: only clutter (owner decision).
// atMost: another's share that is not known is in it (an upper bound, marked
// ≤); never with atLeast. estimate: a running turn's work is in it, at list
// rate (marked ≈ where neither bound is).
export interface Money {
  usd: number;
  atLeast: boolean;
  atMost?: boolean;
  estimate?: boolean;
}

// RunLine is a child session or a subagent unit under a step.
export interface RunLine {
  kind: "session" | "unit";
  id: string;
  // The openable child session (a session run, or a session unit).
  sessionId?: string;
  title?: string;
  model?: string;
  state: "running" | "done" | "failed";
  doing?: string;
  // The child session waits on the owner (question, approval, plan).
  waiting?: boolean;
  at: string;
  ms?: number;
  added?: number;
  removed?: number;
  cost?: Money;
  // Live tokens of a running subagent.
  tokens?: number;
  // More work a message handed to a unit's session (followUps).
  followUp?: true;
  // A plan review session, told apart by its model alone: its objections in
  // each check pass it answered.
  answers?: { pass: number; count: number }[];
}

// LiveAgent is a subagent tool row of the stream whose task has not ended.
export interface LiveAgent {
  toolId: string;
  agentType?: string;
  startedAt?: string;
  tokens?: number;
  // Launched to run on by itself: the ledger gives such a call no share.
  background?: true;
}

// EndedAgent is a subagent tool row of the stream that ended.
export interface EndedAgent extends LiveAgent {
  state: "done" | "failed";
  ms?: number;
}

// PassLine is one run-through of a step that ran more than once.
export interface PassLine {
  n: number;
  at: string;
  end?: string;
  ms?: number;
  // Without an end yet: ms counts up to now.
  running?: boolean;
  // The plan version of a plan pass, or the version a plan check read.
  version?: number;
  read?: number;
  // Plan check: objections of this pass; plan: objections its check raised.
  objections?: number;
  // Code review findings of this pass.
  level?: string;
  count?: number;
  cut?: boolean;
  // A gate pass's repository.
  repo?: string;
  // A mock round's pages.
  files?: string[];
}

// Decision is a fixed decision of the owner's: the word on a mock, a plan's
// approval, a go, a merge let through. One not given is waited on while the
// run waits at one of its steps for that very word (waitRow), else still to
// come.
export interface Decision {
  kind: "mock" | "plan" | "go" | "override";
  given: boolean;
  // The keys of the steps that wait on the owner for it.
  waits: string[];
  // go: how far it goes.
  through?: CourseGoThrough;
  // override: what the merge lacked.
  missing?: CourseStepId[];
  // plan: the version approved, when the build of it began, and its spec
  // session.
  version?: number;
  buildAt?: string;
  specId?: string;
}

// StepLine is one step row of the run.
export interface StepLine {
  step: CourseStep;
  key: string;
  at?: string;
  ms?: number;
  // ms counts up to now.
  running?: boolean;
  model?: string;
  version?: number;
  times?: number;
  units?: { done: number; total: number };
  passes: PassLine[];
  runs: RunLine[];
  // The runs' costs and own together.
  cost?: Money;
  // The orchestrator's own model calls that worked for the step.
  own?: Money;
  // A mock of the spec session, its cost is in the Plan line's amount.
  costInPlan?: boolean;
  // A step of the spec's planning (withPlanning): it ran in the spec session,
  // whose course its fact reads.
  planning?: boolean;
  course?: Course;
  // The newest mock round's pages.
  files?: string[];
  // A plan check that never began, and the version approved without it.
  unchecked?: number;
  // A stale plan check's objections, of its last pass.
  objections?: number;
  // The planning's cost alone, its session not listed: no time, no fact.
  costOnly?: boolean;
  // A row of the owner's, no step: no model, no cost, no passes, no runs.
  decision?: Decision;
  // No step of the course (breakdownLine): pending while it lasts, then done.
  breakdown?: boolean;
}

// RunModel is the factory view's row model: the course's steps with their
// passes and runs, the orchestration outside them, earlier cycles, the total,
// and the cost broken down by model. total and byModel are the cost popover's
// figures (composer/usage.ts), never sums of their own: the two stand side by
// side.
export interface RunModel {
  steps: StepLine[];
  orchestrating: { model: string; cost?: Money };
  earlier?: { cycles: number; cost?: Money };
  total?: Money;
  byModel: { provider: Provider; model: string; cost?: Money }[];
  sessions: number;
}

// PLACED are the steps an unassigned subagent or started session is placed
// under, by a span containing its start.
const PLACED: readonly CourseStepId[] = [
  "plan_check",
  "code_review",
  "acceptance",
  "mock",
  "units",
  "fixes",
];

const isPlacedStep = (id: CourseStepId) => PLACED.includes(id);

// spansOf are a step's spans in this cycle, in its repository.
export function spansOf(
  c: Course,
  s: Pick<CourseStep, "id" | "repo">,
): CourseSpan[] {
  const key = stepKey(s);
  return (c.spans ?? []).filter(
    (sp) => stepKey({ id: sp.step, repo: sp.repo }) === key,
  );
}

// passesOf counts a step's passes: its spans in its repository;
// a step past pending ran at least once, a host without spans aside.
export function passesOf(s: CourseStep, spans: readonly CourseSpan[]): number {
  return s.state === "pending" ? spans.length : Math.max(1, spans.length);
}

// objectionsIn returns the objections of one plan check pass. A host before
// passes names none: they are the last check's (checkPass).
function objectionsIn(c: Course, n: number): number {
  const last = checkPass(c);
  return (c.objections ?? []).filter((o) => (o.pass ?? last) === n).length;
}

// answersOf are a review session's answers in the course's check passes.
export function answersOf(
  c: Course,
  sessionId: string,
): { pass: number; count: number }[] {
  return (c.answers ?? [])
    .filter((a) => a.session === sessionId)
    .map(({ pass, count }) => ({ pass, count }));
}

// passObjections is how many objections a plan check pass raised; undefined
// while nothing says so. Its reviewers' answers know best: the course drops
// an old pass's objections and keeps none for an answer nobody could read.
function passObjections(c: Course, n: number): number | undefined {
  const listed = objectionsIn(c, n);
  const answers = (c.answers ?? []).filter((a) => a.pass === n);
  const told = Math.max(
    listed,
    answers.reduce((sum, a) => sum + a.count, 0),
  );
  if (told > 0) return told;
  const check = c.steps.find((s) => s.id === "plan_check");
  if (check?.state === "missing" && n === checkPass(c)) return undefined;
  return c.answers?.length && !answers.length ? undefined : 0;
}

// Timed is a duration; running: a span of it has no end yet, ms counts up to
// now.
interface Timed {
  ms?: number;
  running?: boolean;
}

// timed measures spans. Whether one is open tells what runs, never the step's
// state: a background push leaves the gate stale while it runs, and a step
// put back to pending keeps its ended spans.
function timed(
  spans: readonly Pick<CourseSpan, "at" | "end">[],
  now: number | undefined,
): Timed {
  const ms = took(spans, now);
  if (ms === undefined) return {};
  return now !== undefined && spans.some((sp) => sp.end === undefined)
    ? { ms, running: true }
    : { ms };
}

// stepTime is how long a step took. The spans of a release CI cuts cover the
// command that started it alone: it counts from there while CI runs, and has
// no duration after, the course does not say when CI ended.
export function stepTime(
  c: Course,
  s: CourseStep,
  spans: readonly CourseSpan[],
  now: number | undefined,
): Timed {
  if (s.state === "ci") return s.at ? timed([{ at: s.at }], now) : {};
  return inCI(c, s) ? {} : timed(spans, now);
}

const inCI = (c: Course, s: CourseStep) =>
  s.id === "release" && !!releaseOf(c, s.repo)?.run;

function spanLine(
  n: number,
  at: string,
  end: string | undefined,
  step: CourseStep,
  time: Timed,
  sp: CourseSpan | undefined,
): PassLine {
  const line: PassLine = { n, at, ...time };
  if (end !== undefined) line.end = end;
  if (sp?.repo !== undefined) line.repo = sp.repo;
  else if (step.repo !== undefined) line.repo = step.repo;
  return line;
}

// passRows expands a step that ran more than once into one line per
// run-through: an ordinary step from its spans, code review from course.passes
// beside its spans, plan check from checkPass/objections beside its spans, and
// plan from its version when the spans are fewer. now: none for a course at
// rest, whose open span has no duration.
export function passRows(
  c: Course,
  s: CourseStep,
  spans: readonly CourseSpan[],
  now: number | undefined,
): PassLine[] {
  const reviews: CoursePass[] = c.passes ?? [];
  let count = spans.length;
  if (s.id === "plan") {
    count = Math.max(count, planVersion(c) ?? 0);
  } else if (s.id === "plan_check") {
    count = Math.max(count, checkPass(c));
  } else if (s.id === "code_review") {
    count = Math.max(count, reviews.length);
  }
  if (count <= 1) return [];

  const out: PassLine[] = [];
  for (let i = 0; i < count; i++) {
    const n = i + 1;
    const sp = spans[i];
    const review = s.id === "code_review" ? reviews[i] : undefined;
    const at = review?.at ?? sp?.at ?? s.at ?? "";
    const end = review?.end ?? sp?.end;
    // A plan version proposed again without a check between has no span of its
    // own: nobody knows how long it took.
    const measured = review ? { at, end } : sp;
    const time = measured && !inCI(c, s) ? timed([measured], now) : {};
    const line = spanLine(n, at, end, s, time, review ? undefined : sp);
    if (s.id === "plan") {
      line.version = n;
      line.objections = passObjections(c, n);
    } else if (s.id === "plan_check") {
      line.read = n === count && s.read !== undefined ? s.read : n;
      line.objections = passObjections(c, n);
    } else if (s.id === "code_review" && review) {
      if (review.level !== undefined) line.level = review.level;
      if (review.count !== undefined) line.count = review.count;
      if (review.cut !== undefined) line.cut = review.cut;
    }
    out.push(line);
  }
  return out;
}

// earlierBoundary is the latest time found in the earlier cycles: their spans'
// end or at, their merge and release times.
function earlierBoundary(
  earlier: readonly CourseEarlier[],
): number | undefined {
  let max: number | undefined;
  const take = (iso: string | undefined) => {
    if (iso === undefined) return;
    const t = Date.parse(iso);
    if (Number.isNaN(t)) return;
    max = max === undefined ? t : Math.max(max, t);
  };
  for (const e of earlier) {
    for (const sp of e.spans ?? []) {
      take(sp.at);
      take(sp.end);
    }
    take(e.mergedAt);
    take(e.releasedAt);
  }
  return max;
}

// earlierCost sums the own turns and started sessions that ended by boundary:
// they belong to earlier cycles, not to the steps.
function earlierCost(
  c: Course,
  started: readonly SessionSummary[],
  usage: SessionUsage | undefined,
  boundary: number | undefined,
): {
  cost?: Money;
  sessionIds: Set<string>;
  turnSubagentIds: Set<string>;
} {
  const listed = new Set(started.map((s) => s.id));
  const units = new Set((c.units ?? []).map((u) => u.id));
  const usageStarted = new Map(
    (usage?.started ?? []).map((s) => [s.sessionId, s]),
  );
  const sessionIds = new Set<string>();
  for (const s of started) {
    if (boundary === undefined) continue;
    const ended = Date.parse(s.endedAt ?? s.lastActivityAt);
    if (!Number.isNaN(ended) && ended <= boundary) sessionIds.add(s.id);
  }
  for (const s of usage?.started ?? []) {
    if (!listed.has(s.sessionId) && !units.has(s.sessionId)) {
      sessionIds.add(s.sessionId);
    }
  }

  const turns: UsageTurn[] = [];
  const turnSubagentIds = new Set<string>();
  if (boundary !== undefined) {
    for (const turn of usage?.turns ?? []) {
      const ended = Date.parse(turn.endedAt);
      if (Number.isNaN(ended) || ended > boundary) continue;
      turns.push(turn);
      for (const sa of turn.subagents) turnSubagentIds.add(sa.toolId);
    }
  }

  let sum: number | undefined;
  let atLeast = false;
  let estimate = false as boolean;
  for (const turn of turns) {
    if (turn.costUsd !== undefined) sum = (sum ?? 0) + turn.costUsd;
    else atLeast = true;
  }
  const counted = new Set<string>();
  const addSession = (u: UsageStarted | undefined) => {
    if (!u) return;
    counted.add(u.sessionId);
    const { total, lowerBound, estimate: open } = costOf(u);
    if (total !== undefined) sum = (sum ?? 0) + total;
    if (lowerBound) atLeast = true;
    if (open) estimate = true;
  };
  for (const s of started) {
    if (sessionIds.has(s.id) && usageStarted.has(s.id))
      addSession(usageStarted.get(s.id));
  }
  for (const u of usage?.started ?? []) {
    if (!sessionIds.has(u.sessionId) || counted.has(u.sessionId)) continue;
    addSession(u);
  }
  const cost: Money | undefined =
    sum !== undefined
      ? { usd: sum, atLeast, ...(estimate && { estimate }) }
      : undefined;
  return {
    ...(cost !== undefined && { cost }),
    sessionIds,
    turnSubagentIds,
  };
}

// asMoney is a cost popover's figure as the factory view's.
function asMoney({
  total,
  lowerBound,
  estimate,
}: ReturnType<typeof money>): Money | undefined {
  return total === undefined
    ? undefined
    : { usd: total, atLeast: lowerBound, ...(estimate && { estimate }) };
}

function sessionCost(u: Spent | undefined): Money | undefined {
  return u && asMoney(costOf(u));
}

// openCost is a call's estimated share of the running turn.
const openCost = (usd: number): Money => ({
  usd,
  atLeast: false,
  estimate: true,
});

function sessionState(status: SessionSummary["status"]): RunLine["state"] {
  if (
    status === "working" ||
    status === "queued" ||
    status === "question" ||
    status === "approval" ||
    status === "plan"
  )
    return "running";
  if (status === "failed") return "failed";
  return "done";
}

// sessionWaits: the session waits on the owner.
function sessionWaits(s: SessionSummary): boolean {
  return (
    s.status === "question" || s.status === "approval" || s.status === "plan"
  );
}

// sessionDoing is what a running session does: its own line, or the wait it
// asks the owner (the text only; the view words one without).
function sessionDoing(s: SessionSummary): string | undefined {
  return sessionWaits(s) ? s.waitingFor : s.doing;
}

// sessionMs is a listed session's duration: up to now while it runs or waits
// on the owner, else to its end or last activity.
function sessionMs(s: SessionSummary, now: number): number | undefined {
  const start = Date.parse(s.createdAt);
  const end =
    sessionState(s.status) === "running"
      ? now
      : Date.parse(s.endedAt ?? s.lastActivityAt);
  if (Number.isNaN(start) || Number.isNaN(end)) return undefined;
  return Math.max(0, end - start);
}

// sessionRun is a started session as a run line of a step.
function sessionRun(
  s: SessionSummary,
  at: string,
  usage: UsageStarted | undefined,
  now: number,
): RunLine {
  const state = sessionState(s.status);
  const waiting = sessionWaits(s);
  const model = s.model || usage?.model;
  const title = s.title || undefined;
  const cost = sessionCost(usage);
  const doing = state === "running" ? sessionDoing(s) : undefined;
  const ms = sessionMs(s, now);
  return {
    kind: "session",
    id: s.id,
    sessionId: s.id,
    ...(title !== undefined && { title }),
    ...(model !== undefined && { model }),
    state,
    ...(waiting && { waiting: true }),
    ...(doing !== undefined && { doing }),
    at,
    ...(ms !== undefined && { ms }),
    ...(cost !== undefined && { cost }),
  };
}

// reviewerRun is a plan review session as a run line. Its title is the same
// for every reviewer of a round, and it ends with the approval, long after
// it answered: neither it nor that time is shown.
export function reviewerRun(
  s: SessionSummary,
  usage: UsageStarted | undefined,
  answers: { pass: number; count: number }[],
): RunLine {
  const line = sessionRun(s, s.createdAt, usage, 0);
  delete line.title;
  delete line.ms;
  return { ...line, answers };
}

// unitSessionRun is a unit run as a started child session.
function unitSessionRun(
  unit: CourseUnit,
  summary: SessionSummary | undefined,
  usage: UsageStarted | undefined,
): RunLine {
  const model = summary?.model || usage?.model;
  const title = unit.title ?? summary?.title;
  const state = unit.state;
  const waiting = summary !== undefined && sessionWaits(summary);
  const doing =
    state === "running" && summary !== undefined
      ? sessionDoing(summary)
      : undefined;
  const cost = sessionCost(usage);
  return {
    kind: "session",
    id: unit.id,
    sessionId: unit.id,
    ...(title !== undefined && { title }),
    ...(model !== undefined && { model }),
    state,
    ...(waiting && { waiting: true }),
    ...(doing !== undefined && { doing }),
    at: unit.at,
    ...(unit.ms !== undefined && { ms: unit.ms }),
    ...(unit.added !== undefined && { added: unit.added }),
    ...(unit.removed !== undefined && { removed: unit.removed }),
    ...(cost !== undefined && { cost }),
  };
}

// unitSubagentRun is a unit run as a subagent call: its cost is the estimated
// share of its finished call, or what it cost so far in the running turn
// (open); while it runs, its live tokens too.
function unitSubagentRun(
  unit: CourseUnit,
  step: CourseStep,
  subagent: UsageSubagent | undefined,
  live: ReadonlyMap<string, LiveAgent>,
  open: number | undefined,
): RunLine {
  const running = unit.state === "running";
  const tokens = running ? live.get(unit.id)?.tokens : undefined;
  const ended = running ? undefined : subagent?.costUsd;
  const cost = sumCosts([
    ...(ended !== undefined ? [{ usd: ended, atLeast: false }] : []),
    ...(open !== undefined ? [openCost(open)] : []),
  ]);
  const title = unit.title ?? (subagent?.agentType || undefined);
  const model = step.model || undefined;
  return {
    kind: "unit",
    id: unit.id,
    ...(title !== undefined && { title }),
    ...(model !== undefined && { model }),
    state: unit.state,
    at: unit.at,
    ...(unit.ms !== undefined && { ms: unit.ms }),
    ...(unit.added !== undefined && { added: unit.added }),
    ...(unit.removed !== undefined && { removed: unit.removed }),
    ...(cost !== undefined && { cost }),
    ...(tokens !== undefined && { tokens }),
  };
}

function placedSubagentRun(sa: UsageSubagent, step: CourseStep): RunLine {
  const state = sa.status === "ok" ? "done" : "failed";
  const cost =
    sa.costUsd !== undefined ? { usd: sa.costUsd, atLeast: false } : undefined;
  const model = step.model || undefined;
  return {
    kind: "unit",
    id: sa.toolId,
    ...(sa.agentType !== "" && { title: sa.agentType }),
    ...(model !== undefined && { model }),
    state,
    at: sa.startedAt,
    ms: sa.durationMs,
    ...(cost !== undefined && { cost }),
  };
}

function contains(sp: CourseSpan, at: number): boolean {
  if (Number.isNaN(at)) return false;
  const start = Date.parse(sp.at);
  if (Number.isNaN(start) || at < start) return false;
  if (sp.end === undefined) return true;
  const end = Date.parse(sp.end);
  return !Number.isNaN(end) && at <= end;
}

// followUps are the spans of units or fixes in which no run of theirs began:
// a message handed a session more work, which the course lists as no unit.
function followUps(
  spans: readonly CourseSpan[],
  line: StepLine,
  now: number,
): RunLine[] {
  return spans
    .filter((sp) => !line.runs.some((r) => contains(sp, Date.parse(r.at))))
    .map((sp) => {
      const { ms } = timed([sp], now);
      return {
        kind: "unit",
        id: `span:${sp.seq}`,
        followUp: true,
        state: sp.end === undefined ? "running" : "done",
        at: sp.at,
        ...(ms !== undefined && { ms }),
      };
    });
}

// stepAtStart is the step (of PLACED) whose span contains the time, if any.
function stepAtStart(
  c: Course,
  steps: readonly StepLine[],
  at: string,
): StepLine | undefined {
  const t = Date.parse(at);
  if (Number.isNaN(t)) return undefined;
  for (const line of steps) {
    if (!isPlacedStep(line.step.id)) continue;
    if (spansOf(c, line.step).some((sp) => contains(sp, t))) return line;
  }
  return undefined;
}

// stepOfCall is the step an own model call of the orchestrator at t worked
// for: the one running then, the last begun of several.
function stepOfCall(
  c: Course,
  steps: readonly StepLine[],
  t: number,
): StepLine | undefined {
  let found: { line: StepLine; from: number } | undefined;
  for (const line of steps) {
    for (const sp of spansOf(c, line.step)) {
      const from = Date.parse(sp.at);
      if (contains(sp, t) && (!found || from > found.from))
        found = { line, from };
    }
  }
  return found?.line;
}

// stepAfter is the step that begins next after t, by until at the latest: the
// call that reads a review and starts the fix belongs to the fix.
function stepAfter(
  c: Course,
  steps: readonly StepLine[],
  t: number,
  until: number,
): StepLine | undefined {
  let found: { line: StepLine; from: number } | undefined;
  for (const line of steps) {
    for (const sp of spansOf(c, line.step)) {
      const from = Date.parse(sp.at);
      if (from > t && from <= until && (!found || from < found.from))
        found = { line, from };
    }
  }
  return found?.line;
}

// reviewLine is the code review a code-reviewer's run from..to overlaps. The
// course begins the step at the Skill call inside the subagent, seconds after
// the subagent's own start: the span containing that start misses it.
function reviewLine(
  c: Course,
  steps: readonly StepLine[],
  from: number,
  to: number,
): StepLine | undefined {
  return steps.find(
    (line) =>
      line.step.id === "code_review" &&
      spansOf(c, line.step).some(
        (sp) =>
          Date.parse(sp.at) <= to &&
          (sp.end === undefined || Date.parse(sp.end) >= from),
      ),
  );
}

// BREAKDOWN is the key of the breakdown's line.
export const BREAKDOWN = "breakdown";

// breakdownLine is the time a build's orchestrator reads the spec and splits
// the work, from the spec to the first step that begins. The course has no
// step for it: its units are pending until the first one starts, and the page
// would stand still meanwhile. Only in a build's first cycle, the one the
// spec begins. now is undefined while nobody works: an open breakdown then
// has no duration, the owner's time is not the orchestrator's.
function breakdownLine(
  c: Course,
  now: number | undefined,
): StepLine | undefined {
  const at = c.steps.find((s) => s.id === "spec" && s.state === "done")?.at;
  const units = c.steps.find((s) => s.id === "units");
  if (at === undefined || !units || c.earlier?.length) return undefined;
  const from = Date.parse(at);
  // A push before the first unit (a shared contract, say) runs the gate in
  // the middle of the split: it ends nothing. The units tell their own start
  // too: the host drops the oldest spans of a long cycle.
  const begun = [
    ...c.steps
      .filter((s) => s.id !== "spec" && s.id !== "gate")
      .map((s) => spansOf(c, s)[0]?.at ?? (s.state === "pending" ? "" : s.at)),
    ...(c.units ?? []).map((u) => u.at),
  ]
    .filter((x): x is string => !Number.isNaN(Date.parse(x ?? "")))
    .sort((a, b) => Date.parse(a) - Date.parse(b));
  const end = begun[0];
  // A revised spec came in while the build was under way.
  if (Number.isNaN(from) || Date.parse(end ?? "") < from) return undefined;
  return {
    step: {
      id: "units",
      state: end === undefined ? "pending" : "done",
      round: units.round,
    },
    key: BREAKDOWN,
    breakdown: true,
    at,
    ...timed([{ at, end }], now),
    passes: [],
    runs: [],
  };
}

// Spent is a session's ended turns and its running one.
export type Spent = Pick<UsageStarted, "totals" | "open">;

// sumSpent is what these sessions cost so far.
export function sumSpent(all: readonly Spent[]): Money | undefined {
  const cost = sumCosts(all.map(sessionCost).filter((m) => m !== undefined));
  // A session of unpriced turns alone has no cost to say so.
  if (cost === undefined) return undefined;
  return {
    ...cost,
    atLeast: all.some((s) => s.totals.unreportedTurns > 0),
  };
}

function totalMoney(usage: SessionUsage | undefined): Money | undefined {
  return usage && asMoney(money(usage));
}

// buildMoney is the total without the planning: what the steps and the
// orchestrating share.
function buildMoney(usage: SessionUsage | undefined): Money | undefined {
  if (!usage) return undefined;
  return sumSpent([usage, ...usage.started]);
}

export function sumCosts(costs: readonly Money[]): Money | undefined {
  if (costs.length === 0) return undefined;
  return {
    usd: costs.reduce((n, c) => n + c.usd, 0),
    atLeast: costs.some((c) => c.atLeast),
    ...(costs.some((c) => c.estimate) && { estimate: true }),
  };
}

// CostRole is a composition's role as its cost is told apart: a name may come
// once per model (several plan reviewers).
export interface CostRole {
  name: string;
  model: string;
}

// roleOf is the role a started session filled, by the composition's names;
// undefined for a member of the spec and build group and for a session with
// worktrees of its own, which no role covers.
function roleOf(s: UsageStarted): string | undefined {
  if (s.link !== undefined) return undefined;
  if (s.reviewRole === "plan-reviewer") return "plan-reviewer";
  if (s.reviewRole === "reviewer") return "code-reviewer";
  return s.worksIn !== undefined ? "implementer" : undefined;
}

// RoleCosts is the costs of a composition's roles, in their order, and what
// no role covers (other): the agents a role's subagent started itself (in a
// measured turn their calls count to the top-level call's role), a call of
// another kind, a session that fits no role. specWriter is the spec
// sessions' own, without their reviewers (the Run's planning has both), with
// the model the first of them runs on.
export interface RoleCosts {
  roles: (Money | undefined)[];
  other?: Money;
  specWriter?: { cost: Money; model?: string };
}

// roleCosts splits the run's total over the roles, so that all of it together
// is the total again: a role's are the subagent calls of its kind and the
// sessions it ran in, the spec's reviewers too, the orchestrator's its own
// turns less their subagents' shares. A call without a share (a
// background one) leaves its cost in the orchestrator's, then an upper
// bound. A foreground one in a measured turn (own) counts nowhere: it is a
// nested agent, whose calls are in the top-level call's share. Undefined where
// the ledger knows nothing of a role. The running turn counts as far as it is
// priced; kinds are its subagent calls' (agentKinds), one without falls under
// other. A background one of it has no share, as once the turn has ended.
export function roleCosts(
  usage: SessionUsage | undefined,
  roles: readonly CostRole[],
  kinds?: ReadonlyMap<string, AgentKind>,
): RoleCosts {
  if (!usage) return { roles: roles.map(() => undefined) };
  const calls = (usage.turns ?? []).flatMap((t) =>
    t.subagents.filter(
      (sa) => sa.costUsd !== undefined || t.own === undefined || sa.background,
    ),
  );
  // The role's index, -1: none. A plan reviewer's session counts on its role's
  // model only: the spec's may have run on others than this composition's. A
  // role listed once takes its other sessions whatever their model, as the
  // catalog may name another by now. A subagent call does not name its model.
  const indexOf = (name: string | undefined, model?: string) => {
    const named = roles.flatMap((r, i) =>
      r.name === name && r.name !== "orchestrator" ? [i] : [],
    );
    const anyModel = model === undefined || name !== "plan-reviewer";
    if (named.length === 1 && anyModel) return named[0];
    return named.find((i) => roles[i].model === model) ?? -1;
  };
  const isSpec = (s: UsageStarted) =>
    s.link === "spec" || s.link === "revision";
  const booked = ledgerBackground(usage);
  const inTurn = usage.open?.subagents ?? [];
  // Launched in this turn: an earlier turn's is among calls.
  const launched = inTurn.filter(
    (sa) => kinds?.get(sa.toolId)?.background && !booked.has(sa.toolId),
  );
  const running = inTurn.filter(
    (sa) =>
      sa.costUsd !== undefined &&
      !launched.includes(sa) &&
      !booked.has(sa.toolId),
  );
  const parts: {
    at: number;
    usd?: number;
    atLeast: boolean;
    estimate?: boolean;
  }[] = [
    ...calls.map((sa) => ({
      at: indexOf(sa.agentType),
      usd: sa.costUsd,
      atLeast: sa.costUsd === undefined,
    })),
    ...running.map((sa) => ({
      at: indexOf(kinds?.get(sa.toolId)?.agentType),
      usd: sa.costUsd,
      atLeast: false,
      estimate: true,
    })),
    ...launched.map((sa) => ({
      at: indexOf(kinds?.get(sa.toolId)?.agentType),
      atLeast: true,
    })),
    ...others(usage)
      .filter((s) => !isSpec(s))
      .map((s) => {
        const { total, lowerBound, estimate } = costOf(s);
        return {
          at: indexOf(roleOf(s), s.model),
          usd: total,
          atLeast: lowerBound,
          estimate,
        };
      }),
  ];
  const sumOf = (at: number): Money | undefined => {
    const mine = parts.filter((p) => p.at === at);
    if (mine.every((p) => p.usd === undefined)) return undefined;
    return {
      usd: mine.reduce((n, p) => n + (p.usd ?? 0), 0),
      atLeast: mine.some((p) => p.atLeast),
      ...(mine.some((p) => p.estimate) && { estimate: true }),
    };
  };
  const orchestrator = (): Money | undefined => {
    const all = sessionCost(usage);
    if (all === undefined) return undefined;
    const atMost =
      launched.length > 0 || calls.some((sa) => sa.costUsd === undefined);
    // Bounded on neither side: no figure at all.
    if (all.atLeast && atMost) return undefined;
    return {
      ...all,
      usd:
        all.usd -
        [...calls, ...running].reduce((n, sa) => n + (sa.costUsd ?? 0), 0),
      ...(atMost && { atMost }),
    };
  };
  const other = sumOf(-1);
  const specs = others(usage).filter(isSpec);
  const written = sumSpent(specs);
  return {
    roles: roles.map((r, i) =>
      r.name === "orchestrator" ? orchestrator() : sumOf(i),
    ),
    ...(other !== undefined && { other }),
    ...(written !== undefined && {
      specWriter: { cost: written, model: specs[0].model },
    }),
  };
}

function byModel(usage: SessionUsage | undefined): RunModel["byModel"] {
  if (!usage) return [];
  return modelRows(usage).map((r) => ({
    provider: r.provider as Provider,
    model: r.model,
    ...(r.costUsd !== undefined && {
      cost: {
        usd: r.costUsd,
        atLeast: false,
        ...(r.estimate && { estimate: true }),
      },
    }),
  }));
}

function* subagentTools(folded: Pick<Folded, "items">): Generator<ToolRow> {
  for (const item of folded.items) {
    if (item.type !== "fold") continue;
    for (const row of item.rows)
      if (row.type === "tool" && row.kind === "subagent") yield row;
  }
}

// AgentKind is what a subagent call asked for.
export type AgentKind = Pick<LiveAgent, "agentType" | "background">;

// agentKinds are the log's subagent calls' kinds, ended ones too.
export function agentKinds(
  folded: Pick<Folded, "items">,
): Map<string, AgentKind> {
  const out = new Map<string, AgentKind>();
  for (const tool of subagentTools(folded)) out.set(tool.toolId, agentOf(tool));
  return out;
}

// ledgerBackground are the ended turns' background calls: one may run on into
// the running turn.
function ledgerBackground(usage: SessionUsage | undefined): Set<string> {
  return new Set(
    (usage?.turns ?? []).flatMap((t) =>
      t.subagents.flatMap((sa) => (sa.background ? [sa.toolId] : [])),
    ),
  );
}

// agentEnded: a background call returns at once while its task runs on: the
// task's status decides, not the call's finish; a foreground call without a
// task yet runs while the call does.
const agentEnded = ({ task, finished }: ToolRow): boolean =>
  task !== undefined ? task.status !== undefined : finished !== undefined;

// agentOf is what the stream knows of a subagent call: its kind and start.
// background is the call's own, as the ledger reads it, not its task's: a call
// sent to the background while it ran keeps its share.
function agentOf(tool: ToolRow): LiveAgent {
  const startedAt = tool.startedAt ?? tool.task?.startedAt;
  return {
    toolId: tool.toolId,
    ...(tool.agentType !== undefined &&
      tool.agentType !== "" && { agentType: tool.agentType }),
    ...(startedAt !== undefined && { startedAt }),
    ...(tool.background && { background: true as const }),
  };
}

// liveAgents maps each running subagent tool call to what the stream knows
// of it, its tokens so far too.
export function liveAgents(
  folded: Pick<Folded, "items">,
): Map<string, LiveAgent> {
  const out = new Map<string, LiveAgent>();
  for (const tool of subagentTools(folded)) {
    if (agentEnded(tool)) continue;
    const tokens = tool.task?.usage?.tokens;
    out.set(tool.toolId, {
      ...agentOf(tool),
      ...(tokens !== undefined && { tokens }),
    });
  }
  return out;
}

// endedAgents maps each top-level subagent call that ended to what the stream
// knows of it. The ledger has it only once its turn ended.
export function endedAgents(
  folded: Pick<Folded, "items">,
): Map<string, EndedAgent> {
  const out = new Map<string, EndedAgent>();
  for (const tool of subagentTools(folded)) {
    if (tool.nested || !agentEnded(tool)) continue;
    const { task, finished } = tool;
    const background = task?.background || tool.background;
    // A background call's finish is its launch's.
    const ms =
      (background ? undefined : finished?.durationMs) ??
      task?.usage?.durationMs;
    const failed =
      (finished !== undefined && finished.status !== "ok") ||
      task?.status === "failed" ||
      task?.status === "stopped";
    out.set(tool.toolId, {
      ...agentOf(tool),
      state: failed ? "failed" : "done",
      ...(ms !== undefined && { ms }),
    });
  }
  return out;
}

// agentRun is a subagent call the ledger lacks, placed under a step, with
// what it cost so far (open).
function agentRun(
  agent: LiveAgent & Partial<EndedAgent>,
  step: CourseStep,
  at: string,
  open: number | undefined,
): RunLine {
  const model = step.model || undefined;
  return {
    kind: "unit",
    id: agent.toolId,
    ...(agent.agentType !== undefined &&
      agent.agentType !== "" && {
        title: agent.agentType,
      }),
    ...(model !== undefined && { model }),
    state: agent.state ?? "running",
    at,
    ...(agent.ms !== undefined && { ms: agent.ms }),
    ...(open !== undefined && { cost: openCost(open) }),
    ...(agent.tokens !== undefined && { tokens: agent.tokens }),
  };
}

// notesTitle: the line is the wrap-up's "Release notes" as a title, a heading
// or bold, with at most a version, a bracket or a colon and the rest after it.
// The words come from the orchestrator's prompt (wrapUpRules in the backend's
// roles.go), which prescribes no markup: changed there alone, the wrap-up
// silently stops being kept.
function notesTitle(line: string): boolean {
  const title = /^ {0,3}(?:(?:[-*+]|\d+[.)]) +)?((?:#{1,6} |\*\*|__).*)$/.exec(
    line,
  )?.[1];
  if (title === undefined) return false;
  return /^release[ -]notes(?:\s*:.*|\s*(?:[–—\u00b7-]\s*)?(?:\([^)]*\)|v?\d[\w.]*)\s*:?)?$/i.test(
    title.replace(/^#+ +|\*\*|__/g, "").trim(),
  );
}

// releaseNotes is a text from its release notes' title on, the wrap-up's other
// blocks with it; undefined for a text without, or with them in a code block.
export function releaseNotes(text: string): string | undefined {
  if (!/release[ -]notes/i.test(text)) return undefined;
  const lines = text.split(/\r?\n/);
  let fence: string | undefined;
  for (const [i, line] of lines.entries()) {
    if (fence !== undefined) {
      const end = /^\s*(`{3,}|~{3,})\s*$/.exec(line);
      if (end?.[1].startsWith(fence)) fence = undefined;
      continue;
    }
    // A block may open on a list item's own line. Backticks after the opening
    // ones make it inline code.
    const open =
      /^\s*(?:(?:[-*+]|\d+[.)])\s+)*(?:(`{3,})[^`]*|(~{3,}).*)$/.exec(line);
    if (open) fence = open[1] ?? open[2];
    else if (notesTitle(line)) return lines.slice(i).join("\n");
  }
  return undefined;
}

// workSeq is where the newest unit, fix or code review began: a wrap-up from
// before it is of finished work. Not where the cycle began: a mere plan
// proposal opens one, and a cycle closed without a merge leaves no trace.
export function workSeq(c: Course | undefined): number {
  const spans = [
    ...(c?.earlier?.slice(-1)[0]?.spans ?? []),
    ...(c?.spans ?? []),
  ];
  return spans
    .filter((sp) => ["units", "fixes", "code_review"].includes(sp.step))
    .reduce((max, sp) => Math.max(max, sp.seq), 0);
}

// latest is the last owner message and the last assistant text of the log.
// wrapUp is the last wrap-up with release notes, once a later message or
// answer took its place: a question after it must not take the notes away.
// Only a turn's last answer is one, a draft on the way is not. since is where
// the newest work began (workSeq): a wrap-up from before it is history.
export function latest(
  items: readonly TimelineItem[],
  since = 0,
): {
  you?: { text: string; ts: string };
  said?: { text: string; ts?: string };
  wrapUp?: { text: string; ts?: string };
} {
  let you: { text: string; ts: string } | undefined;
  let said: { text: string; ts?: string } | undefined;
  let saidItem: TimelineItem | undefined;
  for (const item of items) {
    if (item.type === "user") {
      if (item.origin !== "user" || item.fromSession !== undefined) continue;
      if (item.text.trim() === "") continue;
      you = { text: item.text, ts: item.ts };
      // An answer older than the newest owner message is not its answer.
      said = undefined;
      saidItem = undefined;
    } else if (item.type === "text") {
      if (item.text.trim() === "") continue;
      said = {
        text: item.text,
        ...(item.ts !== undefined && { ts: item.ts }),
      };
      saidItem = item;
    }
  }
  let wrapUp: { text: string; ts?: string } | undefined;
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.seq !== undefined && item.seq < since) break;
    if (item.type !== "text") continue;
    // The latest answer shows its own.
    if (item !== saidItem && !item.endsTurn) continue;
    const text = releaseNotes(item.text);
    if (text === undefined) continue;
    if (item !== saidItem)
      wrapUp = { text, ...(item.ts !== undefined && { ts: item.ts }) };
    break;
  }
  return {
    ...(you !== undefined && { you }),
    ...(said !== undefined && { said }),
    ...(wrapUp !== undefined && { wrapUp }),
  };
}

function compareAt(a: RunLine, b: RunLine): number {
  const ta = Date.parse(a.at);
  const tb = Date.parse(b.at);
  if (Number.isNaN(ta) || Number.isNaN(tb)) return 0;
  return ta - tb;
}

// checkFirst puts the plan check directly before the plan: a check runs before
// the plan it belongs to is approved. For the rows only: the step a course
// stands at (current) goes by the course's own order.
function checkFirst(steps: readonly CourseStep[]): CourseStep[] {
  const check = steps.find((s) => s.id === "plan_check");
  if (!check || !steps.some((s) => s.id === "plan")) return [...steps];
  return steps.flatMap((s) =>
    s === check ? [] : s.id === "plan" ? [check, s] : [s],
  );
}

// isOwners: the step is a decision of the owner's (a mock's review, the spec
// approved), shown as one: no work is booked at it.
const isOwners = (id: CourseStepId) => id === "mock_review" || id === "spec";

const DECIDES: Record<Decision["kind"], CourseStepId> = {
  mock: "mock_review",
  plan: "plan",
  go: "merge",
  override: "merge",
};

// decisionLine is a decision's row; at: when it was given.
export function decisionLine(
  key: string,
  decision: Decision,
  at: string | undefined,
): StepLine {
  return {
    step: {
      id: DECIDES[decision.kind],
      state: decision.given ? "done" : "pending",
      round: 1,
    },
    key: `decision:${decision.kind}:${key}`,
    ...(decision.given && at !== undefined && { at }),
    passes: [],
    runs: [],
    decision,
  };
}

// mockDecision is the row in place of a mock's review.
export const mockDecision = (
  key: string,
  s: CourseStep,
  waits: string[],
): StepLine =>
  decisionLine(key, { kind: "mock", given: s.state === "done", waits }, s.at);

const GO: readonly CourseStepId[] = ["merge", "release", "deploy"];

// goCovers: the go reaches the step. One without a repository is for each.
const goCovers = (
  d: Pick<CourseOwnerDecision, "through" | "repo">,
  s: CourseStep,
) =>
  GO.indexOf(s.id) <= GO.indexOf(d.through ?? "merge") &&
  (d.repo === undefined || s.repo === undefined || s.repo === d.repo);

// wantsGo: the step is still to come on a go not given yet: the one in force
// (c.go) does not reach it; one that ended carries nothing. None is wanted for
// a merge let through while that holds, for a step under way, nor for a
// release the repository's CI cuts.
const wantsGo = (c: Course, s: CourseStep) =>
  !["done", "running", "ci", "overridden"].includes(s.state) &&
  !offState(s.state) &&
  !(s.id === "release" && s.selfRelease) &&
  !(c.go && goCovers(c.go, s));

// withDecisions puts the owner's decisions between the steps: the word on a
// mock in place of its review, a plan's approval after it (a build from a
// spec has it in its planning, withPlanning), each go before the first step
// it carried, each merge let through before that merge, and the go still to
// give before the first step that wants one, after it when that failed.
function withDecisions(c: Course, lines: readonly StepLine[]): StepLine[] {
  const fromSpec = c.steps.some((s) => s.id === "spec");
  const out = lines.flatMap((l) => {
    const s = l.step;
    if (s.id === "mock_review") return [mockDecision(l.key, s, [l.key])];
    if (s.id !== "plan" || fromSpec || offState(s.state)) return [l];
    return [
      l,
      decisionLine(
        l.key,
        {
          kind: "plan",
          given: s.state === "done",
          // Before a proposal there is nothing to approve.
          waits: s.state === "pending" ? [] : [l.key],
          ...(l.version !== undefined && { version: l.version }),
        },
        s.at,
      ),
    ];
  });

  const ship = out.filter((l) => GO.includes(l.step.id));
  if (ship.length === 0) return out;
  const before = new Map<StepLine, StepLine[]>();
  const after = new Map<StepLine, StepLine>();
  const put = (at: StepLine | undefined, row: StepLine) => {
    const to = at ?? ship[0];
    before.set(to, [...(before.get(to) ?? []), row]);
  };
  const given = c.decisions ?? [];
  const goes = given.filter((d) => d.kind === "go");
  for (const d of given) {
    const n = given.filter((x) => x.kind === d.kind).indexOf(d);
    if (d.kind === "go") {
      const at = ship.find(
        ({ step: s }) =>
          goCovers(d, s) &&
          !(s.state === "done" && Date.parse(s.at ?? "") < Date.parse(d.at)),
      );
      const through = d.through ?? "merge";
      put(
        at,
        decisionLine(
          String(n),
          { kind: "go", given: true, waits: [], through },
          d.at,
        ),
      );
    } else {
      const at = ship.find(
        ({ step: s }) =>
          s.id === "merge" &&
          (d.repo === undefined || s.repo === undefined || s.repo === d.repo),
      );
      const missing = d.missing ?? [];
      put(
        at,
        decisionLine(
          String(n),
          { kind: "override", given: true, waits: [], missing },
          d.at,
        ),
      );
    }
  }
  const wanting = ship.filter((l) => wantsGo(c, l.step));
  if (wanting.length > 0) {
    // Its key is the next go's: once given, the row is the same one.
    const row = decisionLine(
      String(goes.length),
      {
        kind: "go",
        given: false,
        // A refused merge, say, asks for something else.
        waits: wanting
          .filter((l) => ownersStep(c, l.step) !== undefined)
          .map((l) => l.key),
      },
      undefined,
    );
    // What failed comes first, then the word it needs (owner decision).
    if (wanting[0].step.state === "failed") after.set(wanting[0], row);
    else put(wanting[0], row);
  }
  return out.flatMap((l) => {
    const next = after.get(l);
    return [...(before.get(l) ?? []), l, ...(next ? [next] : [])];
  });
}

// ASKED are the reasons of a wait (now) that ask for the decision. A question
// while the owner looks at a mock is about the mock.
const ASKED: Record<Decision["kind"], readonly Now["why"][]> = {
  mock: ["question", "asked"],
  plan: ["plan"],
  go: ["pull", "failed", "asked"],
  override: [],
};

// waitRow is the row the run waits on the owner at: the decision still to
// give when that is what the step waits for (why), else the step's own; none
// for a reply that asks where no decision is due (waitsAtStep).
export function waitRow(
  steps: readonly StepLine[],
  waitKey: string | undefined,
  why: Now["why"] | undefined,
): string | undefined {
  if (waitKey === undefined) return undefined;
  const asked = steps.find(
    ({ decision: d }) =>
      d &&
      !d.given &&
      d.waits.includes(waitKey) &&
      why !== undefined &&
      ASKED[d.kind].includes(why),
  );
  return asked?.key ?? (why === "asked" ? undefined : waitKey);
}

// runModel builds the factory view's rows from the session's course, the
// sessions of the run, the usage ledger and the live subagent tokens. now is
// the clock for open spans, in ms. ended are the log's ended subagent calls
// (endedAgents): the ledger lacks the running turn's.
export function runModel(
  session: SessionSummary,
  started: readonly SessionSummary[],
  usage: SessionUsage | undefined,
  live: ReadonlyMap<string, LiveAgent>,
  now: number,
  ended: ReadonlyMap<string, EndedAgent> = new Map(),
): RunModel {
  const c: Course = session.course ?? { steps: [] };
  const lines = startedLines({ session, children: [...started] });
  const runSessions = lines.flatMap((l) =>
    l.kind === "session" ? [l.session] : [],
  );
  const sessionIds = new Set(runSessions.map((s) => s.id));
  for (const unit of c.units ?? []) {
    if (unit.session) sessionIds.add(unit.id);
  }
  for (const s of usage?.started ?? []) sessionIds.add(s.sessionId);
  const sessions = sessionIds.size;
  const usageStarted = new Map(
    (usage?.started ?? []).map((s) => [s.sessionId, s]),
  );
  const subagents = new Map<string, UsageSubagent>();
  const finishedSubagents = new Set<string>();
  for (const turn of usage?.turns ?? []) {
    for (const sa of turn.subagents) {
      finishedSubagents.add(sa.toolId);
      if (!sa.background && !subagents.has(sa.toolId))
        subagents.set(sa.toolId, sa);
    }
  }
  // The running turn's subagent shares; one without a run line stays in the
  // orchestrating, and so does a background call's, as once the turn has ended.
  const booked = ledgerBackground(usage);
  const open = new Map(
    (usage?.open?.subagents ?? [])
      .filter(
        ({ toolId: id }) =>
          !booked.has(id) &&
          !live.get(id)?.background &&
          !ended.get(id)?.background,
      )
      .map((sa) => [sa.toolId, sa.costUsd]),
  );

  const earlierEntries = c.earlier ?? [];
  const hasEarlier = earlierEntries.length > 0;
  const boundary = hasEarlier ? earlierBoundary(earlierEntries) : undefined;
  const earlierInfo = hasEarlier
    ? earlierCost(c, started, usage, boundary)
    : undefined;

  const stepLines: StepLine[] = checkFirst(shownSteps(c)).map((s) => {
    const spans = spansOf(c, s);
    const at = spans[0]?.at ?? s.at;
    const v =
      s.id === "plan"
        ? (planVersion(c) ?? s.version)
        : (s.version ?? (s.id === "spec" ? s.spec?.version : undefined));
    const version = v !== undefined && v > 0 ? v : undefined;
    const count =
      s.id === "units" || s.id === "fixes" ? unitCount(c, s.id) : undefined;
    // A span of units or fixes ends whenever no run is open: a second one is
    // a gap between runs, no repeat. The runs say when they ran themselves,
    // followUps what none of them tells.
    const repeats = s.id !== "units" && s.id !== "fixes";
    const line: StepLine = {
      step: s,
      key: stepKey(s),
      ...(at !== undefined && { at }),
      ...stepTime(c, s, spans, now),
      ...(s.model !== undefined && { model: s.model }),
      ...(version !== undefined && { version }),
      ...(repeats && { times: passesOf(s, spans) }),
      ...(count !== undefined && { units: count }),
      passes: repeats ? passRows(c, s, spans, now) : [],
      runs: [],
    };
    return line;
  });
  const stepById = new Map<CourseStepId, StepLine>();
  for (const line of stepLines) {
    if (!stepById.has(line.step.id)) stepById.set(line.step.id, line);
  }

  const works = [session, ...started].some(
    (s) => s.status === "working" || s.status === "queued",
  );
  const breakdown = breakdownLine(c, works ? now : undefined);
  const breakdownAt = (at: string): StepLine | undefined => {
    if (!breakdown?.at) return undefined;
    const since = Date.parse(at) - Date.parse(breakdown.at);
    const open = breakdown.step.state === "pending";
    return since >= 0 && (open || since <= (breakdown.ms ?? 0))
      ? breakdown
      : undefined;
  };
  // In no step's span, but begun during the breakdown: its runs.
  const lineAt = (at: string): StepLine | undefined =>
    stepAtStart(c, stepLines, at) ?? breakdownAt(at);

  const unitIds = new Set((c.units ?? []).map((u) => u.id));
  const placedSessions = new Set<string>();
  const placedSubagents = new Set<string>();

  // Units and fixes expand into their runs.
  for (const stepId of ["units", "fixes"] as const) {
    const line = stepById.get(stepId);
    if (!line) continue;
    for (const unit of unitsOf(c, stepId)) {
      if (unit.session) {
        if (earlierInfo?.sessionIds.has(unit.id)) continue;
        const summary = started.find((s) => s.id === unit.id);
        line.runs.push(
          unitSessionRun(unit, summary, usageStarted.get(unit.id)),
        );
        placedSessions.add(unit.id);
      } else {
        if (earlierInfo?.turnSubagentIds.has(unit.id)) continue;
        line.runs.push(
          unitSubagentRun(
            unit,
            line.step,
            subagents.get(unit.id),
            live,
            open.get(unit.id),
          ),
        );
        placedSubagents.add(unit.id);
      }
    }
  }

  // Review sessions belong under their review step by their role.
  for (const s of runSessions) {
    if (earlierInfo?.sessionIds.has(s.id)) continue;
    const stepId =
      s.reviewRole === "plan-reviewer"
        ? "plan_check"
        : s.reviewRole === "reviewer"
          ? "code_review"
          : undefined;
    if (stepId === undefined) continue;
    const line = stepById.get(stepId);
    if (!line) continue;
    line.runs.push(
      stepId === "plan_check"
        ? reviewerRun(s, usageStarted.get(s.id), answersOf(c, s.id))
        : sessionRun(s, s.createdAt, usageStarted.get(s.id), now),
    );
    placedSessions.add(s.id);
  }

  // Any other started session belongs to the step its creation falls in.
  for (const s of runSessions) {
    if (earlierInfo?.sessionIds.has(s.id)) continue;
    if (placedSessions.has(s.id) || unitIds.has(s.id)) continue;
    if (s.reviewRole !== undefined) continue;
    const line = lineAt(s.createdAt);
    if (!line) continue;
    line.runs.push(sessionRun(s, s.createdAt, usageStarted.get(s.id), now));
    placedSessions.add(s.id);
  }

  // Any other subagent call is placed by the span containing its start, a
  // code-reviewer first by the review it overlaps (reviewLine). A background
  // call reports its launch, not its task: it is no run line.
  for (const turn of usage?.turns ?? []) {
    for (const sa of turn.subagents) {
      if (sa.background) continue;
      if (earlierInfo?.turnSubagentIds.has(sa.toolId)) continue;
      if (unitIds.has(sa.toolId) || placedSubagents.has(sa.toolId)) continue;
      const from = Date.parse(sa.startedAt);
      const line =
        (sa.agentType === "code-reviewer"
          ? reviewLine(c, stepLines, from, from + sa.durationMs)
          : undefined) ?? lineAt(sa.startedAt);
      if (!line) continue;
      line.runs.push(placedSubagentRun(sa, line.step));
      placedSubagents.add(sa.toolId);
    }
  }

  // A subagent call that is no unit and not yet in the ledger is placed the
  // same way: a running one, and one that ended in the running turn.
  const unbooked: (LiveAgent & Partial<EndedAgent>)[] = [
    ...live.values(),
    ...[...ended.values()].filter((a) => open.has(a.toolId)),
  ];
  for (const agent of unbooked) {
    if (unitIds.has(agent.toolId) || finishedSubagents.has(agent.toolId))
      continue;
    if (placedSubagents.has(agent.toolId) || agent.startedAt === undefined)
      continue;
    const from = Date.parse(agent.startedAt);
    const line =
      (agent.agentType === "code-reviewer"
        ? reviewLine(c, stepLines, from, from + (agent.ms ?? Infinity))
        : undefined) ?? lineAt(agent.startedAt);
    if (!line) continue;
    line.runs.push(
      agentRun(agent, line.step, agent.startedAt, open.get(agent.toolId)),
    );
    placedSubagents.add(agent.toolId);
  }

  // A message needs a session started before it: a unit of this cycle, or of
  // an earlier one. Without either the course is one that lists no units.
  const messaged = !!c.units?.length || hasEarlier;
  for (const stepId of ["units", "fixes"] as const) {
    const line = stepById.get(stepId);
    if (line && messaged)
      line.runs.push(...followUps(spansOf(c, line.step), line, now));
  }

  // The orchestrator's own calls, each at the step it worked for; one that
  // fits none stays in the orchestrating. An earlier cycle's turn is in
  // earlierCost whole, a call before the boundary is no step's of this cycle.
  // The running turn's stand where they will once it has ended.
  const worked = stepLines.filter((l) => !isOwners(l.step.id));
  const book = (
    calls: readonly UsageOwnCall[],
    ended: number,
    est: boolean,
  ) => {
    for (const call of calls) {
      const t = Date.parse(call.at);
      if (call.costUsd === undefined || Number.isNaN(t)) continue;
      if (boundary !== undefined && t <= boundary) continue;
      const line =
        stepOfCall(c, worked, t) ??
        breakdownAt(call.at) ??
        stepAfter(c, worked, t, ended);
      if (!line) continue;
      line.own = sumCosts([
        ...(line.own ? [line.own] : []),
        est ? openCost(call.costUsd) : { usd: call.costUsd, atLeast: false },
      ]);
    }
  };
  for (const turn of usage?.turns ?? []) {
    const ended = Date.parse(turn.endedAt);
    if (boundary !== undefined && ended <= boundary) continue;
    book(turn.own ?? [], ended, false);
  }
  book(usage?.open?.own ?? [], now, true);

  if (breakdown) {
    const spec = stepLines.findIndex((l) => l.step.id === "spec");
    stepLines.splice(spec + 1, 0, breakdown);
  }

  for (const line of stepLines) {
    line.runs.sort(compareAt);
    const cost = sumCosts(
      [...line.runs.map((r) => r.cost), line.own].filter(
        (m) => m !== undefined,
      ),
    );
    if (cost !== undefined) line.cost = cost;
    // Its cost is the orchestrator's alone: the row names that model, not the
    // step's (a review's, whose reviewer ran in the background).
    if (line.own && line.runs.length === 0) line.model = session.model;
  }

  const total = totalMoney(usage);
  const buildCost = buildMoney(usage);
  const ear = earlierInfo?.cost;
  let orchestratingCost: Money | undefined;
  if (buildCost !== undefined) {
    const stepCosts = stepLines.flatMap((l) =>
      l.cost !== undefined ? [l.cost] : [],
    );
    const subtracted = [...stepCosts, ...(ear !== undefined ? [ear] : [])];
    const rest = buildCost.usd - subtracted.reduce((n, c) => n + c.usd, 0);
    orchestratingCost = {
      // Every call at a step leaves the sums' rounding error, shown as $-0.00.
      usd: Math.abs(rest) < 1e-9 ? 0 : rest,
      atLeast: buildCost.atLeast || subtracted.some((c) => c.atLeast),
      ...((buildCost.estimate || subtracted.some((c) => c.estimate)) && {
        estimate: true,
      }),
    };
  }

  return {
    steps: withDecisions(c, stepLines),
    orchestrating: {
      model: session.model,
      ...(orchestratingCost !== undefined && { cost: orchestratingCost }),
    },
    ...(hasEarlier && {
      earlier: {
        cycles: earlierEntries.length,
        ...(ear !== undefined && { cost: ear }),
      },
    }),
    ...(total !== undefined && { total }),
    byModel: byModel(usage),
    sessions,
  };
}
