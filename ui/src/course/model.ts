import type { TFunction } from "i18next";

import {
  type Course,
  COURSE_RISK_LEVEL_VALUES,
  type CourseAcceptance,
  type CourseCriterion,
  type CourseGoThrough,
  type CourseObjection,
  type CoursePull,
  type CourseRelease,
  type CourseRisk,
  type CourseSpan,
  type CourseState,
  type CourseStep,
  type CourseStepId,
  type CourseUnit,
  type CourseWork,
  type SessionSummary,
} from "../api/types.gen";
import {
  formatDateTime,
  formatNumber,
  formatTime,
  isToday,
} from "../i18n/format";
import { specFrozen } from "../shell/specs";

// short is a commit id as git shows it short.
export function short(sha: string | undefined): string {
  return (sha ?? "").slice(0, 7);
}

// LOOK: the states that want the owner's eye.
const LOOK: CourseState[] = [
  "stale",
  "missing",
  "refused",
  "failed",
  "overridden",
];

// offState: the step does not apply (no gate) or does not happen in this
// cycle (none: a round without a plan).
export function offState(s: CourseState): boolean {
  return s === "off" || s === "none";
}

function needsLook(s: CourseStep): boolean {
  return LOOK.includes(s.state);
}

// staleCheck is a spec session's plan check that read an older plan than the
// one proposed since, while that plan is still to be approved. Once the plan
// is approved the stale stamp stays (nothing reruns it) but waits for nobody:
// the owner approved without a further pass.
export function staleCheck(c: Pick<Course, "steps">): CourseStep | undefined {
  const check = c.steps.find(
    (s) => s.id === "plan_check" && s.state === "stale",
  );
  if (!check) return undefined;
  return c.steps.find((s) => s.id === "plan")?.state === "done"
    ? undefined
    : check;
}

// looks: the step wants the owner's look in this course (needsLook), a
// plan check stale or unread (missing) behind an approved plan not: the
// owner approved without it. Nor an acceptance: it holds nothing, the merge
// that waits shows it (AcceptanceLine).
function looks(c: Pick<Course, "steps">, s: CourseStep): boolean {
  if (!needsLook(s) || s.id === "acceptance") return false;
  return (
    s.id !== "plan_check" ||
    c.steps.find((p) => p.id === "plan")?.state !== "done"
  );
}

// planVersion is the version of the newest plan proposed in the cycle;
// undefined from a host that does not count them.
export function planVersion(c: Pick<Course, "steps">): number | undefined {
  return c.steps.find((s) => s.id === "plan")?.version;
}

// checkPass is the plan check's current pass: its count, else the highest
// pass its objections name.
export function checkPass(c: Pick<Course, "steps" | "objections">): number {
  const count = c.steps.find((s) => s.id === "plan_check")?.count;
  if (count !== undefined && count > 0) return count;
  return Math.max(1, ...(c.objections ?? []).map((o) => o.pass ?? 1));
}

// objectionsOf are the objections of one check pass. A host before passes
// names none: all of them are the last check's.
function objectionsOf(
  c: Pick<Course, "objections">,
  pass: number,
): CourseObjection[] {
  return (c.objections ?? []).filter((o) => (o.pass ?? pass) === pass);
}

// deviations are the criteria an acceptance check did not find met, in the
// spec's order.
export function deviations(a: CourseAcceptance): CourseCriterion[] {
  return a.criteria.filter((c) => c.result !== "met");
}

// refused: the agent's merge waits for a stamp or the owner's pass; not once
// GitHub merged or closed the pull request without the session (overtaken).
export function refused(
  c: Course,
  overtaken?: SessionSummary["overtaken"],
): boolean {
  return (
    !overtaken?.merge &&
    c.steps.some((s) => s.id === "merge" && s.state === "refused")
  );
}

// stepOf is the step id, of repo when given: with more than one repository
// in the cycle gate, merge and release come once per repository. Without a
// repo the first in course order.
export function stepOf(
  c: Pick<Course, "steps">,
  id: CourseStepId,
  repo?: string,
): CourseStep | undefined {
  return c.steps.find(
    (s) => s.id === id && (repo === undefined || s.repo === repo),
  );
}

// stepKey is a step's place in the list: its id, and its repository when it
// names one (gate, merge, release with several repositories). With one
// repository the id alone, as before.
export function stepKey(s: Pick<CourseStep, "id" | "repo">): string {
  return s.repo ? `${s.id}@${s.repo}` : s.id;
}

// firstRepo is the repository the course names first (the session's first,
// whose pull and release the course's pull and release are); undefined with
// one repository.
export function firstRepo(c: Pick<Course, "steps">): string | undefined {
  return c.steps.find((s) => s.repo !== undefined)?.repo;
}

// pullOf is the pull request of repo's cycle: the course's own without a
// repo, else the one pulls holds for it.
export function pullOf(c: Course, repo?: string): CoursePull | undefined {
  if (repo === undefined) return c.pull;
  if (c.pulls) return c.pulls.find((p) => p.repo === repo);
  return repo === firstRepo(c) ? c.pull : undefined;
}

// releaseOf is the release of repo's cycle, as pullOf.
export function releaseOf(c: Course, repo?: string): CourseRelease | undefined {
  if (repo === undefined) return c.release;
  if (c.releases) return c.releases.find((r) => r.repo === repo);
  return repo === firstRepo(c) ? c.release : undefined;
}

// Station is where a step stands on the way: a task is planned,
// built in the workshop, inspected, shipped. Fixes stand in the workshop
// though they come after the code review: they are built there. The gate is
// inspected, not shipped: a check like the review's and the acceptance's, and a fix
// pushed after it opens the inspection again. Shipping holds the steps the
// owner's go carries (merge, release, deploy).
export type Station = "planning" | "workshop" | "inspection" | "shipping";

const STATION_OF: Record<CourseStepId, Station> = {
  spec: "planning",
  mock: "planning",
  mock_review: "planning",
  plan: "planning",
  plan_check: "planning",
  units: "workshop",
  fixes: "workshop",
  code_review: "inspection",
  acceptance: "inspection",
  gate: "inspection",
  merge: "shipping",
  release: "shipping",
  deploy: "shipping",
};

export function stationOf(id: CourseStepId): Station {
  return STATION_OF[id];
}

const CODE = /^([^\s:]{1,8}):\s+(.+)$/s;

// unitLabel is a unit's code and title: a title "<code>: <rest>" with a code
// of at most 8 characters gives both; any other has no code (the units table
// numbers it) and the whole title.
export function unitLabel(title: string | undefined): {
  code?: string;
  title: string;
} {
  const m = CODE.exec(title ?? "");
  return m ? { code: m[1], title: m[2] } : { title: title ?? "" };
}

// lane is the course as one repository sees it: the steps of the session and
// those of s's repository. A step of the session sees them all; with one
// repository that is every step.
function lane<S extends Pick<CourseStep, "repo">>(
  steps: readonly S[],
  s: Pick<CourseStep, "repo">,
): S[] {
  return s.repo === undefined
    ? [...steps]
    : steps.filter((p) => p.repo === undefined || p.repo === s.repo);
}

// begins: the step's state says something ran in this session. The gate's
// state is git's (a push by hand), the spec step's another session's (the
// approved spec a build started from, done from the start): neither began
// anything here.
export function begins(s: Pick<CourseStep, "id" | "state">): boolean {
  return (
    s.id !== "gate" &&
    s.id !== "spec" &&
    s.state !== "pending" &&
    !offState(s.state)
  );
}

// reach is how far the course got: the index of the furthest step no longer
// to come. The gate's state is git's, and an earlier push leaves it done or
// stale while steps before it are still to come: it counts only once they
// are not.
export function reach(c: Pick<Course, "steps">): number {
  let last = 0;
  c.steps.forEach((s, i) => {
    if (s.state === "pending" || offState(s.state)) return;
    const open = c.steps.slice(last + 1, i).some((p) => p.state === "pending");
    if (s.id !== "gate" || !open) last = i;
  });
  return last;
}

// current is the step the course stands at: the furthest one running, else
// the refused merge, else a failed release, else the first that wants a look (none once merged: a
// stamp gone stale behind a merge waits for nobody), else the first still to
// come after the last one reached. None once all are through. With several
// repositories each step is read in its lane (the session's steps and its
// repository's): one repository merged and released does not pass over
// another's release still to come; the first in course order wins.
export function current(c: Course): CourseStep | undefined {
  const merged = (steps: readonly CourseStep[]) =>
    steps.some(
      (s) =>
        (s.id === "merge" || s.id === "release" || s.id === "deploy") &&
        s.state === "done",
    );
  // The gate's look is an earlier push's while a step before it is still to
  // come (reach): that step is next, not the gate.
  const early = (steps: readonly CourseStep[], s: CourseStep) =>
    s.id === "gate" &&
    steps.slice(0, steps.indexOf(s)).some((p) => p.state === "pending");
  const wants = (s: CourseStep) => {
    const l = lane(c.steps, s);
    return looks(c, s) && !merged(l) && !early(l, s);
  };
  const next = (s: CourseStep) => {
    const l = lane(c.steps, s);
    return s.state === "pending" && l.indexOf(s) >= reach({ steps: l });
  };
  return (
    [...c.steps].reverse().find((s) => s.state === "running") ??
    c.steps.find((s) => s.state === "refused") ??
    // A release whose run failed is where the course stands, merged or not:
    // nothing ships until it is made.
    c.steps.find((s) => s.id === "release" && s.state === "failed") ??
    c.steps.find(wants) ??
    c.steps.find(next)
  );
}

// Mode is on whom the course waits: the owner, a machine (the gate inside a
// push, a repository's CI cutting its release), or nobody: while agents work,
// or at rest at a step still open. An open step is no wait: agents end short
// of the last one all the time (a deploy done elsewhere, a check nobody
// needs), and calling that a wait had finished sessions ask for the owner.
export type Mode = "you" | "machine" | "work" | "rest";

// NowWhy is what makes it so.
type NowWhy =
  | "approval"
  | "plan"
  | "question"
  | "child"
  | "refused"
  | "pull"
  | "failed"
  | "asked"
  | "stopped"
  | "gate"
  | "ci"
  | "working"
  | "background"
  | "children";

// Now is where the course stands: the step, on whom it waits, why, and since
// when (an ISO time; for a wait on the owner the session's last activity,
// which is the nearest Flow has).
export interface Now {
  mode: Mode;
  why: NowWhy;
  step?: CourseStep;
  since?: string;
  // The open pull request it waits on (why pull).
  pull?: number;
}

// waitsAtStep: its step is what waits on the owner. A reply that asks may ask
// about anything: the step it stands at waits for nothing.
export const waitsAtStep = (n: Now) => n.mode === "you" && n.why !== "asked";

const needs = (status: SessionSummary["status"]) =>
  status === "approval" || status === "plan" || status === "question";
const works = (status: SessionSummary["status"]) =>
  status === "working" || status === "queued";

// deployOpen: the session is offered the deploy tool. A listed deploy step
// alone is not enough: the server refuses a word through deploy (the whole
// message) unless the session is deployable.
export function deployOpen(c: Course): boolean {
  return c.deployable === true;
}

// releasesOut: every release of the cycle is out (one in CI is not yet).
export function releasesOut(c: Course): boolean {
  return c.steps.every(
    (s) => s.id !== "release" || s.state === "done" || offState(s.state),
  );
}

// ownersStep is what the course asks the owner for at a step that comes only
// on their word: the merge, release or deploy, ready to be asked. Undefined
// for any other step.
export function ownersStep(
  c: Course,
  at: CourseStep,
): "merge" | "release" | "deploy" | undefined {
  // With several repositories: the gate and merge of the step's own. A repo
  // without a pre-push hook has no gate to pass (off): the merge waits on
  // nothing else.
  const gate = stepOf(c, "gate", at.repo)?.state;
  if (
    at.id === "merge" &&
    at.state === "pending" &&
    (gate === "done" || gate === "off")
  )
    return "merge";
  // A release the repository's CI cuts (ci, selfRelease) is never the owner's.
  // One whose dispatched run failed is the owner's to ask again.
  if (
    at.id === "release" &&
    (at.state === "pending" || at.state === "failed") &&
    at.selfRelease !== true &&
    stepOf(c, "merge", at.repo)?.state === "done"
  )
    return "release";
  // The deploy once every release is out (one in CI keeps now() on the
  // machine) and none runs; only while the server takes its word.
  if (
    at.id === "deploy" &&
    at.state === "pending" &&
    deployOpen(c) &&
    c.deploy?.state !== "running" &&
    releasesOut(c)
  )
    return "deploy";
  return undefined;
}

// deployOffered: the deploy the owner may ask for though nothing waits on
// it. The server lists a deploy step only once the session first called the
// tool: before that, a released cycle has no step left and now() is done.
// Offered once a merge of the cycle is in and every release is out, while
// no deploy runs.
export function deployOffered(
  c: Course,
  overtaken?: SessionSummary["overtaken"],
): boolean {
  const listed = stepOf(c, "deploy");
  return (
    deployOpen(c) &&
    !refused(c, overtaken) &&
    (listed === undefined || listed.state === "pending") &&
    c.deploy?.state !== "running" &&
    c.steps.some((s) => s.id === "merge" && s.state === "done") &&
    releasesOut(c)
  );
}

// othersOpen: another repository than repo still has its merge or release
// to come from the owner; the deploy then is not this repository's to offer.
function othersOpen(c: Course, repo?: string): boolean {
  if (repo === undefined) return false;
  return c.steps.some(
    (s) =>
      s.repo !== undefined &&
      s.repo !== repo &&
      ((s.id === "merge" && (s.state === "pending" || s.state === "refused")) ||
        (s.id === "release" &&
          (s.state === "pending" || s.state === "failed"))),
  );
}

// selfReleasing: repo's release is cut by its own CI (selfRelease, known
// before the merge too; ci once it runs), never asked of the owner.
export function selfReleasing(c: Course, repo?: string): boolean {
  const rel = stepOf(c, "release", repo);
  return rel?.selfRelease === true || rel?.state === "ci";
}

// chainOf is how far the owner's word can go from a wait: the steps still to
// come of the waiting repository, in order. The release only while it is the
// owner's to ask (pending, as waitOf asks it; a CI cuts its own), the deploy
// while open and no other repository's merge or release is still to come
// (one click must not deploy with another repository unmerged). Empty for a
// wait that is no merge, release or deploy.
export function chainOf(
  c: Course,
  kind: string,
  repo?: string,
): CourseGoThrough[] {
  if (kind === "deploy") return ["deploy"];
  if (kind !== "merge" && kind !== "release") return [];
  const chain: CourseGoThrough[] = kind === "merge" ? ["merge"] : [];
  if (
    kind === "release" ||
    (["pending", "failed"].includes(stepOf(c, "release", repo)?.state ?? "") &&
      !selfReleasing(c, repo))
  )
    chain.push("release");
  if (deployOpen(c) && !othersOpen(c, repo)) chain.push("deploy");
  return chain;
}

// now reads where an orchestrator session's course stands from what Flow
// already holds: the session's status, its course, the sessions it started.
// Undefined without a course, once nothing is left to wait for, and for a
// frozen spec (specFrozen): the server takes no message there, its build
// carries on, so its course waits on nobody whatever step it last stood at.
// So does a spec session at rest in which nothing began yet: it was only
// talked with, there is no plan to decide, unless its last reply asks.
// It waits on the owner on evidence only (waitOn in the sidebar's group.ts):
// a request, a refused merge, a release whose run failed, a pull request open
// on GitHub, a reply that ends with a question. Any other stop is a rest.
// While a background task runs only the request counts, a refused merge does
// not: the sidebar shows such a session working (shownStatus). A failed
// session's refused merge waits all the same: no task's end wakes it.
export function now(
  session: Pick<
    SessionSummary,
    | "status"
    | "turnStartedAt"
    | "lastActivityAt"
    | "course"
    | "kind"
    | "builtBy"
    | "revisionSentAt"
    | "asksOwner"
  > &
    Partial<
      Pick<SessionSummary, "backgroundTasks" | "openPulls" | "overtaken">
    >,
  started: readonly Pick<SessionSummary, "status" | "turnStartedAt">[],
): Now | undefined {
  const c = session.course;
  if (!c || specFrozen(session)) return undefined;
  const step = shownCurrent(c);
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
  // The gate of any repository running inside the push.
  const gate = c.steps.find((s) => s.id === "gate" && s.state === "running");
  if (works(session.status)) {
    return gate
      ? { mode: "machine", why: "gate", step: gate, since: gate.at }
      : { mode: "work", why: "working", step, since: session.turnStartedAt };
  }
  const tasks = (session.backgroundTasks ?? 0) > 0;
  if ((!tasks || session.status === "failed") && refused(c, session.overtaken))
    return {
      mode: "you",
      why: "refused",
      step,
      since: c.steps.find((s) => s.id === "merge" && s.state === "refused")?.at,
    };
  // The mock is built and is the owner's to look at, whatever else runs.
  const looking = step?.id === "mock_review" && step.state === "running";
  const busy = started.filter((s) => works(s.status));
  if (looking && busy.length > 0)
    return session.asksOwner && !tasks
      ? { mode: "you", why: "asked", step, since: idle }
      : { mode: "rest", why: "stopped", step, since: idle };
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
  // The deploy waits on a release a repository's CI cuts, not on the owner.
  const ci = c.steps.find((s) => s.id === "release" && s.state === "ci");
  if (ci && step?.id === "deploy")
    return {
      mode: "machine",
      why: "ci",
      step,
      since: stepOf(c, "merge", ci.repo)?.at,
    };
  const spec = session.kind === "spec";
  const talked =
    spec &&
    session.status !== "failed" &&
    step?.id === "plan" &&
    !c.steps.some(begins);
  if (session.status !== "failed" && !tasks) {
    const failed = c.steps.find(
      (s) => s.id === "release" && s.state === "failed",
    );
    if (failed && !session.overtaken?.release)
      return { mode: "you", why: "failed", step: failed, since: idle };
    const pull = session.openPulls?.[0];
    if (pull)
      return {
        mode: "you",
        why: "pull",
        step:
          c.steps.find(
            (s) =>
              s.id === "merge" &&
              (s.repo === undefined || s.repo === pull.repo),
          ) ?? step,
        since: idle,
        pull: pull.number,
      };
    // The last reply asks the owner. A spec at its end waits on the choice of
    // its build alone.
    if (session.asksOwner && !ci && (step || !spec))
      return {
        mode: "you",
        why: "asked",
        step: talked ? undefined : step,
        since: idle,
      };
  }
  if (!step || talked) return undefined;
  // The turn ended over a background task (a push through its gate): its end
  // wakes the agent, which goes on by itself. A failed turn does not, nor
  // does a step that is the owner's to ask (ownersStep) without their go, or
  // a mock to look at: a dev server left running must not take its buttons
  // away.
  const owners =
    looking || (ownersStep(c, step) !== undefined && c.go === undefined);
  if (session.status !== "failed" && !owners && tasks)
    return gate
      ? { mode: "machine", why: "gate", step: gate, since: gate.at }
      : { mode: "work", why: "background", step };
  return { mode: "rest", why: "stopped", step, since: idle };
}

type T = TFunction<"course">;

// timeOf is an ISO time as its time of day, with the date when it is not
// today: a stamp from yesterday must not read as today's.
export function timeOf(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  return isToday(d) ? formatTime(d) : formatDateTime(d);
}

const at = (s: CourseStep) => timeOf(s.at);

// took is the time spans took, in ms: the ended ones, and an open one up to
// until when given; undefined while none counts.
export function took(
  spans: readonly Pick<CourseSpan, "at" | "end">[],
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

// unitsOf is the course's runs counted for a step (units or fixes), in the
// order they started.
export function unitsOf(
  c: Course | undefined,
  step: "units" | "fixes",
): CourseUnit[] {
  return (c?.units ?? []).filter((u) => u.step === step);
}

// unitCount is a units or fixes step's runs done of all, as the
// sidebar's line counts them; undefined while none ran.
export function unitCount(
  c: Course | undefined,
  step: "units" | "fixes",
): { done: number; total: number } | undefined {
  const runs = unitsOf(c, step);
  if (runs.length === 0) return undefined;
  const done = runs.filter((u) => u.state === "done").length;
  return { done, total: runs.length };
}

// ran: the step began in this cycle (a state past pending, or a span).
function ran(c: Pick<Course, "steps" | "spans">, id: CourseStepId): boolean {
  const s = c.steps.find((p) => p.id === id);
  return (
    (s !== undefined && s.state !== "pending" && !offState(s.state)) ||
    (c.spans ?? []).some((sp) => sp.step === id)
  );
}

// shownSteps are the steps the marker list shows: the mock and its review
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
  // Only the steps before it in its own lane: another repository's merge
  // still to come leaves this one's gate as it is.
  return shown.map((s, i) =>
    s.id === "gate" &&
    (s.state === "done" || s.state === "stale") &&
    lane(shown.slice(0, i), s).some(
      (p) => p.state === "pending" || p.state === "running",
    )
      ? {
          id: s.id,
          round: s.round,
          state: "pending",
          ...(s.repo !== undefined ? { repo: s.repo } : {}),
        }
      : s,
  );
}

// shownCurrent is the step the course stands at among the steps the marker
// list shows (shownSteps): where a step waits, works or comes next. A
// hidden step (a fixes step with a round count kept from an earlier cycle)
// is never where the course stands.
export function shownCurrent(c: Course): CourseStep | undefined {
  return current({ ...c, steps: shownSteps(c) });
}

// mergeWait is the merge the course asks the owner for and the repository it
// is for (none with one repository); undefined while no merge is theirs to
// ask. The merge line and the sidebar's words on it both read it here: with
// two repositories they must not speak of different ones.
export function mergeWait(c: Course): { repo?: string } | undefined {
  const at = shownCurrent(c);
  return at && ownersStep(c, at) === "merge" ? { repo: at.repo } : undefined;
}

// riskOf is what the host read from repo's diff; without a repo the course's
// own, the first worktree's. A repository may have several worktrees: the
// highest level of those ahead, without one the first with a risk. Undefined:
// nothing was read, which is not none.
export function riskOf(c: Course, repo?: string): CourseRisk | undefined {
  const own = repo ?? c.work?.[0]?.repo;
  const read = (c.work ?? []).filter((w) => w.repo === own && w.risk);
  const rank = (w: CourseWork) =>
    w.risk ? COURSE_RISK_LEVEL_VALUES.indexOf(w.risk.level) : -1;
  // The sort is stable: the first stays first on a tie.
  const [top] = read
    .filter((w) => w.ahead > 0)
    .sort((a, b) => rank(b) - rank(a));
  return (top ?? read[0])?.risk;
}

// The newest mock round's files.
function newestMocks(c: Course): string[] {
  const mocks = c.mocks ?? [];
  const round = Math.max(0, ...mocks.map((m) => m.round));
  return mocks.filter((m) => m.round === round).map((m) => m.file);
}

// NAMED is how many criteria of a kind the acceptance's fact names one by one.
const NAMED = 2;

// acceptanceFact is the acceptance step's short line: the criteria met of
// those checked, which are not, which nobody could check yet, what was built
// beyond the spec, the defects seen, and whether work came since; undefined
// without an answer.
// An unchecked one stays out of "x of y met": there it reads as failed.
export function acceptanceFact(
  t: T,
  s: Pick<CourseStep, "state">,
  a: CourseAcceptance | undefined,
): string | undefined {
  if (!a || (s.state !== "done" && s.state !== "stale")) return undefined;
  const off = deviations(a);
  const failed = off.filter((c) => c.result !== "not_checked");
  const unchecked = off.filter((c) => c.result === "not_checked");
  const met = a.criteria.length - off.length;
  const extras = a.extras?.length ?? 0;
  const parts: string[] = [];
  const name = (list: CourseCriterion[]) => {
    for (const c of list)
      parts.push(t("sm.acceptOne", { id: c.id, word: t(`acc.${c.result}`) }));
  };
  if (off.length === 0) parts.push(t("sm.acceptAll", { count: met }));
  else if (failed.length > 0)
    parts.push(t("sm.acceptOf", { met, total: met + failed.length }));
  else if (met > 0) parts.push(t("sm.acceptMet", { count: met }));
  if (failed.length > NAMED)
    parts.push(t("sm.acceptOpen", { count: failed.length }));
  else name(failed);
  if (unchecked.length > NAMED)
    parts.push(t("sm.acceptUnchecked", { count: unchecked.length }));
  else name(unchecked);
  if (extras > 0) parts.push(t("sm.acceptExtras", { count: extras }));
  const defects = a.defects?.length ?? 0;
  if (defects > 0) parts.push(t("sm.acceptDefects", { count: defects }));
  if (s.state === "stale") parts.push(t("sm.acceptStale"));
  return parts.join(t("sm.sep"));
}

// FactOf is what the fact may read besides the step: the course's results
// (absent on an older host, then the step's own fact), and whether the
// course waits on the owner at this step ("bare": the fact without saying
// so, where the page says it already).
interface FactOf {
  course?: Course;
  wait?: boolean | "bare";
}

// richer is the fact the course's results give, the wait's included;
// undefined when they give none.
function richer(t: T, s: CourseStep, o: FactOf): string | undefined {
  const c = o.course;
  const sep = t("sm.sep");
  if (o.wait) {
    const bare = o.wait === "bare";
    if (s.id === "mock_review")
      return t(bare ? "sm.mockReviewBare" : "sm.mockReviewWait");
    // Still to come: none was proposed, there is nothing to approve.
    if (s.id === "plan" && s.state !== "pending")
      return t(bare ? "sm.planBare" : "sm.planWait");
    if (s.id === "merge" && s.state !== "done") {
      const p = c && pullOf(c, s.repo);
      if (bare)
        return p ? t("sm.mergeBare", { pr: p.number }) : t("sm.mergeBareNoPr");
      return p ? t("sm.mergeWait", { pr: p.number }) : t("sm.mergeWaitNoPr");
    }
  }
  if (!c) return undefined;
  switch (`${s.id}:${s.state}`) {
    case "mock:done": {
      const files = newestMocks(c);
      return files.length > 0 ? files.join(", ") : undefined;
    }
    // The version the check read, then its last pass's objections; without
    // objections the stamp's own fact: when the check ran.
    case "plan_check:done": {
      const n = objectionsOf(c, checkPass(c)).length;
      const said =
        n > 0
          ? t("sm.objections", { count: n })
          : s.read !== undefined
            ? t("sm.checkDone", { at: at(s) }).trim()
            : undefined;
      if (s.read === undefined) return said;
      return [t("sm.read", { v: s.read }), ...(said ? [said] : [])].join(sep);
    }
    case "plan_check:stale": {
      const v = planVersion(c);
      if (s.read === undefined) return undefined;
      return v === undefined
        ? t("sm.read", { v: s.read })
        : t("sm.readStale", { read: s.read, v });
    }
    // The reviewer failed or its answer could not be read: nobody read it.
    case "plan_check:missing":
      return t("sm.checkMissing");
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
    // The findings are those of the review before the fixes (the stamp's), not
    // of all passes: a further one may have ended without an answer.
    case "code_review:stale": {
      if (!s.cut && !s.count) return undefined;
      const level = s.level ?? c.passes?.[c.passes.length - 1]?.level;
      return [
        ...(level ? [level] : []),
        s.cut ? t("sm.findingsCut") : t("sm.findings", { count: s.count ?? 0 }),
        t("sm.fixesUnreviewed"),
      ].join(sep);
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
    case "acceptance:done":
    case "acceptance:stale":
      return acceptanceFact(t, s, c.acceptance);
    case "gate:done":
      return s.commit ? t("sm.gateOn", { commit: short(s.commit) }) : undefined;
    case "merge:done": {
      const p = pullOf(c, s.repo);
      if (!p) return undefined;
      const parts: string[] = [
        p.method
          ? t("sm.mergedBy", { pr: p.number, method: p.method })
          : t("sm.merged", { pr: p.number }),
      ];
      if (p.commits) parts.push(t("sm.commits", { count: p.commits }));
      return parts.join(sep);
    }
    case "release:pending": {
      const cur = shownCurrent(c);
      return cur?.id === "merge" && cur.repo === s.repo
        ? t("sm.afterMerge")
        : undefined;
    }
    // A host that sends no release: the step's own fact, with its time.
    case "release:done": {
      const r = releaseOf(c, s.repo);
      if (!r) return undefined;
      // A tag on origin closed it: no command of the session to call ok.
      if (r.tagged && r.version)
        return t("sm.releasedTag", { version: r.version });
      return r.version
        ? t("sm.released", { version: r.version })
        : t("sm.releaseOk");
    }
  }
  return undefined;
}

// summary is the step's short line under its label: what its results say
// when the course carries them, else what the stamp says.
export function summary(t: T, s: CourseStep, o: FactOf = {}): string {
  // The approved spec a build started from: its title and version, when the
  // course names it yet.
  if (s.id === "spec") {
    const parts = s.spec
      ? [
          s.spec.title,
          ...(s.spec.version !== undefined && s.spec.version > 0
            ? [t("specVersion", { ns: "common", n: s.spec.version })]
            : []),
        ]
      : [];
    return [...parts, t("sm.specApproved")].join(t("sm.sep"));
  }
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
    case "code_review:stale":
      if (s.cut) return t("sm.reviewStaleNoCount");
      if (count > 0) return t("sm.reviewStale", { count });
      break;
    case "code_review:missing":
      return t("sm.reviewMissing");
    case "code_review:overridden":
      return t("sm.reviewOverridden");
    case "fixes:running":
    case "fixes:done":
      return t("sm.fixes", { count });
    case "acceptance:running":
      return t("sm.acceptRunning");
    case "acceptance:missing":
      return t("sm.acceptMissing");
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

// GO_STEPS are the steps the owner's word goes through, in order.
const GO_STEPS: readonly CourseStepId[] = ["merge", "release", "deploy"];

export const isGoStep = (id: CourseStepId) => GO_STEPS.includes(id);

// covered: the owner's word (go) reaches the step: one up to its through, in
// its repository (the first one without; a deploy is the session's).
export function covered(
  c: Course,
  s: Pick<CourseStep, "id" | "repo">,
): boolean {
  const go = c.go;
  if (!go) return false;
  const n = GO_STEPS.indexOf(s.id);
  if (n < 0 || n > GO_STEPS.indexOf(go.through)) return false;
  return s.repo === undefined || s.repo === (go.repo ?? firstRepo(c));
}
