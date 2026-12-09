// Numbers, dates and times in Flow's one locale: English text, Swiss
// conventions. 1'234'567.5, 26.11.2026, 14:05 (24-hour).
export const LOCALE = "en-CH";

// Explicit fields: the locale's defaults differ between ICU versions, these
// do not.
const dateFields: Intl.DateTimeFormatOptions = {
  day: "2-digit",
  month: "2-digit",
  year: "numeric",
};
const timeFields: Intl.DateTimeFormatOptions = {
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
};

const dateFormat = new Intl.DateTimeFormat(LOCALE, dateFields);
// Calendar-day strings carry no zone: format them as written, never shifted by the browser's.
const dayFormat = new Intl.DateTimeFormat(LOCALE, {
  ...dateFields,
  timeZone: "UTC",
});
const shortDayFormat = new Intl.DateTimeFormat(LOCALE, {
  day: "2-digit",
  month: "2-digit",
  timeZone: "UTC",
});
const timeFormat = new Intl.DateTimeFormat(LOCALE, timeFields);
const timeSecondsFormat = new Intl.DateTimeFormat(LOCALE, {
  ...timeFields,
  second: "2-digit",
});
const dateTimeFormat = new Intl.DateTimeFormat(LOCALE, {
  ...dateFields,
  ...timeFields,
});

// formatNumber groups thousands with an apostrophe; options as Intl takes
// them (maximumFractionDigits, style: "percent", ...).
export function formatNumber(
  value: number,
  options?: Intl.NumberFormatOptions,
): string {
  return new Intl.NumberFormat(LOCALE, options).format(value);
}

// formatCompact is a count shortened to one decimal: 300, 1.2K, 12.3K, 1M.
export function formatCompact(value: number): string {
  return formatNumber(value, { notation: "compact", maximumFractionDigits: 1 });
}

// formatUsd is an amount in dollars and cents: $1'234.50; one that would
// round to nothing is <$0.01.
export function formatUsd(value: number): string {
  if (value > 0 && value < 0.005) return "<$0.01";
  return (
    "$" +
    formatNumber(value, { minimumFractionDigits: 2, maximumFractionDigits: 2 })
  );
}

// formatUsdRough is an estimated amount at two significant digits: $18,
// $1'200, $4.30.
export function formatUsdRough(value: number): string {
  const r = Number(value.toPrecision(2));
  return r >= 10
    ? "$" + formatNumber(r, { maximumFractionDigits: 0 })
    : formatUsd(r);
}

// formatShare is a ratio in whole percent; a share never rounds to 0% or
// 100% unless it is.
export function formatShare(ratio: number): string {
  if (ratio > 0 && ratio < 0.005) return "<1%";
  if (ratio < 1 && ratio >= 0.995) return ">99%";
  return formatNumber(ratio, { style: "percent", maximumFractionDigits: 0 });
}

// formatDate is the day as dd.mm.yyyy, in the browser's time zone.
export function formatDate(date: Date): string {
  return dateFormat.format(date);
}

// dayDate reads a YYYY-MM-DD calendar day as UTC noon, so no zone moves it.
function dayDate(day: string): Date {
  const [y, m, d] = day.split("-").map(Number);
  return new Date(Date.UTC(y, m - 1, d, 12));
}

// formatDay is a YYYY-MM-DD calendar day as dd.mm.yyyy, whatever the browser's zone.
export function formatDay(day: string): string {
  return dayFormat.format(dayDate(day));
}

// formatDayShort is a YYYY-MM-DD calendar day as dd.mm, whatever the browser's zone.
export function formatDayShort(day: string): string {
  return shortDayFormat.format(dayDate(day));
}

// formatTime is hh:mm on a 24-hour clock.
export function formatTime(date: Date): string {
  return timeFormat.format(date);
}

// formatTimeSeconds is hh:mm:ss on a 24-hour clock, where seconds tell
// events apart (a page load is dozens of requests within one).
export function formatTimeSeconds(date: Date): string {
  return timeSecondsFormat.format(date);
}

// formatDateTime is both, "26.11.2026, 14:05".
export function formatDateTime(date: Date): string {
  return dateTimeFormat.format(date);
}

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const WEEK = 7 * DAY;
const YEAR = 365 * DAY;

// Narrow units, no months: the narrow month ("3m") reads like minutes.
const agoSteps: readonly [number, number, string][] = [
  [HOUR, MINUTE, "minute"],
  [DAY, HOUR, "hour"],
  [WEEK, DAY, "day"],
  [YEAR, WEEK, "week"],
  [Infinity, YEAR, "year"],
];
const agoFormats = new Map(
  agoSteps.map(([, , unit]) => [
    unit,
    new Intl.NumberFormat(LOCALE, {
      style: "unit",
      unit,
      unitDisplay: "narrow",
    }),
  ]),
);

// formatAgo is how long ago something was, in the largest whole unit: "4m",
// "2h", "3d", "5w", "1y". Under a minute (and a time in the future) it is
// null: the caller says "now" in its own words.
export function formatAgo(ms: number): string | null {
  if (!(ms >= MINUTE)) return null;
  const [, size, unit] = agoSteps.find(([limit]) => ms < limit)!;
  return agoFormats.get(unit)!.format(Math.floor(ms / size));
}
