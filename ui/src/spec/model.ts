import type { Course, CourseObjection, SessionSummary } from "../api/types.gen";
import { checkPass, offState, planVersion, stepOf } from "../course/model";
import type { PlanItem, TimelineItem } from "../timeline/fold";

// SpecDoc is the document a spec session's page shows: its newest plan, its
// version and the text of the version before.
export interface SpecDoc {
  plan: PlanItem;
  version?: number;
  before?: { text: string; version?: number };
}

const plansOf = (items: readonly TimelineItem[]) =>
  items.filter((i): i is PlanItem => i.type === "plan");

// planVersions numbers a spec session's plans: the newest is the course's
// version, or the count of them from a host that does not count.
export function planVersions(
  items: readonly TimelineItem[],
  course: Pick<Course, "steps"> | undefined,
): ReadonlyMap<string, number> {
  const plans = plansOf(items);
  const newest = (course && planVersion(course)) || plans.length;
  return new Map(
    plans.flatMap((p, i) => {
      const n = newest - (plans.length - 1 - i);
      return n > 0 ? [[p.key, n] as const] : [];
    }),
  );
}

// specDoc is the newest plan with the one before it. A revision's first plan
// is compared with the approved one it starts from, which came with its first
// message. Undefined before the first plan.
export function specDoc(
  items: readonly TimelineItem[],
  versions: ReadonlyMap<string, number>,
): SpecDoc | undefined {
  const plans = plansOf(items);
  const plan = plans[plans.length - 1];
  if (!plan) return undefined;
  const version = versions.get(plan.key);
  const prev = plans[plans.length - 2];
  const base = items.find((i) => i.type === "user" && i.spec);
  const from = base?.type === "user" ? base.spec : undefined;
  const before = prev
    ? { text: prev.request.plan, version: versions.get(prev.key) }
    : from && { text: from.plan, version: from.version };
  return {
    plan,
    ...(version !== undefined && { version }),
    ...(before && { before }),
  };
}

// planCounts says how large a plan is: its unit headings and its acceptance
// criteria (the ids that start a line).
export function planCounts(text: string): { units: number; criteria: number } {
  const units = text.match(/^#{2,6}\s+(?:unit\s+|u)\d+\b/gim)?.length ?? 0;
  const ids = new Set(
    [...text.matchAll(/^[\s>*_+\-[\]x.\d)`]*\b(AC-\d+)\b/gm)].map((m) => m[1]),
  );
  return { units, criteria: ids.size };
}

// Reader is one reviewer of the plan check and its newest answer.
export interface Reader {
  id: string;
  session?: SessionSummary;
  // It has not answered the pass that runs now.
  reading: boolean;
  // Absent: it never answered.
  answer?: { count: number; objections: readonly CourseObjection[] };
}

export interface CheckView {
  readers: Reader[];
  // Objections nobody is named for (a reviewer that is no session, counts
  // that do not add up).
  unnamed: readonly CourseObjection[];
  // The plan version the last check read, and that a newer one came since.
  read?: number;
  stale: boolean;
  unread: boolean;
}

// checkView is the plan check by reviewer, undefined while none began.
export function checkView(
  course: Course,
  specId: string,
  sessions: readonly SessionSummary[],
): CheckView | undefined {
  const step = stepOf(course, "plan_check");
  if (!step || offState(step.state) || step.state === "pending")
    return undefined;
  const running = step.state === "running";
  const pass = checkPass(course);
  const answers = course.answers ?? [];
  const objections = course.objections ?? [];
  // A pass's objections stand in the order its reviewers answered: each
  // takes its count. Counts that do not add up (a pass cut from the course, a
  // failed reviewer's objections) tell nobody's: the pass's stay unnamed.
  const matesOf = (n: number) => answers.filter((x) => x.pass === n);
  const passOf = (n: number) =>
    objections.filter((o) => (o.pass ?? pass) === n);
  const addsUp = (n: number) =>
    matesOf(n).reduce((sum, x) => sum + x.count, 0) === passOf(n).length;
  const shareOf = (a: (typeof answers)[number]) => {
    if (!addsUp(a.pass)) return [];
    const mates = matesOf(a.pass);
    const all = passOf(a.pass);
    const from = mates
      .slice(0, mates.indexOf(a))
      .reduce((n, x) => n + x.count, 0);
    return all.slice(from, from + a.count);
  };
  // A reviewer from before this cycle's checks read another plan, unless it
  // answered in this one.
  const began = Date.parse(
    course.spans?.find((s) => s.step === "plan_check")?.at ?? "",
  );
  const listed = sessions
    .filter(
      (s) =>
        s.parentId === specId &&
        s.reviewRole === "plan-reviewer" &&
        (!(Date.parse(s.createdAt) < began) ||
          answers.some((a) => a.session === s.id)),
    )
    .sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt));
  const ids = new Set([
    ...listed.map((s) => s.id),
    ...answers.map((a) => a.session),
  ]);
  const told = new Set<number>();
  const readers = [...ids].map((id): Reader => {
    const last = answers
      .filter((a) => a.session === id)
      .reduce<(typeof answers)[number] | undefined>(
        (best, a) => (best && best.pass > a.pass ? best : a),
        undefined,
      );
    if (last) told.add(last.pass);
    const session = listed.find((s) => s.id === id);
    return {
      id,
      ...(session && { session }),
      reading: running && session?.status === "working" && last?.pass !== pass,
      ...(last && { answer: { count: last.count, objections: shareOf(last) } }),
    };
  });
  // A host from before answers were counted names nobody: a lone reviewer's
  // objections are its own, several stay unnamed.
  const counted = answers.length > 0;
  const loose = counted
    ? [...told].filter((n) => !addsUp(n)).flatMap(passOf)
    : passOf(pass);
  const nameless = !counted && loose.length > 0 && !running;
  const lone = nameless && readers.length === 1;
  return {
    readers: lone
      ? [
          {
            ...readers[0],
            answer: { count: loose.length, objections: loose },
          },
        ]
      : nameless
        ? []
        : readers,
    unnamed: lone ? [] : loose,
    ...(step.read !== undefined && { read: step.read }),
    stale: step.state === "stale",
    unread: step.state === "missing",
  };
}
