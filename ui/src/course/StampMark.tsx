import { useTranslation } from "react-i18next";

import {
  calendarDay,
  formatDateTime,
  formatDayShort,
  formatTime,
  isToday,
} from "../i18n/format";
import "./course.css";

// StampMark is a done step's stamp: its time, the day instead when it is not
// today (a stamp from yesterday must not read as today's), the whole date and
// time on hover; a check mark without a time.
export function StampMark({ at }: { at?: string }) {
  const { t } = useTranslation("course");
  if (!at)
    return (
      <span className="mk-stamp" role="img" aria-label={t("stamp.done")}>
        <svg viewBox="0 0 10 10" aria-hidden="true">
          <path d="M2 5.3 4.1 7.3 8 2.8" />
        </svg>
      </span>
    );
  const d = new Date(at);
  return (
    <span className="mk-stamp" title={formatDateTime(d)}>
      {isToday(d) ? formatTime(d) : formatDayShort(calendarDay(d))}
    </span>
  );
}
