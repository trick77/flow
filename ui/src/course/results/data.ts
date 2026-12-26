import type {
  Course,
  CourseAcceptance,
  CourseCheckAnswer,
  CourseMockFile,
  CourseObjection,
  CoursePass,
  CoursePull,
  CourseRelease,
  CourseSpec,
  CourseStep,
  CourseUnit,
} from "../../api/types.gen";
import {
  checkPass,
  firstRepo,
  pullOf,
  releaseOf,
  stepKey,
  stepOf,
  took,
  unitsOf,
} from "../model";

// ResultData is what a step's result shows, read from one course snapshot:
// the props of its component. The timeline's fold compares it between
// snapshots (resultPrint): a change puts the result in the stream again.
export type ResultData =
  | { id: "spec"; spec: CourseSpec }
  | { id: "mock"; mocks: CourseMockFile[] }
  | { id: "mock_review"; step: CourseStep; rounds: number }
  | {
      id: "plan_check";
      objections: CourseObjection[];
      passes: number;
      running: boolean;
      said: CheckSaid[];
      answers: CourseCheckAnswer[];
    }
  | { id: "units"; units: CourseUnit[]; total?: number }
  | { id: "code_review"; passes: CoursePass[]; level?: string }
  | { id: "fixes"; runs: CourseUnit[] }
  | { id: "acceptance"; acceptance: CourseAcceptance; at?: string }
  | { id: "gate"; step: CourseStep; line?: string; ms?: number }
  | { id: "merge"; pull: CoursePull; gated: boolean }
  | { id: "release"; release: CourseRelease };

// resultData is the step's result in course c; undefined while it has none
// to show. The plan has none: its card in the stream is the plan.
export function resultData(
  c: Course,
  step: CourseStep,
): ResultData | undefined {
  const spans = (c.spans ?? []).filter(
    (sp) => stepKey({ id: sp.step, repo: sp.repo }) === stepKey(step),
  );
  switch (step.id) {
    case "spec":
      return step.spec && { id: "spec", spec: step.spec };
    case "mock":
      return c.mocks?.length ? { id: "mock", mocks: c.mocks } : undefined;
    case "mock_review":
      return step.state === "done"
        ? {
            id: "mock_review",
            step,
            rounds:
              new Set((c.mocks ?? []).map((m) => m.round)).size ||
              (stepOf(c, "mock")?.round ?? 0),
          }
        : undefined;
    case "plan_check":
      return c.objections?.length
        ? {
            id: "plan_check",
            objections: c.objections,
            passes: checkPass(c),
            running: step.state === "running",
            said: checkSaid(c, step),
            answers: c.answers ?? [],
          }
        : undefined;
    case "units": {
      const units = unitsOf(c, "units");
      return units.length
        ? {
            id: "units",
            units,
            total: step.state === "done" ? took(spans) : undefined,
          }
        : undefined;
    }
    case "code_review":
      return c.passes?.length
        ? { id: "code_review", passes: c.passes, level: step.level }
        : undefined;
    case "fixes": {
      const runs = unitsOf(c, "fixes");
      return runs.length ? { id: "fixes", runs } : undefined;
    }
    // While it runs again the last answer is the earlier pass's. Its time
    // makes a further answer new, though it says the same; not the round,
    // which a check that failed raises too.
    case "acceptance":
      return c.acceptance && (step.state === "done" || step.state === "stale")
        ? { id: "acceptance", acceptance: c.acceptance, at: step.at }
        : undefined;
    // With several repositories each gate, merge and release reads its own
    // repository's results; the gate's line is the course's, under the
    // first repository's.
    case "gate":
      return step.state === "done" && step.commit
        ? {
            id: "gate",
            step,
            line:
              step.repo === undefined || step.repo === firstRepo(c)
                ? c.gateLine
                : undefined,
            ms: took(spans),
          }
        : undefined;
    case "merge": {
      const pull = pullOf(c, step.repo);
      return pull
        ? {
            id: "merge",
            pull,
            gated: stepOf(c, "gate", step.repo)?.state === "done",
          }
        : undefined;
    }
    case "release": {
      const release = releaseOf(c, step.repo);
      return release && step.state === "done"
        ? { id: "release", release }
        : undefined;
    }
  }
  return undefined;
}

// CheckSaid is what is known of a plan check pass: "clean", answered
// with none; "silent", nobody gave an answer; "partly", not every reviewer
// did; "unknown", nothing tells: the host counts a review
// session's answers only, the newest 24, and an approval ends a pass unread.
export type CheckSaid = "clean" | "silent" | "partly" | "unknown";

// checkSaid is it for each pass, the first first. That an answer is missing is
// known of the newest pass alone, by the step's state.
function checkSaid(c: Course, step: CourseStep): CheckSaid[] {
  const newest = checkPass(c);
  return Array.from({ length: newest }, (_, i) => {
    const n = i + 1;
    const answers = (c.answers ?? []).filter((a) => a.pass === n);
    if (n === newest && step.state === "missing")
      return answers.length > 0 || c.objections?.some((o) => o.pass === n)
        ? "partly"
        : "silent";
    // A count without its objections: the host dropped them (its cap).
    return answers.length > 0 && answers.every((a) => a.count === 0)
      ? "clean"
      : "unknown";
  });
}

// resultPrint is what makes a step's result new, as a string to compare;
// undefined while it has none. Only what happens counts: a new mock round
// or file, a unit or run started or ended, a review pass started or ended,
// a check pass answered. What changes on the way (a file opened, a unit's
// figures, findings coming in) updates the newest result where it stands.
export function resultPrint(c: Course, step: CourseStep): string | undefined {
  const d = resultData(c, step);
  if (!d) return undefined;
  const finished = (us: CourseUnit[]) => us.map((u) => [u.id, u.state]);
  switch (d.id) {
    case "mock":
      return JSON.stringify(d.mocks.map((m) => [m.round, m.file]));
    case "units":
      return JSON.stringify(finished(d.units));
    case "fixes":
      return JSON.stringify(finished(d.runs));
    case "plan_check": {
      // The passes answered: a pass ended, or its objections came. A further
      // pass is new at its answer, not at its start; one whose objections
      // came is answered, though an older host ends a review session's
      // check only with the approval, after the plan they went into (there a
      // further pass without objections shows only then). The cycle, told
      // by the newest earlier one's seq, keeps a new cycle's first pass from
      // reading as the old one's.
      const objected = Math.max(0, ...d.objections.map((o) => o.pass ?? 0));
      return JSON.stringify([
        c.earlier?.[c.earlier.length - 1]?.seq ?? 0,
        Math.max(objected, d.running ? d.passes - 1 : d.passes),
      ]);
    }
    case "code_review":
      return JSON.stringify(d.passes.map((p) => p.end !== undefined));
  }
  return JSON.stringify(d);
}
