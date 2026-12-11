import {
  LOCALE,
  formatAgo,
  formatBytes,
  formatCompact,
  formatDate,
  formatDateTime,
  formatDay,
  formatDayShort,
  formatDuration,
  formatNumber,
  formatShare,
  formatTime,
  formatTimeSeconds,
  formatUsd,
  formatUsdRough,
} from "./format";

// Local time on both sides: the same wall clock in every time zone the tests
// run in.
const afternoon = new Date(2026, 10, 26, 14, 5, 9);
const morning = new Date(2026, 0, 3, 7, 4);

// ICU versions differ in the apostrophe they group with: ASCII ' or U+2019.
const apostrophe = "['’]";

describe("format", () => {
  it("uses en-CH", () => {
    expect(LOCALE).toBe("en-CH");
  });

  it("groups thousands with an apostrophe and keeps a decimal point", () => {
    expect(formatNumber(1234567)).toMatch(
      new RegExp(`^1${apostrophe}234${apostrophe}567$`),
    );
    expect(formatNumber(-9876.5)).toMatch(
      new RegExp(`^-9${apostrophe}876\\.5$`),
    );
    expect(formatNumber(999)).toBe("999");
  });

  it("passes Intl options through", () => {
    expect(formatNumber(0.256, { style: "percent" })).toBe("26%");
    expect(formatNumber(1.23456, { maximumFractionDigits: 2 })).toBe("1.23");
  });

  it("shortens counts to one decimal with a capital K", () => {
    expect(formatCompact(300)).toBe("300");
    expect(formatCompact(1234)).toBe("1.2K");
    expect(formatCompact(12345)).toBe("12.3K");
    expect(formatCompact(1_000_000)).toBe("1M");
  });

  it("writes dollars and cents, a tiny amount never as nothing", () => {
    expect(formatUsd(12.5)).toBe("$12.50");
    expect(formatUsd(1234.5)).toMatch(
      new RegExp(`^\\$1${apostrophe}234\\.50$`),
    );
    expect(formatUsd(0.004)).toBe("<$0.01");
    expect(formatUsd(0.005)).toBe("$0.01");
    expect(formatUsd(0)).toBe("$0.00");
  });

  it("writes a rough amount at two significant digits", () => {
    expect(formatUsdRough(18.37)).toBe("$18");
    expect(formatUsdRough(1234.5)).toMatch(
      new RegExp(`^\\$1${apostrophe}200$`),
    );
    expect(formatUsdRough(4.321)).toBe("$4.30");
    expect(formatUsdRough(0.517)).toBe("$0.52");
    expect(formatUsdRough(9.96)).toBe("$10");
  });

  it("rounds a share to 0% or 100% only when it is", () => {
    expect(formatShare(0)).toBe("0%");
    expect(formatShare(0.004)).toBe("<1%");
    expect(formatShare(0.256)).toBe("26%");
    expect(formatShare(0.996)).toBe(">99%");
    expect(formatShare(1)).toBe("100%");
  });

  it("writes dates as dd.mm.yyyy", () => {
    expect(formatDate(afternoon)).toBe("26.11.2026");
    expect(formatDate(morning)).toBe("03.01.2026");
  });

  it("writes a calendar-day string in UTC, whatever the browser's zone", () => {
    // Built from the parts at UTC, so a date near midnight cannot move.
    expect(formatDay("2026-03-29")).toBe("29.03.2026");
    expect(formatDayShort("2026-03-29")).toBe("29.03");
    expect(formatDay("2026-10-25")).toBe("25.10.2026");
    expect(formatDayShort("2026-12-09")).toBe("09.12");
  });

  it("writes times on a 24-hour clock", () => {
    expect(formatTime(afternoon)).toBe("14:05");
    expect(formatTime(morning)).toBe("07:04");
    expect(formatTime(new Date(2026, 0, 1, 0, 30))).toBe("00:30");
  });

  it("writes times with seconds on a 24-hour clock", () => {
    expect(formatTimeSeconds(afternoon)).toBe("14:05:09");
    expect(formatTimeSeconds(morning)).toBe("07:04:00");
    expect(formatTimeSeconds(new Date(2026, 0, 1, 0, 0, 5))).toBe("00:00:05");
  });

  it("writes date and time together", () => {
    expect(formatDateTime(afternoon)).toBe("26.11.2026, 14:05");
  });

  it("says how long ago in the largest whole narrow unit", () => {
    const min = 60_000;
    expect(formatAgo(59_999)).toBeNull();
    expect(formatAgo(-5 * min)).toBeNull();
    expect(formatAgo(Number.NaN)).toBeNull();
    expect(formatAgo(min)).toBe("1m");
    expect(formatAgo(59 * min)).toBe("59m");
    expect(formatAgo(2 * 60 * min + 5 * min)).toBe("2h");
    expect(formatAgo(3 * 24 * 60 * min)).toBe("3d");
    expect(formatAgo(15 * 24 * 60 * min)).toBe("2w");
    expect(formatAgo(800 * 24 * 60 * min)).toBe("2y");
  });

  it.each([
    [0, "0 B"],
    [-5, "0 B"],
    [512, "512 B"],
    [999, "999 B"],
    [1024, "1 KB"],
    [1536, "1.5 KB"],
    [184 * 1024 ** 2, "184 MB"],
    [99.94 * 1024 ** 2, "99.9 MB"],
    [99.96 * 1024 ** 2, "100 MB"],
    [9.4 * 1024 ** 3, "9.4 GB"],
    [60 * 1024 ** 3, "60 GB"],
    [1023.9 * 1024 ** 3, "1 TB"],
    [2.5 * 1024 ** 4, "2.5 TB"],
  ])("writes %d bytes as %s", (bytes, text) => {
    expect(formatBytes(bytes)).toBe(text);
  });

  it("keeps the apostrophe for large terabytes", () => {
    expect(formatBytes(1500 * 1024 ** 4)).toMatch(
      new RegExp(`^1${apostrophe}500 TB$`),
    );
  });

  it.each([
    [0, "0m"],
    [59_999, "0m"],
    [-1, "0m"],
    [52 * 60_000, "52m"],
    [60 * 60_000, "1h 0m"],
    [(3 * 60 + 12) * 60_000 + 30_000, "3h 12m"],
    [(6 * 24 + 4) * 60 * 60_000 + 5 * 60_000, "6d 4h"],
  ])("writes %d ms as %s", (ms, text) => {
    expect(formatDuration(ms)).toBe(text);
  });
});
