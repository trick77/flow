import { useTranslation } from "react-i18next";

import type { CourseUnit } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";
import { useFormatDuration } from "../../timeline/time";
import { Mark } from "../Dot";
import { timeOf } from "../model";

// FixesResult is a line per fix run: its number, the findings of the review
// pass before it when counted, how long it took and when it ended.
export function FixesResult({ runs }: { runs: readonly CourseUnit[] }) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  if (runs.length === 0) return null;
  return (
    <ul className="rs-list">
      {runs.map((u, i) => {
        const end =
          u.ms !== undefined
            ? new Date(Date.parse(u.at) + u.ms).toISOString()
            : undefined;
        return (
          <li key={u.id}>
            <Mark
              kind={
                u.state === "running"
                  ? "run"
                  : u.state === "failed"
                    ? "failed"
                    : "done"
              }
              size={12}
            />
            <span className="rs-what">
              <b>{t("res.run", { n: formatNumber(i + 1) })}</b>
              {u.after !== undefined && (
                <>
                  {t("res.sep")}
                  {t("sm.afterFindings", { count: u.after })}
                </>
              )}
            </span>
            <span className="rs-tail">
              {u.state === "running"
                ? t("res.since", { at: timeOf(u.at) })
                : end !== undefined
                  ? `${duration(u.ms ?? 0)}${t("res.sep")}${timeOf(end)}`
                  : ""}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
