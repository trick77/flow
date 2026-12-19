import type { TokenUsage, UsageModel, UsageReport } from "../api/types.gen";
import {
  buckets,
  dayRows,
  days,
  rankModels,
  TIME_SERIES,
  timeBuckets,
  timeTicks,
} from "./report";
import { tokenTotal as total } from "../composer/usage";

const tok = (input = 0, output = 0): TokenUsage => ({
  inputTokens: input,
  outputTokens: output,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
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

function report(over: Partial<UsageReport> = {}): UsageReport {
  return {
    from: "2026-12-03T00:00:00+01:00",
    to: "2026-12-10T00:00:00+01:00",
    days: 7,
    timeZone: "Europe/Zurich",
    totals: { turns: 1, sessions: 1, usage: tok() },
    models: [],
    daily: [],
    projects: [],
    roles: [],
    helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
    sessions: [],
    time: {
      agentMs: 0,
      waitingMs: 0,
      sessions: 0,
      daily: [],
      mergedSessions: 0,
      medianSessionAgentMs: 0,
      medianSessionMs: 0,
      turns: 0,
      medianTurnMs: 0,
      medianWaitMs: 0,
      longest: [],
    },
    ...over,
  };
}

describe("days", () => {
  it("steps through a spring DST change without a gap or a repeat", () => {
    expect(days(report({ to: "2026-03-30T22:00:00Z", days: 7 }))).toEqual([
      "2026-03-24",
      "2026-03-25",
      "2026-03-26",
      "2026-03-27",
      "2026-03-28",
      "2026-03-29",
      "2026-03-30",
    ]);
  });
});

describe("buckets", () => {
  it("makes 13 weeks that sum to the report's totals in both measures", () => {
    const all = days(report({ to: "2026-12-09T23:00:00Z", days: 90 }));
    const opus = { provider: "claude", model: "claude-opus-5-5" };
    const full = report({
      to: "2026-12-09T23:00:00Z",
      days: 90,
      daily: [
        { day: all[0], models: [{ ...opus, usage: tok(2, 3), costUsd: 1.25 }] },
        {
          day: all[89],
          models: [{ ...opus, usage: tok(11, 13), costUsd: 2.5 }],
        },
      ],
      totals: { turns: 1, sessions: 1, usage: tok(29), costUsd: 3.75 },
    });
    expect(buckets(full, "tokens")).toHaveLength(13);
    for (const measure of ["tokens", "cost"] as const) {
      const sum = buckets(full, measure).reduce((n, b) => n + b.total, 0);
      expect(sum).toBe(
        measure === "tokens" ? total(full.totals.usage) : full.totals.costUsd,
      );
    }
  });
});

describe("timeBuckets", () => {
  it("stacks agent time under the waiting, a week per bucket at 90 days", () => {
    const base = report();
    const all = days(report({ to: "2026-12-09T23:00:00Z", days: 90 }));
    const full = report({
      to: "2026-12-09T23:00:00Z",
      days: 90,
      time: {
        ...base.time,
        daily: [
          { day: all[0], agentMs: 1000, waitingMs: 0 },
          { day: all[88], agentMs: 2000, waitingMs: 500 },
          { day: all[89], agentMs: 3000, waitingMs: 700 },
        ],
      },
    });
    const list = timeBuckets(full);
    expect(list).toHaveLength(13);
    expect(list[0].values).toEqual(new Map([["agent", 1000]]));
    expect(list[12].values).toEqual(
      new Map([
        ["agent", 5000],
        ["waiting", 1200],
      ]),
    );
    expect(list[12].total).toBe(6200);
    expect([...TIME_SERIES]).toEqual(["agent", "waiting"]);
  });
});

describe("timeTicks", () => {
  it("steps in whole minutes, hours or days", () => {
    const min = 60_000;
    expect(timeTicks(0)).toEqual([0, min, 2 * min, 3 * min, 4 * min]);
    expect(timeTicks(50 * min)[1]).toBe(15 * min);
    expect(timeTicks(7 * 60 * min)[1]).toBe(120 * min);
    const top = timeTicks(400 * 60 * min);
    expect(top[1]).toBe(7200 * min);
    expect(top[4]).toBeGreaterThanOrEqual(400 * 60 * min);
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
});

describe("dayRows", () => {
  it("lists the newest thirty days first", () => {
    const list = dayRows(report({ to: "2026-12-09T23:00:00Z", days: 90 }));
    expect(list).toHaveLength(30);
    expect(list[0].day).toBe("2026-12-09");
  });
});
