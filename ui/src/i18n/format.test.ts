import {
  formatAgo,
  formatBytes,
  formatDate,
  formatDateTime,
  formatDay,
  formatClock,
  formatDuration,
  formatList,
  formatNumber,
  formatShare,
  formatTimeSpan,
  formatUsd,
  sentence,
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

  it.each([
    ["read v1", "Read v1"],
    ["high", "High"],
    ["last deploy done", "Last deploy done"],
    ["this session: U2", "This session: U2"],
    ["übersetzt den Text", "Übersetzt den Text"],
    // Names and versions keep their spelling.
    ["v0.38.0 · tag on origin", "v0.38.0 · tag on origin"],
    ["v1 was not checked", "v1 was not checked"],
    ["a.html, b.html", "a.html, b.html"],
    ["#148 merged", "#148 merged"],
    ["", ""],
  ])("starts the line %j as %j", (line, want) => {
    expect(sentence(line)).toBe(want);
  });

  it("joins names in a sentence", () => {
    expect(formatList(["DeepSeek Flash"])).toBe("DeepSeek Flash");
    expect(formatList(["DeepSeek Flash", "MiMo-V2.6-Pro"])).toBe(
      "DeepSeek Flash and MiMo-V2.6-Pro",
    );
    expect(formatList(["A", "B", "C"])).toBe("A, B and C");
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
    expect(formatBytes(123.4 * 1024 ** 2)).toBe("123 MB");
    expect(formatBytes(999, true)).toBe("999 B");
    expect(formatBytes(1_536_000, true)).toBe("1.5 MB");
    expect(formatBytes(123_000_000, true)).toBe("123.0 MB");
    expect(formatDuration((3 * 60 + 12) * 60_000 + 30_000)).toBe("3h 12m");
  });

  it("writes how long something runs as a clock", () => {
    const s = 1000;
    expect(formatClock(41 * s)).toBe("41s");
    expect(formatClock(-5 * s)).toBe("0s");
    expect(formatClock((2 * 60 + 4) * s)).toBe("2m 04s");
    expect(formatClock((65 * 60 + 9) * s)).toBe("1h 05m");
    expect(formatClock((2 * 60 + 4) * s, true)).toBe("2m");
    expect(formatClock((65 * 60 + 9) * s, true)).toBe("1h 05m");
    expect(formatClock(26 * 3600 * s)).toBe("26h 00m");
  });

  it("writes a time span to the precision its size calls for", () => {
    const s = 1000;
    const min = 60 * s;
    const h = 60 * min;
    expect(formatTimeSpan(0)).toBe("0 s");
    expect(formatTimeSpan(-5 * s)).toBe("0 s");
    expect(formatTimeSpan(NaN)).toBe("0 s");
    expect(formatTimeSpan(40 * s)).toBe("40 s");
    expect(formatTimeSpan(59.6 * s)).toBe("1 min");
    expect(formatTimeSpan(2 * min + 40 * s)).toBe("2 min 40 s");
    expect(formatTimeSpan(6 * min)).toBe("6 min");
    expect(formatTimeSpan(9 * min + 59.6 * s)).toBe("10 min");
    expect(formatTimeSpan(38 * min + 20 * s)).toBe("38 min");
    expect(formatTimeSpan(59 * min + 40 * s)).toBe("1 h");
    expect(formatTimeSpan(4 * h + 11 * min)).toBe("4 h 11 min");
    expect(formatTimeSpan(99 * h + 59 * min)).toBe("99 h 59 min");
    expect(formatTimeSpan(1234 * h + 20 * min)).toMatch(
      new RegExp(`^1${apostrophe}234 h$`),
    );
  });
});
