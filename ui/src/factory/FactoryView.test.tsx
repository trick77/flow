import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type {
  AgentCatalog,
  Course,
  CourseStep,
  CourseStepId,
  SessionSummary,
  SessionUsage,
} from "../api/types.gen";
import { formatDateTime, formatTime } from "../i18n/format";
import { MainSession, OpenSession } from "../timeline/SessionLink";
import { FactoryView, type FactoryViewProps } from "./FactoryView";
import {
  decisionLine,
  runModel,
  type PassLine,
  type RunModel,
  type StepLine,
} from "./model";
import { planningOf, withPlanning } from "./planning";

const now = new Date();
const at = (h: number, m: number) =>
  new Date(
    now.getFullYear(),
    now.getMonth(),
    now.getDate(),
    h,
    m,
  ).toISOString();

const step = (
  id: CourseStepId,
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const course: Course = {
  steps: [
    step("plan", "done", {
      at: at(13, 25),
      version: 2,
      model: "claude-fable",
      provider: "claude",
    }),
    step("plan_check", "done", {
      at: at(13, 33),
      count: 2,
      read: 2,
      model: "gpt-codex",
      provider: "opencode",
    }),
    step("units", "running", {
      at: at(13, 36),
      count: 2,
      model: "claude-sonnet",
      provider: "claude",
    }),
    step("gate", "done", {
      at: at(13, 42),
      model: "claude-sonnet",
      provider: "claude",
    }),
  ],
  objections: [
    { claim: "a", pass: 1 },
    { claim: "b", pass: 1 },
    { claim: "c", pass: 1 },
  ],
};

const session = (more: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "orch",
  projectId: "p",
  title: "ui: factory view for orchestrated sessions",
  titlePending: false,
  provider: "claude",
  model: "claude-fable",
  mode: "auto",
  role: "orchestrator",
  status: "working",
  unseen: false,
  repos: ["flow"],
  branch: "flow/factory-view",
  backgroundTasks: 0,
  createdAt: at(13, 2),
  lastActivityAt: at(14, 0),
  course,
  ...more,
});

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
        { id: "claude-sonnet", label: "Sonnet 5.5" },
        { id: "claude-opus", label: "Opus 5.5" },
        { id: "claude-fable", label: "Fable 5.2" },
      ],
    },
    {
      provider: "opencode",
      available: true,
      capabilities: {
        taskStop: false,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [{ id: "gpt-codex", label: "gpt-5.2-codex" }],
    },
  ],
  modes: ["auto"],
};

const pass = (n: number, more: Partial<PassLine> = {}): PassLine => ({
  n,
  at: at(13, 19 + (n - 1) * 10),
  end: at(13, 23 + (n - 1) * 10),
  ms: 4 * 60_000,
  ...more,
});

const stepLine = (s: CourseStep, more: Partial<StepLine> = {}): StepLine => ({
  step: s,
  key: s.id,
  passes: [],
  runs: [],
  ...more,
});

const builtRun = (): RunModel => {
  const [planStep, checkStep, unitsStep, gateStep] = course.steps;
  return {
    steps: [
      stepLine(planStep, {
        at: at(13, 14),
        ms: 11 * 60_000,
        model: "claude-fable",
        version: 2,
        times: 2,
        passes: [
          pass(1, { version: 1, objections: 3 }),
          pass(2, { version: 2, objections: 0 }),
        ],
      }),
      stepLine(checkStep, {
        at: at(13, 19),
        ms: 8 * 60_000,
        model: "gpt-codex",
        times: 2,
        passes: [
          pass(1, { read: 1, objections: 3 }),
          pass(2, { read: 2, objections: 0 }),
        ],
      }),
      stepLine(unitsStep, {
        at: at(13, 36),
        ms: 29 * 60_000,
        running: true,
        model: "claude-sonnet",
        times: 1,
        units: { done: 2, total: 4 },
        runs: [
          {
            kind: "session",
            id: "u1",
            sessionId: "u1",
            title: "U1: Run card: stations, rows and their states",
            model: "claude-sonnet",
            state: "done",
            at: at(13, 37),
            ms: 14 * 60_000,
            added: 412,
            removed: 18,
            cost: { usd: 1.21, atLeast: false },
          },
          {
            kind: "unit",
            id: "toolu_1",
            title: "U2: Stat strip and summary card",
            model: "claude-opus",
            state: "done",
            at: at(13, 38),
            ms: 11 * 60_000,
            added: 236,
            removed: 4,
            cost: { usd: 0.87, atLeast: false },
          },
          {
            kind: "unit",
            id: "toolu_2",
            title: "U3: Child sessions as a tree under a step",
            model: "claude-opus",
            state: "running",
            doing: "editing ui/src/factory/Run.tsx",
            at: at(13, 39),
            tokens: 1234,
          },
          {
            kind: "unit",
            id: "toolu_3",
            title: "U4: Cost per step and model in the course API",
            model: "claude-sonnet",
            state: "running",
            doing: "running go test ./internal/course/",
            at: at(13, 40),
          },
        ],
        cost: { usd: 2.08, atLeast: false },
      }),
      stepLine(gateStep, {
        at: at(13, 40),
        ms: 2 * 60_000,
        model: "claude-sonnet",
      }),
    ],
    orchestrating: {
      model: "claude-fable",
      cost: { usd: 0.54, atLeast: false },
    },
    total: { usd: 6.82, atLeast: false },
    byModel: [
      {
        provider: "claude",
        model: "claude-sonnet",
        cost: { usd: 3.12, atLeast: false },
      },
      {
        provider: "claude",
        model: "claude-fable",
        cost: { usd: 1.58, atLeast: false },
      },
    ],
    sessions: 5,
  };
};

const latestView = () => ({
  you: {
    text: "keep the composer on the page, not inside the Run card",
    ts: at(13, 58),
  },
  said: {
    text: "Noted: the composer stays docked at the foot of the page.",
    ts: at(13, 59),
  },
});

function view(
  over: Partial<FactoryViewProps> = {},
  onOpen: (id: string) => void = () => {},
) {
  return (
    <OpenSession.Provider value={onOpen}>
      <FactoryView
        session={session()}
        projectName="flow"
        run={builtRun()}
        usage={{ stale: false, failed: false }}
        now={{ mode: "work", why: "working", step: course.steps[2] }}
        recap={{
          text: "A factory view for orchestrated sessions.",
          at: at(13, 59),
        }}
        latest={latestView()}
        conversation={<div data-testid="conversation">Conversation stream</div>}
        composer={<div data-testid="composer">Composer box</div>}
        catalog={catalog}
        {...over}
      />
    </OpenSession.Provider>
  );
}

const word = () =>
  screen.getByRole("region", { name: "Latest from the orchestrator" });

// figures are the row's own columns: how long, on which model, for how much.
const figures = (row: HTMLElement) =>
  [".tl-took", ".tl-model", ".tl-cost"].map(
    (cell) => row.querySelector(cell)?.textContent,
  );

// The side column's Cost card: its total, and an amount by its name.
const costTotal = () => document.querySelector(".cost-total") as HTMLElement;
const costOf = (name: string) =>
  screen.getByText(name, { selector: ".cost-card dt" })
    .nextSibling as HTMLElement;

function stepRow(name: string): HTMLElement {
  const el = screen.getByText(name, {
    selector: ".tl-step, .row-open",
  });
  return el.closest("li.tl-row") as HTMLElement;
}

describe("FactoryView", () => {
  it("renders the head: kicker, title, lead and status pill", () => {
    render(view());
    expect(
      screen.getByText("Orchestrator", { selector: ".src" }),
    ).toBeInTheDocument();
    expect(screen.getByText("flow")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", {
        name: "ui: factory view for orchestrated sessions",
      }),
    ).toBeInTheDocument();
    const lead = document.querySelector(".page-lead") as HTMLElement;
    expect(lead).toHaveTextContent(formatDateTime(new Date(at(13, 2))));
    expect(lead).toHaveTextContent("flow/factory-view");
    expect(
      within(document.querySelector(".page-top") as HTMLElement).getByText(
        "working, through Build",
      ),
    ).toBeInTheDocument();
  });

  it("shows no branch chip for a session without a repository", () => {
    const { rerender } = render(view());
    const lead = document.querySelector(".page-lead") as HTMLElement;
    expect(lead.querySelector(".lead-branch")).not.toBeNull();

    rerender(view({ session: session({ branch: "", repos: [] }) }));
    expect(lead.querySelector(".lead-branch")).toBeNull();
    expect(lead.textContent).not.toContain("·");
  });

  it("puts an earlier day over a step's time, none over today's", () => {
    const run = builtRun();
    run.steps[0] = { ...run.steps[0], at: "2026-01-18T12:05:00Z" };
    const before = new Date("2026-01-18T12:05:00Z");
    render(view({ run }));
    const time = stepRow("Plan").querySelector(".tl-time") as HTMLElement;
    expect(time).toHaveAttribute("title", formatDateTime(before));
    expect(time.querySelector(".tl-day")).toHaveTextContent(/^18\.0?1\.?$/);
    expect(time).toHaveTextContent(formatTime(before));
    expect(stepRow("Gate").querySelector(".tl-day")).toBeNull();
  });

  it("shows no dash for a cost nobody knows, at a step or a run", () => {
    const run = builtRun();
    run.steps.push(stepLine(step("merge", "pending"), { at: at(14, 0) }));
    render(view({ run }));
    expect(stepRow("Merge").querySelector(".tl-cost")).toHaveTextContent(/^$/);
    const amounts = [...document.querySelectorAll(".tline .tl-cost")];
    expect(amounts.length).toBeGreaterThan(5);
    for (const el of amounts) expect(el).not.toHaveTextContent("–");
  });

  it("names the orchestrator at no step: runs alone under one, no figures without", () => {
    const run = builtRun();
    // As the server sends a gate: no model runs it.
    run.steps[3] = stepLine(step("gate", "done"), { at: at(13, 42) });
    render(view({ run }));
    const units = stepRow("Build");
    expect(units.querySelector("details")).toHaveAttribute("open");
    const rows = [...units.querySelectorAll<HTMLElement>(".subs > li")];
    expect(rows.map((r) => r.querySelector(".kid-id")?.textContent)).toEqual([
      "U1",
      "U2",
      "U3",
      "U4",
    ]);
    expect(figures(units).slice(1)).toEqual(["Sonnet 5.5", "$2.08"]);
    // The latest word, which names its speaker, stands beside the lines.
    const lines = [...document.querySelectorAll(".tline .tl-line")];
    expect(lines.length).toBeGreaterThan(rows.length);
    for (const line of lines)
      expect(line).not.toHaveTextContent("Orchestrator");
    expect(figures(stepRow("Gate"))).toEqual(["", "", ""]);
  });

  it("shows each step's time, fact, duration, model and cost, no cost where none is known", () => {
    render(view());
    const plan = stepRow("Plan");
    expect(
      within(plan).getByText(formatTime(new Date(at(13, 14)))),
    ).toBeInTheDocument();
    expect(within(plan).getByText(/^Proposed/)).toBeInTheDocument();
    expect(within(plan).getByText("11m")).toHaveAttribute("title", "took 11m");
    expect(within(plan).getByText("Fable 5.2")).toBeInTheDocument();
    expect(
      within(plan.querySelector("summary") as HTMLElement).getByText("v2"),
    ).toBeInTheDocument();

    const gate = stepRow("Gate");
    expect(within(gate).getByText(/^Passed/)).toBeInTheDocument();
    expect(within(gate).getByText("2m")).toBeInTheDocument();
    expect(within(gate).getByText("Sonnet 5.5")).toBeInTheDocument();
  });

  it("expands Plan check ×2 into its passes", () => {
    render(view());
    const check = stepRow("Plan check");
    expect(within(check).getByText("×2")).toBeInTheDocument();
    const details = check.querySelector("details")!;
    expect(details).not.toHaveAttribute("open");
    expect(within(check).getByText("Pass 1")).toBeInTheDocument();
    expect(within(check).getByText("Pass 2")).toBeInTheDocument();
    expect(within(check).getByText("3 objections")).toBeInTheDocument();
    expect(within(check).getByText("No objections.")).toBeInTheDocument();
    expect(within(check).getByText("read v1")).toBeInTheDocument();
    expect(within(check).getByText("read v2")).toBeInTheDocument();
  });

  it("shows how long each row took in its own column, in seconds under a minute", () => {
    const run = builtRun();
    run.steps[1].passes = [
      pass(1),
      pass(2, { end: undefined, ms: 24 * 60_000, running: true }),
    ];
    run.steps[2].runs[2].ms = 9 * 60_000;
    run.steps.push(
      // The open span words it, not the step's state.
      stepLine(step("acceptance", "missing"), {
        ms: 3 * 60_000,
        running: true,
      }),
      stepLine(step("merge", "pending"), { ms: 34_000 }),
      stepLine(step("code_review", "stale"), { ms: 5 * 60_000 }),
    );
    render(view({ run }));
    const units = stepRow("Build");
    const span = (row: HTMLElement) => {
      const el = row.querySelector(".tl-took");
      return [el?.textContent, el?.getAttribute("title")];
    };
    expect(span(units)).toEqual(["29m", "29m so far"]);
    const kid = (row: HTMLElement, text: string) =>
      within(row).getByText(text).closest("li") as HTMLElement;
    const check = stepRow("Plan check");
    expect(span(kid(check, "Pass 1"))).toEqual(["4m", "took 4m"]);
    expect(span(kid(check, "Pass 2"))).toEqual(["24m", "24m so far"]);
    expect(kid(units, "U1")).toHaveTextContent(/Done 13:51/);
    expect(span(kid(units, "U1"))).toEqual(["14m", "took 14m"]);
    expect(span(kid(units, "U3"))).toEqual(["9m", "9m so far"]);
    // The tag says the state: nothing is left for the fact.
    expect(stepRow("Code review").querySelector(".s")).toBeNull();
    expect(span(stepRow("Code review"))).toEqual(["5m", "took 5m"]);
    expect(span(stepRow("Acceptance"))).toEqual(["3m", "3m so far"]);
    expect(span(stepRow("Merge"))).toEqual(["34s", "took 34s"]);
  });

  it("expands Build into child sessions and subagent runs with costs and tokens", () => {
    const onOpen = vi.fn();
    render(view({}, onOpen));
    const units = stepRow("Build");
    expect(units.querySelector("details")).toHaveAttribute("open");
    expect(within(units).getByText("2/4")).toBeInTheDocument();

    expect(
      within(units).getByText("Run card: stations, rows and their states"),
    ).toBeInTheDocument();
    expect(within(units).getByText("U1")).toBeInTheDocument();
    const kids = [...units.querySelectorAll<HTMLElement>(".kid")].map(figures);
    expect(kids).toContainEqual(["14m", "Sonnet 5.5", "$1.21"]);
    expect(within(units).getByText(/Done 13:51/)).toBeInTheDocument();
    expect(within(units).getByText("+412")).toBeInTheDocument();
    expect(within(units).getByText("−18")).toBeInTheDocument();

    expect(kids.map((k) => k.slice(1))).toContainEqual(["Opus 5.5", "$0.87"]);
    expect(within(units).getByText(/1\.2K tokens/)).toBeInTheDocument();
    expect(kids.map((k) => k.slice(1))).toContainEqual(["Sonnet 5.5", ""]);
    expect(
      within(units).getByText("Editing ui/src/factory/Run.tsx"),
    ).toBeInTheDocument();
    expect(
      within(units).getByText("Running go test ./internal/course/"),
    ).toBeInTheDocument();

    // The one with a session of its own; a subagent has none to open.
    const row = within(units).getByRole("button");
    expect(row).toHaveAccessibleName(
      /U1\s*Run card: stations, rows and their states/,
    );
    fireEvent.click(row);
    expect(onOpen).toHaveBeenCalledWith("u1");
  });

  describe("a step's folding", () => {
    const kid = (
      id: string,
      began: string,
      state: "running" | "done" | "failed" = "done",
    ) => ({ kind: "unit" as const, id, title: id, state, at: began });
    const units = (state: CourseStep["state"], ...runs: StepLine["runs"]) =>
      stepLine(step("units", state), { runs });
    const review = (state: CourseStep["state"], ...runs: StepLine["runs"]) =>
      stepLine(step("code_review", state), { runs });
    const shown = (...steps: StepLine[]) =>
      view({ run: { ...builtRun(), steps }, now: undefined });
    const details = (name: string) => stepRow(name).querySelector("details");
    const u1 = kid("u1", at(13, 10));
    const r1 = kid("r1", at(13, 30), "running");

    it("closes a done step once a later one has a run, not before", () => {
      const { rerender } = render(shown(units("running", u1)));
      expect(details("Build")).toHaveAttribute("open");
      rerender(shown(units("done", u1), review("running")));
      expect(details("Build")).toHaveAttribute("open");
      rerender(shown(units("done", u1), review("running", r1)));
      expect(details("Build")).not.toHaveAttribute("open");
      expect(details("Code review")).toHaveAttribute("open");

      // The run ended and is not in the usage yet: nothing opens again.
      rerender(shown(units("done", u1), review("running")));
      expect(details("Build")).not.toHaveAttribute("open");
    });

    it("keeps a done step open though its newest run is gone from it", () => {
      const agent = kid("a1", at(13, 20), "running");
      const { rerender } = render(shown(units("running", u1, agent)));
      rerender(shown(units("done", u1), review("running")));
      expect(details("Build")).toHaveAttribute("open");
      rerender(shown(units("done", u1), review("running", r1)));
      expect(details("Build")).not.toHaveAttribute("open");
    });

    it("leaves open what still runs and what failed", () => {
      const still = kid("u2", at(13, 11), "running");
      const { rerender } = render(
        shown(units("done", u1, still), review("running", r1)),
      );
      expect(details("Build")).toHaveAttribute("open");
      const failed = kid("u2", at(13, 11), "failed");
      rerender(shown(units("done", u1, failed), review("running", r1)));
      expect(details("Build")).toHaveAttribute("open");
    });

    it("leaves the owner's own folding alone", async () => {
      const { rerender } = render(
        shown(units("done", u1), review("running", r1)),
      );
      const click = async (name: string) => {
        const el = details(name)!;
        await act(
          () =>
            new Promise<void>((done) => {
              el.addEventListener("toggle", () => done(), { once: true });
              fireEvent.click(el.querySelector("summary")!);
            }),
        );
      };
      await click("Build");
      await click("Code review");

      // The steps' own folding would turn both round, twice.
      const u2 = kid("u2", at(13, 40));
      const r2 = kid("r2", at(13, 50));
      const ended = kid("r1", at(13, 30));
      rerender(shown(units("done", u1, u2), review("done", ended)));
      expect(details("Build")).toHaveAttribute("open");
      expect(details("Code review")).not.toHaveAttribute("open");
      rerender(shown(units("done", u1, u2), review("done", ended, r2)));
      expect(details("Build")).toHaveAttribute("open");
      expect(details("Code review")).not.toHaveAttribute("open");

      // Started again, a step shows its runs.
      rerender(shown(units("done", u1, u2), review("running", ended, r2)));
      expect(details("Code review")).toHaveAttribute("open");
    });
  });

  it("opens no unit whose session is gone", () => {
    render(
      <MainSession.Provider value={() => undefined}>
        {view()}
      </MainSession.Provider>,
    );
    const units = stepRow("Build");
    expect(within(units).getByText("U1")).toBeInTheDocument();
    expect(within(units).queryByRole("button")).toBeNull();
  });

  it("shows what the cost is made of, earlier cycles only with some", () => {
    const { rerender } = render(view());
    expect(costOf("Steps")).toHaveTextContent(/^\$2\.08$/);
    expect(costOf("Orchestrating")).toHaveTextContent(/^\$0\.54$/);
    expect(costTotal()).toHaveTextContent(/^\$6\.82$/);
    expect(screen.queryByText(/Earlier:/)).toBeNull();

    const run = builtRun();
    run.earlier = {
      cycles: 2,
      cost: { usd: 1.2, atLeast: false },
    };
    rerender(view({ run }));
    expect(costOf("Earlier: 2 cycles")).toHaveTextContent(/^\$1\.20$/);
  });

  it("shows Summary, and Cost by model with a stale hint", () => {
    const { rerender } = render(view());
    const summary = screen
      .getByText("Summary")
      .closest(".box-card") as HTMLElement;
    expect(within(summary).getByText("Step")).toBeInTheDocument();
    expect(within(summary).getByText("Sessions")).toBeInTheDocument();
    expect(within(summary).getByText("Duration")).toBeInTheDocument();
    expect(within(summary).queryByText("Cost")).toBeNull();
    const cost = document.querySelector(".cost-card") as HTMLElement;
    expect(within(cost).getByText("By model")).toBeInTheDocument();
    expect(within(cost).getByText("Sonnet 5.5")).toBeInTheDocument();
    expect(within(cost).getByText("$3.12")).toBeInTheDocument();
    expect(within(cost).getByText("Fable 5.2")).toBeInTheDocument();
    expect(within(cost).getByText("$1.58")).toBeInTheDocument();
    expect(within(cost).queryByText(/could not refresh/i)).toBeNull();

    rerender(view({ usage: { stale: true, failed: true } }));
    expect(within(cost).getByText(/Could not refresh/)).toBeInTheDocument();
  });

  it.each([
    ["working", { mode: "work", why: "working", step: course.steps[2] }],
    ["nobody is waited on", undefined],
  ] as const)("has nothing for the owner to do when %s", (_, now) => {
    render(view({ now }));
    const next = screen.getByText("Next").closest(".box-card") as HTMLElement;
    const line = within(next).getByText("Nothing for you to do");
    expect(line).not.toHaveClass("you");
    expect(next).not.toHaveClass("card-you");
    expect(within(next).queryByRole("button")).toBeNull();
  });

  it("says where the run stopped, with the word at that station", () => {
    const stopped = {
      mode: "rest",
      why: "stopped",
      step: course.steps[3],
    } as const;
    const s = session({ status: "idle" });
    const { rerender } = render(view({ session: s, now: stopped }));
    const next = () =>
      screen.getByText("Next").closest(".box-card") as HTMLElement;
    expect(next()).toHaveTextContent(/Stopped at Gate\s·\sreply to go on/);
    // A stop is no wait: nothing says the owner is waited on.
    expect(document.querySelector(".page-top .label-pill")).toHaveTextContent(
      "stopped at Gate",
    );
    expect(screen.queryByText(/waiting on/i)).toBeNull();
    expect(next()).not.toHaveClass("card-you");
    expect(word().closest("li")).toBe(stepRow("Gate"));
    expect(stepRow("Gate")).not.toHaveClass("you");
    expect(word()).not.toHaveClass("you");

    // The reply is on its way.
    rerender(view({ session: s, now: stopped, sending: true }));
    expect(within(next()).getByText("Nothing for you to do")).toBeVisible();
    expect(screen.queryByText(/waiting on/i)).toBeNull();
    expect(word()).not.toHaveClass("you");
  });

  it("asks for a reply after a failed run without a step left", () => {
    const failed = { session: session({ status: "failed" }), now: undefined };
    const { rerender } = render(view(failed));
    expect(screen.getByRole("status")).toHaveTextContent("failed");
    expect(screen.getByText(/^Stopped\s·\sreply to go on$/)).toBeVisible();

    rerender(view({ ...failed, sending: true }));
    expect(screen.getByRole("status")).toHaveTextContent("working");
    expect(screen.getByText("Nothing for you to do")).toBeVisible();
  });

  it("names how far the owner's word goes while the run works", () => {
    render(
      view({
        session: session({ course: { ...course, go: { through: "release" } } }),
      }),
    );
    expect(document.querySelector(".page-top .label-pill")).toHaveTextContent(
      "working, through Release",
    );
  });

  it("shows the Next slot in place of its own line", () => {
    render(view({ next: <div>Wait card slot</div>, asks: false }));
    expect(screen.getByText("Wait card slot")).toBeInTheDocument();
    expect(screen.queryByText("Nothing for you to do")).toBeNull();
  });

  it("shows the run or the conversation, the composer under both", () => {
    const { rerender } = render(view());
    const composer = screen.getByTestId("composer");
    const convo = screen.getByTestId("conversation");
    expect(convo).not.toBeVisible();
    expect(screen.getByText("Run")).toBeVisible();

    rerender(view({ talking: true }));
    expect(convo).toBeVisible();
    expect(screen.getByText("Run")).not.toBeVisible();
    // The same element: a switch keeps the draft.
    expect(screen.getByTestId("composer")).toBe(composer);
    expect(composer).toBeVisible();
  });

  it("asks at the station, not in the conversation", () => {
    render(view({ asks: true, cards: <div>Question card</div> }));
    expect(within(word()).getByText("Question card")).toBeVisible();
    expect(screen.getByText("Answer the orchestrator")).toBeVisible();
    expect(screen.getByTestId("conversation")).not.toBeVisible();
  });

  it("names what waits when it is no question", () => {
    const at = (why: "pull" | "failed") => ({
      now: { mode: "you" as const, why, pull: 7 },
      asks: false,
    });
    const { rerender } = render(view(at("pull")));
    expect(screen.getByText("Pull request #7 is open on GitHub")).toBeVisible();
    rerender(view(at("failed")));
    expect(screen.getByText("The release run failed")).toBeVisible();
    expect(screen.queryByText("Answer the orchestrator")).toBeNull();
  });

  it("shows the latest word at the running station, whole and as Markdown", () => {
    const latest = latestView();
    latest.said.text = "## Built\n\n- one\n- two";
    render(view({ latest }));
    expect(word().closest("li")).toBe(
      screen.getByText("Build", { selector: ".tl-step" }).closest("li.tl-row"),
    );
    const of = within(word());
    expect(
      of.getByText(`You, ${formatTime(new Date(at(13, 58)))}:`),
    ).toBeInTheDocument();
    expect(of.getByText(/keep the composer on the page/)).toBeInTheDocument();
    expect(of.getByRole("heading", { name: "Built" })).toBeInTheDocument();
    expect(of.getAllByRole("listitem")).toHaveLength(2);
    expect(of.getByText(formatTime(new Date(at(13, 59))))).toBeInTheDocument();
  });

  it("keeps the word at the last station reached once the run is over", () => {
    const run = builtRun();
    run.steps.push(stepLine(step("merge", "pending")));
    render(view({ run, now: undefined, session: session({ status: "idle" }) }));
    expect(word().closest("li")).toBe(stepRow("Gate"));
  });

  it("shows the word under the stations while there is none to stand at", () => {
    const run = { ...builtRun(), steps: [] };
    render(view({ run, now: undefined }));
    expect(word().closest("li")).toBeNull();
    expect(word()).toBeVisible();
  });

  it("shows dots while the owner's message has no answer yet", () => {
    const { you } = latestView();
    render(view({ latest: { you } }));
    expect(
      within(word()).getByRole("img", { name: "working" }),
    ).toBeInTheDocument();
  });

  it("keeps the last wrap-up under a later answer, and while none is there", () => {
    const wrapUp = { text: "**Release notes**\n- faster", ts: at(13, 40) };
    const { rerender } = render(view({ latest: { ...latestView(), wrapUp } }));
    const of = within(word());
    expect(of.getByText(/composer stays docked/)).toBeVisible();
    expect(of.getByText("Wrap-up")).toBeVisible();
    expect(of.getByText(formatTime(new Date(wrapUp.ts)))).toBeVisible();
    expect(of.getByText("faster")).toBeVisible();

    rerender(view({ latest: { you: latestView().you, wrapUp } }));
    expect(of.getByRole("img", { name: "working" })).toBeInTheDocument();
    expect(of.getByText("faster")).toBeVisible();
  });

  it("brings the word into view once, when the log is read back", () => {
    const seen = vi.fn();
    const before = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = seen;
    // jsdom lays nothing out: 0 is a page that is not shown.
    const height = vi
      .spyOn(Element.prototype, "clientHeight", "get")
      .mockReturnValue(0);
    const resized: (() => void)[] = [];
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: () => void) {
          resized.push(cb);
        }
        observe() {}
        disconnect() {}
      },
    );
    try {
      const { rerender } = render(view());
      rerender(view({ ready: true }));
      const resize = () => act(() => resized.forEach((cb) => cb()));
      resize();
      expect(seen).not.toHaveBeenCalled();
      height.mockReturnValue(600);
      resize();
      expect(seen.mock.contexts).toEqual([word()]);
      rerender(view({ ready: true, latest: latestView() }));
      expect(seen).toHaveBeenCalledTimes(1);
    } finally {
      Element.prototype.scrollIntoView = before;
      height.mockRestore();
      vi.unstubAllGlobals();
    }
  });

  it("brings the word into view before the paint, once what moves in is there", () => {
    const seen = vi.fn();
    const before = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = seen;
    const height = vi
      .spyOn(Element.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      const slot = <div className="moved" />;
      const { container, rerender } = render(view({ asks: true, cards: slot }));
      rerender(view({ asks: true, cards: slot, ready: true }));
      expect(seen).not.toHaveBeenCalled();
      container
        .querySelector(".word .moved")!
        .append(document.createElement("p"));
      // No observer, no frame: the commit itself places it.
      rerender(view({ asks: true, cards: slot, ready: true }));
      expect(seen.mock.contexts).toEqual([word()]);
      expect(seen).toHaveBeenCalledWith({
        block: "nearest",
        behavior: "instant",
      });
    } finally {
      Element.prototype.scrollIntoView = before;
      height.mockRestore();
    }
  });

  it("leaves the page where the owner scrolled it", () => {
    const seen = vi.fn();
    const before = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = seen;
    const height = vi
      .spyOn(Element.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      const { container, rerender } = render(view());
      container.querySelector(".page")!.scrollTop = 40;
      rerender(view({ ready: true }));
      expect(seen).not.toHaveBeenCalled();
      // The same commit places a page at its top.
      render(view({ ready: true }));
      expect(seen).toHaveBeenCalledTimes(1);
    } finally {
      Element.prototype.scrollIntoView = before;
      height.mockRestore();
    }
  });

  it("keeps a card at its station while it waits, then follows the run", () => {
    const cards = <div>Question card</div>;
    const { rerender } = render(view({ asks: true, cards }));
    const at0 = word().closest("li");
    const gate: FactoryViewProps["now"] = {
      mode: "work",
      why: "working",
      step: step("gate", "running"),
    };
    rerender(view({ asks: true, cards, now: gate }));
    expect(word().closest("li")).toBe(at0);
    rerender(view({ now: gate }));
    expect(word().closest("li")).toBe(stepRow("Gate"));
  });

  it("prints cost and tokens, or the model alone, for a running placed subagent row", () => {
    const run = builtRun();
    run.steps[1].runs = [
      {
        kind: "unit",
        id: "agent-1",
        title: "plan-review",
        model: "gpt-codex",
        state: "running",
        at: at(13, 25),
        tokens: 500,
        cost: { usd: 0.3, atLeast: false, estimate: true },
      },
      {
        kind: "unit",
        id: "agent-2",
        title: "plan-review-2",
        model: "gpt-codex",
        state: "running",
        at: at(13, 26),
      },
    ];
    render(view({ run }));
    const check = stepRow("Plan check");
    const withTokens = within(check)
      .getByText("plan-review")
      .closest("li.kid") as HTMLElement;
    expect(figures(withTokens).slice(1)).toEqual(["gpt-5.2-codex", "≈$0.30"]);
    expect(within(withTokens).getByText("500 tokens")).toBeInTheDocument();
    const noTokens = within(check)
      .getByText("plan-review-2")
      .closest("li.kid") as HTMLElement;
    expect(within(noTokens).getByText("gpt-5.2-codex")).toBeInTheDocument();
  });

  it("words a waiting session with its wait text or waiting on you", () => {
    const run = builtRun();
    run.steps[2].runs.push(
      {
        kind: "session",
        id: "u-wait",
        sessionId: "u-wait",
        title: "U5: Waiting without text",
        state: "running",
        waiting: true,
        at: at(13, 45),
      },
      {
        kind: "session",
        id: "u-wait-doing",
        sessionId: "u-wait-doing",
        title: "U6: Waiting with text",
        state: "running",
        waiting: true,
        doing: "Which key?",
        at: at(13, 46),
      },
    );
    render(view({ run }));
    const units = stepRow("Build");
    expect(within(units).getByText("Waiting on you")).toBeInTheDocument();
    expect(within(units).getByText("Which key?")).toBeInTheDocument();
  });

  it("prints done without a time when a run has no end", () => {
    const run = builtRun();
    run.steps[2].runs.push({
      kind: "unit",
      id: "u-noend",
      title: "U5: No end yet",
      model: "claude-sonnet",
      state: "done",
      at: at(13, 50),
    });
    render(view({ run }));
    const units = stepRow("Build");
    const row = within(units)
      .getByText("No end yet")
      .closest("li.kid") as HTMLElement;
    expect(within(row).getByText("Done")).toBeInTheDocument();
    expect(within(row).queryByText(/done /)).toBeNull();
  });

  it("reads waiting statuses as waiting on you without a now", () => {
    const { rerender } = render(
      view({ session: session({ status: "plan" }), now: undefined }),
    );
    const headline = () =>
      document.querySelector(".page-top .label-pill") as HTMLElement;
    expect(headline()).toHaveTextContent("waiting on you");

    rerender(view({ session: session({ status: "working" }), now: undefined }));
    expect(headline()).toHaveTextContent("working");
  });

  it("leaves a step to come to its empty dot, in words only for a screen reader", () => {
    const run = builtRun();
    run.steps.push(stepLine(step("merge", "pending")));
    render(view({ run }));
    const merge = stepRow("Merge");
    expect(within(merge).getByText("not yet")).toHaveClass("sr-only");
    expect(merge.querySelector(".s")).toBeNull();
  });

  describe("where the run works", () => {
    const units = step("units", "pending");
    const fresh = (): RunModel => ({
      ...builtRun(),
      steps: [
        stepLine(step("spec", "done")),
        stepLine(units),
        stepLine(step("code_review", "pending")),
      ],
    });
    const ownRow = () =>
      screen
        .queryByText("Orchestrating", { selector: ".tl-step" })
        ?.closest("li") ?? null;

    it("pulses at a step whose first pass is still to begin", () => {
      const now = { mode: "work", why: "working", step: units } as const;
      render(view({ run: fresh(), now }));
      expect(stepRow("Build")).toHaveClass("run", "live");
      expect(within(stepRow("Build")).getByText("Preparing")).toBeVisible();
      expect(within(stepRow("Build")).queryByText("not yet")).toBeNull();
      expect(stepRow("Code review")).toHaveClass("skip");
      expect(stepRow("Code review")).not.toHaveClass("live");
      expect(ownRow()).toBeNull();
    });

    it("stands still while it waits on the owner, until the reply is sent", () => {
      const now = { mode: "you", why: "stopped", step: units } as const;
      const { rerender } = render(view({ run: fresh(), now }));
      expect(stepRow("Build")).toHaveClass("you", "skip");
      expect(stepRow("Build")).not.toHaveClass("live");
      expect(screen.queryByText("Preparing")).toBeNull();

      rerender(view({ run: fresh(), now, sending: true }));
      expect(stepRow("Build")).toHaveClass("run", "live");
      expect(stepRow("Build")).not.toHaveClass("you");
    });

    it("keeps the color and tag of a stamp that does not hold", () => {
      const review = step("code_review", "stale");
      const run = fresh();
      run.steps[2] = stepLine(review);
      const now = { mode: "work", why: "working", step: review } as const;
      render(view({ run, now }));
      const row = stepRow("Code review");
      expect(row).toHaveClass("hint", "live");
      expect(row.querySelector(".ftag.hint")).toBeInTheDocument();
    });

    it("says beside a stale review's tag that the fixes were not reviewed", () => {
      const run = fresh();
      run.steps[2] = stepLine(step("code_review", "stale", { count: 12 }));
      const { rerender } = render(view({ run }));
      const row = () => stepRow("Code review");
      expect(row().querySelector(".ftag.hint")).toHaveTextContent("stale");
      expect(row().querySelector(".s")).toHaveTextContent(
        /^12 findings\s·\sfixes not reviewed yet$/,
      );
      run.steps[2] = stepLine(step("code_review", "stale", { cut: true }));
      rerender(view({ run: { ...run } }));
      expect(row().querySelector(".s")).toHaveTextContent(
        /^Findings not counted\s·\sfixes not reviewed yet$/,
      );
    });

    it("has a row for the orchestrator's own work, after the last step begun", () => {
      const { rerender } = render(view({ run: fresh(), now: undefined }));
      const row = ownRow() as HTMLElement;
      expect(row).toHaveClass("run", "live");
      expect(document.querySelectorAll(".tl-row.live")).toHaveLength(1);
      expect(row.nextElementSibling).toBe(stepRow("Build"));
      // Since the owner's message, the last thing that happened.
      expect(row.querySelector(".tl-time")).toHaveTextContent(
        formatTime(new Date(at(13, 58))),
      );
      // The word stays at the step before it.
      expect(row.previousElementSibling).toContainElement(word());

      // Before any step it comes first.
      const run = fresh();
      run.steps = run.steps.slice(1);
      rerender(view({ run, now: undefined }));
      expect(ownRow()?.previousElementSibling).toBeNull();
    });

    describe("before a merge without a go", () => {
      const merge = step("merge", "pending");
      const run = (more: Partial<StepLine> = {}): RunModel => ({
        ...builtRun(),
        steps: [
          stepLine(step("gate", "done"), {
            at: at(13, 40),
            ms: 2 * 60_000,
            ...more,
          }),
          stepLine(merge),
        ],
      });
      const work = { mode: "work", why: "working", step: merge } as const;
      const since = () => ownRow()?.querySelector(".tl-time");

      it("counts from the turn's start, whoever began it", () => {
        const s = session({ turnStartedAt: at(14, 30) });
        render(view({ run: run(), now: work, session: s }));
        expect(since()).toHaveTextContent(formatTime(new Date(at(14, 30))));
      });

      it("counts to the end of what ended, not of what still runs", () => {
        const kid = {
          kind: "session",
          id: "k",
          state: "running",
          at: at(13, 41),
          ms: 3 * 3_600_000,
        } as const;
        render(view({ run: run({ runs: [kid] }), now: work }));
        expect(since()).toHaveTextContent(formatTime(new Date(at(13, 58))));
      });

      it.each(["children", "background"] as const)(
        "is not at work while only its %s are",
        (why) => {
          render(view({ run: run(), now: { ...work, why } }));
          expect(ownRow()).toBeNull();
        },
      );

      it("shows a card where the run waits, not where the word stood", () => {
        const cards = <div>Approval card</div>;
        const waits = { mode: "you", why: "approval", step: merge } as const;
        const { rerender } = render(view({ run: run(), now: work }));
        expect(word().closest("li")).toBe(stepRow("Gate"));
        rerender(view({ run: run(), now: waits, cards }));
        expect(word().closest("li")).toBe(stepRow("Merge"));

        // The card can come before the word that the run waits.
        rerender(view({ run: run(), now: work }));
        expect(word().closest("li")).toBe(stepRow("Gate"));
        rerender(view({ run: run(), now: work, cards }));
        rerender(view({ run: run(), now: waits, cards }));
        expect(word().closest("li")).toBe(stepRow("Merge"));
      });
    });

    it("prepares a merge on the owner's word only", () => {
      const merge = step("merge", "pending");
      const run = { ...builtRun(), steps: [stepLine(merge)] };
      const now = { mode: "work", why: "working", step: merge } as const;
      const { rerender } = render(view({ run, now }));
      expect(stepRow("Merge")).toHaveClass("skip");
      expect(stepRow("Merge")).not.toHaveClass("live");
      expect(ownRow()).toBeInTheDocument();

      const go = session({ course: { ...course, go: { through: "merge" } } });
      rerender(view({ run, now, session: go }));
      expect(stepRow("Merge")).toHaveClass("run", "live");
      expect(ownRow()).toBeNull();
    });

    it("leaves the pulse to the release CI cuts, not to the deploy after it", () => {
      const deploy = step("deploy", "pending");
      const run = {
        ...builtRun(),
        steps: [stepLine(step("release", "ci")), stepLine(deploy)],
      };
      render(view({ run, now: { mode: "machine", why: "ci", step: deploy } }));
      expect(stepRow("Release")).toHaveClass("run");
      expect(stepRow("Deploy")).toHaveClass("skip");
      expect(ownRow()).toBeNull();
    });

    it("stands at the breakdown, not the units, while the work is split", () => {
      const run = fresh();
      const line = (state: CourseStep["state"]) =>
        stepLine(step("units", state), {
          key: "breakdown",
          breakdown: true,
          at: at(13, 2),
          ms: 4 * 60_000,
          running: state === "pending",
        });
      run.steps.splice(1, 0, line("pending"));
      const work = { mode: "work", why: "working", step: units } as const;
      const { rerender } = render(view({ run, now: work }));
      expect(stepRow("Breakdown")).toHaveClass("run", "live");
      expect(stepRow("Breakdown")).toHaveTextContent(
        /Splitting the work into units4m/,
      );
      expect(stepRow("Build")).toHaveClass("skip");
      expect(word().closest("li")).toBe(stepRow("Breakdown"));
      expect(document.querySelector(".page-top .label-pill")).toHaveTextContent(
        "working, through Breakdown",
      );

      rerender(view({ run, now: { ...work, mode: "rest", why: "stopped" } }));
      expect(stepRow("Breakdown")).not.toHaveClass("you");
      expect(screen.getByText(/^Stopped at Breakdown/)).toBeVisible();

      const running = step("units", "running");
      run.steps.splice(1, 2, line("done"), stepLine(running));
      rerender(view({ run: { ...run }, now: { ...work, step: running } }));
      expect(stepRow("Breakdown")).toHaveClass("ok");
      expect(stepRow("Breakdown")).toHaveTextContent(/Done4m/);
      expect(stepRow("Build")).toHaveClass("run", "live");
    });
  });

  it("opens the spec session from the plan's approval", () => {
    const run = builtRun();
    run.steps.unshift(
      decisionLine(
        "spec",
        {
          kind: "plan",
          given: true,
          waits: [],
          version: 1,
          specId: "the-spec",
        },
        at(13, 0),
      ),
    );
    const onOpen = vi.fn();
    const { rerender } = render(view({ run }, onOpen));
    const word = () => stepRow("You approved Plan v1");
    fireEvent.click(within(word()).getByRole("link"));
    expect(onOpen).toHaveBeenCalledWith("the-spec");
    expect(within(stepRow("Gate")).queryByRole("link")).toBeNull();

    // Deleted: nothing to open.
    rerender(
      <MainSession.Provider value={() => undefined}>
        {view({ run }, onOpen)}
      </MainSession.Provider>,
    );
    expect(within(word()).queryByRole("link")).toBeNull();
  });

  // The approved mock's scenarios, from the course and the ledger on.
  describe("the owner's decisions and a running turn's cost", () => {
    const totals = (costUsd?: number) => ({
      turns: 1,
      unreportedTurns: 0,
      durationMs: 1,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheReadTokens: 0,
        cacheWriteTokens: 0,
      },
      costUsd,
    });
    const linked = [
      {
        sessionId: "the-spec",
        provider: "claude" as const,
        model: "claude-opus",
        archived: false,
        totals: totals(1.4),
        models: [],
      },
    ];
    const own = [
      { at: at(10, 27), model: "claude-fable", costUsd: 0.42 },
      { at: at(10, 35), model: "claude-fable", costUsd: 0.35 },
    ];
    const usage = (more: Partial<SessionUsage>): SessionUsage => ({
      sessionId: "orch",
      provider: "claude",
      totals: totals(),
      models: [],
      helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
      started: [],
      linked,
      turns: [],
      ...more,
    });
    const open = usage({
      open: {
        own,
        subagents: [{ toolId: "u1", costUsd: 2.1 }],
        models: [],
        costUsd: 3.05,
      },
    });
    const ended = usage({
      totals: totals(3.05),
      turns: [
        {
          seq: 1,
          turn: "t1",
          startedAt: at(10, 26),
          endedAt: at(10, 50),
          durationMs: 1,
          outcome: "ok",
          provider: "claude",
          model: "claude-fable",
          effort: "high",
          usage: totals().usage,
          costUsd: 3.05,
          models: [],
          own,
          subagents: [
            {
              toolId: "u1",
              agentType: "implementer",
              background: false,
              startedAt: at(10, 28),
              durationMs: 300_000,
              status: "ok",
              costUsd: 2.1,
            },
          ],
        },
      ],
    });
    const specSession = (mocked: boolean) =>
      session({
        id: "the-spec",
        kind: "spec",
        role: undefined,
        builtBy: "orch",
        course: {
          steps: [
            ...(mocked
              ? [
                  step("mock", "done", { at: at(10, 2) }),
                  step("mock_review", "done", { at: at(10, 9) }),
                ]
              : []),
            step("plan", "done", { at: at(10, 26), version: 1 }),
            step("plan_check", "done", { at: at(10, 16), read: 1 }),
          ],
          spans: [
            {
              step: "plan",
              seq: 3,
              at: at(10, 17),
              end: at(10, 26),
            },
          ],
          ...(mocked && { mocks: [{ round: 1, file: "docs/a.html" }] }),
        },
      });
    const build = (
      ship: CourseStep["state"],
      more: Partial<Course> = {},
      gate: CourseStep = step("gate", "done", { at: at(10, 47) }),
    ): SessionSummary =>
      session({
        course: {
          steps: [
            step("spec", "done", {
              at: at(10, 27),
              spec: { sessionId: "the-spec", title: "Target", version: 1 },
            }),
            step("units", "done"),
            step("code_review", "done"),
            gate,
            step("merge", ship, ship === "done" ? { at: at(10, 53) } : {}),
            step("deploy", ship, ship === "done" ? { at: at(10, 58) } : {}),
          ],
          spans: [
            { step: "units", seq: 1, at: at(10, 28), end: at(10, 33) },
            { step: "code_review", seq: 2, at: at(10, 34), end: at(10, 38) },
          ],
          units: [{ id: "u1", step: "units", state: "done", at: at(10, 28) }],
          ...more,
        },
      });
    const shown = (
      s: SessionSummary,
      u: SessionUsage,
      now?: FactoryViewProps["now"],
      mocked = false,
    ) => {
      const sessions = [s, specSession(mocked)];
      const run = withPlanning(
        runModel(s, [], u, new Map(), Date.parse(at(10, 40))),
        planningOf(s, sessions),
        sessions,
        u,
        Date.parse(at(10, 40)),
      );
      return view({ session: s, run, now });
    };
    const decisions = () => [
      ...document.querySelectorAll<HTMLElement>(".tl-row.dec"),
    ];
    const names = () =>
      [...document.querySelectorAll(".tline .tl-step")].map(
        (el) => el.firstChild?.textContent,
      );
    const amounts = () =>
      [...document.querySelectorAll(".tl-cost")]
        .map((el) => el.textContent)
        .filter((text) => text.includes("$"));

    afterEach(() => {
      const rows = decisions();
      expect(rows.length).toBeGreaterThan(0);
      for (const row of rows) {
        expect(row.querySelector(".tl-dot svg")).not.toBeNull();
        expect(row.querySelector(".tl-cost")).toBeNull();
      }
      expect(names()).not.toContain("Spec");
      expect(names()).not.toContain("Mock review");
      expect(stepRow("Plan")).not.toHaveTextContent(/approved/i);
    });

    it("A: under way, the running turn's amounts are estimates", () => {
      const now = {
        mode: "work",
        why: "working",
        step: step("units", "running"),
      } as const;
      const { rerender } = render(shown(build("pending"), open, now));
      expect(names()).toEqual([
        "Plan check",
        "Plan",
        "You approved Plan v1",
        "Breakdown",
        "Build",
        "run",
        "Code review",
        "Gate",
        "Your go",
        "Merge",
        "Deploy",
      ]);
      const [plan, go] = decisions();
      expect(plan).toHaveClass("given");
      expect(plan).toHaveTextContent(
        `Build started ${formatTime(new Date(at(10, 27)))}`,
      );
      expect(go).toHaveClass("coming");
      expect(within(go).getByText("not yet")).toHaveClass("sr-only");
      expect(go.querySelector(".tl-time")).toBeEmptyDOMElement();
      expect(stepRow("Build")).toHaveTextContent("≈$2.10");
      for (const name of ["Breakdown", "Code review", "Gate"])
        expect(figures(stepRow(name)).slice(1)).toEqual(["", ""]);
      expect(costOf("Orchestrating")).toHaveTextContent("≈$0.95");
      expect(costOf("Steps")).toHaveTextContent("≈$3.50");
      expect(stepRow("Plan").querySelector(".tl-cost")).toHaveTextContent(
        /^\$1\.40$/,
      );
      expect(costTotal()).toHaveTextContent("≈$4.45");

      // The same rows, once the turn has ended.
      const before = amounts();
      rerender(shown(build("pending"), ended, now));
      expect(amounts()).toEqual(before.map((text) => text.replace("≈", "")));
      expect(costTotal()).toHaveTextContent("$4.45");
      expect(document.body).not.toHaveTextContent("≈");
    });

    it("B: waiting on the go, at its row with the word, not at the merge", () => {
      const now = {
        mode: "you",
        why: "pull",
        step: step("merge", "pending"),
      } as const;
      const { rerender } = render(shown(build("pending"), ended, now));
      const go = stepRow("Your go");
      expect(go).toHaveClass("dec", "wait");
      expect(go.querySelector(".s")).toHaveTextContent(/^Waiting on you$/);
      expect(word().closest("li")).toBe(go);
      expect(stepRow("Merge")).toHaveClass("skip");
      expect(stepRow("Merge")).not.toHaveClass("you");

      const said = build("pending", {
        go: { through: "deploy" },
        decisions: [{ kind: "go", at: at(10, 52), through: "deploy" }],
      });
      rerender(shown(said, ended, { ...now, mode: "work", why: "working" }));
      expect(screen.queryByText("Your go")).toBeNull();
      expect(stepRow("You said go through deploy")).toHaveClass("given");
      expect(stepRow("Merge")).toHaveClass("run", "live");
      expect(word().closest("li")).toBe(stepRow("Merge"));
    });

    it("waits at the merge itself for anything but the go", () => {
      const at = (why: "approval" | "refused", state: CourseStep["state"]) =>
        shown(build(state), ended, {
          mode: "you",
          why,
          step: step("merge", state),
        });
      const { rerender } = render(at("approval", "pending"));
      for (const next of [undefined, at("refused", "refused")]) {
        if (next) rerender(next);
        expect(stepRow("Your go")).toHaveClass("coming");
        expect(stepRow("Merge")).toHaveClass("you");
        expect(word().closest("li")).toBe(stepRow("Merge"));
      }
    });

    it("C: shipped, the go stays before the merge", () => {
      const s = build("done", {
        decisions: [{ kind: "go", at: at(10, 52), through: "deploy" }],
      });
      render(shown(s, ended));
      expect(names().slice(-5)).toEqual([
        "Gate",
        "You said go through deploy",
        "Merge",
        "Deploy",
        "Orchestrating",
      ]);
      const go = stepRow("You said go through deploy");
      expect(go.querySelector(".tl-time")).toHaveTextContent(
        formatTime(new Date(at(10, 52))),
      );
      expect(word().closest("li")).toBe(stepRow("Deploy"));
    });

    it("D: with a mock, and a merge let through", () => {
      const s = build(
        "done",
        {
          decisions: [{ kind: "override", at: at(10, 52), missing: ["gate"] }],
        },
        step("gate", "missing"),
      );
      render(shown(s, ended, undefined, true));
      expect(names().slice(0, 5)).toEqual([
        "Mock",
        "You accepted the mock",
        "Plan check",
        "Plan",
        "You approved Plan v1",
      ]);
      expect(names().slice(-5)).toEqual([
        "Gate",
        "You let the merge through without Gate",
        "Merge",
        "Deploy",
        "Orchestrating",
      ]);
      expect(stepRow("Mock")).toHaveTextContent("cost in Plan");
    });
  });

  it("waits for the plan's approval at its own row, the plan proposed", () => {
    const s = session({
      course: {
        steps: [step("plan", "running", { at: at(13, 0), version: 1 })],
      },
    });
    const run = runModel(s, [], undefined, new Map(), Date.parse(at(13, 5)));
    const now = {
      mode: "you",
      why: "plan",
      step: step("plan", "running"),
    } as const;
    render(view({ session: s, run, now }));
    expect(stepRow("Your approval")).toHaveClass("dec", "wait");
    expect(word().closest("li")).toBe(stepRow("Your approval"));
    expect(stepRow("Plan")).toHaveClass("ok");
    expect(stepRow("Plan").querySelector(".s")).toHaveTextContent(/^Proposed/);
  });

  it("holds the word at the mock while the owner looks", () => {
    const s = session({
      course: {
        steps: [
          step("mock", "done", { at: at(13, 0) }),
          step("mock_review", "running", { at: at(13, 1) }),
          step("plan", "pending"),
        ],
      },
    });
    const run = runModel(s, [], undefined, new Map(), Date.parse(at(13, 5)));
    const now = {
      mode: "you",
      why: "asked",
      step: step("mock_review", "running"),
    } as const;
    const { rerender } = render(view({ session: s, run, now }));
    const look = () => stepRow("Your word on the mock");
    expect(look()).toHaveClass("wait");
    expect(word().closest("li")).toBe(look());

    // Its reply asks nothing: the look is offered, nothing waits.
    const rest = { ...now, mode: "rest", why: "stopped" } as const;
    rerender(view({ session: s, run, now: rest }));
    expect(look()).toHaveClass("coming");
    expect(word().closest("li")).toBe(look());

    // The reply is on its way.
    rerender(view({ session: s, run, now, sending: true }));
    expect(look()).toHaveClass("coming");
    expect(word().closest("li")).toBe(look());
  });

  it("renders the composer slot", () => {
    render(view());
    expect(screen.getByTestId("composer")).toBeInTheDocument();
  });
});
