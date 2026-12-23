import {
  calendarDay,
  formatDateTime,
  formatDayShort,
  formatTime,
  isToday,
} from "../i18n/format";

// StepTime is a step's start in the narrow time column: the time of day, under
// its day when that is not today (both on one line do not fit), the whole date
// on hover.
export function StepTime({
  at,
  className = "tl-time",
}: {
  at: string | undefined;
  className?: string;
}) {
  if (!at) return <span className={className}>–</span>;
  const d = new Date(at);
  return (
    <span className={className} title={formatDateTime(d)}>
      {!isToday(d) && (
        <span className="tl-day">{formatDayShort(calendarDay(d))}</span>
      )}
      {formatTime(d)}
    </span>
  );
}
