import type {
  TokenUsage,
  UsageDay,
  UsageModel,
  UsageReport,
} from "../api/types.gen";
import {
  buckets,
  cacheShare,
  dayRows,
  days,
  rankModels,
  total,
  ticks,
} from "./report";

const tok = (
  input = 0,
  output = 0,
  cacheRead = 0,
  cacheWrite = 0,
): TokenUsage => ({
  inputTokens: input,
  outputTokens: output,
  cacheReadTokens: cacheRead,
  cacheWriteTokens: cacheWrite,
});

const model = (
  name: string,
  usage: TokenUsage,
  costUsd?: number,
): UsageModel => ({
  provider: "claude",
  model: name,
  turns: 1,
  usage,
  costUsd,
});

// report builds a report whose daily rows and totals agree with its models.
function report(over: Partial<UsageReport> = {}): UsageReport {
  const models = over.models ?? [];
  const daily = over.daily ?? [];
  const usage = models.reduce((sum, m) => sum + total(m.usage), 0);
  const cost = models.some((m) => m.costUsd !== undefined)
    ? models.reduce((sum, m) => sum + (m.costUsd ?? 0), 0)
    : undefined;
  return {
    from: "2026-12-03T00:00:00+01:00",
    to: "2026-12-10T00:00:00+01:00",
    days: 7,
    timeZone: "Europe/Zurich",
    totals: {
      turns: 1,
      sessions: 1,
      usage: tok(usage),
      costUsd: cost,
    },
    models,
    daily,
    projects: [],
    roles: [],
    helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
    sessions: [],
    ...over,
  };
}

function expectConsecutive(list: string[]) {
  for (let i = 1; i < list.length; i += 1) {
    const prev = new Date(`${list[i - 1]}T12:00:00Z`);
    prev.setUTCDate(prev.getUTCDate() + 1);
    expect(`${prev.toISOString().slice(0, 10)}`).toBe(list[i]);
  }
  expect(new Set(list).size).toBe(list.length);
}

describe("days", () => {
  it("steps through a spring DST change without a gap or a repeat", () => {
    const list = days(report({ to: "2026-03-30T22:00:00Z", days: 7 }));
    expect(list).toEqual([
      "2026-03-24",
      "2026-03-25",
      "2026-03-26",
      "2026-03-27",
      "2026-03-28",
      "2026-03-29",
      "2026-03-30",
    ]);
    expectConsecutive(list);
  });

  it("takes the day before report.to, also on a 23-hour DST day", () => {
    expect(days(report({ to: "2026-03-29T22:00:00Z", days: 7 }))).toEqual([
      "2026-03-23",
      "2026-03-24",
      "2026-03-25",
      "2026-03-26",
      "2026-03-27",
      "2026-03-28",
      "2026-03-29",
    ]);
  });

  it("reads an unknown zone as UTC instead of throwing", () => {
    expect(() =>
      days(report({ to: "2026-12-09T23:00:00Z", timeZone: "Local" })),
    ).not.toThrow();
    expect(
      days(report({ to: "2026-12-09T23:00:00Z", timeZone: "Local" })),
    ).toHaveLength(7);
  });

  it("steps through an autumn DST change without a gap or a repeat", () => {
    const list = days(report({ to: "2026-10-26T23:00:00Z", days: 7 }));
    expect(list).toEqual([
      "2026-10-20",
      "2026-10-21",
      "2026-10-22",
      "2026-10-23",
      "2026-10-24",
      "2026-10-25",
      "2026-10-26",
    ]);
    expectConsecutive(list);
  });
});

describe("buckets", () => {
  const all = days(report({ to: "2026-12-09T23:00:00Z", days: 90 }));
  const daily: UsageDay[] = [
    {
      day: all[0],
      models: [
        {
          provider: "claude",
          model: "claude-opus-5-5",
          usage: tok(2, 3, 5, 7),
          costUsd: 1.25,
        },
      ],
    },
    {
      day: all[89],
      models: [
        {
          provider: "claude",
          model: "claude-opus-5-5",
          usage: tok(11, 13, 17, 19),
          costUsd: 2.5,
        },
      ],
    },
  ];
  const full = report({
    to: "2026-12-09T23:00:00Z",
    days: 90,
    daily,
    models: [model("claude-opus-5-5", tok(13, 16, 22, 26), 3.75)],
  });

  it("makes 13 weeks from the last day, the oldest holding six days", () => {
    const list = buckets(full, "tokens");
    expect(list).toHaveLength(13);
    expect(list[0].first).toBe(all[0]);
    expect(list[0].last).toBe(all[5]);
    expect(list[12].last).toBe(all[89]);
    let covered = 0;
    for (const bucket of list) {
      const from = all.indexOf(bucket.first);
      const to = all.indexOf(bucket.last);
      expect(to).toBeGreaterThanOrEqual(from);
      covered += to - from + 1;
    }
    expect(covered).toBe(90);
  });

  it("sums to the report's totals in both measures", () => {
    for (const measure of ["tokens", "cost"] as const) {
      const sum = buckets(full, measure).reduce((n, b) => n + b.total, 0);
      expect(sum).toBe(
        measure === "tokens" ? total(full.totals.usage) : full.totals.costUsd,
      );
    }
  });
});

describe("ticks", () => {
  it("uses whole dollars above a few dollars", () => {
    const list = ticks(340, "cost");
    expect(list).toHaveLength(5);
    expect(list[0]).toBe(0);
    expect(list.every((v) => Number.isInteger(v))).toBe(true);
    expect(list[4]).toBeGreaterThanOrEqual(340);
  });

  it("steps below a dollar by cents", () => {
    const list = ticks(0.06, "cost");
    expect(list[1]).toBeGreaterThanOrEqual(0.01);
    expect(list[4]).toBeGreaterThanOrEqual(0.06);
  });

  it("keeps its minimum step at zero", () => {
    expect(ticks(0, "tokens")).toEqual([0, 1, 2, 3, 4]);
    expect(ticks(0, "cost")).toEqual([0, 0.01, 0.02, 0.03, 0.04]);
  });

  it("steps a tiny cost in whole cents without repeated labels", () => {
    const list = ticks(0.06, "cost");
    expect(list[1]).toBe(0.02);
    expect(new Set(list).size).toBe(list.length);
    expect(
      list.every((v) => Math.abs(v * 100 - Math.round(v * 100)) < 1e-9),
    ).toBe(true);
  });

  it("steps a small token count in whole tokens", () => {
    const list = ticks(5, "tokens");
    expect(list.every((v) => Number.isInteger(v))).toBe(true);
    expect(list[4]).toBeGreaterThanOrEqual(5);
    expect(new Set(list).size).toBe(list.length);
  });
});

describe("cacheShare", () => {
  it("is 0 without a prompt", () => {
    expect(cacheShare(tok())).toBe(0);
  });

  it("is the cached part of the prompt lanes", () => {
    expect(cacheShare(tok(10, 100, 30, 10))).toBe(0.6);
  });
});

describe("rankModels", () => {
  it("puts an absent cost last in cost order", () => {
    const list = rankModels(
      [
        model("a", tok(1000), undefined),
        model("b", tok(1), 2),
        model("c", tok(10), 1),
      ],
      "cost",
    );
    expect(list.map((m) => m.model)).toEqual(["b", "c", "a"]);
  });

  it("breaks ties by model key and ignores the input order", () => {
    const list = rankModels(
      [model("b", tok(5), 1), model("a", tok(5), 1)],
      "tokens",
    );
    expect(list.map((m) => m.model)).toEqual(["a", "b"]);
  });
});

describe("dayRows", () => {
  it("lists the newest thirty days first", () => {
    const list = dayRows(report({ to: "2026-12-09T23:00:00Z", days: 90 }));
    expect(list).toHaveLength(30);
    expect(list[0].day).toBe("2026-12-09");
    expect(list[29].day).toBe("2026-11-10");
  });
});
