import type {
  Course,
  CourseOwnerDecision,
  CourseSpan,
  CourseStep,
  CourseStepId,
  CourseUnit,
  SessionSummary,
  SessionUsage,
  TokenUsage,
  UsageModel,
  UsageOwnCall,
  UsageStarted,
  UsageSubagent,
  UsageTotals,
  UsageTurn,
} from "../api/types.gen";
import { modelRows, money } from "../composer/usage";
import type {
  FoldItem,
  TextItem,
  TimelineItem,
  ToolRow,
  UserItem,
} from "../timeline/fold";
import {
  latest,
  releaseNotes,
  workSeq,
  endedAgents,
  liveAgents,
  passRows,
  roleCosts,
  runModel,
  waitRow,
  type EndedAgent,
  type LiveAgent,
  type RunModel,
} from "./model";

const T = (hhmm: string) => `2026-12-19T${hhmm}:00Z`;
const NOW = Date.parse(T("14:00"));

const step = (
  id: CourseStepId,
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const span = (
  id: CourseStepId,
  seq: number,
  at: string,
  end?: string,
  repo?: string,
): CourseSpan => ({
  step: id,
  seq,
  at,
  ...(end !== undefined && { end }),
  ...(repo !== undefined && { repo }),
});

const ses = (
  over: Partial<SessionSummary> & { id: string },
): SessionSummary => ({
  projectId: "p",
  title: over.id,
  titlePending: false,
  provider: "claude",
  model: "orch-model",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["flow"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: T("13:00"),
  createdAt: T("13:00"),
  ...over,
});

const tokens: TokenUsage = {
  inputTokens: 0,
  outputTokens: 0,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
};

const totals = (more: Partial<UsageTotals> = {}): UsageTotals => ({
  turns: 1,
  unreportedTurns: 0,
  durationMs: 1000,
  usage: tokens,
  ...more,
});

const umodel = (model: string, costUsd: number | undefined): UsageModel => ({
  provider: "claude",
  model,
  turns: 1,
  usage: tokens,
  ...(costUsd !== undefined && { costUsd }),
});

const startedUsage = (
  sessionId: string,
  more: Partial<UsageStarted> = {},
): UsageStarted => ({
  sessionId,
  provider: "claude",
  model: "child-model",
  archived: false,
  totals: totals({ costUsd: 0 }),
  models: [],
  ...more,
});

const subagent = (
  more: Partial<UsageSubagent> & { toolId: string },
): UsageSubagent => ({
  agentType: "implementer",
  background: false,
  startedAt: T("13:40"),
  durationMs: 1000,
  status: "ok",
  ...more,
});

const turn = (more: Partial<UsageTurn> & { seq: number }): UsageTurn => ({
  turn: `t${more.seq}`,
  startedAt: T("13:30"),
  endedAt: T("13:50"),
  durationMs: 1000,
  outcome: "ok",
  provider: "claude",
  model: "orch-model",
  effort: "high",
  usage: tokens,
  models: [],
  subagents: [],
  ...more,
});

const usageOf = (more: Partial<SessionUsage> = {}): SessionUsage => ({
  sessionId: "orch",
  provider: "claude",
  totals: totals(),
  models: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  linked: [],
  turns: [],
  ...more,
});

const unit = (
  more: Partial<CourseUnit> & { id: string; step: CourseUnit["step"] },
): CourseUnit => ({
  state: "done",
  at: T("13:36"),
  ...more,
});

// stepsOf are the rows of the steps, without the owner's decisions.
const stepsOf = (m: RunModel) => m.steps.filter((l) => !l.decision);

// sumOf is what the rows add up to.
const sumOf = (m: RunModel) =>
  m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0) +
  (m.orchestrating.cost?.usd ?? 0) +
  (m.earlier?.cost?.usd ?? 0);

describe("roleCosts", () => {
  const roles = [
    { name: "orchestrator", model: "orch-model" },
    { name: "Explore", model: "sonnet" },
    { name: "implementer", model: "deepseek" },
    { name: "plan-reviewer", model: "deepseek" },
    { name: "plan-reviewer", model: "mimo" },
    { name: "code-reviewer", model: "opus" },
  ];

  it("sums each role's subagent calls and sessions, the orchestrator its rest", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 5 }),
      turns: [
        turn({
          seq: 1,
          costUsd: 5,
          subagents: [
            subagent({ toolId: "a", agentType: "code-reviewer", costUsd: 1 }),
            subagent({ toolId: "b", agentType: "code-reviewer", costUsd: 0.5 }),
            // No role's: its share is still not the orchestrator's.
            subagent({ toolId: "c", agentType: "other", costUsd: 0.25 }),
          ],
        }),
      ],
      started: [
        startedUsage("u1", {
          worksIn: "orch",
          model: "deepseek",
          totals: totals({ costUsd: 0.4 }),
        }),
        startedUsage("u2", {
          worksIn: "orch",
          model: "deepseek",
          totals: totals({ costUsd: 0.2, unreportedTurns: 1 }),
        }),
        startedUsage("pr", {
          worksIn: "orch",
          reviewRole: "plan-reviewer",
          model: "mimo",
          totals: totals({ costUsd: 0.1 }),
        }),
        startedUsage("the-spec", {
          link: "spec",
          worksIn: "orch",
          totals: totals({ costUsd: 9 }),
        }),
      ],
    });
    expect(roleCosts(usage, roles)).toEqual({
      roles: [
        { usd: expect.closeTo(3.25, 10), atLeast: false },
        undefined,
        { usd: expect.closeTo(0.6, 10), atLeast: true },
        undefined,
        { usd: 0.1, atLeast: false },
        { usd: 1.5, atLeast: false },
      ],
      other: { usd: 0.25, atLeast: false },
      specWriter: { cost: { usd: 9, atLeast: false }, model: "child-model" },
    });
  });

  it("adds up to the run's total, the spec and its reviewers included", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 3 }),
      turns: [
        turn({
          seq: 1,
          costUsd: 3,
          subagents: [
            subagent({ toolId: "a", agentType: "Explore", costUsd: 0.2 }),
            subagent({ toolId: "b", agentType: "code-reviewer", costUsd: 1 }),
          ],
        }),
      ],
      linked: [
        startedUsage("spec", {
          link: "spec",
          model: "fable",
          totals: totals({ costUsd: 2.3 }),
        }),
        startedUsage("r1", {
          reviewRole: "plan-reviewer",
          model: "mimo",
          totals: totals({ costUsd: 0.01 }),
        }),
      ],
    });
    const got = roleCosts(usage, roles);
    expect(got.specWriter).toEqual({
      cost: { usd: 2.3, atLeast: false },
      model: "fable",
    });
    expect(got.roles[4]).toEqual({ usd: 0.01, atLeast: false });
    const all = [...got.roles, got.other, got.specWriter?.cost];
    expect(all.reduce((n, m) => n + (m?.usd ?? 0), 0)).toBeCloseTo(
      money(usage).total!,
      10,
    );
  });

  it("gives a plan reviewer no session on another model, the implementer any", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 1 }),
      started: [
        startedUsage("u1", {
          worksIn: "orch",
          model: "an-older-model",
          totals: totals({ costUsd: 0.4 }),
        }),
      ],
      linked: [
        startedUsage("r1", {
          reviewRole: "plan-reviewer",
          model: "mimo",
          totals: totals({ costUsd: 0.1 }),
        }),
      ],
    });
    expect(
      roleCosts(usage, [
        { name: "orchestrator", model: "orch-model" },
        { name: "plan-reviewer", model: "opus" },
        { name: "implementer", model: "deepseek" },
      ]),
    ).toEqual({
      roles: [
        { usd: 1, atLeast: false },
        undefined,
        { usd: 0.4, atLeast: false },
      ],
      other: { usd: 0.1, atLeast: false },
    });
  });

  it("bounds the orchestrator from above while a background call's share is unknown", () => {
    const usage = (unreportedTurns: number) =>
      usageOf({
        totals: totals({ costUsd: 5, unreportedTurns }),
        turns: [
          turn({
            seq: 1,
            costUsd: 5,
            subagents: [
              subagent({
                toolId: "a",
                agentType: "code-reviewer",
                background: true,
              }),
            ],
          }),
        ],
      });
    const known = roleCosts(usage(0), roles);
    expect(known.roles[0]).toEqual({ usd: 5, atLeast: false, atMost: true });
    expect(known.roles[5]).toBeUndefined();
    // Too low for one reason, too high for the other: no figure.
    expect(roleCosts(usage(1), roles).roles[0]).toBeUndefined();
  });

  it.each([
    { measured: true, background: false, atMost: false },
    { measured: true, background: true, atMost: true },
    { measured: false, background: false, atMost: true },
  ])(
    "a call without a share, measured $measured, background $background: upper bound $atMost",
    ({ measured, background, atMost }) => {
      const usage = usageOf({
        totals: totals({ costUsd: 5 }),
        turns: [
          turn({
            seq: 1,
            costUsd: 5,
            subagents: [
              subagent({ toolId: "a", agentType: "implementer", costUsd: 2 }),
              subagent({ toolId: "b", agentType: "Explore", background }),
            ],
            ...(measured && {
              own: [{ at: T("13:31"), model: "orch-model", costUsd: 3 }],
            }),
          }),
        ],
      });
      expect(roleCosts(usage, roles).roles[0]).toEqual({
        usd: 3,
        atLeast: false,
        ...(atMost && { atMost }),
      });
    },
  );

  it.each([
    { measured: true, background: false, atLeast: false },
    { measured: true, background: true, atLeast: true },
    { measured: false, background: false, atLeast: true },
  ])(
    "a role's call without a share, measured $measured, background $background: lower bound $atLeast",
    ({ measured, background, atLeast }) => {
      const usage = usageOf({
        totals: totals({ costUsd: 5 }),
        turns: [
          turn({
            seq: 1,
            costUsd: 5,
            subagents: [
              subagent({ toolId: "a", agentType: "Explore", costUsd: 2 }),
              subagent({ toolId: "b", agentType: "Explore", background }),
            ],
            ...(measured && {
              own: [{ at: T("13:31"), model: "orch-model", costUsd: 3 }],
            }),
          }),
        ],
      });
      expect(roleCosts(usage, roles).roles[1]).toEqual({ usd: 2, atLeast });
    },
  );

  it("knows nothing without usage", () => {
    expect(roleCosts(undefined, roles)).toEqual({
      roles: roles.map(() => undefined),
    });
  });
});

describe("runModel steps and passes", () => {
  it("gives each shown step its time, duration, model, version and passes", () => {
    const course: Course = {
      steps: [
        step("plan", "done", { model: "fable", version: 2, at: T("13:25") }),
        step("gate", "done", { model: "gate-model" }),
        step("merge", "pending"),
      ],
      spans: [
        span("plan", 1, T("13:14"), T("13:19")),
        span("plan", 2, T("13:19"), T("13:25")),
        span("gate", 3, T("13:40"), T("13:42")),
      ],
    };
    const session = ses({ id: "orch", role: "orchestrator", course });
    const m = runModel(session, [], undefined, new Map(), NOW);
    const steps = stepsOf(m);
    expect(steps.map((s) => s.step.id)).toEqual(["plan", "gate", "merge"]);

    const plan = steps[0];
    expect(plan.at).toBe(T("13:14"));
    expect(plan.ms).toBe(11 * 60_000);
    expect(plan.model).toBe("fable");
    expect(plan.version).toBe(2);
    expect(plan.times).toBe(2);
    expect(plan.passes).toHaveLength(2);
    expect(plan.passes[0]).toMatchObject({
      n: 1,
      at: T("13:14"),
      end: T("13:19"),
      ms: 5 * 60_000,
      version: 1,
    });
    expect(plan.passes[1]).toMatchObject({
      n: 2,
      at: T("13:19"),
      end: T("13:25"),
      ms: 6 * 60_000,
      version: 2,
    });
    expect(plan.cost).toBeUndefined();

    const gate = steps[1];
    expect(gate.at).toBe(T("13:40"));
    expect(gate.ms).toBe(2 * 60_000);
    expect(gate.model).toBe("gate-model");
    expect(gate.version).toBeUndefined();
    expect(gate.times).toBe(1);
    expect(gate.passes).toEqual([]);
    expect(gate.cost).toBeUndefined();

    const merge = steps[2];
    expect(merge.at).toBeUndefined();
    expect(merge.ms).toBeUndefined();
    expect(merge.times).toBe(0);
    expect(merge.passes).toEqual([]);
  });

  it("measures an open span up to now", () => {
    const course: Course = {
      steps: [step("units", "running")],
      spans: [span("units", 1, T("13:36"))],
    };
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      new Map(),
      NOW,
    );
    expect(m.steps[0].ms).toBe(24 * 60_000);
  });

  it("marks the pass without an end as running, none of a course at rest", () => {
    const gate = step("gate", "running");
    const spans = [
      span("gate", 1, T("13:10"), T("13:30")),
      span("gate", 2, T("13:36")),
    ];
    const course: Course = { steps: [gate], spans };
    const [ended, open] = passRows(course, gate, spans, NOW);
    expect(ended.running).toBeUndefined();
    expect(open).toMatchObject({ ms: 24 * 60_000, running: true });

    const resting = passRows(course, gate, spans, undefined)[1];
    expect(resting.ms).toBeUndefined();
    expect(resting.running).toBeUndefined();
  });

  it.each(["units", "fixes"] as const)(
    "takes a gap between the runs of %s for no repeat",
    (id) => {
      const course: Course = {
        steps: [step(id, "done")],
        spans: [
          span(id, 1, T("13:10"), T("13:16")),
          span(id, 2, T("13:17"), T("13:24")),
        ],
        units: [
          { id: "a", step: id, state: "done", at: T("13:10"), ms: 360_000 },
          { id: "b", step: id, state: "done", at: T("13:17"), ms: 420_000 },
        ],
      };
      const [line] = runModel(
        ses({ id: "orch", role: "orchestrator", course }),
        [],
        undefined,
        new Map(),
        NOW,
      ).steps;
      expect(line.passes).toEqual([]);
      expect(line.times).toBeUndefined();
      expect(line.ms).toBe(13 * 60_000);
      expect(line.runs.map((r) => r.id)).toEqual(["a", "b"]);
    },
  );

  it("shows the work a message handed to a unit's session", () => {
    const course: Course = {
      steps: [step("units", "running"), step("fixes", "done")],
      spans: [
        span("units", 1, T("13:10"), T("13:24")),
        span("units", 2, T("13:40")),
        span("fixes", 3, T("13:30"), T("13:35")),
      ],
      units: [
        {
          id: "s1",
          step: "units",
          session: true,
          state: "done",
          at: T("13:10"),
          ms: 14 * 60_000,
        },
      ],
    };
    const [units, fixes] = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      new Map(),
      NOW,
    ).steps;
    expect(units.runs).toMatchObject([
      { id: "s1", state: "done" },
      { followUp: true, state: "running", at: T("13:40"), ms: 20 * 60_000 },
    ]);
    expect(fixes.runs).toMatchObject([
      { followUp: true, state: "done", at: T("13:30"), ms: 5 * 60_000 },
    ]);
  });

  describe("what tells that a step runs", () => {
    const only = (course: Course) =>
      stepsOf(
        runModel(
          ses({ id: "orch", role: "orchestrator", course }),
          [],
          undefined,
          new Map(),
          NOW,
        ),
      )[0];

    it("is its open span, not a state a background push leaves", () => {
      const gate = only({
        steps: [step("gate", "stale")],
        spans: [span("gate", 1, T("13:57"))],
      });
      expect(gate).toMatchObject({ ms: 3 * 60_000, running: true });
    });

    it("is not a step put back to pending with its spans ended", () => {
      const merge = only({
        steps: [step("merge", "pending")],
        spans: [span("merge", 1, T("13:50"), T("13:51"))],
      });
      expect(merge.ms).toBe(60_000);
      expect(merge.running).toBeUndefined();
    });

    it("gives a plan version without a span of its own no duration", () => {
      const plan = only({
        steps: [step("plan", "done", { version: 2, at: T("13:25") })],
        spans: [span("plan", 1, T("13:14"), T("13:25"))],
      });
      expect(plan.passes[0].ms).toBe(11 * 60_000);
      expect(plan.passes[1].ms).toBeUndefined();
      expect(plan.passes[1].running).toBeUndefined();
    });

    it("counts a release CI cuts from its command, without a duration after", () => {
      const release = (state: CourseStep["state"]) =>
        only({
          steps: [step("release", state, { at: T("13:52") })],
          spans: [
            span("release", 1, T("13:40"), T("13:40")),
            span("release", 2, T("13:52"), T("13:52")),
          ],
          release: { at: T("13:52"), run: "https://example.com/runs/1" },
        });
      expect(release("ci")).toMatchObject({ ms: 8 * 60_000, running: true });
      const done = release("done");
      expect(done.ms).toBeUndefined();
      expect(done.passes.map((p) => p.ms)).toEqual([undefined, undefined]);
    });
  });

  it("lists the plan check before the plan, the other steps as the course does", () => {
    const ids = (...steps: CourseStep[]) =>
      stepsOf(
        runModel(
          ses({ id: "orch", role: "orchestrator", course: { steps } }),
          [],
          undefined,
          new Map(),
          NOW,
        ),
      ).map((l) => l.step.id);
    const plan = step("plan", "done");
    const units = step("units", "running");
    expect(ids(plan, step("plan_check", "done"), units)).toEqual([
      "plan_check",
      "plan",
      "units",
    ]);
    expect(ids(plan, units, step("gate", "pending"))).toEqual([
      "plan",
      "units",
      "gate",
    ]);
  });

  it("expands plan, plan check, code review and gate runs into passes", () => {
    const course: Course = {
      steps: [
        step("plan", "done", { version: 2 }),
        step("plan_check", "done", { read: 2 }),
        step("code_review", "done"),
        step("gate", "done"),
      ],
      spans: [
        span("plan", 1, T("13:00"), T("13:02")),
        span("plan", 2, T("13:04"), T("13:06")),
        span("plan_check", 3, T("13:19"), T("13:23")),
        span("plan_check", 4, T("13:29"), T("13:33")),
        span("code_review", 5, T("13:49"), T("13:58")),
        span("code_review", 6, T("14:00"), T("14:08")),
        span("gate", 7, T("14:10"), T("14:12")),
        span("gate", 8, T("14:14"), T("14:16")),
      ],
      objections: [
        { claim: "a", pass: 1 },
        { claim: "b", pass: 1 },
        { claim: "c", pass: 1 },
      ],
      passes: [
        {
          at: T("13:49"),
          end: T("13:58"),
          level: "high",
          count: 2,
          cut: false,
        },
        { at: T("14:00"), end: T("14:08"), level: "low", count: 0, cut: true },
      ],
    };
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      new Map(),
      NOW,
    );
    const [check, plan, review, gate] = stepsOf(m);

    expect(plan.passes).toHaveLength(2);
    expect(plan.passes[0]).toMatchObject({ n: 1, version: 1, objections: 3 });
    expect(plan.passes[1]).toMatchObject({ n: 2, version: 2, objections: 0 });

    expect(check.passes).toHaveLength(2);
    expect(check.passes[0]).toMatchObject({
      n: 1,
      at: T("13:19"),
      end: T("13:23"),
      ms: 4 * 60_000,
      read: 1,
      objections: 3,
    });
    expect(check.passes[1]).toMatchObject({
      n: 2,
      at: T("13:29"),
      end: T("13:33"),
      ms: 4 * 60_000,
      read: 2,
      objections: 0,
    });

    expect(review.passes).toHaveLength(2);
    expect(review.passes[0]).toMatchObject({
      n: 1,
      at: T("13:49"),
      end: T("13:58"),
      ms: 9 * 60_000,
      level: "high",
      count: 2,
      cut: false,
    });
    expect(review.passes[1]).toMatchObject({
      n: 2,
      at: T("14:00"),
      end: T("14:08"),
      ms: 8 * 60_000,
      level: "low",
      count: 0,
      cut: true,
    });

    expect(gate.passes).toHaveLength(2);
    expect(gate.passes[0]).toMatchObject({
      n: 1,
      at: T("14:10"),
      end: T("14:12"),
      ms: 2 * 60_000,
    });
    expect(gate.passes[1]).toMatchObject({
      n: 2,
      at: T("14:14"),
      end: T("14:16"),
      ms: 2 * 60_000,
    });
  });

  it("expands a plan version without enough spans into passes", () => {
    const course: Course = {
      steps: [step("plan", "done", { version: 2, at: T("13:25") })],
      spans: [span("plan", 1, T("13:14"), T("13:25"))],
    };
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      new Map(),
      NOW,
    );
    expect(m.steps[0].version).toBe(2);
    expect(m.steps[0].passes).toHaveLength(2);
  });
});

describe("runModel runs", () => {
  const course: Course = {
    steps: [
      step("units", "running", { model: "claude-sonnet" }),
      step("fixes", "done", { model: "claude-sonnet" }),
    ],
    spans: [
      span("units", 1, T("13:36")),
      span("fixes", 2, T("14:00"), T("14:05")),
    ],
    units: [
      unit({
        id: "u-done",
        step: "units",
        title: "U1: Run card",
        session: true,
        ms: 14 * 60_000,
        added: 412,
        removed: 18,
      }),
      unit({
        id: "u-work",
        step: "units",
        title: "U2: Stat strip",
        session: true,
        state: "running",
        at: T("13:37"),
      }),
      unit({
        id: "toolu_done",
        step: "units",
        title: "U3: Child tree",
        ms: 16 * 60_000,
        added: 188,
        removed: 9,
        at: T("13:38"),
      }),
      unit({
        id: "toolu_live",
        step: "units",
        title: "U4: Cost",
        state: "running",
        at: T("13:39"),
      }),
      unit({
        id: "toolu_nolive",
        step: "units",
        state: "running",
        at: T("13:40"),
      }),
      unit({
        id: "fix-1",
        step: "fixes",
        session: true,
        at: T("14:00"),
        ms: 5 * 60_000,
      }),
    ],
  };

  it("expands units and fixes into child sessions and subagent units", () => {
    const session = ses({ id: "orch", role: "orchestrator", course });
    const started = [
      ses({
        id: "u-done",
        parentId: "orch",
        model: "claude-opus",
        status: "done",
        createdAt: T("13:36"),
      }),
      ses({
        id: "u-work",
        parentId: "orch",
        model: "claude-opus",
        status: "working",
        doing: "editing ui/src/factory/Run.tsx",
        createdAt: T("13:37"),
      }),
      ses({
        id: "fix-1",
        parentId: "orch",
        model: "claude-haiku",
        status: "done",
        createdAt: T("14:00"),
      }),
    ];
    const usage = usageOf({
      started: [
        startedUsage("u-done", {
          model: "usage-model",
          totals: totals({ costUsd: 1.21 }),
        }),
        startedUsage("u-work", {
          totals: totals({ costUsd: 0.7, unreportedTurns: 1 }),
        }),
        startedUsage("fix-1", { totals: totals({ costUsd: 2 }) }),
      ],
      turns: [
        turn({
          seq: 1,
          subagents: [
            subagent({
              toolId: "toolu_done",
              startedAt: T("13:38"),
              tokens: 9000,
              costUsd: 0.58,
            }),
          ],
        }),
      ],
    });
    const live = new Map([
      ["toolu_live", { toolId: "toolu_live", tokens: 1234 }],
    ]);
    const m = runModel(session, started, usage, live, NOW);
    const units = m.steps[0];
    const fixes = m.steps[1];

    expect(units.units).toEqual({ done: 2, total: 5 });
    expect(units.runs.map((r) => r.id)).toEqual([
      "u-done",
      "u-work",
      "toolu_done",
      "toolu_live",
      "toolu_nolive",
    ]);

    const done = units.runs[0];
    expect(done).toMatchObject({
      kind: "session",
      id: "u-done",
      sessionId: "u-done",
      title: "U1: Run card",
      model: "claude-opus",
      state: "done",
      at: T("13:36"),
      ms: 14 * 60_000,
      added: 412,
      removed: 18,
      cost: { usd: 1.21, atLeast: false },
    });

    const working = units.runs[1];
    expect(working).toMatchObject({
      kind: "session",
      id: "u-work",
      sessionId: "u-work",
      model: "claude-opus",
      state: "running",
      doing: "editing ui/src/factory/Run.tsx",
      cost: { usd: 0.7, atLeast: true },
    });

    const subDone = units.runs[2];
    expect(subDone).toMatchObject({
      kind: "unit",
      id: "toolu_done",
      title: "U3: Child tree",
      model: "claude-sonnet",
      state: "done",
      ms: 16 * 60_000,
      added: 188,
      removed: 9,
      cost: { usd: 0.58, atLeast: false },
    });
    expect(subDone.sessionId).toBeUndefined();
    expect(subDone.tokens).toBeUndefined();

    const subLive = units.runs[3];
    expect(subLive).toMatchObject({
      kind: "unit",
      id: "toolu_live",
      title: "U4: Cost",
      model: "claude-sonnet",
      state: "running",
      tokens: 1234,
    });
    expect(subLive.cost).toBeUndefined();

    const subNoLive = units.runs[4];
    expect(subNoLive.cost).toBeUndefined();
    expect(subNoLive.tokens).toBeUndefined();

    expect(units.cost?.usd).toBeCloseTo(2.49, 10);
    expect(units.cost?.atLeast).toBe(true);

    expect(fixes.runs).toHaveLength(1);
    expect(fixes.runs[0]).toMatchObject({
      kind: "session",
      id: "fix-1",
      sessionId: "fix-1",
      model: "claude-haiku",
      cost: { usd: 2, atLeast: false },
    });
    expect(fixes.cost).toEqual({ usd: 2, atLeast: false });
  });

  it("puts review sessions under their step and places strays by span", () => {
    const c: Course = {
      steps: [
        step("mock", "done", { model: "mock-model" }),
        step("plan_check", "done", { model: "gpt-codex" }),
        step("code_review", "done", { model: "opus" }),
        step("acceptance", "done", { model: "accept-model" }),
        step("merge", "pending"),
      ],
      spans: [
        span("mock", 1, T("13:00"), T("13:09")),
        span("plan_check", 2, T("13:19"), T("13:33")),
        span("code_review", 3, T("13:49"), T("13:59")),
        span("acceptance", 4, T("14:00"), T("14:05")),
      ],
    };
    const session = ses({ id: "orch", role: "orchestrator", course: c });
    const started = [
      ses({
        id: "rev",
        parentId: "orch",
        reviewRole: "plan-reviewer",
        model: "plan-rev-model",
        status: "done",
        createdAt: T("13:20"),
        endedAt: T("13:27"),
      }),
      ses({
        id: "cr",
        parentId: "orch",
        reviewRole: "reviewer",
        model: "rev-model",
        status: "done",
        createdAt: T("13:50"),
        endedAt: T("13:55"),
      }),
      ses({
        id: "extra",
        parentId: "orch",
        model: "extra-model",
        status: "done",
        createdAt: T("13:03"),
        endedAt: T("13:05"),
      }),
      ses({
        id: "stray",
        parentId: "orch",
        model: "stray-model",
        status: "done",
        createdAt: T("15:00"),
      }),
    ];
    const usage = usageOf({
      started: [
        startedUsage("rev", { totals: totals({ costUsd: 0.41 }) }),
        startedUsage("cr", { totals: totals({ costUsd: 0.33 }) }),
        startedUsage("extra", { totals: totals({ costUsd: 0.2 }) }),
        startedUsage("stray", { totals: totals({ costUsd: 0.9 }) }),
      ],
      turns: [
        turn({
          seq: 1,
          costUsd: 5,
          subagents: [
            subagent({
              toolId: "sa-plan",
              agentType: "plan-review",
              startedAt: T("13:25"),
              durationMs: 60_000,
              costUsd: 0.11,
            }),
            subagent({
              toolId: "sa-accept",
              agentType: "acceptance-agent",
              startedAt: T("14:02"),
              costUsd: 0.22,
            }),
            subagent({
              toolId: "sa-bg",
              agentType: "background",
              background: true,
              startedAt: T("14:03"),
              costUsd: 0.05,
            }),
            subagent({
              toolId: "sa-stray",
              agentType: "other",
              startedAt: T("15:30"),
              costUsd: 0.05,
            }),
          ],
        }),
      ],
    });
    const m = runModel(session, started, usage, new Map(), NOW);
    const [mock, check, review, acceptance] = m.steps;

    expect(check.runs.map((r) => r.id)).toEqual(["rev", "sa-plan"]);
    expect(check.runs[0]).toMatchObject({
      kind: "session",
      id: "rev",
      sessionId: "rev",
      model: "plan-rev-model",
      answers: [],
      cost: { usd: 0.41, atLeast: false },
    });
    // It ends with the approval, not with its answer.
    expect(check.runs[0].ms).toBeUndefined();
    expect(check.runs[1]).toMatchObject({
      kind: "unit",
      id: "sa-plan",
      title: "plan-review",
      model: "gpt-codex",
      state: "done",
      at: T("13:25"),
      ms: 60_000,
      cost: { usd: 0.11, atLeast: false },
    });
    expect(check.cost?.usd).toBeCloseTo(0.52, 10);

    expect(review.runs.map((r) => r.id)).toEqual(["cr"]);
    expect(review.runs[0]).toMatchObject({
      kind: "session",
      id: "cr",
      sessionId: "cr",
      model: "rev-model",
      ms: 5 * 60_000,
      cost: { usd: 0.33, atLeast: false },
    });

    expect(mock.runs.map((r) => r.id)).toEqual(["extra"]);
    expect(mock.runs[0]).toMatchObject({
      kind: "session",
      id: "extra",
      sessionId: "extra",
      model: "extra-model",
      at: T("13:03"),
      ms: 2 * 60_000,
      cost: { usd: 0.2, atLeast: false },
    });

    expect(acceptance.runs.map((r) => r.id)).toEqual(["sa-accept"]);
    expect(acceptance.runs[0]).toMatchObject({
      kind: "unit",
      title: "acceptance-agent",
      cost: { usd: 0.22, atLeast: false },
    });

    const placedIds = m.steps.flatMap((s) => s.runs.map((r) => r.id));
    expect(placedIds).not.toContain("stray");
    expect(placedIds).not.toContain("sa-stray");
    expect(placedIds).not.toContain("sa-bg");
  });

  it("keeps a waiting child session running with its wait line", () => {
    const c: Course = {
      steps: [step("mock", "done")],
      spans: [span("mock", 1, T("13:00"), T("13:20"))],
    };
    const started = [
      ses({
        id: "ask",
        parentId: "orch",
        status: "question",
        waitingFor: "Which key?",
        createdAt: T("13:03"),
        lastActivityAt: T("13:04"),
      }),
      ses({
        id: "approve",
        parentId: "orch",
        status: "approval",
        waitingFor: "Run make check?",
        createdAt: T("13:05"),
        lastActivityAt: T("13:06"),
      }),
      ses({
        id: "planning",
        parentId: "orch",
        status: "plan",
        createdAt: T("13:07"),
        lastActivityAt: T("13:08"),
      }),
    ];
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course: c }),
      started,
      undefined,
      new Map(),
      NOW,
    );
    const runs = m.steps[0].runs;
    expect(runs.find((r) => r.id === "ask")).toMatchObject({
      state: "running",
      waiting: true,
      doing: "Which key?",
      // Up to now, not to its last activity.
      ms: 57 * 60_000,
    });
    expect(runs.find((r) => r.id === "approve")).toMatchObject({
      state: "running",
      waiting: true,
      doing: "Run make check?",
    });
    const planning = runs.find((r) => r.id === "planning");
    expect(planning).toMatchObject({ state: "running", waiting: true });
    expect(planning?.doing).toBeUndefined();
  });

  it("counts sessions known only from units and usage.started", () => {
    const c: Course = {
      steps: [step("units", "running")],
      units: [
        unit({
          id: "u-unit",
          step: "units",
          state: "running",
          session: true,
        }),
      ],
    };
    const usage = usageOf({
      started: [startedUsage("u-usage", { totals: totals({ costUsd: 1 }) })],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course: c }),
      [],
      usage,
      new Map(),
      NOW,
    );
    expect(m.sessions).toBe(2);
    // A session not listed has no end, so no duration from usage alone.
    expect(m.steps[0].runs[0].ms).toBeUndefined();
  });

  it("leaves a step's own runs without cost", () => {
    const c: Course = {
      steps: [
        step("plan", "done", { model: "fable" }),
        step("gate", "done"),
        step("merge", "done"),
        step("release", "done"),
        step("deploy", "done"),
      ],
      spans: [
        span("plan", 1, T("13:00"), T("13:05")),
        span("gate", 2, T("13:06"), T("13:08")),
        span("merge", 3, T("13:09"), T("13:10")),
        span("release", 4, T("13:11"), T("13:12")),
        span("deploy", 5, T("13:13"), T("13:14")),
      ],
    };
    const usage = usageOf({
      totals: totals({ costUsd: 10 }),
      turns: [turn({ seq: 1, costUsd: 10 })],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course: c }),
      [],
      usage,
      new Map(),
      NOW,
    );
    for (const s of m.steps) expect(s.cost).toBeUndefined();
    expect(m.orchestrating.cost?.usd).toBe(10);
    expect(m.total?.usd).toBe(10);
  });
});

describe("runModel costs", () => {
  const baseCourse = (): Course => ({
    steps: [
      step("plan", "done", { model: "fable", version: 1 }),
      step("units", "running", { model: "claude-sonnet" }),
      step("gate", "done"),
    ],
    spans: [
      span("plan", 1, T("13:00"), T("13:05")),
      span("units", 2, T("13:36")),
      span("gate", 3, T("13:50"), T("13:52")),
    ],
    units: [
      unit({
        id: "u1",
        step: "units",
        title: "U1: child",
        session: true,
      }),
      unit({
        id: "toolu_1",
        step: "units",
        title: "U2: sub",
        at: T("13:40"),
        ms: 1000,
      }),
    ],
  });

  const u1Summary = () =>
    ses({
      id: "u1",
      parentId: "orch",
      model: "claude-opus",
      status: "done",
      createdAt: T("13:36"),
    });

  const currentTurn = () =>
    turn({
      seq: 2,
      startedAt: T("13:30"),
      endedAt: T("13:50"),
      costUsd: 8,
      subagents: [
        subagent({
          toolId: "toolu_1",
          startedAt: T("13:44"),
          tokens: 100,
          costUsd: 0.58,
        }),
      ],
    });

  // The Summary stands beside the cost popover: one figure, whatever the
  // session is linked to.
  it("totals what the cost popover totals, the planning included", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 2 }),
      models: [umodel("claude-fable", 1.5), umodel("claude-opus", 0.5)],
      started: [
        startedUsage("u1", {
          totals: totals({ costUsd: 1 }),
          models: [umodel("claude-opus", 1)],
        }),
      ],
      linked: [
        startedUsage("spec", {
          link: "spec",
          totals: totals({ costUsd: 4, unreportedTurns: 1 }),
          models: [
            umodel("claude-fable", 3),
            { ...umodel("mimo", 1), provider: "opencode" },
          ],
        }),
      ],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course: baseCourse() }),
      [u1Summary()],
      usage,
      new Map(),
      NOW,
    );
    expect(m.total).toEqual({ usd: money(usage).total, atLeast: true });
    expect(m.total?.usd).toBe(7);
    expect(m.byModel.map((r) => [r.provider, r.model, r.cost?.usd])).toEqual(
      modelRows(usage).map((r) => [r.provider, r.model, r.costUsd]),
    );
    expect(m.byModel[0].cost?.usd).toBe(4.5);
    // The planning is no orchestrating, nor is its missing cost.
    expect(m.orchestrating.cost).toEqual({ usd: 2, atLeast: false });
  });

  it("keeps steps + orchestrating + earlier === total without an earlier cycle", () => {
    const course = baseCourse();
    const session = ses({
      id: "orch",
      role: "orchestrator",
      course,
      model: "orch-model",
    });
    const u1 = startedUsage("u1", {
      model: "claude-opus",
      totals: totals({ costUsd: 1.21 }),
      models: [umodel("claude-opus", 1.21)],
    });
    const usage = usageOf({
      totals: totals({ turns: 2, costUsd: 10 }),
      models: [umodel("claude-fable", 10), umodel("gpt-5.2-codex", 0.74)],
      started: [u1],
      turns: [currentTurn()],
    });
    const m = runModel(session, [u1Summary()], usage, new Map(), NOW);
    const [plan, units, gate] = stepsOf(m);

    expect(units.runs.map((r) => r.id)).toEqual(["u1", "toolu_1"]);
    expect(units.cost?.usd).toBeCloseTo(1.79, 10);
    expect(units.cost?.atLeast).toBe(false);
    expect(plan.cost).toBeUndefined();
    expect(gate.cost).toBeUndefined();

    expect(m.total).toEqual({ usd: 11.21, atLeast: false });
    expect(m.total?.usd).toBeCloseTo(
      usage.totals.costUsd! +
        usage.started.reduce((n, s) => n + s.totals.costUsd!, 0),
      10,
    );
    expect(m.earlier).toBeUndefined();
    expect(m.orchestrating).toEqual({
      model: "orch-model",
      cost: { usd: expect.closeTo(9.42, 10), atLeast: false },
    });
    const stepCost = m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0);
    expect(stepCost + m.orchestrating.cost!.usd).toBeCloseTo(m.total!.usd, 10);

    expect(m.sessions).toBe(1);
    expect(m.byModel).toEqual([
      {
        provider: "claude",
        model: "claude-fable",
        cost: { usd: 10, atLeast: false },
      },
      {
        provider: "claude",
        model: "claude-opus",
        cost: { usd: 1.21, atLeast: false },
      },
      {
        provider: "claude",
        model: "gpt-5.2-codex",
        cost: { usd: 0.74, atLeast: false },
      },
    ]);
  });

  it("keeps the identity with an earlier cycle and leaves earlier costs out of steps", () => {
    const course = baseCourse();
    course.earlier = [
      {
        seq: 1,
        version: "0.1.2",
        releasedAt: T("12:00"),
        spans: [span("gate", 1, T("11:50"), T("11:58"))],
      },
      { seq: 2, version: "0.1.1" },
    ];
    const session = ses({
      id: "orch",
      role: "orchestrator",
      course,
      model: "orch-model",
    });
    const oldSummary = ses({
      id: "old",
      parentId: "orch",
      status: "done",
      createdAt: T("11:40"),
      endedAt: T("11:55"),
    });
    const u1 = startedUsage("u1", {
      totals: totals({ costUsd: 1.21 }),
    });
    const usage = usageOf({
      totals: totals({ turns: 2, costUsd: 10 }),
      started: [
        u1,
        startedUsage("old", { totals: totals({ costUsd: 0.75 }) }),
        startedUsage("ghost", { totals: totals({ costUsd: 0.4 }) }),
      ],
      turns: [
        turn({
          seq: 1,
          startedAt: T("11:45"),
          endedAt: T("11:59"),
          costUsd: 2,
          subagents: [
            subagent({
              toolId: "old-sub",
              startedAt: T("11:50"),
              costUsd: 0.3,
            }),
          ],
        }),
        currentTurn(),
      ],
    });
    const m = runModel(
      session,
      [u1Summary(), oldSummary],
      usage,
      new Map(),
      NOW,
    );

    expect(m.earlier).toEqual({
      cycles: 2,
      cost: { usd: expect.closeTo(3.15, 10), atLeast: false },
    });
    expect(m.total?.usd).toBeCloseTo(12.36, 10);
    const units = stepsOf(m)[1];
    expect(units.cost?.usd).toBeCloseTo(1.79, 10);
    expect(units.runs.map((r) => r.id)).toEqual(["u1", "toolu_1"]);
    const placedIds = m.steps.flatMap((s) => s.runs.map((r) => r.id));
    expect(placedIds).not.toContain("old-sub");
    expect(placedIds).not.toContain("old");
    expect(placedIds).not.toContain("ghost");

    const stepCost = m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0);
    expect(
      stepCost + m.orchestrating.cost!.usd + m.earlier!.cost!.usd,
    ).toBeCloseTo(m.total!.usd, 10);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(7.42, 10);
    expect(m.orchestrating.cost?.atLeast).toBe(false);
  });

  it("marks atLeast when an unpriced turn is in the figures", () => {
    const course = baseCourse();
    const usage = usageOf({
      totals: totals({ costUsd: 5, unreportedTurns: 1 }),
      started: [startedUsage("u1", { totals: totals({ costUsd: 1 }) })],
      turns: [turn({ seq: 1, costUsd: 5 })],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [u1Summary()],
      usage,
      new Map(),
      NOW,
    );
    expect(m.total).toEqual({ usd: 6, atLeast: true });
    expect(stepsOf(m)[1].cost).toEqual({
      usd: 1,
      atLeast: false,
    });
    expect(m.orchestrating.cost).toEqual({
      usd: 5,
      atLeast: true,
    });
    expect(m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0) + 5).toBe(6);
  });

  it("builds the same rows without costs when usage is undefined", () => {
    const course = baseCourse();
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [u1Summary()],
      undefined,
      new Map([["toolu_live", { toolId: "toolu_live", tokens: 50 }]]),
      NOW,
    );
    expect(m.total).toBeUndefined();
    expect(m.earlier).toBeUndefined();
    expect(m.byModel).toEqual([]);
    expect(m.orchestrating.cost).toBeUndefined();
    expect(m.sessions).toBe(1);
    for (const s of m.steps) {
      expect(s.cost).toBeUndefined();
      for (const r of s.runs) expect(r.cost).toBeUndefined();
    }
  });
});

describe("runModel own calls", () => {
  const own = (at: string, costUsd?: number): UsageOwnCall => ({
    at,
    model: "orch-model",
    ...(costUsd !== undefined && { costUsd }),
  });
  const build = (
    course: Course,
    turns: UsageTurn[],
    more: {
      started?: SessionSummary[];
      usage?: UsageStarted[];
      live?: LiveAgent[];
    } = {},
  ) =>
    runModel(
      ses({ id: "orch", role: "orchestrator", status: "working", course }),
      more.started ?? [],
      usageOf({
        totals: totals({
          costUsd: turns.reduce((n, t) => n + (t.costUsd ?? 0), 0),
        }),
        turns,
        started: more.usage ?? [],
      }),
      new Map((more.live ?? []).map((a) => [a.toolId, a])),
      NOW,
    );
  type Built = ReturnType<typeof build>;
  const at = (m: Built, key: string) => m.steps.find((s) => s.key === key)!;
  const sum = (m: Built) =>
    m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0) +
    m.orchestrating.cost!.usd +
    (m.earlier?.cost?.usd ?? 0);

  // Spec 13:00, units 13:10-13:20, review 13:22-13:25, fixes 13:27-13:30, a
  // gate inside the fixes, merge 13:40.
  const course = (): Course => ({
    steps: [
      step("spec", "done", { at: T("13:00") }),
      step("units", "done", { model: "impl-model" }),
      step("code_review", "done", { model: "review-model" }),
      step("fixes", "done", { model: "impl-model" }),
      step("gate", "done"),
      step("merge", "done"),
      step("release", "pending"),
    ],
    spans: [
      span("units", 1, T("13:10"), T("13:20")),
      span("code_review", 2, T("13:22"), T("13:25")),
      span("fixes", 3, T("13:27"), T("13:32")),
      span("gate", 4, T("13:29"), T("13:31")),
      span("merge", 5, T("13:40"), T("13:42")),
    ],
    units: [
      unit({ id: "impl", step: "units", at: T("13:10"), ms: 600_000 }),
      unit({ id: "fix", step: "fixes", at: T("13:27"), ms: 60_000 }),
    ],
  });
  const calls = () => [
    turn({
      seq: 1,
      startedAt: T("13:00"),
      endedAt: T("13:34"),
      costUsd: 10,
      subagents: [
        subagent({ toolId: "impl", startedAt: T("13:10"), costUsd: 3 }),
        subagent({ toolId: "fix", startedAt: T("13:27"), costUsd: 1 }),
      ],
      own: [
        own(T("13:02"), 0.5),
        own(T("13:12"), 0.25),
        own(T("13:26"), 0.75),
        own(T("13:28"), 0.1),
        own(T("13:30"), 0.2),
        // Its share is unknown.
        own(T("13:30")),
        // After the last step of the turn: the merge begins in another one.
        own(T("13:33"), 0.4),
      ],
    }),
    turn({
      seq: 2,
      startedAt: T("13:39"),
      endedAt: T("13:43"),
      costUsd: 2,
      own: [own(T("13:41"), 1.5)],
    }),
    // The owner's question.
    turn({
      seq: 3,
      startedAt: T("13:50"),
      endedAt: T("13:51"),
      costUsd: 0.6,
      own: [own(T("13:50"), 0.6)],
    }),
  ];

  it("leaves them all in the orchestrating, a step costs what its runs did", () => {
    const m = build(course(), calls());
    const costs = Object.fromEntries(
      stepsOf(m).map((s) => [s.key, s.cost?.usd]),
    );
    expect(costs).toEqual({
      spec: undefined,
      breakdown: undefined,
      units: 3,
      code_review: undefined,
      fixes: 1,
      gate: undefined,
      merge: undefined,
      release: undefined,
    });
    expect(m.orchestrating.cost?.usd).toBeCloseTo(12.6 - 4, 10);
    expect(sum(m)).toBeCloseTo(m.total!.usd, 10);
  });

  // The server stamps the turn's model on a step the orchestrator does itself.
  const ownSteps = (): Course => {
    const c = course();
    return {
      ...c,
      steps: [
        step("plan", "done", { at: T("13:01"), model: "orch-model" }),
        ...c.steps.map((s) =>
          s.id === "code_review" ? { ...s, model: "orch-model" } : s,
        ),
      ],
    };
  };

  it("names the orchestrator's model at no step it did itself", () => {
    const m = build(ownSteps(), calls());
    for (const key of ["plan", "breakdown", "code_review", "gate", "merge"]) {
      expect(at(m, key).runs).toEqual([]);
      expect(at(m, key)).not.toHaveProperty("model");
    }
    expect(at(m, "units").model).toBe("impl-model");
    expect(m.orchestrating.model).toBe("orch-model");
  });

  it("keeps the orchestrator's model at a step with a run", () => {
    const m = build(ownSteps(), [
      turn({
        seq: 1,
        startedAt: T("13:20"),
        endedAt: T("13:26"),
        costUsd: 3,
        subagents: [
          subagent({
            toolId: "rev",
            agentType: "code-reviewer",
            startedAt: T("13:22"),
            costUsd: 2,
          }),
        ],
      }),
    ]);
    expect(at(m, "code_review").runs).toHaveLength(1);
    expect(at(m, "code_review").model).toBe("orch-model");
  });

  it("shows no cost at a step whose reviewer ran in the background", () => {
    const review = (background: boolean) =>
      build(course(), [
        turn({
          seq: 1,
          startedAt: T("13:20"),
          endedAt: T("13:26"),
          costUsd: 3,
          subagents: [
            subagent({
              toolId: "rev",
              agentType: "code-reviewer",
              startedAt: T("13:22"),
              background,
              ...(!background && { costUsd: 2 }),
            }),
          ],
          own: [own(T("13:23"), 0.05)],
        }),
      ]);
    const m = review(true);
    const alone = at(m, "code_review");
    expect(alone.runs).toEqual([]);
    expect(alone.cost).toBeUndefined();
    expect(alone.model).toBe("review-model");
    expect(m.orchestrating.cost?.usd).toBe(3);
    const measured = review(false);
    expect(at(measured, "code_review").cost?.usd).toBe(2);
    expect(at(measured, "code_review").model).toBe("review-model");
    expect(measured.orchestrating.cost?.usd).toBe(1);
  });

  it("reads the same for a turn that was not measured", () => {
    const turns = calls().map((t) => {
      delete t.own;
      return t;
    });
    expect(build(course(), turns)).toEqual(build(course(), calls()));
  });

  it("leaves a plain zero when the runs cost all of it", () => {
    const m = build(course(), [
      turn({
        seq: 1,
        startedAt: T("13:10"),
        endedAt: T("13:30"),
        costUsd: 0.3,
        subagents: [
          subagent({ toolId: "impl", startedAt: T("13:10"), costUsd: 0.1 }),
          subagent({ toolId: "fix", startedAt: T("13:27"), costUsd: 0.2 }),
        ],
        own: [],
      }),
    ]);
    expect(m.orchestrating.cost).toEqual({ usd: 0, atLeast: false });
  });

  it("counts a turn that ended by the earlier cycles' boundary there, whole", () => {
    const c = course();
    c.earlier = [{ seq: 1, releasedAt: T("13:12") }];
    const m = build(c, [
      turn({
        seq: 1,
        startedAt: T("13:09"),
        endedAt: T("13:12"),
        costUsd: 1,
        own: [own(T("13:11"), 1)],
      }),
      // It ends in this cycle but began before it.
      turn({
        seq: 2,
        startedAt: T("13:11"),
        endedAt: T("13:15"),
        costUsd: 0.7,
        own: [own(T("13:12"), 0.4), own(T("13:14"), 0.3)],
      }),
    ]);
    expect(at(m, "units").cost).toBeUndefined();
    expect(m.earlier?.cost?.usd).toBe(1);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(0.7, 10);
    expect(sum(m)).toBeCloseTo(m.total!.usd, 10);
  });

  it("counts a unit session's cost once beside the calls in its span", () => {
    const c = course();
    c.units = [
      unit({ id: "u1", step: "units", at: T("13:10"), session: true }),
    ];
    const m = build(
      c,
      [
        turn({
          seq: 1,
          startedAt: T("13:05"),
          endedAt: T("13:20"),
          costUsd: 1,
          own: [own(T("13:10"), 0.4), own(T("13:15"), 0.35)],
        }),
      ],
      {
        started: [ses({ id: "u1", parentId: "orch", status: "done" })],
        usage: [startedUsage("u1", { totals: totals({ costUsd: 2 }) })],
      },
    );
    const units = at(m, "units");
    expect(units.runs.map((r) => [r.id, r.cost?.usd])).toEqual([["u1", 2]]);
    expect(units.cost?.usd).toBe(2);
    expect(m.orchestrating.cost?.usd).toBe(1);
    expect(m.total?.usd).toBe(3);
    expect(sum(m)).toBeCloseTo(3, 10);
  });

  describe("a code-reviewer begun before its step", () => {
    const review = "2026-12-19T13:21:58Z";
    const reviewer = (startedAt: string) =>
      turn({
        seq: 1,
        startedAt: T("13:00"),
        endedAt: T("13:26"),
        costUsd: 4,
        subagents: [
          subagent({
            toolId: "rev",
            agentType: "code-reviewer",
            startedAt,
            durationMs: 180_000,
            costUsd: 2.5,
          }),
        ],
      });
    const steps = (spans: CourseSpan[]): Course => ({
      steps: [
        step("spec", "done", { at: T("13:00") }),
        step("units", spans.length > 1 ? "running" : "pending"),
        step("code_review", "done"),
      ],
      spans,
    });
    const reviewed = span("code_review", 2, T("13:22"), T("13:25"));

    it.each([
      ["in no span", course()],
      [
        "in an open units span",
        steps([span("units", 1, T("13:10")), reviewed]),
      ],
      ["in the breakdown", steps([reviewed])],
    ])("stands at the review: %s", (_, c) => {
      const m = build(c, [reviewer(review)]);
      const line = at(m, "code_review");
      expect(line.runs.map((r) => r.id)).toEqual(["rev"]);
      expect(line.cost?.usd).toBe(2.5);
      expect(
        m.steps.flatMap((s) => s.runs).filter((r) => r.id === "rev"),
      ).toHaveLength(1);
      expect(sum(m)).toBeCloseTo(m.total!.usd, 10);
    });

    it("goes by its start when it overlaps no review", () => {
      const m = build(course(), [reviewer(T("13:11"))]);
      expect(at(m, "units").runs.map((r) => r.id)).toContain("rev");
      expect(at(m, "code_review").runs).toEqual([]);
    });

    it("stands there while it still runs", () => {
      const c = steps([
        span("units", 1, T("13:10")),
        span("code_review", 2, T("13:22")),
      ]);
      const live = [
        { toolId: "rev", agentType: "code-reviewer", startedAt: review },
      ];
      const m = build(c, [], { live });
      expect(at(m, "code_review").runs).toMatchObject([
        { id: "rev", state: "running" },
      ]);
      expect(at(m, "units").runs).toEqual([]);
    });
  });
});

describe("runModel the running turn", () => {
  const own = (at: string, costUsd?: number): UsageOwnCall => ({
    at,
    model: "orch-model",
    ...(costUsd !== undefined && { costUsd }),
  });
  // Spec 13:00, units 13:10-13:20, a review since 13:22.
  const course: Course = {
    steps: [
      step("spec", "done", { at: T("13:00") }),
      step("units", "done", { model: "impl-model" }),
      step("code_review", "running", { model: "review-model" }),
      step("gate", "pending"),
    ],
    spans: [
      span("units", 1, T("13:10"), T("13:20")),
      span("code_review", 2, T("13:22")),
    ],
    units: [unit({ id: "impl", step: "units", at: T("13:10"), ms: 600_000 })],
  };
  const calls = [
    own(T("13:02"), 0.5),
    own(T("13:12"), 0.25),
    // Between two steps: it began the review.
    own(T("13:21"), 0.75),
    own(T("13:23"), 0.1),
  ];
  const build = (
    usage: SessionUsage,
    live: LiveAgent[] = [],
    started: SessionSummary[] = [],
    c = course,
  ) =>
    runModel(
      ses({ id: "orch", role: "orchestrator", status: "working", course: c }),
      started,
      usage,
      new Map(live.map((a) => [a.toolId, a])),
      NOW,
    );
  const costs = (m: RunModel) =>
    m.steps.flatMap((s) => (s.cost ? [[s.key, s.cost.usd]] : []));
  const at = (m: RunModel, key: string) => m.steps.find((s) => s.key === key)!;

  const running = usageOf({
    totals: totals({ turns: 0 }),
    open: {
      own: [...calls, own(T("13:24"))],
      subagents: [{ toolId: "impl", costUsd: 3 }, { toolId: "unpriced" }],
      models: [
        { provider: "claude", model: "orch-model", costUsd: 2 },
        { provider: "claude", model: "impl-model", costUsd: 3 },
      ],
      costUsd: 5,
    },
  });
  const ended = usageOf({
    totals: totals({ costUsd: 5 }),
    models: [umodel("impl-model", 3), umodel("orch-model", 2)],
    turns: [
      turn({
        seq: 1,
        startedAt: T("13:00"),
        endedAt: T("13:26"),
        costUsd: 5,
        own: calls,
        subagents: [
          subagent({ toolId: "impl", startedAt: T("13:10"), costUsd: 3 }),
        ],
      }),
    ],
  });

  it("splits it as the ended turn's, as an estimate until then", () => {
    const m = build(running);
    const after = build(ended);
    expect(costs(m)).toEqual([["units", 3]]);
    expect(m.orchestrating.cost?.usd).toBe(2);
    expect(costs(after)).toEqual(costs(m));
    expect(after.orchestrating.cost?.usd).toBe(2);
    for (const x of [m, after]) expect(sumOf(x)).toBe(x.total?.usd);

    const all = (x: RunModel) => [
      ...x.steps.flatMap((s) => (s.cost ? [s.cost] : [])),
      ...x.byModel.map((r) => r.cost),
      x.orchestrating.cost,
      x.total,
    ];
    expect(all(m)).toHaveLength(5);
    for (const cost of all(m)) expect(cost).toHaveProperty("estimate", true);
    for (const cost of all(after)) expect(cost).not.toHaveProperty("estimate");
  });

  it("adds up to the popover's total, an ended turn beside it", () => {
    const usage = {
      ...ended,
      open: {
        own: [own(T("13:27"), 0.2)],
        subagents: [{ toolId: "nowhere", costUsd: 0.3 }],
        models: [],
        costUsd: 0.6,
      },
    };
    const m = build(usage);
    expect(m.total?.usd).toBeCloseTo(5.6, 10);
    expect(m.total?.usd).toBe(money(usage).total);
    expect(sumOf(m)).toBeCloseTo(5.6, 10);
    // No part of it is of the running turn.
    expect(at(m, "units").cost).toEqual({ usd: 3, atLeast: false });
    expect(at(m, "code_review").cost).toBeUndefined();
    expect(m.orchestrating.cost?.usd).toBeCloseTo(2.6, 10);
    expect(m.orchestrating.cost?.estimate).toBe(true);
  });

  it("shows a running subagent's share beside its tokens", () => {
    const c: Course = {
      ...course,
      steps: course.steps.map((s) =>
        s.id === "units" ? { ...s, state: "running" } : s,
      ),
      units: [
        unit({ id: "impl", step: "units", state: "running", at: T("13:10") }),
      ],
    };
    const usage = usageOf({
      open: {
        own: [],
        subagents: [
          { toolId: "impl", costUsd: 0.4 },
          { toolId: "rev", costUsd: 0.6 },
        ],
        models: [],
        costUsd: 1,
      },
    });
    const m = build(
      usage,
      [
        { toolId: "impl", tokens: 100 },
        { toolId: "rev", startedAt: T("13:23"), tokens: 200 },
      ],
      [],
      c,
    );
    const estimate = (usd: number) => ({ usd, atLeast: false, estimate: true });
    expect(at(m, "units").runs).toMatchObject([
      { id: "impl", state: "running", tokens: 100, cost: estimate(0.4) },
    ]);
    expect(at(m, "code_review").runs).toMatchObject([
      { id: "rev", state: "running", tokens: 200, cost: estimate(0.6) },
    ]);
    expect(m.orchestrating.cost).toEqual(estimate(0));
  });

  it("keeps an ended subagent's share at its step until the ledger has it", () => {
    // It starts before its review's span, which its Skill call begins.
    const rev: EndedAgent = {
      toolId: "rev",
      agentType: "code-reviewer",
      startedAt: T("13:21"),
      state: "done",
      ms: 180_000,
    };
    const agents = new Map<string, EndedAgent>([
      ["rev", rev],
      // An earlier turn's, no work of the running one.
      ["old", { ...rev, toolId: "old" }],
    ]);
    const show = (usage: SessionUsage) =>
      runModel(
        ses({ id: "orch", role: "orchestrator", status: "working", course }),
        [],
        usage,
        new Map(),
        NOW,
        agents,
      );
    const estimate = (usd: number) => ({ usd, atLeast: false, estimate: true });

    const m = show(
      usageOf({
        totals: totals({ turns: 0 }),
        open: {
          own: [],
          subagents: [
            { toolId: "impl", costUsd: 3 },
            { toolId: "rev", costUsd: 0.6 },
          ],
          models: [],
          costUsd: 4,
        },
      }),
    );
    expect(at(m, "code_review").runs).toEqual([
      {
        kind: "unit",
        id: "rev",
        title: "code-reviewer",
        model: "review-model",
        state: "done",
        at: T("13:21"),
        ms: 180_000,
        cost: estimate(0.6),
      },
    ]);
    // A unit that ended too.
    expect(at(m, "units").runs).toMatchObject([
      { id: "impl", state: "done", cost: estimate(3) },
    ]);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(0.4, 10);

    const after = show(
      usageOf({
        totals: totals({ costUsd: 4 }),
        turns: [
          turn({
            seq: 1,
            costUsd: 4,
            subagents: [
              subagent({
                toolId: "rev",
                agentType: "code-reviewer",
                startedAt: T("13:21"),
                durationMs: 180_000,
                costUsd: 0.7,
              }),
            ],
          }),
        ],
      }),
    );
    expect(at(after, "code_review").runs).toMatchObject([
      { id: "rev", state: "done", cost: { usd: 0.7, atLeast: false } },
    ]);
  });

  it("knows what a started session spent before its first turn ended", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 1 }),
      started: [
        startedUsage("u1", {
          totals: totals({ turns: 0 }),
          open: { own: [], subagents: [], models: [], costUsd: 0.4 },
        }),
      ],
    });
    const u1 = ses({
      id: "u1",
      parentId: "orch",
      status: "working",
      createdAt: T("13:12"),
    });
    const m = build(usage, [], [u1]);
    expect(at(m, "units").runs.find((r) => r.id === "u1")?.cost).toEqual({
      usd: 0.4,
      atLeast: false,
      estimate: true,
    });
    expect(m.total).toEqual({ usd: 1.4, atLeast: false, estimate: true });
    expect(sumOf(m)).toBeCloseTo(1.4, 10);
  });

  it("splits it over the roles, a call of an unknown kind under other", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 1 }),
      open: {
        own: [],
        subagents: [
          { toolId: "a", costUsd: 0.5 },
          { toolId: "b", costUsd: 0.25 },
        ],
        models: [],
        costUsd: 1,
      },
    });
    const roles = [
      { name: "orchestrator", model: "orch-model" },
      { name: "implementer", model: "impl-model" },
    ];
    const estimate = (usd: number) => ({ usd, atLeast: false, estimate: true });
    const kinds = new Map([["a", { agentType: "implementer" }]]);
    expect(roleCosts(usage, roles, kinds)).toEqual({
      roles: [estimate(1.25), estimate(0.5)],
      other: estimate(0.25),
    });
  });

  describe("with a background call", () => {
    // The unit "impl", and a review placed by its start.
    const calls: LiveAgent[] = [
      {
        toolId: "impl",
        agentType: "implementer",
        startedAt: T("13:10"),
        background: true,
      },
      {
        toolId: "rev",
        agentType: "code-reviewer",
        startedAt: T("13:23"),
        background: true,
      },
    ];
    const during = usageOf({
      totals: totals({ turns: 0 }),
      open: {
        own: [],
        subagents: [
          { toolId: "impl", costUsd: 3 },
          { toolId: "rev", costUsd: 1 },
        ],
        models: [],
        costUsd: 4,
      },
    });
    const after = usageOf({
      totals: totals({ costUsd: 4 }),
      turns: [
        turn({
          seq: 1,
          costUsd: 4,
          own: [],
          subagents: calls.map((a) =>
            subagent({
              toolId: a.toolId,
              agentType: a.agentType,
              startedAt: a.startedAt,
              background: true,
            }),
          ),
        }),
      ],
    });
    const show = (
      usage: SessionUsage,
      live: LiveAgent[],
      ended: EndedAgent[] = [],
    ) =>
      runModel(
        ses({ id: "orch", role: "orchestrator", status: "working", course }),
        [],
        usage,
        new Map(live.map((a) => [a.toolId, a])),
        NOW,
        new Map(ended.map((a) => [a.toolId, a])),
      );
    const over = calls.map((a): EndedAgent => ({ ...a, state: "done" }));

    it.each([
      ["while it runs", show(during, calls), true],
      ["once it ended", show(during, [], over), true],
      ["after the turn", show(after, [], over), false],
      [
        "in the turn after its own",
        show({ ...after, open: during.open }, []),
        true,
      ],
    ])("leaves its share in the orchestrating %s", (_, m, estimate) => {
      expect(costs(m)).toEqual([]);
      expect(m.orchestrating.cost?.usd).toBe(m.total?.usd);
      expect(m.orchestrating.cost?.estimate ?? false).toBe(estimate);
    });

    it("leaves it with the orchestrator's role, before and after the end", () => {
      const roles = [
        { name: "orchestrator", model: "orch-model" },
        { name: "implementer", model: "impl-model" },
      ];
      const kinds = new Map(calls.map((a) => [a.toolId, a]));
      const bound = { usd: 4, atLeast: false, atMost: true };
      expect(roleCosts(during, roles, kinds)).toEqual({
        roles: [{ ...bound, estimate: true }, undefined],
      });
      expect(roleCosts(after, roles, kinds)).toEqual({
        roles: [bound, undefined],
      });
    });
  });
});

describe("runModel the owner's decisions", () => {
  const rows = (course: Course) =>
    runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      new Map(),
      NOW,
    ).steps;
  const keys = (course: Course) => rows(course).map((l) => l.key);
  const ship = (
    merge: CourseStep["state"],
    release: CourseStep["state"] = merge,
    more: Partial<Course> = {},
  ): Course => ({
    steps: [
      step("gate", "done"),
      step("merge", merge, merge === "done" ? { at: T("13:10") } : {}),
      step("release", release, release === "done" ? { at: T("13:20") } : {}),
    ],
    ...more,
  });
  const go = (at: string, more: Partial<CourseOwnerDecision> = {}) => ({
    kind: "go" as const,
    at,
    through: "release" as const,
    ...more,
  });

  it("keeps a go before the merge it carried, once all is done too", () => {
    const decisions = [go(T("13:05"))];
    const at = ["gate", "decision:go:0", "merge", "release"];
    const inForce = { decisions, go: { through: "release" as const } };
    expect(keys(ship("pending", "pending", inForce))).toEqual(at);
    const done = rows(ship("done", "done", { decisions }));
    expect(done.map((l) => l.key)).toEqual(at);
    expect(done[1]).toMatchObject({
      at: T("13:05"),
      decision: { kind: "go", given: true, through: "release" },
    });
    expect(done[1].model).toBeUndefined();
    expect(done[1].cost).toBeUndefined();
  });

  it("puts a second go before the step still to come then", () => {
    const decisions = [
      go(T("13:05"), { through: "merge" }),
      go(T("13:15"), { through: "release" }),
    ];
    expect(keys(ship("done", "done", { decisions }))).toEqual([
      "gate",
      "decision:go:0",
      "merge",
      "decision:go:1",
      "release",
    ]);
  });

  it("puts a go for one repository before that one's merge", () => {
    const steps = ["o/a", "o/b"].map((repo) =>
      step("merge", "pending", { repo }),
    );
    const course: Course = {
      steps,
      decisions: [go(T("13:05"), { repo: "o/b" })],
      go: { through: "release", repo: "o/b" },
    };
    expect(keys(course)).toEqual([
      // The other one still wants its own.
      "decision:go:1",
      "merge@o/a",
      "decision:go:0",
      "merge@o/b",
    ]);
  });

  it("puts a merge let through before it, with what it lacked", () => {
    const missing: CourseStepId[] = ["code_review", "gate"];
    const course = ship("done", "pending", {
      decisions: [{ kind: "override", at: T("13:09"), missing }],
    });
    const lines = rows(course);
    // The release still wants its go.
    expect(lines.map((l) => l.key)).toEqual([
      "gate",
      "decision:override:0",
      "merge",
      "decision:go:0",
      "release",
    ]);
    expect(lines[1]).toMatchObject({
      at: T("13:09"),
      decision: { kind: "override", missing },
    });
    expect(waitRow(lines, "release", "failed")).toBe("decision:go:0");
  });

  it("wants no go for a merge let through, still for another repository's", () => {
    const override = { kind: "override" as const, at: T("13:09") };
    const decisions = [override];
    const lines = rows(ship("overridden", "pending", { decisions }));
    expect(lines.map((l) => l.key)).toEqual([
      "gate",
      "decision:override:0",
      "merge",
      "decision:go:0",
      "release",
    ]);
    expect(waitRow(lines, "merge", "pull")).toBe("merge");
    // HEAD moved: what was let through is no more.
    expect(keys(ship("refused", "pending", { decisions }))).toEqual([
      "gate",
      "decision:override:0",
      "decision:go:0",
      "merge",
      "release",
    ]);
    expect(
      keys({
        steps: [
          step("merge", "overridden", { repo: "o/a" }),
          step("merge", "pending", { repo: "o/b" }),
        ],
        decisions: [{ ...override, repo: "o/a" }],
      }),
    ).toEqual([
      "decision:override:0",
      "merge@o/a",
      "decision:go:0",
      "merge@o/b",
    ]);
  });

  it("wants a go before a merge to come, waited on once the run waits there", () => {
    const lines = rows(ship("pending"));
    expect(lines.map((l) => l.key)).toEqual([
      "gate",
      "decision:go:0",
      "merge",
      "release",
    ]);
    expect(lines[1].decision?.given).toBe(false);
    expect(lines[1].at).toBeUndefined();
    expect(waitRow(lines, "merge", "pull")).toBe("decision:go:0");
    expect(waitRow(lines, "merge", "asked")).toBe("decision:go:0");
    // It waits for something else there.
    expect(waitRow(lines, "gate", "child")).toBe("gate");
    // A reply that asks where no decision is due: no row waits.
    expect(waitRow(lines, "gate", "asked")).toBeUndefined();
    for (const why of ["approval", "question", "child", "plan"] as const)
      expect(waitRow(lines, "merge", why)).toBe("merge");
    expect(waitRow(lines, undefined, "pull")).toBeUndefined();
    // Refused, it is not the go that is missing.
    const refused = rows(ship("refused", "pending"));
    expect(waitRow(refused, "merge", "refused")).toBe("merge");
    expect(waitRow(refused, "merge", "pull")).toBe("merge");
  });

  it("puts the go still to give after the release that failed", () => {
    const decisions = [go(T("13:05"))];
    const lines = rows(ship("done", "failed", { decisions }));
    expect(lines.map((l) => l.key)).toEqual([
      "gate",
      "decision:go:0",
      "merge",
      "release",
      "decision:go:1",
    ]);
    expect(waitRow(lines, "release", "failed")).toBe("decision:go:1");
  });

  it("wants a new go once the last one ended without the merge", () => {
    const decisions = [go(T("13:05"))];
    const lines = rows(ship("pending", "pending", { decisions }));
    expect(lines.map((l) => l.key)).toEqual([
      "gate",
      "decision:go:0",
      "decision:go:1",
      "merge",
      "release",
    ]);
    expect(lines.map((l) => l.decision?.given)).toEqual([
      undefined,
      true,
      false,
      undefined,
      undefined,
    ]);
    expect(waitRow(lines, "merge", "pull")).toBe("decision:go:1");
  });

  it("wants the next go where the one in force stops", () => {
    const through = "merge" as const;
    const given = { decisions: [go(T("13:05"), { through })], go: { through } };
    const at = ["gate", "decision:go:0", "merge", "decision:go:1", "release"];
    expect(keys(ship("pending", "pending", given))).toEqual(at);
    expect(keys(ship("running", "pending", given))).toEqual(at);
  });

  it("wants none for a release its CI cuts", () => {
    const course = ship("done", "pending");
    course.steps[2].selfRelease = true;
    expect(keys(course)).toEqual(["gate", "merge", "release"]);
    expect(keys(ship("done", "ci"))).toEqual(["gate", "merge", "release"]);
  });

  it("says nothing of a merge done without a word", () => {
    expect(keys(ship("done"))).toEqual(["gate", "merge", "release"]);
  });

  it("puts the word on a mock in its review's place and the plan's after it", () => {
    const course = (
      look: CourseStep["state"],
      plan: CourseStep["state"],
    ): Course => ({
      steps: [
        step("mock", "done", { at: T("13:00") }),
        step("mock_review", look, { at: T("13:05") }),
        step("plan", plan, { at: T("13:10"), version: 2 }),
      ],
      spans: [span("mock_review", 1, T("13:01"))],
    });
    const given = rows(course("done", "done"));
    expect(given.map((l) => l.key)).toEqual([
      "mock",
      "decision:mock:mock_review",
      "plan",
      "decision:plan:plan",
    ]);
    expect(given[1]).toMatchObject({
      at: T("13:05"),
      decision: { given: true },
    });
    expect(given[3]).toMatchObject({
      at: T("13:10"),
      decision: { given: true, version: 2 },
    });

    const open = rows(course("running", "running"));
    expect(open.map((l) => l.decision?.given)).toEqual([
      undefined,
      false,
      undefined,
      false,
    ]);
    const look = "decision:mock:mock_review";
    expect(waitRow(open, "mock_review", "asked")).toBe(look);
    expect(waitRow(open, "mock_review", "question")).toBe(look);
    expect(waitRow(open, "plan", "plan")).toBe("decision:plan:plan");
    // A question while it is planned.
    expect(waitRow(open, "plan", "question")).toBe("plan");
    // None was proposed: nothing to approve.
    const planless = rows(course("done", "pending"));
    expect(waitRow(planless, "plan", "plan")).toBe("plan");
    // A round without a plan.
    expect(keys({ steps: [step("plan", "none")] })).toEqual(["plan"]);
  });

  it("books no work at a mock's review: its row shows none", () => {
    const m = runModel(
      ses({
        id: "orch",
        role: "orchestrator",
        course: {
          steps: [
            step("mock", "done"),
            step("mock_review", "running"),
            step("plan", "pending"),
          ],
          spans: [span("mock_review", 1, T("13:01"))],
        },
      }),
      [],
      usageOf({
        totals: totals({ costUsd: 1 }),
        turns: [
          turn({
            seq: 1,
            costUsd: 1,
            own: [{ at: T("13:35"), model: "orch-model", costUsd: 1 }],
          }),
        ],
      }),
      new Map(),
      NOW,
    );
    expect(m.steps.every((l) => l.cost === undefined)).toBe(true);
    expect(m.orchestrating.cost?.usd).toBe(1);
  });
});

describe("liveAgents", () => {
  const toolRow = (
    over: Partial<ToolRow> & Pick<ToolRow, "toolId" | "kind">,
  ): ToolRow => ({
    type: "tool",
    key: over.toolId,
    name: "Agent",
    nested: false,
    ...over,
  });
  const fold = (rows: ToolRow[]): FoldItem => ({
    type: "fold",
    key: `${rows[0]?.toolId ?? "empty"}:fold`,
    running: true,
    latest: true,
    rows,
  });

  it("collects live subagent agents whose task has not ended", () => {
    const items: TimelineItem[] = [
      fold([
        toolRow({
          toolId: "t1",
          kind: "subagent",
          agentType: "implementer",
          startedAt: T("13:00"),
          task: {
            taskId: "a1",
            background: true,
            ambient: false,
            usage: { tokens: 500 },
          },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t2",
          kind: "subagent",
          task: {
            taskId: "a2",
            background: true,
            ambient: false,
            status: "completed",
            usage: { tokens: 300 },
          },
          finished: { status: "ok" },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t3",
          kind: "bash",
          task: {
            taskId: "a3",
            background: true,
            ambient: false,
            usage: { tokens: 200 },
          },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t4",
          kind: "subagent",
          task: {
            taskId: "a4",
            background: true,
            ambient: false,
            usage: { tokens: 0 },
          },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t5",
          kind: "subagent",
          task: { taskId: "a5", background: true, ambient: false },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t6",
          kind: "subagent",
          task: {
            taskId: "a6",
            background: true,
            ambient: false,
            usage: { tokens: 250 },
          },
          finished: { status: "ok" },
        }),
      ]),
      fold([
        toolRow({
          toolId: "t7",
          kind: "subagent",
          agentType: "plan-review",
          startedAt: T("13:01"),
        }),
      ]),
      fold([
        toolRow({
          toolId: "t8",
          kind: "subagent",
          finished: { status: "ok" },
        }),
      ]),
    ];
    expect(liveAgents({ items })).toEqual(
      new Map<string, LiveAgent>([
        [
          "t1",
          {
            toolId: "t1",
            agentType: "implementer",
            startedAt: T("13:00"),
            tokens: 500,
          },
        ],
        ["t4", { toolId: "t4", tokens: 0 }],
        ["t5", { toolId: "t5" }],
        ["t6", { toolId: "t6", tokens: 250 }],
        [
          "t7",
          {
            toolId: "t7",
            agentType: "plan-review",
            startedAt: T("13:01"),
          },
        ],
      ]),
    );
  });
});

describe("endedAgents", () => {
  it("collects the top-level subagent calls that ended, a background one by its task", () => {
    const row = (toolId: string, more: Partial<ToolRow> = {}): ToolRow => ({
      type: "tool",
      key: toolId,
      toolId,
      name: "Agent",
      kind: "subagent",
      nested: false,
      agentType: "code-reviewer",
      startedAt: T("13:00"),
      finished: { status: "ok", durationMs: 2000 },
      ...more,
    });
    const task = { taskId: "a", background: true, ambient: false };
    const items: TimelineItem[] = [
      {
        type: "fold",
        key: "fold",
        running: true,
        latest: true,
        rows: [
          row("fg"),
          row("failed", { finished: { status: "error" } }),
          row("bg", {
            task: {
              ...task,
              status: "completed",
              usage: { durationMs: 90_000 },
            },
          }),
          row("bg-runs", { task }),
          row("launched", { background: true }),
          row("runs", { finished: undefined }),
          row("nested", { nested: true }),
          row("bash", { kind: "bash" }),
        ],
      },
    ];
    const agent = { agentType: "code-reviewer", startedAt: T("13:00") };
    expect([...endedAgents({ items }).values()]).toEqual([
      { ...agent, toolId: "fg", state: "done", ms: 2000 },
      { ...agent, toolId: "failed", state: "failed" },
      { ...agent, toolId: "bg", state: "done", ms: 90_000 },
      { ...agent, toolId: "launched", state: "done", background: true },
    ]);
  });
});

describe("runModel live placed subagents", () => {
  const course: Course = {
    steps: [
      step("plan_check", "running", { model: "gpt-codex" }),
      step("gate", "pending"),
    ],
    spans: [span("plan_check", 1, T("13:19"))],
  };

  it("shows a running subagent in the plan-check span with its tokens", () => {
    const live = new Map<string, LiveAgent>([
      [
        "sa-run",
        {
          toolId: "sa-run",
          agentType: "plan-review",
          startedAt: T("13:25"),
          tokens: 500,
        },
      ],
    ]);
    const usage = usageOf({
      totals: totals({ costUsd: 5 }),
      turns: [turn({ seq: 1, costUsd: 5 })],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      usage,
      live,
      NOW,
    );
    const check = m.steps[0];
    const row = check.runs.find((r) => r.id === "sa-run");
    expect(row).toMatchObject({
      kind: "unit",
      id: "sa-run",
      title: "plan-review",
      model: "gpt-codex",
      state: "running",
      at: T("13:25"),
      tokens: 500,
    });
    expect(row?.cost).toBeUndefined();
    expect(row?.ms).toBeUndefined();
    expect(check.cost).toBeUndefined();
    expect(m.total?.usd).toBe(5);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(5, 10);
    const stepCost = m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0);
    expect(stepCost + m.orchestrating.cost!.usd).toBeCloseTo(m.total!.usd, 10);
  });

  it("shows a running subagent without reported tokens as a row without tokens", () => {
    const live = new Map<string, LiveAgent>([
      [
        "sa-no-tokens",
        {
          toolId: "sa-no-tokens",
          agentType: "plan-review",
          startedAt: T("13:26"),
        },
      ],
    ]);
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      live,
      NOW,
    );
    const row = m.steps[0].runs.find((r) => r.id === "sa-no-tokens");
    expect(row).toMatchObject({
      kind: "unit",
      state: "running",
      at: T("13:26"),
    });
    expect(row?.tokens).toBeUndefined();
    expect(row?.cost).toBeUndefined();
  });

  it("replaces a live agent with its finished row and keeps the cost identity", () => {
    const live = new Map<string, LiveAgent>([
      [
        "sa-done",
        {
          toolId: "sa-done",
          agentType: "plan-review",
          startedAt: T("13:25"),
          tokens: 999,
        },
      ],
    ]);
    const usage = usageOf({
      totals: totals({ costUsd: 5 }),
      turns: [
        turn({
          seq: 1,
          costUsd: 5,
          subagents: [
            subagent({
              toolId: "sa-done",
              agentType: "plan-review",
              startedAt: T("13:25"),
              durationMs: 2000,
              costUsd: 0.4,
            }),
          ],
        }),
      ],
    });
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      usage,
      live,
      NOW,
    );
    const rows = m.steps[0].runs.filter((r) => r.id === "sa-done");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({
      kind: "unit",
      title: "plan-review",
      state: "done",
      ms: 2000,
      cost: { usd: 0.4, atLeast: false },
    });
    expect(rows[0].tokens).toBeUndefined();
    expect(m.steps[0].cost?.usd).toBeCloseTo(0.4, 10);
    expect(m.total?.usd).toBe(5);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(4.6, 10);
    const stepCost = m.steps.reduce((n, s) => n + (s.cost?.usd ?? 0), 0);
    expect(stepCost + m.orchestrating.cost!.usd).toBeCloseTo(m.total!.usd, 10);
  });

  it("places no row without a matching span or start", () => {
    const live = new Map<string, LiveAgent>([
      [
        "sa-before",
        {
          toolId: "sa-before",
          agentType: "plan-review",
          startedAt: T("13:00"),
        },
      ],
      ["sa-no-start", { toolId: "sa-no-start", agentType: "plan-review" }],
    ]);
    const m = runModel(
      ses({ id: "orch", role: "orchestrator", course }),
      [],
      undefined,
      live,
      NOW,
    );
    expect(m.steps.flatMap((s) => s.runs.map((r) => r.id))).not.toContain(
      "sa-before",
    );
    expect(m.steps.flatMap((s) => s.runs.map((r) => r.id))).not.toContain(
      "sa-no-start",
    );
  });
});

describe("runModel breakdown", () => {
  const spec = step("spec", "done", { at: T("13:00") });
  const build = (
    course: Course,
    live: LiveAgent[] = [],
    usage?: SessionUsage,
    status: SessionSummary["status"] = "working",
  ) =>
    runModel(
      ses({ id: "orch", role: "orchestrator", status, course }),
      [],
      usage,
      new Map(live.map((a) => [a.toolId, a])),
      NOW,
    );

  it("counts no time while it waits on the owner", () => {
    const course = { steps: [spec, step("units", "pending")] };
    const line = build(course, [], undefined, "question").steps[1];
    expect(line).toMatchObject({
      key: "breakdown",
      step: { state: "pending" },
    });
    expect(line.ms).toBeUndefined();
  });

  it("goes on over a push before the first unit", () => {
    const gate = step("gate", "done", { at: T("13:03") });
    const push = span("gate", 4, T("13:02"), T("13:03"));
    const open = build({
      steps: [spec, step("units", "pending"), gate],
      spans: [push],
    });
    expect(open.steps[1]).toMatchObject({
      key: "breakdown",
      ms: 60 * 60_000,
      step: { state: "pending" },
    });

    const begun = build({
      steps: [spec, step("units", "running", { at: T("13:10") }), gate],
      spans: [push, span("units", 9, T("13:10"))],
    });
    expect(begun.steps[1]).toMatchObject({ ms: 10 * 60_000 });
  });

  it("keeps its end once the host dropped the first unit's span", () => {
    const m = build({
      steps: [spec, step("units", "running", { at: T("13:40") })],
      spans: [span("units", 90, T("13:40"))],
      units: [{ id: "u1", step: "units", state: "done", at: T("13:04") }],
    });
    expect(m.steps[1]).toMatchObject({ key: "breakdown", ms: 4 * 60_000 });
  });

  it("stands open between the spec and the units, with the agents that read for it", () => {
    const m = build(
      { steps: [spec, step("units", "pending"), step("gate", "pending")] },
      [{ toolId: "x", agentType: "Explore", startedAt: T("13:01") }],
    );
    expect(m.steps.map((s) => s.key)).toEqual([
      "spec",
      "breakdown",
      "units",
      "gate",
    ]);
    expect(m.steps[1]).toMatchObject({
      at: T("13:00"),
      ms: 60 * 60_000,
      step: { state: "pending" },
      runs: [{ id: "x", title: "Explore", state: "running" }],
    });
  });

  it("ends where the first step begins and keeps its cost", () => {
    const usage = usageOf({
      totals: totals({ costUsd: 5 }),
      turns: [
        turn({
          seq: 1,
          costUsd: 5,
          subagents: [
            subagent({ toolId: "x", startedAt: T("13:01"), costUsd: 0.4 }),
          ],
        }),
      ],
    });
    const m = build(
      {
        steps: [spec, step("units", "running", { at: T("13:04") })],
        spans: [span("units", 5, T("13:04"))],
      },
      [],
      usage,
    );
    expect(m.steps[1]).toMatchObject({
      key: "breakdown",
      ms: 4 * 60_000,
      step: { state: "done" },
      runs: [{ id: "x" }],
      cost: { usd: 0.4 },
    });
    expect(m.steps[2].runs).toEqual([]);
    expect(m.orchestrating.cost?.usd).toBeCloseTo(4.6, 10);
  });

  it("is absent without a spec, in a later cycle and for a spec revised under way", () => {
    const units = step("units", "running", { at: T("13:04") });
    const keys = (course: Course) => build(course).steps.map((s) => s.key);
    expect(keys({ steps: [units] })).toEqual(["units"]);
    expect(keys({ steps: [{ ...spec, at: T("13:30") }, units] })).toEqual([
      "spec",
      "units",
    ]);
    expect(
      keys({
        steps: [spec, step("units", "pending")],
        earlier: [{ seq: 9 }],
      }),
    ).toEqual(["spec", "units"]);
  });
});

describe("latest", () => {
  const userItem = (
    over: Partial<UserItem> & Pick<UserItem, "text">,
  ): UserItem => ({
    type: "user",
    key: over.text,
    ts: T("13:00"),
    origin: "user",
    ...over,
  });
  const textItem = (text: string, ts?: string): TextItem => ({
    type: "text",
    key: text,
    text,
    live: ts === undefined,
    ...(ts !== undefined && { ts }),
  });

  it("takes the last owner message and the last assistant text", () => {
    const items: TimelineItem[] = [
      userItem({ text: "first", ts: T("13:00") }),
      textItem("answer 1", T("13:01")),
      userItem({
        text: "from child",
        origin: "child_report",
        fromSession: "c1",
        ts: T("13:02"),
      }),
      userItem({
        text: "from parent",
        origin: "parent_session",
        fromSession: "p1",
        ts: T("13:03"),
      }),
      userItem({ text: "" }),
      userItem({ text: "keep the composer on the page", ts: T("13:58") }),
      textItem("Noted: the composer stays docked.", T("13:59")),
    ];
    expect(latest(items)).toEqual({
      you: { text: "keep the composer on the page", ts: T("13:58") },
      said: { text: "Noted: the composer stays docked.", ts: T("13:59") },
    });

    // A live assistant text has no time yet.
    expect(latest([...items, textItem("still writing")])).toEqual({
      you: { text: "keep the composer on the page", ts: T("13:58") },
      said: { text: "still writing" },
    });
    expect(latest([])).toEqual({});
  });

  it("drops an answer that came before the newest owner message", () => {
    expect(
      latest([
        userItem({ text: "first", ts: T("13:00") }),
        textItem("answer to first", T("13:01")),
        userItem({ text: "second", ts: T("13:58") }),
      ]),
    ).toEqual({ you: { text: "second", ts: T("13:58") } });
  });

  describe("the wrap-up", () => {
    const notes =
      "**Release notes**\n- faster\n\n**Decisions**\nnone\n\n**Open**\nnone";
    const at = (seq: number, item: TimelineItem): TimelineItem => ({
      ...item,
      seq,
      ...(item.type === "text" && !item.live && { endsTurn: true }),
    });
    const asked = [
      at(1, userItem({ text: "merge", ts: T("13:00") })),
      at(2, textItem(`Deployed.\n\n${notes}`, T("13:10"))),
      at(3, userItem({ text: "important?", ts: T("13:20") })),
    ];
    const kept = { text: notes, ts: T("13:10") };

    it("stays through later questions and their answers", () => {
      expect(latest(asked).wrapUp).toEqual(kept);
      expect(latest(asked).said).toBeUndefined();
      const more = [
        ...asked,
        at(4, textItem("No.", T("13:21"))),
        at(5, userItem({ text: "sure?", ts: T("13:30") })),
        at(5, textItem("The release notes st")),
      ];
      expect(latest(more).wrapUp).toEqual(kept);
      expect(latest(more).said).toEqual({ text: "The release notes st" });
    });

    it("is not shown twice, and gives way to a newer one", () => {
      expect(latest(asked.slice(0, 2)).wrapUp).toBeUndefined();
      const newer = [
        ...asked,
        at(4, textItem("## Release notes (0.1.2)\n- new", T("13:40"))),
      ];
      expect(latest(newer).wrapUp).toBeUndefined();
      expect(
        latest([...newer, at(5, userItem({ text: "ok", ts: T("13:50") }))])
          .wrapUp,
      ).toEqual({ text: "## Release notes (0.1.2)\n- new", ts: T("13:40") });
    });

    it("is no draft written on the way", () => {
      const draft = textItem("**Release notes**\n- draft", T("13:30"));
      const failed = [
        ...asked,
        { ...draft, seq: 4 },
        at(5, textItem("The deploy failed.", T("13:31"))),
      ];
      expect(latest(failed).wrapUp).toEqual(kept);
    });

    it("goes once new work begins, not with a plan proposed", () => {
      const span = (step: CourseSpan["step"], seq: number): CourseSpan => ({
        step,
        seq,
        at: T("13:30"),
      });
      const since = (c: Partial<Course>) =>
        latest(asked, workSeq({ steps: [], ...c })).wrapUp;
      expect(latest(asked, workSeq(undefined)).wrapUp).toEqual(kept);
      const earlier = [{ seq: 4, spans: [span("units", 1)] }];
      expect(since({ earlier, spans: [span("plan", 4)] })).toEqual(kept);
      expect(since({ spans: [span("deploy", 4)] })).toEqual(kept);
      // Without a merge before it, the last cycle is not among the earlier.
      expect(since({ spans: [span("units", 4)] })).toBeUndefined();
      // Of the cycle before the last: the last one wrote none.
      expect(
        since({
          earlier: [{ seq: 6, spans: [span("units", 4)] }],
          spans: [span("plan", 6)],
        }),
      ).toBeUndefined();
    });

    it.each([
      "**Release notes**",
      "**Release notes:**",
      "**Release notes**:",
      "**Release Notes** (0.1.351, läuft auf `flow/flow`)",
      "**Release notes (0.1.351)**",
      "**Release notes 0.1.351**",
      "### Release notes",
      "## **Release notes**",
      "**Release-Notes**",
      "**Release notes:** none",
      "**Release notes** · 0.1.351",
      "**Release notes – 0.1.351**",
      "1. **Release notes**",
    ])("begins at the title %s", (title) => {
      expect(releaseNotes(`Done.\n\n${title}\n- one`)).toBe(`${title}\n- one`);
    });

    it.each([
      "The release notes are above.",
      "**Release notes** are above.",
      "**Release notes are missing**",
      "Release notes",
      "```md\n## Release notes\n```",
      "````md\n```\n## Release notes\n```\n````",
    ])("does not begin at %j", (text) => {
      expect(releaseNotes(text)).toBeUndefined();
    });

    it.each([
      "```sh\nls\n```",
      "```ls```",
      "- ```sh\n  make deploy\n  ```",
      "~~~\nls\n~~~",
    ])("begins after the closed code %j", (code) => {
      expect(releaseNotes(`${code}\n\n**Release notes**\n- one`)).toBe(
        "**Release notes**\n- one",
      );
    });
  });
});
