import { useTranslation } from "react-i18next";

import type { CourseObjection } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";

// CheckResult is the plan check's objections, numbered: the claim, then why
// it is wrong and what to change, each when the reviewer gave it.
export function CheckResult({
  objections,
}: {
  objections: readonly CourseObjection[];
}) {
  const { t } = useTranslation("course");
  if (objections.length === 0) return null;
  return (
    <ol className="rs-list rs-objections">
      {objections.map((o, i) => (
        <li key={i}>
          <span className="rs-n">{formatNumber(i + 1)}</span>
          <span className="rs-what">
            {o.claim}
            {o.why && (
              <span className="rs-subl">{t("res.why", { text: o.why })}</span>
            )}
            {o.change && (
              <span className="rs-subl">
                {t("res.change", { text: o.change })}
              </span>
            )}
          </span>
        </li>
      ))}
    </ol>
  );
}
