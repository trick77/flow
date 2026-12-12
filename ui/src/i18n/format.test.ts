import {
  formatAgo,
  formatBytes,
  formatDate,
  formatDateTime,
  formatDay,
  formatDuration,
  formatNumber,
  formatShare,
  formatUsd,
} from "./format";

// Local time on both sides: the same wall clock in every time zone the tests
// run in.
const afternoon = new Date(2026, 10, 26, 14, 5, 9);

// ICU versions differ in the apostrophe they group with: ASCII ' or U+2019.
const apostrophe = "['’]";

describe("format", () => {
  it("groups thousands with an apostrophe and keeps a decimal point", () => {
    expect(formatNumber(-9876.5)).toMatch(
      new RegExp(`^-9${apostrophe}876\\.5$`),
    );
  });

  it("writes dates as dd.mm.yyyy on a 24-hour clock", () => {
    expect(formatDateTime(afternoon)).toBe("26.11.2026, 14:05");
    expect(formatDate(new Date(2026, 0, 3))).toBe("03.01.2026");
    // A calendar-day string is read at UTC, so midnight cannot move it.
    expect(formatDay("2026-03-29")).toBe("29.03.2026");
  });

  it("never rounds a tiny amount or share to nothing", () => {
    expect(formatUsd(0.004)).toBe("<$0.01");
    expect(formatShare(0.004)).toBe("<1%");
    expect(formatShare(0.996)).toBe(">99%");
  });

  it("writes ages, sizes and durations in their largest unit", () => {
    expect(formatAgo(59_999)).toBeNull();
    expect(formatAgo(2 * 3_600_000 + 300_000)).toBe("2h");
    expect(formatBytes(1536)).toBe("1.5 KB");
    expect(formatDuration((3 * 60 + 12) * 60_000 + 30_000)).toBe("3h 12m");
  });
});
