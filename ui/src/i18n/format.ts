// Numbers, dates and times in Flow's one locale: English text, Swiss
// conventions. 1'234'567.5, 26.11.2026, 14:05 (24-hour).
export const LOCALE = "en-CH";

// sentence gives a line its capital, for text that reads on after a name in
// one place ("Plan check  read v1") and stands alone in another. Only a first
// word of small letters alone: a version or a file name (v0.38.0, a.html)
// stays as it is.
export function sentence(text: string): string {
  return /^\p{Ll}+(?=[,:;.]?(\s|$))/u.test(text)
    ? text[0].toUpperCase() + text.slice(1)
    : text;
}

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

// Intl.ListFormat is ES2021, past the ES2020 lib the app compiles against;
// every browser Flow supports has it.
const listFormat = new (
  Intl as unknown as {
    ListFormat: new (
      locale: string,
      options: { style: "long"; type: "conjunction" },
    ) => { format(items: Iterable<string>): string };
  }
).ListFormat(LOCALE, { style: "long", type: "conjunction" });

// formatList joins names in a sentence: "A", "A and B", "A, B and C".
export function formatList(items: readonly string[]): string {
  return listFormat.format(items);
}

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

// calendarDay is a time's YYYY-MM-DD calendar day in the browser's zone, as
// formatDay and formatDayShort read it.
export function calendarDay(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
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

// isToday: date falls on now's calendar day, in the browser's time zone.
export function isToday(date: Date, now = new Date()): boolean {
  return date.toDateString() === now.toDateString();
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

const byteUnits = ["B", "KB", "MB", "GB", "TB"] as const;

// formatBytes is a size in powers of 1024: one decimal below 100 of a unit,
// none from 100 on ("512 B", "9.4 GB", "184 MB"); a value that would round to
// 1'024 moves up a unit. decimal: powers of 1000 and always one decimal above
// bytes ("1.0 MB", "123.4 MB"), as the logs show them.
export function formatBytes(bytes: number, decimal = false): string {
  const base = decimal ? 1000 : 1024;
  let value = Math.max(0, bytes);
  let unit = 0;
  const digits = () => (unit === 0 || (!decimal && value >= 99.95) ? 0 : 1);
  while (
    unit < byteUnits.length - 1 &&
    Number(value.toFixed(digits())) >= base
  ) {
    value /= base;
    unit++;
  }
  const text = formatNumber(value, {
    minimumFractionDigits: decimal ? digits() : 0,
    maximumFractionDigits: digits(),
  });
  return `${text} ${byteUnits[unit]}`;
}

// formatDuration is a span in its two largest units of days, hours and
// minutes, both always shown once the larger is: "52m", "3h 12m", "6d 4h".
// Under a minute it is "0m".
export function formatDuration(ms: number): string {
  const minutes = Math.max(
    0,
    Math.floor((Number.isFinite(ms) ? ms : 0) / MINUTE),
  );
  const d = Math.floor(minutes / (24 * 60));
  const h = Math.floor(minutes / 60) % 24;
  const m = minutes % 60;
  const unit = (n: number, name: string) => agoFormats.get(name)!.format(n);
  if (d > 0) return `${unit(d, "day")} ${unit(h, "hour")}`;
  if (h > 0) return `${unit(h, "hour")} ${unit(m, "minute")}`;
  return unit(m, "minute");
}

const clockUnits = new Map(
  (["second", "minute", "hour"] as const).map((unit) => [
    unit,
    {
      lead: new Intl.NumberFormat(LOCALE, {
        style: "unit",
        unit,
        unitDisplay: "narrow",
      }),
      padded: new Intl.NumberFormat(LOCALE, {
        style: "unit",
        unit,
        unitDisplay: "narrow",
        minimumIntegerDigits: 2,
      }),
    },
  ]),
);

// formatClock is how long something runs, as a clock reads it: "41s",
// "2m 14s", "1h 05m" (hours go on past a day). minutes: on a clock that
// ticks once a minute, "2m" with no seconds, "0m" under a minute.
export function formatClock(ms: number, minutes = false): string {
  const total = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const unit = (n: number, name: "second" | "minute" | "hour", pad = false) =>
    clockUnits.get(name)![pad ? "padded" : "lead"].format(n);
  if (h > 0) return `${unit(h, "hour")} ${unit(m, "minute", true)}`;
  if (minutes) return unit(m, "minute");
  if (m > 0) return `${unit(m, "minute")} ${unit(s, "second", true)}`;
  return unit(s, "second");
}

// formatTimeSpan is a measured span to the precision its size calls for:
// "40 s" and "2 min 40 s" under ten minutes, "38 min" under an hour,
// "4 h 11 min" under 100 hours, "312 h" from there on.
export function formatTimeSpan(ms: number): string {
  const safe = Math.max(0, Number.isFinite(ms) ? ms : 0);
  const seconds = Math.round(safe / 1000);
  if (seconds < 60) return `${seconds} s`;
  if (seconds < 600) {
    const s = seconds % 60;
    const m = `${Math.floor(seconds / 60)} min`;
    return s === 0 ? m : `${m} ${s} s`;
  }
  const minutes = Math.round(safe / MINUTE);
  if (minutes < 60) return `${minutes} min`;
  if (minutes < 100 * 60) {
    const m = minutes % 60;
    const h = `${Math.floor(minutes / 60)} h`;
    return m === 0 ? h : `${h} ${m} min`;
  }
  return `${formatNumber(Math.round(minutes / 60))} h`;
}

// formatAgo is how long ago something was, in the largest whole unit: "4m",
// "2h", "3d", "5w", "1y". Under a minute (and a time in the future) it is
// null: the caller says "now" in its own words.
export function formatAgo(ms: number): string | null {
  if (!(ms >= MINUTE)) return null;
  const [, size, unit] = agoSteps.find(([limit]) => ms < limit)!;
  return agoFormats.get(unit)!.format(Math.floor(ms / size));
}
