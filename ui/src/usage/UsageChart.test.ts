import { chartSegments, type Series } from "./UsageChart";
import type { Bucket } from "./report";

describe("chartSegments", () => {
  it("gives every model key a segment whose values add up to the bucket total", () => {
    const series: Series[] = [
      { key: "claude/claude-haiku-5-5", label: "Haiku", color: "a" },
      { key: "other/claude-haiku-5-5", label: "Haiku", color: "b" },
      { key: "openai/mini", label: "mini", color: "c" },
    ];
    const bucket: Bucket = {
      key: "2026-12-09",
      first: "2026-12-09",
      last: "2026-12-09",
      values: new Map([
        ["claude/claude-haiku-5-5", 3],
        ["other/claude-haiku-5-5", 4],
        ["openai/mini", 5],
      ]),
      total: 12,
    };
    const segments = chartSegments(bucket, series);
    expect(segments.map((s) => s.series.key)).toEqual([
      "claude/claude-haiku-5-5",
      "other/claude-haiku-5-5",
      "openai/mini",
    ]);
    expect(segments.reduce((sum, s) => sum + s.value, 0)).toBe(bucket.total);
  });
});
