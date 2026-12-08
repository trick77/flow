import type {
  SessionUsage,
  TokenUsage,
  UsageModel,
  UsageStarted,
  UsageTotals,
} from "../api/types.gen";
import {
  addTokens,
  allTokens,
  cacheShare,
  chargedKeys,
  modelRows,
  money,
  saved,
  tokenTotal,
  unattributed,
  unreportedTurns,
} from "./usage";

const tok = (i = 0, o = 0, r = 0, w = 0): TokenUsage => ({
  inputTokens: i,
  outputTokens: o,
  cacheReadTokens: r,
  cacheWriteTokens: w,
});

const totals = (over: Partial<UsageTotals> = {}): UsageTotals => ({
  turns: 1,
  unreportedTurns: 0,
  durationMs: 1000,
  usage: tok(),
  ...over,
});

const model = (over: Partial<UsageModel> = {}): UsageModel => ({
  provider: "claude",
  model: "opus",
  turns: 1,
  usage: tok(),
  ...over,
});

const started = (over: Partial<UsageStarted> = {}): UsageStarted => ({
  sessionId: "s2",
  provider: "opencode",
  credentialMode: "provider_key",
  archived: false,
  totals: totals(),
  models: [],
  ...over,
});

const usage = (over: Partial<SessionUsage> = {}): SessionUsage => ({
  sessionId: "s1",
  provider: "claude",
  credentialMode: "subscription_token",
  totals: totals(),
  models: [],
  subagents: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  ...over,
});

describe("money and chargedKeys", () => {
  it("covers a subscription session whole", () => {
    const u = usage({ totals: totals({ costUsd: 2, apiEquivalentUsd: 2 }) });
    expect(money(u)).toEqual({
      total: 2,
      charged: 0,
      covered: 2,
      lowerBound: false,
    });
    expect(chargedKeys(u)).toEqual([]);
  });

  it("charges an API key session whole", () => {
    const u = usage({
      credentialMode: "api_key",
      totals: totals({ costUsd: 2 }),
    });
    expect(money(u)).toMatchObject({ total: 2, charged: 2, covered: 0 });
    expect(chargedKeys(u)).toEqual(["claude"]);
  });

  it("splits a subscription session and its started ones on a key", () => {
    const u = usage({
      totals: totals({ costUsd: 2, apiEquivalentUsd: 2 }),
      started: [
        started({ totals: totals({ costUsd: 0.5 }) }),
        started({ sessionId: "s3", totals: totals({ costUsd: 0.25 }) }),
      ],
    });
    expect(money(u)).toMatchObject({ total: 2.75, charged: 0.75, covered: 2 });
    expect(chargedKeys(u)).toEqual(["opencode"]);
  });

  it("names both keys, Claude's first", () => {
    const u = usage({
      provider: "opencode",
      credentialMode: "provider_key",
      totals: totals({ costUsd: 1 }),
      started: [
        started({
          provider: "claude",
          credentialMode: "api_key",
          totals: totals({ costUsd: 1 }),
        }),
      ],
    });
    expect(chargedKeys(u)).toEqual(["claude", "opencode"]);
  });

  it("names the key of turns from before a switch to the subscription", () => {
    const u = usage({ totals: totals({ costUsd: 3, apiEquivalentUsd: 1 }) });
    expect(chargedKeys(u)).toEqual(["claude"]);
  });

  it("has no total when none is reported", () => {
    const u = usage({ totals: totals({ unreportedTurns: 1 }) });
    expect(money(u)).toEqual({
      total: undefined,
      charged: 0,
      covered: 0,
      lowerBound: true,
    });
  });

  it("is a lower bound when a started session's turn is unreported", () => {
    const u = usage({
      totals: totals({ costUsd: 1 }),
      started: [started({ totals: totals({ unreportedTurns: 2 }) })],
    });
    expect(money(u)).toMatchObject({ total: 1, lowerBound: true });
    expect(unreportedTurns(u)).toBe(2);
  });
});

describe("saved", () => {
  const baseline = { model: "fable", costUsd: 44 };

  it("counts the started sessions' costs in the total", () => {
    expect(
      saved(
        usage({
          baseline,
          totals: totals({ costUsd: 2, apiEquivalentUsd: 2 }),
          started: [started({ totals: totals({ costUsd: 0.5 }) })],
        }),
      ),
    ).toEqual({ model: "fable", amount: 41.5, share: 41.5 / 44 });
  });

  it("is undefined without a baseline", () => {
    expect(saved(usage({ totals: totals({ costUsd: 10 }) }))).toBeUndefined();
  });

  it("is undefined while the total is unknown", () => {
    expect(saved(usage({ baseline }))).toBeUndefined();
  });

  it("is undefined while the total is a lower bound", () => {
    expect(
      saved(
        usage({
          baseline,
          totals: totals({ costUsd: 10, unreportedTurns: 1 }),
        }),
      ),
    ).toBeUndefined();
  });

  it("is undefined when the baseline is equal to or below the total", () => {
    for (const costUsd of [44, 50]) {
      expect(
        saved(usage({ baseline, totals: totals({ costUsd }) })),
      ).toBeUndefined();
    }
  });

  it("is undefined for a saving below one percent", () => {
    expect(
      saved(
        usage({
          baseline: { ...baseline, costUsd: 20 },
          totals: totals({ costUsd: 19.95 }),
        }),
      ),
    ).toBeUndefined();
  });

  it("keeps a saving of exactly one percent", () => {
    const s = saved(
      usage({
        baseline: { ...baseline, costUsd: 20 },
        totals: totals({ costUsd: 19.8 }),
      }),
    );
    expect(s).toBeDefined();
    expect(s?.share).toBeCloseTo(0.01);
  });
});

describe("modelRows", () => {
  it("merges the started sessions' models, highest cost first", () => {
    const rows = modelRows(
      usage({
        models: [
          model({ turns: 2, usage: tok(1, 2, 3, 4), costUsd: 1 }),
          model({ model: "free" }),
          model({ model: "also-free" }),
        ],
        started: [
          started({ models: [model({ usage: tok(1), costUsd: 0.5 })] }),
          started({
            sessionId: "s3",
            models: [
              model({ costUsd: 0.5 }),
              model({ provider: "opencode", costUsd: 4 }),
            ],
          }),
        ],
      }),
    );
    expect(rows).toEqual([
      {
        provider: "opencode",
        model: "opus",
        ownTurns: 0,
        sessions: 1,
        usage: tok(),
        costUsd: 4,
      },
      {
        provider: "claude",
        model: "opus",
        ownTurns: 2,
        sessions: 2,
        usage: tok(2, 2, 3, 4),
        costUsd: 2,
      },
      expect.objectContaining({ model: "also-free", sessions: 0 }),
      expect.objectContaining({ model: "free", sessions: 0 }),
    ]);
    expect(rows[2].costUsd).toBeUndefined();
  });

  it("sorts a zero cost before an unreported one", () => {
    const rows = modelRows(
      usage({ models: [model({ model: "a" }), model({ costUsd: 0 })] }),
    );
    expect(rows.map((r) => r.model)).toEqual(["opus", "a"]);
  });
});

describe("unattributed", () => {
  const at = (costUsd: number | undefined) =>
    unattributed(
      usage({ totals: totals({ costUsd }), models: [model({ costUsd: 1 })] }),
    );

  it("is what the models leave of the cost", () => {
    expect(at(1.5)).toBe(0.5);
  });

  it("is none below half a cent, when negative or without a cost", () => {
    expect(at(1.004)).toBe(0);
    expect(at(0.5)).toBe(0);
    expect(at(undefined)).toBe(0);
  });

  it("takes in a started session's cost without models", () => {
    const u = usage({
      // This session's models exceed its cost: that takes nothing off.
      totals: totals({ costUsd: 1 }),
      models: [model({ costUsd: 2 })],
      started: [started({ totals: totals({ costUsd: 0.75 }) })],
    });
    expect(unattributed(u)).toBe(0.75);
  });

  it("makes the models add up to the total", () => {
    const u = usage({
      totals: totals({ costUsd: 2 }),
      models: [model({ costUsd: 1.5 })],
      started: [started({ totals: totals({ costUsd: 0.75 }) })],
    });
    const rows = modelRows(u).reduce((sum, r) => sum + (r.costUsd ?? 0), 0);
    expect(rows + unattributed(u)).toBe(money(u).total);
  });
});

describe("tokens", () => {
  it("adds up", () => {
    expect(tokenTotal(tok(1, 2, 3, 4))).toBe(10);
    expect(addTokens(tok(1, 2, 3, 4), tok(1, 1, 1, 1))).toEqual(
      tok(2, 3, 4, 5),
    );
  });

  it("takes the started sessions in", () => {
    const u = usage({
      totals: totals({ usage: tok(1, 2, 3, 4) }),
      started: [started({ totals: totals({ usage: tok(10, 10, 10, 10) }) })],
    });
    expect(allTokens(u)).toEqual(tok(11, 12, 13, 14));
  });

  it("shares the cache reads in the prompt, output left out", () => {
    expect(cacheShare(tok(1, 100, 8, 1))).toBe(0.8);
    expect(cacheShare(tok(0, 100))).toBeUndefined();
  });
});
