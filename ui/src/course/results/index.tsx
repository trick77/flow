import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseStep } from "../../api/types.gen";
import type { PlanItem, TimelineItem } from "../../timeline/fold";
import type { Station } from "../assign";
import { firstRepo, pullOf, releaseOf, stepOf, took, unitsOf } from "../model";
import { CheckResult } from "./CheckResult";
import { FixesResult } from "./FixesResult";
import { GateResult } from "./GateResult";
import { MergeResult } from "./MergeResult";
import { MockResult } from "./MockResult";
import { MockReviewResult } from "./MockReviewResult";
import { PlanResult } from "./PlanResult";
import { ReleaseResult } from "./ReleaseResult";
import { ReviewResult } from "./ReviewResult";
import { UnitsResult } from "./UnitsResult";

// What a result needs besides its station: the session (a mock page opens
// in its files preview) and the course with the cycle's results.
export interface ResultCtx {
  sessionId: string;
  course: Course;
}

// planShown is the plan item the plan station's document shows: its newest
// plan, open or decided. An open one is decided in the wait line under it.
function planShown(st: Station): PlanItem | undefined {
  if (st.step.id !== "plan") return undefined;
  return [...st.items]
    .reverse()
    .find((it): it is PlanItem => it.type === "plan");
}

// GuardOff says the project lets merges through without the stamps.
function GuardOff() {
  const { t } = useTranslation("course");
  return <p className="rs-note rs-guard">{t("guardOffTitle")}</p>;
}

// first: the step is the first repository's, or the only one's.
function first(c: Course, step: CourseStep): boolean {
  return step.repo === undefined || step.repo === firstRepo(c);
}

// inResult: the item shows in the station's result, so its conversation
// leaves it out.
export function inResult(st: Station, item: TimelineItem): boolean {
  return item.type === "plan" && planShown(st) === item;
}

// resultOf is what a station of the current cycle produced, from the
// course's results; nothing when the course carries none for it (a host on
// an older release).
export function resultOf(st: Station, ctx: ResultCtx): ReactNode {
  const c = ctx.course;
  const step = st.step;
  switch (step.id) {
    case "mock":
      return c.mocks?.length ? (
        <MockResult sessionId={ctx.sessionId} mocks={c.mocks} />
      ) : null;
    case "mock_review": {
      const rounds =
        new Set((c.mocks ?? []).map((m) => m.round)).size ||
        (stepOf(c, "mock")?.round ?? 0);
      return step.state === "done" ? (
        <MockReviewResult step={step} rounds={rounds} />
      ) : null;
    }
    case "plan": {
      const plan = planShown(st);
      return plan ? <PlanResult item={plan} at={step.at} /> : null;
    }
    case "plan_check":
      return c.objections?.length ? (
        <CheckResult objections={c.objections} />
      ) : null;
    case "units": {
      const units = unitsOf(c, "units");
      return units.length ? (
        <UnitsResult
          units={units}
          total={step.state === "done" ? took(st.spans) : undefined}
        />
      ) : null;
    }
    case "code_review":
      return c.passes?.length ? (
        <ReviewResult passes={c.passes} level={step.level} />
      ) : null;
    case "fixes": {
      const runs = unitsOf(c, "fixes");
      return runs.length ? <FixesResult runs={runs} /> : null;
    }
    // With several repositories each gate, merge and release reads its own
    // repository's results; the gate's line and the guard note are the
    // course's, under the first repository's.
    case "gate":
      return step.state === "done" && step.commit ? (
        <GateResult
          step={step}
          line={first(c, step) ? c.gateLine : undefined}
          ms={took(st.spans)}
        />
      ) : null;
    case "merge": {
      const pull = pullOf(c, step.repo);
      const guardOff = !c.guard && first(c, step);
      return pull || guardOff ? (
        <>
          {pull && (
            <MergeResult
              pull={pull}
              gated={stepOf(c, "gate", step.repo)?.state === "done"}
            />
          )}
          {guardOff && <GuardOff />}
        </>
      ) : null;
    }
    case "release": {
      const release = releaseOf(c, step.repo);
      return release && step.state === "done" ? (
        <ReleaseResult release={release} />
      ) : null;
    }
  }
  return null;
}
