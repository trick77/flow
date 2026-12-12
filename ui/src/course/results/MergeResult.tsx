import { useTranslation } from "react-i18next";

import type { CoursePull } from "../../api/types.gen";
import { Mark } from "../Dot";
import { timeOf } from "../model";

// MergeResult is the cycle's pull request: its number and title, under them
// the branch into its base and the commits, then that the gate passed while
// it is open, or how and when it was merged.
export function MergeResult({
  pull,
  gated,
}: {
  pull: CoursePull;
  // The gate step is done.
  gated: boolean;
}) {
  const { t } = useTranslation("course");
  const merged = pull.mergedAt !== undefined;
  const parts: string[] = [];
  if (pull.branch && pull.base)
    parts.push(t("res.branchTo", { branch: pull.branch, base: pull.base }));
  if (pull.commits) parts.push(t("sm.commits", { count: pull.commits }));
  if (merged)
    parts.push(
      pull.method
        ? t("res.mergedBy", { method: pull.method, at: timeOf(pull.mergedAt) })
        : t("res.merged", { at: timeOf(pull.mergedAt) }),
    );
  else if (gated) parts.push(t("res.gateDone"));
  return (
    <div className="rs-line stack">
      <Mark kind={merged ? "done" : "pending"} size={12} />
      <span className="rs-txt">
        <b>#{pull.number}</b>
        {pull.title && <>&ensp;{pull.title}</>}
      </span>
      {parts.length > 0 && (
        <span className="rs-tail">{parts.join(t("res.sep"))}</span>
      )}
    </div>
  );
}
