import type {
  Course,
  CourseSpan,
  CourseState,
  CourseStep,
  CourseStepId,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import {
  firstRepo,
  now,
  offState,
  shownCurrent,
  shownSteps,
  STATIONS,
  stationOf,
  stepKey,
  unitCount,
  unitLabel,
  unitsOf,
  type Station,
} from "./model";
import { specFrozen } from "../shell/specs";

// The work order: a task and every session that works on it (its spec, its
// build, the units and checks they start), shown as one slip with the same
// stamps on each of their pages (docs/ideas/mocks/work-order.html).

type S = SessionSummary;

// Member is how the session stands to the order's lead: the lead itself, a
// session the lead (or its spec) started, or the lead's built spec. Anything
// but lead is read-only: the owner talks to the lead (a spec built simply,
// its own lead, is frozen too: specFrozen).
type Member = "lead" | "child" | "spec";

// The order a session belongs to: whose course the slip shows, which session
// one talks to, where this session stands on it.
export interface Order {
  // Whose course the slip shows: a steered build; a spec before it is built
  // or one built simply (then the owner talks to its build); the session
  // itself when alone.
  lead: S;
  // The order's course, the lead's.
  course: Course;
  // The spec session whose plan steps fill Planning on a build.
  planning?: PlanningFrom;
  // Where this session works on the slip. Absent on the lead (unless it
  // shows a unit), and on a child the course does not place.
  here?: Here;
  member: Member;
}

export interface PlanningFrom {
  session: S;
  steps: CourseStep[];
  spans: CourseSpan[];
}

// UnitRef is a unit as the units table names it: the code its title gives,
// else its place among its step's units (n, from 1: the table's res.unit);
// title is the rest of its title.
interface UnitRef {
  id: string;
  code?: string;
  n: number;
  title?: string;
}

export interface Here {
  station: Station;
  step?: CourseStepId;
  unit?: UnitRef;
  // A subagent unit revealed inside the lead's own page.
  shown?: boolean;
}

const PLAN_STEPS: readonly CourseStepId[] = [
  "mock",
  "mock_review",
  "plan",
  "plan_check",
];

const find = (sessions: readonly S[], id: string | undefined) =>
  id ? sessions.find((s) => s.id === id) : undefined;

// builtInto is the listed build a frozen spec belongs to: the one built from
// it, or the one a sent revision went to (both read-only, as specFrozen). An
// open revision is still the owner's to talk to: none.
function builtInto(s: S, sessions: readonly S[]): S | undefined {
  if (s.kind !== "spec") return undefined;
  return find(
    sessions,
    s.builtBy || (s.revisionSentAt ? s.revisionOf : undefined),
  );
}

// unitRef names the course's unit id, undefined when the course has none.
function unitRef(c: Course, id: string) {
  const u = c.units?.find((x) => x.id === id);
  if (!u) return undefined;
  const step: "units" | "fixes" = u.step === "fixes" ? "fixes" : "units";
  const n = unitsOf(c, step).indexOf(u) + 1;
  const { code, title } = unitLabel(u.title);
  const ref: UnitRef = {
    id,
    n,
    ...(code && { code }),
    ...(title && { title }),
  };
  return { u, step, ref };
}

// childHere places a started session on its lead's course: a check by its
// review role (asked first: a check is never a unit), a unit session by the
// course's unit with its id.
function childHere(child: S, c: Course): Here | undefined {
  if (child.reviewRole === "plan-reviewer")
    return { station: "planning", step: "plan_check" };
  if (child.reviewRole === "reviewer")
    return { station: "inspection", step: "code_review" };
  const r = unitRef(c, child.id);
  if (!r?.u.session) return undefined;
  return { station: "workshop", step: r.step, unit: r.ref };
}

// planningOf is the spec session a build's spec step names, with its plan
// steps as its marker list shows them: the approved revision when one was
// sent, so the step, not the build's specId. Undefined while that session is
// not listed or has no course.
export function planningOf(
  lead: S,
  sessions: readonly S[],
): PlanningFrom | undefined {
  const c = lead.course;
  if (!c || c.ship) return undefined;
  const id = c.steps.find((s) => s.id === "spec")?.spec?.sessionId;
  const spec = id !== lead.id ? find(sessions, id) : undefined;
  if (!spec?.course) return undefined;
  return {
    session: spec,
    steps: shownSteps(spec.course).filter((s) => PLAN_STEPS.includes(s.id)),
    spans: (spec.course.spans ?? []).filter((sp) =>
      PLAN_STEPS.includes(sp.step),
    ),
  };
}

function make(
  lead: S & { course: Course },
  sessions: readonly S[],
  member: Member,
  here: Here | undefined,
): Order {
  const planning = planningOf(lead, sessions);
  return {
    lead,
    course: lead.course,
    member,
    ...(planning && { planning }),
    ...(here && { here }),
  };
}

const hasCourse = (s: S | undefined): s is S & { course: Course } =>
  s?.course !== undefined;

// steered: a build whose course leads its spec's order. A simple build has
// none, or only the ship course every owner session carries (gate, merge,
// release): its spec keeps its own plan steps.
const steered = (s: S | undefined): s is S & { course: Course } =>
  hasCourse(s) && !s.course.ship;

// orderOf is the order session belongs to; undefined when no course applies
// (a plain session, a child of a session without one). shownUnit: a unit's
// id revealed in the lead's own page.
export function orderOf(
  session: S,
  sessions: readonly S[],
  shownUnit?: string,
): Order | undefined {
  if (session.parentId) {
    const parent = find(sessions, session.parentId);
    if (!parent) return undefined;
    // A check the spec started belongs to the build once a steered build
    // built the spec.
    const build = builtInto(parent, sessions);
    const lead = steered(build) ? build : parent;
    if (!hasCourse(lead)) return undefined;
    return make(lead, sessions, "child", childHere(session, lead.course));
  }
  const build = builtInto(session, sessions);
  // A spec built simply keeps its own: there is no order to show beyond it.
  if (steered(build))
    return make(build, sessions, "spec", { station: "planning" });
  if (!hasCourse(session)) return undefined;
  const r =
    shownUnit !== undefined ? unitRef(session.course, shownUnit) : undefined;
  return make(
    session,
    sessions,
    "lead",
    r && { station: "workshop", step: r.step, unit: r.ref, shown: true },
  );
}

// Stamp is what the slip prints for a step: its state, "you" where the
// course waits on the owner, "next" for a step still to come that the
// owner's word (go) covers, "open" for an acceptance check nobody ran or
// could read: it holds nothing, so it is no alarm.
export type Stamp =
  | "done"
  | "pending"
  | "next"
  | "running"
  | "you"
  | "ci"
  | "stale"
  | "open"
  | "missing"
  | "refused"
  | "failed"
  | "overridden";

export interface SlipRow {
  id: CourseStepId;
  repo?: string;
  stamp: Stamp;
  // The stamp's time; absent when the course gave none.
  at?: string;
  // The step's passes (×n), from the course's spans.
  passes: number;
  version?: number;
  // A units or fixes step's runs done of all, as the sidebar's line counts.
  units?: { done: number; total: number };
  // The session the step happened in when not the lead.
  from?: string;
  here?: boolean;
}

interface SlipStation {
  station: Station;
  rows: SlipRow[];
  // The most urgent of its rows.
  stamp: Stamp;
  // This session works at the station: marked at its row when one has here,
  // else on the station itself (a built spec).
  here?: boolean;
  // Holds the step the course is at.
  current?: boolean;
}

export interface Slip {
  stations: SlipStation[];
  at?: { station: Station; row: SlipRow };
  earlier?: { cycles: number; version?: string };
}

// SlipStatus is what now() reads beside the lead's summary: the lead's
// status as its view shows it (the summary's when absent) and the sessions
// the lead started.
interface SlipStatus {
  status?: SessionStatus;
  started: readonly Pick<S, "status" | "turnStartedAt">[];
}

// URGENCY orders the stamps by how much a station wants the eye; a station
// is done only when all its rows are.
const URGENCY: readonly Stamp[] = [
  "refused",
  "failed",
  "missing",
  "you",
  "running",
  "ci",
  "stale",
  "open",
  "overridden",
  "next",
  "pending",
];

// SHIP_STATIONS are the stations an owner's own session that ships fills:
// its gate is inspected, its merge, release and deploy shipped.
const SHIP_STATIONS: readonly Station[] = ["inspection", "shipping"];

// GO_STEPS are the steps the owner's word goes through, in order.
const GO_STEPS: readonly CourseStepId[] = ["merge", "release", "deploy"];

export const isGoStep = (id: CourseStepId) => GO_STEPS.includes(id);

// covered: the owner's word (go) reaches the row's step: a step up to its
// through, in its repository (the first one without; a deploy is the
// session's).
export function covered(c: Course, r: Pick<SlipRow, "id" | "repo">): boolean {
  const go = c.go;
  if (!go) return false;
  const n = GO_STEPS.indexOf(r.id);
  if (n < 0 || n > GO_STEPS.indexOf(go.through)) return false;
  return r.repo === undefined || r.repo === (go.repo ?? firstRepo(c));
}

const STAMP: Partial<Record<CourseState, Stamp>> = {
  done: "done",
  pending: "pending",
  running: "running",
  ci: "ci",
  stale: "stale",
  missing: "missing",
  refused: "refused",
  failed: "failed",
  overridden: "overridden",
};

// stampOf is a step's stamp. "you" covers only a step not through yet: at a
// refused merge now() waits on the owner too, and the slip says refused. A
// frozen spec's steps rest (rests): one it last stood at runs no more, it
// stamps as one that never came.
function stampOf(s: CourseStep, waits: boolean, rests: boolean): Stamp {
  if (rests && s.state === "running") return "pending";
  if (waits && (s.state === "pending" || s.state === "running")) return "you";
  if (s.id === "acceptance" && s.state === "missing") return "open";
  return STAMP[s.state] ?? "pending";
}

// passesOf counts a step's spans in its repository; a step past pending ran
// at least once, a host without spans aside.
function passesOf(s: CourseStep, spans: readonly CourseSpan[]): number {
  const key = stepKey(s);
  const n = spans.filter(
    (sp) => stepKey({ id: sp.step, repo: sp.repo }) === key,
  ).length;
  return s.state === "pending" ? n : Math.max(1, n);
}

// slipOf is the order's slip: its steps by station, in course order within
// each, stamped as the course stands. A step that does not apply (off) or
// not in this cycle (none) drops out, as in the strip.
export function slipOf(order: Order, o: SlipStatus): Slip {
  const c = order.course;
  const lead = order.lead;
  // An owner's own session that ships is not steered: nothing waits on the
  // owner's word there, as in its view.
  const n = c.ship
    ? undefined
    : now(
        {
          status: o.status ?? lead.status,
          turnStartedAt: lead.turnStartedAt,
          lastActivityAt: lead.lastActivityAt,
          course: c,
          kind: lead.kind,
          builtBy: lead.builtBy,
          revisionSentAt: lead.revisionSentAt,
        },
        o.started,
      );
  const waits = n?.mode === "you" && n.step ? stepKey(n.step) : undefined;
  // A frozen lead (a spec built simply) rests: no step is current, none runs.
  const rests = specFrozen(lead);
  const cur = rests ? undefined : shownCurrent(c);
  // The planning's steps are a built spec's (a build's spec step names it):
  // they rest the same way.
  const planRests =
    order.planning !== undefined && specFrozen(order.planning.session);
  const curKey = cur && stepKey(cur);
  const here = order.here;

  const row = (
    s: CourseStep,
    spans: readonly CourseSpan[],
    from: string | undefined,
    own: boolean,
  ): SlipRow & { own: boolean } => {
    // A version of 0 is one the host did not count, as specVersion.
    const v = s.version ?? (s.id === "spec" ? s.spec?.version : undefined);
    const version = v !== undefined && v > 0 ? v : undefined;
    // Only the lead's own steps carry runs: the planning's never do.
    const units =
      own && (s.id === "units" || s.id === "fixes")
        ? unitCount(c, s.id)
        : undefined;
    const stamp = stampOf(
      s,
      own && waits === stepKey(s),
      own ? rests : planRests,
    );
    return {
      id: s.id,
      ...(s.repo !== undefined && { repo: s.repo }),
      stamp: own && stamp === "pending" && covered(c, s) ? "next" : stamp,
      ...(s.at !== undefined && { at: s.at }),
      passes: passesOf(s, spans),
      ...(version !== undefined && { version }),
      ...(units && { units }),
      ...(from !== undefined && { from }),
      own,
    };
  };

  const p = order.planning;
  const all = [
    ...(p?.steps ?? [])
      .filter((s) => !offState(s.state))
      .map((s) => row(s, p?.spans ?? [], p?.session.id, false)),
    ...shownSteps(c)
      .filter((s) => !offState(s.state) && !(p && s.id === "spec"))
      .map((s) =>
        row(
          s,
          c.spans ?? [],
          s.id === "spec" ? s.spec?.sessionId : undefined,
          true,
        ),
      ),
  ];
  // The course lists a deploy only once the session first called its tool;
  // the wait line offers one as soon as the session may: the slip lists it
  // too, at the end of Shipping (a course with no shipping steps, a spec's,
  // gets none; a gate alone is inspected, it ships nothing). No step stands
  // behind it: nothing to open, never current (own: false), and it leaves
  // the station's lamp to the listed steps.
  const shipsSteps = all.some((r) => stationOf(r.id) === "shipping");
  const listed = c.steps.some((s) => s.id === "deploy");
  const offered =
    c.deployable === true && !listed && shipsSteps
      ? ({
          id: "deploy" as const,
          stamp: covered(c, { id: "deploy" }) ? "next" : "pending",
          passes: 0,
          own: false,
        } satisfies SlipRow & { own: boolean })
      : undefined;
  if (offered) all.push(offered);
  // One mark: a build that plans itself beside its spec's planning lists a
  // plan check twice, and nothing tells whose check the session is; the
  // spec's comes first.
  const mark = all.find((r) => r.id === here?.step);
  if (mark) mark.here = true;

  // A spec before its build shows the stations to come empty: the order
  // starts there. One built simply, its build steering none, does not.
  const keepEmpty =
    !c.ship && lead.kind === "spec" && !lead.builtBy && !lead.revisionSentAt;
  const stations: SlipStation[] = [];
  let at: Slip["at"];
  for (const station of c.ship ? SHIP_STATIONS : STATIONS) {
    const mine = all.filter((r) => stationOf(r.id) === station);
    if (mine.length === 0 && !keepEmpty) continue;
    const curRow = mine.find(
      (r) => r.own && curKey !== undefined && stepKey(r) === curKey,
    );
    const rows = mine.map(({ own: _own, ...r }) => r);
    const lit = rows.filter((_, i) => mine[i] !== offered);
    const stamp =
      URGENCY.find((u) => lit.some((r) => r.stamp === u)) ??
      (lit.length > 0 ? "done" : "pending");
    const shown = curRow && rows[mine.indexOf(curRow)];
    if (shown && !at) at = { station, row: shown };
    stations.push({
      station,
      rows,
      stamp,
      ...(here?.station === station && { here: true }),
      ...(shown && { current: true }),
    });
  }

  const earlier = c.earlier ?? [];
  const version = [...earlier].reverse().find((e) => e.version)?.version;
  return {
    stations,
    ...(at && { at }),
    ...(earlier.length > 0 && {
      earlier: { cycles: earlier.length, ...(version && { version }) },
    }),
  };
}
