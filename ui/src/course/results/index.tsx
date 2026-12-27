import type { ReactNode } from "react";

import type { ResultData } from "./data";
import { AcceptanceResult } from "./AcceptanceResult";
import { CheckResult } from "./CheckResult";
import { FixesResult } from "./FixesResult";
import { GateResult } from "./GateResult";
import { MergeResult } from "./MergeResult";
import { MockResult } from "./MockResult";
import { MockReviewResult } from "./MockReviewResult";
import { ReleaseResult } from "./ReleaseResult";
import { ReviewResult } from "./ReviewResult";
import { SpecResult } from "./SpecResult";
import { UnitsResult } from "./UnitsResult";

export { resultData, resultPrint, type ResultData } from "./data";

// resultOf is a step's result as its component shows it (resultData); the
// session's id opens a mock page in its files preview.
export function resultOf(d: ResultData, sessionId: string): ReactNode {
  switch (d.id) {
    case "spec":
      return <SpecResult spec={d.spec} />;
    case "mock":
      return <MockResult sessionId={sessionId} mocks={d.mocks} />;
    case "mock_review":
      return <MockReviewResult step={d.step} rounds={d.rounds} />;
    case "plan_check":
      return (
        <CheckResult
          objections={d.objections}
          passes={d.passes}
          running={d.running}
          said={d.said}
          answers={d.answers}
        />
      );
    case "units":
      return (
        <UnitsResult units={d.units} total={d.total} sessionId={sessionId} />
      );
    case "code_review":
      return <ReviewResult passes={d.passes} level={d.level} />;
    case "fixes":
      return <FixesResult runs={d.runs} />;
    case "acceptance":
      return (
        <AcceptanceResult sessionId={sessionId} acceptance={d.acceptance} />
      );
    case "gate":
      return <GateResult step={d.step} line={d.line} ms={d.ms} />;
    case "merge":
      return <MergeResult pull={d.pull} gated={d.gated} />;
    case "release":
      return <ReleaseResult release={d.release} />;
  }
}
