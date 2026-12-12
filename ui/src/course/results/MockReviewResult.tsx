import { useTranslation } from "react-i18next";

import type { CourseStep } from "../../api/types.gen";
import { Mark } from "../Dot";
import { timeOf } from "../model";

// MockReviewResult is the mock review's result once the owner accepted the
// mock: with the plan, after how many rounds. While it waits it shows
// nothing here.
export function MockReviewResult({
  step,
  rounds,
}: {
  step: CourseStep;
  rounds: number;
}) {
  const { t } = useTranslation("course");
  if (step.state !== "done") return null;
  return (
    <div className="rs-line">
      <Mark kind="done" size={12} />
      <span className="rs-txt">
        <b>{t("res.accepted")}</b>
        {rounds > 0 && (
          <>
            {t("res.sep")}
            {t("res.rounds", { count: rounds })}
          </>
        )}
      </span>
      <span className="rs-tail">{timeOf(step.at)}</span>
    </div>
  );
}
