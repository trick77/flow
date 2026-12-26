import { render, screen, within } from "@testing-library/react";

import "../i18n";
import type {
  AgentCatalog,
  Course,
  CourseStep,
  CourseStepId,
  SessionSummary,
  SessionUsage,
} from "../api/types.gen";
import { timeOf } from "../course/model";
import { SEP } from "../i18n/middot";
import { runModel, type RunModel } from "./model";
import { planningOf, withPlanning } from "./planning";
import { Run } from "./Run";

const T = (hhmm: string) => `2026-12-19T${hhmm}:00Z`;
const NOW = Date.parse(T("18:00"));

const step = (
  id: CourseStepId,
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const ses = (
  over: Partial<SessionSummary> & { id: string },
): SessionSummary => ({
  projectId: "p",
  title: over.id,
  titlePending: false,
  provider: "claude",
  model: "opus",
  mode: "auto",
  status: "done",
  unseen: false,
  repos: ["flow"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: T("13:00"),
  createdAt: T("13:00"),
  ...over,
});

const build = ses({
  id: "build",
  role: "orchestrator",
  status: "working",
  specId: "spec",
  course: {
    steps: [
      step("spec", "done", {
        at: T("14:00"),
        spec: { sessionId: "spec", title: "Spec", version: 2 },
      }),
      step("units", "running", { at: T("14:05") }),
    ],
  },
});

const reviewer = (id: string, model: string, at: string) =>
  ses({
    id,
    parentId: "spec",
    reviewRole: "plan-reviewer",
    title: "Check the plan",
    model,
    createdAt: at,
    endedAt: T("13:59"),
  });

const totals = (costUsd: number | undefined, unreportedTurns = 0) => ({
  turns: 1,
  unreportedTurns,
  durationMs: 1,
  usage: {
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
  },
  costUsd,
});

const of = (
  sessionId: string,
  costUsd: number | undefined,
  unreportedTurns = 0,
) => ({
  sessionId,
  provider: "claude" as const,
  model: "opus",
  archived: false,
  totals: totals(costUsd, unreportedTurns),
  models: [],
});

const usageOf = (...linked: ReturnType<typeof of>[]) =>
  ({
    totals: totals(7),
    models: [],
    turns: [],
    subagents: [],
    started: [],
    linked,
  }) as unknown as SessionUsage;

// sumOf is what the steps and the orchestrating cost together.
const sumOf = (run: RunModel) =>
  run.steps.reduce((n, l) => n + (l.cost?.usd ?? 0), 0) +
  (run.orchestrating.cost?.usd ?? 0);

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [
        { id: "ds", label: "DeepSeek" },
        { id: "mimo", label: "MiMo" },
      ],
    },
  ],
  modes: ["auto"],
};

function planned(
  course: Course,
  others: SessionSummary[] = [],
  usage?: SessionUsage,
): RunModel {
  const spec = ses({ id: "spec", kind: "spec", builtBy: "build", course });
  const sessions = [build, spec, ...others];
  return withPlanning(
    runModel(build, [], usage, new Map(), NOW),
    planningOf(build, sessions),
    sessions,
    usage,
    NOW,
  );
}

const show = (run: RunModel) =>
  render(<Run course={build.course} run={run} catalog={catalog} />).container;

const row = (container: HTMLElement, n: number) =>
  container.querySelectorAll<HTMLElement>(".tl-row")[n];

const plan = step("plan", "done", { at: T("13:50"), version: 1 });
const check = (
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => step("plan_check", state, { at: T("13:40"), ...more });

describe("planningOf", () => {
  const course: Course = {
    steps: [plan, check("done", { read: 1 }), step("gate", "off")],
  };

  it("reads the spec from the spec step, not specId: an approved revision replaces it", () => {
    const first = ses({ id: "spec", kind: "spec", course });
    const rev = ses({ id: "rev", kind: "spec", revisionOf: "build", course });
    const on = (id: string) => ({
      ...build,
      course: {
        steps: [
          step("spec", "done", { spec: { sessionId: id, title: "Spec" } }),
        ],
      },
    });
    const of = (id: string) => planningOf(on(id), [first, rev]);
    expect(of("spec")?.session.id).toBe("spec");
    expect(of("spec")?.steps.map((s) => s.id)).toEqual(["plan", "plan_check"]);
    expect(of("rev")?.session.id).toBe("rev");
    expect(of("gone")).toBeUndefined();
  });
});

describe("a build's planning", () => {
  it("stands before the build's own steps, by start", () => {
    const run = planned({
      steps: [
        step("mock", "done", { at: T("13:10") }),
        step("mock_review", "done", { at: T("13:20") }),
        plan,
        check("done", { read: 1 }),
      ],
      spans: [
        { step: "mock", seq: 1, at: T("13:02"), end: T("13:10") },
        { step: "plan_check", seq: 2, at: T("13:30"), end: T("13:40") },
        { step: "plan", seq: 3, at: T("13:45"), end: T("13:50") },
      ],
      mocks: [{ round: 1, file: "docs/mocks/a.html" }],
    });
    expect(run.steps.map((s) => s.key)).toEqual([
      "spec:mock",
      "decision:mock:spec:mock_review",
      "spec:plan_check",
      "spec:plan",
      "decision:plan:spec",
      "breakdown",
      "units",
    ]);
    const c = show(run);
    expect(row(c, 0)).toHaveTextContent("a.html");
    expect(row(c, 1)).toHaveClass("dec", "given");
    expect(run.steps[1].at).toBe(T("13:20"));
    expect(row(c, 1).querySelector(".tl-step")).toHaveTextContent(
      /^You accepted the mock$/,
    );
    expect(row(c, 3).querySelector(".s")).toHaveTextContent(/^Proposed/);
    expect(row(c, 3)).not.toHaveTextContent(/approved/i);
    const word = row(c, 4);
    expect(word).toHaveClass("dec", "given");
    expect(word.querySelector(".tl-cost")).toBeNull();
    expect(within(word).getByRole("link")).toHaveTextContent(
      "You approved Plan v1",
    );
    expect(word.querySelector(".s")).toHaveTextContent(
      `Build started ${timeOf(T("14:00"))}`,
    );
    expect(run.steps[4].at).toBe(plan.at);
  });

  it("names each reviewer's model with what it raised, none included", () => {
    const c = show(
      planned(
        {
          steps: [plan, check("done", { read: 1 })],
          spans: [
            { step: "plan_check", seq: 2, at: T("13:30"), end: T("13:40") },
          ],
          objections: [{ claim: "a", pass: 1 }],
          answers: [
            { session: "r1", pass: 1, count: 0 },
            { session: "r2", pass: 1, count: 5 },
          ],
        },
        [
          reviewer("old", "opus", T("13:01")),
          reviewer("r1", "ds", T("13:31")),
          reviewer("r2", "mimo", T("13:32")),
        ],
      ),
    );
    const r = row(c, 0);
    expect(r).toHaveTextContent("2 models");
    const runs = within(r).getAllByRole("listitem");
    expect(runs).toHaveLength(2);
    expect(runs[0]).toHaveTextContent(/^DeepSeekNo objections$/);
    expect(runs[1]).toHaveTextContent(/^MiMo5 objections$/);
  });

  it("gives every pass its counts by model", () => {
    const c = show(
      planned(
        {
          steps: [{ ...plan, version: 2 }, check("done", { read: 2 })],
          spans: [
            { step: "plan_check", seq: 2, at: T("13:20"), end: T("13:25") },
            { step: "plan_check", seq: 3, at: T("13:30"), end: T("13:40") },
          ],
          objections: [{ claim: "a", pass: 1, verdict: "taken" }],
          answers: [
            { session: "r1", pass: 1, count: 1 },
            { session: "r2", pass: 1, count: 0 },
            { session: "r1", pass: 2, count: 0 },
          ],
        },
        [reviewer("r1", "ds", T("13:21")), reviewer("r2", "mimo", T("13:21"))],
      ),
    );
    const passes = c.querySelectorAll(".kid.pass");
    expect(passes).toHaveLength(2);
    expect(passes[0]).toHaveTextContent("1 objection·1 taken");
    expect(passes[0]).toHaveTextContent("DeepSeek 1, MiMo 0");
    expect(passes[1]).toHaveTextContent("DeepSeek 0");
    expect(passes[1]).not.toHaveTextContent("MiMo");
  });

  it("says how many objections were taken, of the check and of each reviewer", () => {
    // Listed objections by reviewer: t taken, r rejected, - no verdict.
    const shown = (r1: string, r2: string, counts = [r1.length, r2.length]) => {
      const objections = Object.entries({ r1, r2 }).flatMap(([session, vs]) =>
        [...vs].map((v, i) => ({
          claim: `${session} ${i}`,
          pass: 1,
          session,
          ...(v !== "-" && {
            verdict: v === "t" ? ("taken" as const) : ("rejected" as const),
          }),
        })),
      );
      const c = show(
        planned(
          {
            steps: [plan, check("done", { read: 1 })],
            ...(objections.length > 0 && { objections }),
            answers: [
              { session: "r1", pass: 1, count: counts[0] },
              { session: "r2", pass: 1, count: counts[1] },
            ],
          },
          [
            reviewer("r1", "ds", T("13:41")),
            reviewer("r2", "mimo", T("13:42")),
          ],
        ),
      );
      const r = row(c, 0);
      return [
        r.querySelector("summary > .s")?.textContent,
        ...[...r.querySelectorAll(".kid .s")].map((s) => s.textContent),
      ];
    };
    expect(shown("ttrt", "trt")).toEqual([
      ["Read v1", "7 objections", "5 taken"].join(SEP),
      "4 objections·3 taken",
      "3 objections·2 taken",
    ]);
    // An answer that counts more than the course lists changes no ratio.
    expect(shown("tr", "t", [5, 1])).toEqual([
      ["Read v1", "3 objections", "2 taken"].join(SEP),
      "2 objections·1 taken",
      "1 objection·1 taken",
    ]);
    expect(shown("tr-", "--")).toEqual([
      ["Read v1", "5 objections", "1 taken", "3 not rated"].join(SEP),
      "3 objections·1 taken",
      "2 objections",
    ]);
    expect(shown("--", "-")).toEqual([
      ["Read v1", "3 objections", "not rated"].join(SEP),
      "2 objections",
      "1 objection",
    ]);
    // The host dropped them, the answers still count.
    const dropped = shown("", "", [3, 2]);
    expect(dropped.slice(1)).toEqual(["3 objections", "2 objections"]);
    expect(dropped[0]).not.toMatch(/taken|rated/);
  });

  it("shows the check's passes though its reviewers are no longer listed", () => {
    const c = show(
      planned({
        steps: [plan, check("done", { read: 2 })],
        spans: [
          { step: "plan_check", seq: 2, at: T("13:20"), end: T("13:25") },
          { step: "plan_check", seq: 3, at: T("13:30"), end: T("13:40") },
        ],
      }),
    );
    expect(row(c, 0).querySelector("details")).toHaveAttribute("open");
    expect(row(c, 0).querySelectorAll(".kid.pass")).toHaveLength(2);
  });

  it("says no counts for a course logged before they were", () => {
    const c = show(
      planned({ steps: [plan, check("done", { read: 1 })] }, [
        reviewer("r1", "ds", T("13:31")),
      ]),
    );
    expect(within(row(c, 0)).getByRole("listitem")).toHaveTextContent(
      /^DeepSeek$/,
    );
  });

  it("marks a stale check, the plan proposed after it all the same", () => {
    const c = show(
      planned({
        steps: [{ ...plan, version: 2 }, check("stale", { read: 1 })],
        objections: [{ claim: "a", pass: 1 }],
      }),
    );
    const stale = row(c, 0);
    expect(stale).toHaveClass("hint");
    expect(within(stale).getByText("stale")).toHaveClass("ftag", "hint");
    expect(stale.querySelector(".s")?.textContent).toBe(
      ["Read v1", "v2 is not checked", "1 objection", "not rated"].join(SEP),
    );
    expect(row(c, 1).querySelector(".s")).toHaveTextContent(/^Proposed$/);
  });

  it("says a stale step's word once", () => {
    const run = planned({ steps: [plan] });
    run.steps.push({
      step: step("acceptance", "stale"),
      key: "acceptance",
      passes: [],
      runs: [],
    });
    const last = show(run).querySelector(".tl-row:last-child");
    expect(last).toHaveClass("hint");
    expect(last?.textContent?.match(/stale/gi)).toHaveLength(1);
  });

  it("marks a plan approved though its check never began", () => {
    const c = show(planned({ steps: [plan, step("plan_check", "pending")] }));
    const none = row(c, 0);
    expect(none).toHaveClass("fail");
    expect(none).toHaveTextContent("missing");
    expect(none).toHaveTextContent("v1 was not checked");
    expect(row(c, 1).querySelector(".s")).toHaveTextContent(/^Proposed$/);
  });

  const twoPasses = [
    { step: "plan_check" as const, seq: 2, at: T("13:20"), end: T("13:25") },
    { step: "plan_check" as const, seq: 3, at: T("13:30"), end: T("13:40") },
  ];

  it("names the one that fell silent in a later pass", () => {
    const c = show(
      planned(
        {
          steps: [plan, check("missing", { count: 2 })],
          spans: twoPasses,
          answers: [
            { session: "r1", pass: 1, count: 0 },
            { session: "r2", pass: 1, count: 0 },
            { session: "r1", pass: 2, count: 0 },
          ],
        },
        [reviewer("r1", "ds", T("13:21")), reviewer("r2", "mimo", T("13:21"))],
      ),
    );
    const runs = c.querySelectorAll(".kid.run");
    expect(runs[0]).not.toHaveTextContent("No answer");
    expect(runs[1]).toHaveTextContent("No answer");
    // A pass that failed found nothing out.
    expect(c.querySelectorAll(".kid.pass")[1]).not.toHaveTextContent(
      "No objections",
    );
  });

  it("counts a pass by its answers where the objections were dropped", () => {
    const run = planned({
      steps: [plan, check("done", { read: 3, count: 2 })],
      spans: twoPasses,
      answers: [
        { session: "r1", pass: 1, count: 5 },
        { session: "r2", pass: 1, count: 4 },
        { session: "r1", pass: 2, count: 0 },
      ],
    });
    const passes = run.steps.find((s) => s.key === "spec:plan_check")?.passes;
    expect(passes?.map((p) => p.objections)).toEqual([9, 0]);
    // Only the last pass's version is known.
    expect(passes?.map((p) => p.read)).toEqual([undefined, 3]);
  });

  it("keeps a reviewer from before the check that answered it", () => {
    const run = planned(
      {
        steps: [plan, check("done", { read: 1 })],
        spans: [twoPasses[1]],
        answers: [{ session: "r1", pass: 1, count: 3 }],
      },
      [reviewer("r1", "ds", T("13:05")), reviewer("old", "ds", T("13:05"))],
    );
    expect(
      run.steps.find((s) => s.key === "spec:plan_check")?.runs.map((r) => r.id),
    ).toEqual(["r1"]);
  });

  it("lists a further plan's mock rounds with their own pages", () => {
    const run = planned({
      steps: [step("mock", "done", { round: 4 }), plan],
      spans: [
        { step: "mock", seq: 1, at: T("13:02"), end: T("13:05") },
        { step: "mock", seq: 2, at: T("13:06"), end: T("13:10") },
      ],
      mocks: [1, 2, 3, 4].map((round) => ({ round, file: `m${round}.html` })),
    });
    expect(run.steps[0].passes.map((p) => [p.n, p.files])).toEqual([
      [3, ["m3.html"]],
      [4, ["m4.html"]],
    ]);
  });

  it("rests with its spec: nothing runs on, no time goes on", () => {
    const run = planned({
      steps: [plan, check("running")],
      spans: [{ step: "plan_check", seq: 2, at: T("13:30") }],
    });
    const line = run.steps.find((s) => s.key === "spec:plan_check");
    expect(line?.step.state).toBe("pending");
    expect(line?.ms).toBeUndefined();
  });

  it("puts the planning cost at its steps, the rows adding up to the total", () => {
    const run = planned(
      { steps: [plan, check("done", { read: 1 })] },
      [reviewer("r1", "ds", T("13:31"))],
      usageOf(of("spec", 2), of("r1", 0.5)),
    );
    expect(run.steps.find((s) => s.key === "spec:plan")?.cost?.usd).toBe(2);
    expect(run.steps.find((s) => s.key === "spec:plan_check")?.cost?.usd).toBe(
      0.5,
    );
    expect(run.orchestrating.cost?.usd).toBe(7);
    expect(run.total?.usd).toBe(9.5);
    expect(sumOf(run)).toBe(run.total?.usd);
    show(run);
    expect(screen.queryByText("In the spec session")).toBeNull();
    expect(screen.queryByText("Planning")).toBeNull();
  });

  it("puts the cost on a Plan row before the approval without a spec session listed", () => {
    const usage = usageOf(of("spec", 2), of("r1", 0.5));
    const run = withPlanning(
      runModel(build, [], usage, new Map(), NOW),
      planningOf(build, [build]),
      [build],
      usage,
      NOW,
    );
    expect(run.steps.map((s) => s.key)).toEqual([
      "spec:plan",
      "decision:plan:spec",
      "breakdown",
      "units",
    ]);
    expect(run.steps[0].cost?.usd).toBe(2.5);
    expect(sumOf(run)).toBe(run.total?.usd);

    const c = show(run);
    const cost = row(c, 0);
    expect(cost.querySelector(".tl-step")).toHaveTextContent(/^Plan$/);
    expect(cost.querySelector(".tl-time")).toHaveTextContent(/^–$/);
    expect(cost.querySelector(".tl-cost")).toHaveTextContent(/^\$2\.50$/);
    expect(row(c, 1)).toHaveTextContent(
      `You approved Plan v2Build started ${timeOf(T("14:00"))}`,
    );
    // When it was given is the spec session's to know.
    expect(row(c, 1).querySelector(".tl-time")).toBeEmptyDOMElement();
  });

  it("puts the cost on a Plan row before the build has a course", () => {
    const usage = usageOf(of("spec", 2));
    const fresh = { ...build, course: undefined };
    const run = withPlanning(
      runModel(fresh, [], usage, new Map(), NOW),
      planningOf(fresh, [fresh]),
      [fresh],
      usage,
      NOW,
    );
    expect(run.steps.map((s) => s.key)).toEqual(["spec:plan"]);
    expect(sumOf(run)).toBe(run.total?.usd);
  });

  it("holds a reviewer's cost with no line in the plan's amount", () => {
    const run = planned(
      { steps: [plan, check("done", { read: 1 })] },
      [],
      usageOf(of("spec", 2), of("r1", 0.5)),
    );
    expect(run.steps.find((s) => s.key === "spec:plan")?.cost?.usd).toBe(2.5);
    expect(sumOf(run)).toBe(run.total?.usd);
  });

  it("says a mock's cost is in the plan's amount", () => {
    const course = {
      steps: [step("mock", "done", { at: T("13:10") }), plan],
    };
    const run = planned(course, [], usageOf(of("spec", 2)));
    expect(row(show(run), 0)).toHaveTextContent("cost in Plan");
    expect(show(planned(course))).not.toHaveTextContent("cost in Plan");
  });

  it("bounds the check's amount where a reviewer's turn went unpriced", () => {
    const run = planned(
      { steps: [plan, check("done", { read: 1 })] },
      [reviewer("r1", "ds", T("13:31")), reviewer("r2", "mimo", T("13:32"))],
      usageOf(of("spec", 2), of("r1", 0.5), of("r2", undefined, 1)),
    );
    expect(run.steps.find((s) => s.key === "spec:plan")?.cost).toEqual({
      usd: 2,
      atLeast: false,
    });
    expect(run.steps.find((s) => s.key === "spec:plan_check")?.cost).toEqual({
      usd: 0.5,
      atLeast: true,
    });
    const c = show(run);
    const at = (key: string) =>
      row(
        c,
        run.steps.findIndex((s) => s.key === key),
      );
    expect(at("spec:plan_check")).toHaveTextContent("≥$0.50");
    expect(at("spec:plan")).toHaveTextContent("$2.00");
    expect(at("spec:plan")).not.toHaveTextContent("≥");
  });

  it("says ≥$0.00 for a plan whose cost went unreported", () => {
    const run = planned(
      {
        steps: [
          step("mock", "done", { at: T("13:10") }),
          plan,
          check("done", { read: 1 }),
        ],
      },
      [reviewer("r1", "ds", T("13:31"))],
      usageOf(of("spec", undefined, 1), of("r1", 0.5)),
    );
    expect(run.steps.find((s) => s.key === "spec:plan")?.cost).toEqual({
      usd: 0,
      atLeast: true,
    });
    const c = show(run);
    const at = (key: string) =>
      row(
        c,
        run.steps.findIndex((s) => s.key === key),
      );
    expect(at("spec:plan")).toHaveTextContent("≥$0.00");
    expect(at("spec:mock")).toHaveTextContent("cost in Plan");
  });

  it("puts ≥$0.00 on that Plan row with nothing reported", () => {
    const usage = usageOf(of("spec", undefined, 1), of("r1", undefined, 1));
    const run = withPlanning(
      runModel(build, [], usage, new Map(), NOW),
      planningOf(build, [build]),
      [build],
      usage,
      NOW,
    );
    expect(run.steps.find((s) => s.key === "spec:plan")?.cost).toEqual({
      usd: 0,
      atLeast: true,
    });
  });
});
