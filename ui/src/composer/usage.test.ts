import type {
  SessionSummary,
  SessionUsage,
  TokenUsage,
  UsageModel,
  UsageStarted,
  UsageTotals,
} from "../api/types.gen";
import { runModel } from "../factory/model";
import {
  allTokens,
  cacheShare,
  modelRows,
  money,
  saved,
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
  archived: false,
  totals: totals(),
  models: [],
  ...over,
});

const usage = (over: Partial<SessionUsage> = {}): SessionUsage => ({
  sessionId: "s1",
  provider: "claude",
  totals: totals(),
  models: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  linked: [],
  ...over,
});

describe("money", () => {
  it("adds the session's and the started sessions' costs", () => {
    const u = usage({
      totals: totals({ costUsd: 12.5 }),
      started: [started({ totals: totals({ costUsd: 0.75 }) })],
    });
    expect(money(u)).toEqual({ total: 13.25, lowerBound: false });
  });

  it("adds the spec and build group's costs", () => {
    const u = usage({
      totals: totals({ costUsd: 4 }),
      started: [started({ totals: totals({ costUsd: 0.5 }) })],
      linked: [
        started({
          sessionId: "spec",
          link: "spec",
          totals: totals({ costUsd: 1 }),
        }),
        started({ sessionId: "rev", totals: totals({ unreportedTurns: 1 }) }),
      ],
    });
    expect(money(u)).toEqual({ total: 5.5, lowerBound: true });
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
  const baseline = {
    model: "fable",
    costUsd: 44,
    comparedCostUsd: 2.5,
    skippedTurns: 0,
  };

  it("compares the compared turns' cost, not the total", () => {
    expect(
      saved(
        usage({
          baseline: { ...baseline, skippedTurns: 2 },
          totals: totals({ costUsd: 30, unreportedTurns: 2 }),
        }),
      ),
    ).toEqual({ model: "fable", amount: 41.5, share: 41.5 / 44, skipped: 2 });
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
});

describe("unattributed", () => {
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

describe("a running turn", () => {
  const open = (costUsd: number, name: string, provider = "claude") => ({
    own: [],
    subagents: [],
    models: [
      { provider, model: name, costUsd },
      { provider, model: "free" },
    ],
    costUsd,
  });
  const u = usage({
    totals: totals({ costUsd: 2 }),
    models: [model({ costUsd: 2 }), model({ model: "haiku", costUsd: 0.25 })],
    open: open(0.5, "opus"),
    started: [
      // Nothing ended yet.
      started({ open: open(1, "mimo", "opencode") }),
      started({
        sessionId: "s3",
        totals: totals({ costUsd: 1 }),
        models: [model({ costUsd: 1 })],
        open: open(0.25, "opus"),
      }),
    ],
    linked: [started({ sessionId: "s4", open: open(0.125, "opus") })],
  });

  it("counts in the total, as an estimate", () => {
    expect(money(u)).toEqual({
      total: 4.875,
      lowerBound: false,
      estimate: true,
    });
  });

  it("counts at its models, each session once", () => {
    expect(
      modelRows(u).map((r) => [
        r.model,
        r.costUsd,
        r.estimate,
        r.ownTurns,
        r.sessions,
      ]),
    ).toEqual([
      ["opus", 3.875, true, 1, 2],
      ["mimo", 1, true, 0, 1],
      ["haiku", 0.25, undefined, 1, 0],
      ["free", undefined, undefined, 0, 2],
      ["free", undefined, undefined, 0, 1],
    ]);
  });

  it("leaves nothing unattributed", () => {
    const all = { ...u, models: [model({ costUsd: 2 })] };
    expect(unattributed(all)).toBe(0);
  });

  it("is the factory's total too", () => {
    const session = { id: "s1", model: "opus", course: { steps: [] } };
    const run = runModel(
      session as unknown as SessionSummary,
      [],
      u,
      new Map(),
      0,
    );
    expect(run.total).toEqual({ usd: 4.875, atLeast: false, estimate: true });
    expect(run.byModel.map((r) => r.cost?.usd)).toEqual(
      modelRows(u).map((r) => r.costUsd),
    );
  });
});

it("tokens take the started sessions in", () => {
  const u = usage({
    totals: totals({ usage: tok(1, 2, 3, 4) }),
    started: [started({ totals: totals({ usage: tok(10, 10, 10, 10) }) })],
  });
  expect(allTokens(u)).toEqual(tok(11, 12, 13, 14));
  expect(cacheShare(tok(1, 100, 8, 1))).toBe(0.8);
});
