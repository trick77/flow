import { useTranslation } from "react-i18next";

import { formatDateTime, formatDayShort, formatTime } from "../i18n/format";
import type { Stamp } from "./order";
import "./course.css";

// dayOf is a time's calendar day in the browser's zone, as formatDayShort
// reads it.
const dayOf = (d: Date) =>
  `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;

// StampMark is a row's stamp. Done prints its time, the day instead when it
// is not today (a stamp from yesterday must not read as today's), the whole
// date and time on hover.
export function StampMark({ stamp, at }: { stamp: Stamp; at?: string }) {
  const { t } = useTranslation("course");
  if (stamp === "done") {
    if (!at)
      return (
        <span
          className="wo-stamp s-done"
          role="img"
          aria-label={t("stamp.done")}
        >
          <svg viewBox="0 0 10 10" aria-hidden="true">
            <path d="M2 5.3 4.1 7.3 8 2.8" />
          </svg>
        </span>
      );
    const d = new Date(at);
    const today = d.toDateString() === new Date().toDateString();
    return (
      <span className="wo-stamp s-done" title={formatDateTime(d)}>
        {today ? formatTime(d) : formatDayShort(dayOf(d))}
      </span>
    );
  }
  // Not reached yet: an empty box, its word for a screen reader only.
  if (stamp === "pending")
    return (
      <span className="wo-stamp s-pending">
        <span className="sr">{t("stamp.pending")}</span>
      </span>
    );
  return <span className={`wo-stamp s-${stamp}`}>{t(`stamp.${stamp}`)}</span>;
}
