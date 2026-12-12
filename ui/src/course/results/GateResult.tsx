import { useTranslation } from "react-i18next";

import type { CourseStep } from "../../api/types.gen";
import { useFormatDuration } from "../../timeline/time";
import { Mark } from "../Dot";
import { short, timeOf } from "../model";

// GateResult is the gate's line once it passed: on which HEAD, the gate's
// own last line when the push printed one, how long it ran and when.
export function GateResult({
  step,
  line,
  ms,
}: {
  step: CourseStep;
  line?: string;
  ms?: number;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  if (step.state !== "done" || !step.commit) return null;
  const tail = [ms !== undefined ? duration(ms) : "", timeOf(step.at)]
    .filter((s) => s !== "")
    .join(t("res.sep"));
  return (
    <div className="rs-line">
      <Mark kind="done" size={12} />
      <span className="rs-txt">
        <b>{t("res.gatePassed")}</b> {t("res.onHead")}{" "}
        <code>{short(step.commit)}</code>
        {line && (
          <>
            {t("res.sep")}
            {line}
          </>
        )}
      </span>
      <span className="rs-tail">{tail}</span>
    </div>
  );
}
