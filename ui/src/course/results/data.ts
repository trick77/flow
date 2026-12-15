import type {
  Course,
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
    }
  | { id: "units"; units: CourseUnit[]; total?: number }
  | { id: "code_review"; passes: CoursePass[]; level?: string }
  | { id: "fixes"; runs: CourseUnit[] }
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

// resultPrint is the step's result as a string to compare; undefined while
// it has none.
export function resultPrint(c: Course, step: CourseStep): string | undefined {
  const d = resultData(c, step);
  return d && JSON.stringify(d);
}
